package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"github.com/MoeForge/moego/ojson"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func (s *OpenAIGatewayService) validateUpstreamBaseURL(raw string) (string, error) {
	normalized, err := s.validateOutboundURL(raw)
	if err != nil {
		return "", fmt.Errorf("invalid base_url: %w", err)
	}
	return normalized, nil
}

// validateOutboundURL 按 security.url_allowlist 策略校验网关主动连接的出站 URL。
func (s *OpenAIGatewayService) validateOutboundURL(raw string) (string, error) {
	if s.cfg == nil {
		return urlvalidator.ValidateURLFormat(raw, false)
	}
	if !s.cfg.Security.URLAllowlist.Enabled {
		return urlvalidator.ValidateURLFormat(raw, s.cfg.Security.URLAllowlist.AllowInsecureHTTP)
	}
	return urlvalidator.ValidateHTTPSURL(raw, urlvalidator.ValidationOptions{
		AllowedHosts:     s.cfg.Security.URLAllowlist.UpstreamHosts,
		RequireAllowlist: true,
		AllowPrivate:     s.cfg.Security.URLAllowlist.AllowPrivateHosts,
	})
}

// buildOpenAIResponsesURL 组装 OpenAI Responses 端点。
// - base 以 /v1 结尾：追加 /responses
// - base 以其他版本段结尾（如 /v4）：追加 /responses
// - base 已是 /responses：原样返回
// - 其他情况：追加 /v1/responses
func buildOpenAIResponsesURL(base string) string {
	return buildOpenAIEndpointURL(base, "/v1/responses")
}

// buildOpenAIResponsesURLForPlatform 组装 Responses 端点（平台感知）。
// 供应商 profile 声明了 ResponsesPath 时按其拼接（如 DeepSeek 为无 /v1 前缀的
// /responses）；其余平台维持 /v1/responses。
func buildOpenAIResponsesURLForPlatform(platform string, base string) string {
	if profile := LookupProviderProfile(platform); profile != nil && profile.ResponsesPath != "" {
		return buildOpenAIEndpointURL(base, profile.ResponsesPath)
	}
	return buildOpenAIResponsesURL(base)
}

func shouldPreserveOpenAIResponsesNoneReasoningEffort(account *Account) bool {
	if account == nil {
		return false
	}
	if account.IsOpenAIPassthroughEnabled() {
		return true
	}
	if account.IsOpenAIOAuthLike() {
		return true
	}
	if !account.IsOpenAIApiKey() {
		return false
	}
	baseURL := strings.TrimSpace(account.GetCredential("base_url"))
	return baseURL == "" || isOfficialOpenAIModelsBaseURL(baseURL)
}

// acceptsOpenAIPromptCacheOptions reports whether the upstream is known to take
// prompt_cache_options. Compatible upstreams may reject it (#4417), and so do
// OpenAI models before GPT-5.6.
func acceptsOpenAIPromptCacheOptions(account *Account, upstreamModel string) bool {
	if !account.IsOpenAIApiKey() || (!isOpenAIGPT56Model(upstreamModel) && !isOpenAIGPT6Model(upstreamModel)) {
		return false
	}
	baseURL := account.GetOpenAIBaseURL()
	if isOfficialOpenAIModelsBaseURL(baseURL) {
		return true
	}
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	return strings.HasSuffix(host, ".api.openai.com") ||
		strings.HasSuffix(host, ".openai.azure.com") ||
		strings.HasSuffix(host, ".services.ai.azure.com") ||
		strings.HasSuffix(host, ".cognitiveservices.azure.com")
}

const openAIRequestBodyJSONValidatedKey = "openai_request_body_json_validated"

// MarkOpenAIRequestBodyJSONValidated 标记当前请求体已通过入口 JSON 语法校验，
// 供下游只读规范化步骤跳过重复的全量 gjson.ValidBytes 扫描。
func MarkOpenAIRequestBodyJSONValidated(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(openAIRequestBodyJSONValidatedKey, true)
}

func isOpenAIRequestBodyJSONValidated(c *gin.Context) bool {
	if c == nil {
		return false
	}
	v, ok := c.Get(openAIRequestBodyJSONValidatedKey)
	if !ok {
		return false
	}
	validated, ok := v.(bool)
	return ok && validated
}

// Codex 0.149.0 needs a single advertised effort to directly select a visible
// non-reasoning model. Treat that catalog-only "none" value as omission for
// compatible upstreams, while preserving official OpenAI request semantics.
func filterOpenAIResponsesNoneReasoningEffortForAccount(account *Account, body []byte) ([]byte, error) {
	if len(body) == 0 || shouldPreserveOpenAIResponsesNoneReasoningEffort(account) {
		return body, nil
	}
	mayEscape := JSONMayEscapePlainASCII(body)
	seenReasoning := !bytes.Contains(body, []byte(`"reasoning"`)) && !mayEscape
	seenNestedEffort := seenReasoning
	seenReasoningEffort := !bytes.Contains(body, []byte(`"reasoning_effort"`)) && !mayEscape
	if seenReasoning && seenReasoningEffort {
		return body, nil
	}

	root := parseRawJSONView(body)
	if !root.IsObject() {
		return body, nil
	}
	var reasoning, effortVal, reasoningEffort gjson.Result
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "reasoning":
			if !seenReasoning {
				reasoning = value
				seenReasoning = true
			}
			if !seenNestedEffort {
				if v := value.Get("effort"); v.Exists() {
					effortVal = v
					seenNestedEffort = true
				}
			}
		case "reasoning_effort":
			if !seenReasoningEffort {
				reasoningEffort = value
				seenReasoningEffort = true
			}
		}
		return !seenReasoning || !seenNestedEffort || !seenReasoningEffort
	})

	dropNestedNone := effortVal.Type == gjson.String && strings.EqualFold(strings.TrimSpace(effortVal.String()), "none")
	dropTopNone := reasoningEffort.Type == gjson.String && strings.EqualFold(strings.TrimSpace(reasoningEffort.String()), "none")
	dropEmptyReasoning := reasoning.IsObject() && !gjsonObjectHasMembers(reasoning)
	if !dropNestedNone && !dropTopNone && !dropEmptyReasoning {
		return body, nil
	}

	out := body
	if dropNestedNone {
		next, err := sjson.DeleteBytes(out, "reasoning.effort")
		if err != nil {
			return body, fmt.Errorf("strip reasoning.effort none placeholder: %w", err)
		}
		out = next
	}
	if dropTopNone {
		next, err := sjson.DeleteBytes(out, "reasoning_effort")
		if err != nil {
			return body, fmt.Errorf("strip reasoning_effort none placeholder: %w", err)
		}
		out = next
	}
	if r := parseRawJSONView(out).Get("reasoning"); r.IsObject() && !gjsonObjectHasMembers(r) {
		next, err := sjson.DeleteBytes(out, "reasoning")
		if err != nil {
			return body, fmt.Errorf("strip empty reasoning object: %w", err)
		}
		out = next
	}
	return out, nil
}

func gjsonObjectHasMembers(value gjson.Result) bool {
	if !value.IsObject() {
		return false
	}
	has := false
	value.ForEach(func(_, _ gjson.Result) bool {
		has = true
		return false
	})
	return has
}

func deleteOpenAIResponsesNoneReasoningEffortFromObject(account *Account, body map[string]any) {
	if body == nil || shouldPreserveOpenAIResponsesNoneReasoningEffort(account) {
		return
	}
	if effort, ok := body["reasoning_effort"].(string); ok && strings.EqualFold(strings.TrimSpace(effort), "none") {
		delete(body, "reasoning_effort")
	}
	reasoning, ok := body["reasoning"].(map[string]any)
	if !ok {
		return
	}
	if effort, ok := reasoning["effort"].(string); ok && strings.EqualFold(strings.TrimSpace(effort), "none") {
		delete(reasoning, "effort")
	}
	if len(reasoning) == 0 {
		delete(body, "reasoning")
	}
}

// normalizeDeepSeekResponsesRequestBody 适配无状态 CN Responses 端点：
// 强制 store=false 并清除 previous_response_id（DeepSeek / Kimi / Ollama Cloud
// 官方 Responses 均不支持服务端状态存储，携带这些字段会被拒绝）。
//
// DeepSeek 另需把兼容格式的图片输入归一化为官方 image_url 字段；openai
// 平台但 base_url 指向 api.deepseek.com 的映射账号同样走这条出站改写。
// 非 CN / 非 DeepSeek 上游原样返回。
//
// 请求体携带非 null 的 conversation 时返回 *openAIResponsesStatelessFieldError
// 且不改写 body：一律 400 是产品选择——显式失败优于静默丢上下文——不是该用法
// 不存在。依赖 conversation 的客户端把历史存在服务端、通常不重发 input，静默剥离
// 等于静默丢上下文（回答质量下降且零错误信号）。已知代价是 conversation + 完整
// input 的 non-stream 用法被误伤；出现真实此类客户端时按平台/账号开关显式
// 放行，不得回退静默剥离。
//
// 判定用 Type != gjson.Null 而非 Exists()：gjson 对 JSON null 也返回
// Exists()==true（Raw 非空），而 conversation: null 语义上与「省略该字段」等价
// （很多客户端会把可选字段序列化成 null），必须按无会话依赖正常出站。
func normalizeDeepSeekResponsesRequestBody(account *Account, body []byte) ([]byte, error) {
	if account == nil {
		return body, nil
	}
	applyStateless := account.UsesNativeCNResponses()
	applyImages := shouldAliasDeepSeekResponsesInputImages(account)
	if !applyStateless && !applyImages {
		return body, nil
	}
	if applyStateless && gjson.GetBytes(body, "conversation").Type != gjson.Null {
		return body, &openAIResponsesStatelessFieldError{field: "conversation"}
	}

	normalized := body
	if applyStateless {
		patched, err := sjson.SetBytes(normalized, "store", false)
		if err != nil {
			return body, fmt.Errorf("force responses store=false: %w", err)
		}
		normalized = patched
		if stripped, err := sjson.DeleteBytes(normalized, "previous_response_id"); err == nil {
			normalized = stripped
		}
	}

	var requestBody map[string]any
	if err := decodeOpenAIJSONUseNumber(normalized, &requestBody); err != nil {
		return normalized, nil
	}
	input, exists := requestBody["input"]
	if !exists {
		return normalized, nil
	}

	changed := false
	if liftedInput, lifted := apicompat.LiftResponsesToolOutputMedia(input); lifted {
		requestBody["input"] = liftedInput
		input = liftedInput
		changed = true
	}
	if applyImages {
		if aliased, aliasedChanged := aliasDeepSeekResponsesInputImages(input); aliasedChanged {
			requestBody["input"] = aliased
			changed = true
		}
	}
	if !changed {
		return normalized, nil
	}
	rebuilt, err := marshalOpenAIUpstreamJSON(requestBody)
	if err != nil {
		return normalized, nil
	}
	normalized = rebuilt
	return normalized, nil
}

// openAIResponsesStatelessFieldError 标记请求体携带无状态 Responses 端点不支持
// 的服务端状态字段（如 conversation）。网关必须把它应答为 400
// invalid_request_error，不得向上游转发，也不得触发账号 failover。
type openAIResponsesStatelessFieldError struct {
	field string
}

func (e *openAIResponsesStatelessFieldError) Error() string {
	return fmt.Sprintf(
		"%s is not supported on this stateless /responses endpoint: omit it and send the full input with store=false",
		e.field,
	)
}

// respondOpenAIStatelessFieldError 按 stripOpenAIResponsesInputNamespaces 的先例
// 把无状态端点不支持的字段应答为 400 invalid_request_error（由服务层写出响应，
// handler 侧 ensureForwardErrorResponse 检测到响应已提交便不再追加 fallback）。
// 写前 MarkResponseCommitted 与 cyber_policy / grok content 拒绝及 ollama_cloud
// 定价预检 400 同款：本 400 的错误消息（"%s is not supported ..."）不在
// openAIForwardErrorAlreadyCommunicated 识别的消息前缀里，不置位的话 handler 会因
// Writer 已写出而向 JSON body 尾部追加 SSE 终止帧，污染响应体。
func respondOpenAIStatelessFieldError(c *gin.Context, statelessErr *openAIResponsesStatelessFieldError) {
	if c == nil {
		return
	}
	writeServiceLocalInvalidRequestResponse(c, statelessErr.Error())
}

func shouldAliasDeepSeekResponsesInputImages(account *Account) bool {
	return targetsDeepSeekAPIHost(account)
}

// aliasDeepSeekResponsesInputImages 把图片 part 改写成 DeepSeek 官方形状：
// type=input_image，同时只保留字符串字段 image_url。仅有 file_id、没有可用
// URL 的 part 原样保留。
func aliasDeepSeekResponsesInputImages(input any) (any, bool) {
	items, ok := asDeepSeekResponsesSlice(input)
	if !ok {
		return input, false
	}
	changed := false
	for i, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if aliasDeepSeekResponsesInputItem(item) {
			items[i] = item
			changed = true
		}
	}
	if !changed {
		return input, false
	}
	return items, true
}

func aliasDeepSeekResponsesInputItem(item map[string]any) bool {
	changed := aliasDeepSeekResponsesImagePart(item)
	if content, exists := item["content"]; exists {
		if rewritten, did := aliasDeepSeekResponsesContent(content); did {
			item["content"] = rewritten
			changed = true
		}
	}
	if output, exists := item["output"]; exists {
		if rewritten, did := aliasDeepSeekResponsesContent(output); did {
			item["output"] = rewritten
			changed = true
		}
	}
	return changed
}

func aliasDeepSeekResponsesContent(content any) (any, bool) {
	parts, ok := asDeepSeekResponsesSlice(content)
	if !ok {
		return content, false
	}
	changed := false
	for i, raw := range parts {
		part, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if aliasDeepSeekResponsesImagePart(part) {
			parts[i] = part
			changed = true
		}
	}
	if !changed {
		return content, false
	}
	return parts, true
}

func aliasDeepSeekResponsesImagePart(part map[string]any) bool {
	partType := strings.TrimSpace(stringValue(part["type"]))
	switch partType {
	case "input_image", "image_url", "image":
	default:
		return false
	}
	imageURL := extractDeepSeekResponsesImageURL(part)
	if imageURL == "" {
		return false
	}
	changed := false
	if partType != "input_image" {
		part["type"] = "input_image"
		changed = true
	}
	if current, ok := part["image_url"].(string); !ok || strings.TrimSpace(current) != imageURL {
		part["image_url"] = imageURL
		changed = true
	}
	if _, exists := part["url"]; exists {
		delete(part, "url")
		changed = true
	}
	return changed
}

func extractDeepSeekResponsesImageURL(part map[string]any) string {
	if imageURL := deepSeekResponsesURLValue(part["image_url"]); imageURL != "" {
		return imageURL
	}
	if imageURL := deepSeekResponsesURLValue(part["url"]); imageURL != "" {
		return imageURL
	}
	if imageURL := deepSeekResponsesURLValue(part["image"]); imageURL != "" {
		return imageURL
	}
	source, ok := part["source"].(map[string]any)
	if !ok {
		return ""
	}
	if imageURL := deepSeekResponsesURLValue(source["url"]); imageURL != "" {
		return imageURL
	}
	data := strings.TrimSpace(stringValue(source["data"]))
	if data == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(data), "data:") {
		return data
	}
	mediaType := strings.TrimSpace(stringValue(source["media_type"]))
	if mediaType == "" {
		mediaType = "image/png"
	}
	return "data:" + mediaType + ";base64," + data
}

func deepSeekResponsesURLValue(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		if imageURL := strings.TrimSpace(stringValue(typed["url"])); imageURL != "" {
			return imageURL
		}
		return strings.TrimSpace(stringValue(typed["image_url"]))
	default:
		return ""
	}
}

func asDeepSeekResponsesSlice(value any) ([]any, bool) {
	switch items := value.(type) {
	case []any:
		return items, true
	case []map[string]any:
		out := make([]any, len(items))
		for i := range items {
			out[i] = items[i]
		}
		return out, true
	default:
		return nil, false
	}
}

func trimOpenAIEncryptedReasoningItems(reqBody map[string]any, stripReasoningID bool) bool {
	if len(reqBody) == 0 {
		return false
	}

	inputValue, has := reqBody["input"]
	if !has {
		return false
	}

	switch input := inputValue.(type) {
	case []any:
		filtered := input[:0]
		changed := false
		for _, item := range input {
			nextItem, itemChanged, keep := sanitizeEncryptedReasoningInputItem(item, stripReasoningID)
			if itemChanged {
				changed = true
			}
			if !keep {
				continue
			}
			filtered = append(filtered, nextItem)
		}
		if !changed {
			return false
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return true
		}
		reqBody["input"] = filtered
		return true
	case []map[string]any:
		filtered := input[:0]
		changed := false
		for _, item := range input {
			nextItem, itemChanged, keep := sanitizeEncryptedReasoningInputItem(item, stripReasoningID)
			if itemChanged {
				changed = true
			}
			if !keep {
				continue
			}
			nextMap, ok := nextItem.(map[string]any)
			if !ok {
				filtered = append(filtered, item)
				continue
			}
			filtered = append(filtered, nextMap)
		}
		if !changed {
			return false
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return true
		}
		reqBody["input"] = filtered
		return true
	case map[string]any:
		nextItem, changed, keep := sanitizeEncryptedReasoningInputItem(input, stripReasoningID)
		if !changed {
			return false
		}
		if !keep {
			delete(reqBody, "input")
			return true
		}
		nextMap, ok := nextItem.(map[string]any)
		if !ok {
			return false
		}
		reqBody["input"] = nextMap
		return true
	default:
		return false
	}
}

func sanitizeEncryptedReasoningInputItem(item any, stripReasoningID bool) (next any, changed bool, keep bool) {
	inputItem, ok := item.(map[string]any)
	if !ok {
		return item, false, true
	}

	itemType, _ := inputItem["type"].(string)
	switch strings.TrimSpace(itemType) {
	case "compaction", "compaction_summary":
		if _, encrypted := inputItem["encrypted_content"]; encrypted {
			return nil, true, false
		}
		return item, false, true
	case "reasoning":
	default:
		return item, false, true
	}

	if _, has := inputItem["encrypted_content"]; has {
		delete(inputItem, "encrypted_content")
		// Without the ciphertext a retained rs_* would be a server-side
		// reference. Only remove it on stateless API-key retries.
		if id, _ := inputItem["id"].(string); stripReasoningID && strings.HasPrefix(strings.TrimSpace(id), "rs_") {
			delete(inputItem, "id")
		}
		changed = true
	}

	// xAI 422: "content": null 导致 untagged enum 反序列化失败
	if v, has := inputItem["content"]; has && v == nil {
		delete(inputItem, "content")
		changed = true
	}

	if !changed {
		return item, false, true
	}
	if len(inputItem) == 1 {
		return nil, true, false
	}
	return inputItem, true, true
}

// SanitizeOpenAICrossModeFailoverReasoning derives a failover attempt body from
// the canonical request body by dropping provider-specific encrypted reasoning
// input items in full (encrypted_content plus the coupled id/summary shape).
//
// This is the proactive counterpart to the reactive same-account
// invalid_encrypted_content recovery in Forward: when a failover switches from an
// OpenAI passthrough account (which forwards upstream-native encrypted reasoning,
// e.g. Kiro) to a non-passthrough account (e.g. Bedrock Mantle) that rejects the
// provider-specific reasoning IDs/shape, the whole reasoning item must go before
// the request reaches the new upstream. Same-account retries can keep the
// reasoning summary. For stateless API-key replay they drop the retained rs_*
// ID together with the rejected ciphertext.
//
// The input slice is treated as immutable and is never mutated; a distinct slice
// is returned only when changed is true.
func SanitizeOpenAICrossModeFailoverReasoning(body []byte) (sanitized []byte, changed bool, err error) {
	if len(body) == 0 {
		return body, false, nil
	}
	if !parseRawJSONView(body).Get("input").Exists() {
		return body, false, nil
	}
	var decoded map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &decoded); err != nil {
		return body, false, fmt.Errorf("decode cross-mode failover body: %w", err)
	}
	if !dropOpenAIEncryptedReasoningInputItems(decoded) {
		return body, false, nil
	}
	out, marshalErr := marshalOpenAIUpstreamJSON(decoded)
	if marshalErr != nil {
		return body, false, fmt.Errorf("serialize cross-mode failover body: %w", marshalErr)
	}
	return out, true, nil
}

// dropOpenAIEncryptedReasoningInputItems removes reasoning input items that carry
// provider-specific encrypted_content in full — including their coupled id and
// summary — and reports whether anything changed. Contrast with
// trimOpenAIEncryptedReasoningItems, which only strips fields while keeping the
// reasoning item skeleton.
func dropOpenAIEncryptedReasoningInputItems(reqBody map[string]any) bool {
	if len(reqBody) == 0 {
		return false
	}
	inputValue, has := reqBody["input"]
	if !has {
		return false
	}
	switch input := inputValue.(type) {
	case []any:
		filtered := input[:0]
		changed := false
		for _, item := range input {
			if isOpenAIEncryptedReasoningInputItem(item) {
				changed = true
				continue
			}
			filtered = append(filtered, item)
		}
		if !changed {
			return false
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return true
		}
		reqBody["input"] = filtered
		return true
	case []map[string]any:
		filtered := input[:0]
		changed := false
		for _, item := range input {
			if isOpenAIEncryptedReasoningInputItem(item) {
				changed = true
				continue
			}
			filtered = append(filtered, item)
		}
		if !changed {
			return false
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return true
		}
		reqBody["input"] = filtered
		return true
	case map[string]any:
		if isOpenAIEncryptedReasoningInputItem(input) {
			delete(reqBody, "input")
			return true
		}
		return false
	default:
		return false
	}
}

func isOpenAIEncryptedReasoningInputItem(item any) bool {
	inputItem, ok := item.(map[string]any)
	if !ok {
		return false
	}
	if itemType, _ := inputItem["type"].(string); strings.TrimSpace(itemType) != "reasoning" {
		return false
	}
	_, has := inputItem["encrypted_content"]
	return has
}

// IsOpenAIResponsesCompactPath reports whether the request targets the legacy
// /responses/compact endpoint, including its forwardable subpaths.
func IsOpenAIResponsesCompactPath(c *gin.Context) bool {
	return isOpenAIResponsesCompactPath(c)
}

func OpenAICompactSessionSeedKeyForTest() string {
	return openAICompactSessionSeedKey
}

func NormalizeOpenAICompactRequestBodyForTest(body []byte) ([]byte, bool, error) {
	return normalizeOpenAICompactRequestBody(body)
}

func isOpenAIResponsesCompactPath(c *gin.Context) bool {
	suffix := strings.TrimSpace(openAIResponsesRequestPathSuffix(c))
	return suffix == "/compact" || strings.HasPrefix(suffix, "/compact/")
}

func normalizeOpenAICompactRequestBody(body []byte) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}
	normalized := []byte(`{}`)
	// Keep the current Codex /compact schema while still dropping request-scoped
	// fields such as prompt_cache_key, store, and stream.
	for _, field := range []string{
		"model",
		"input",
		"instructions",
		"tools",
		"parallel_tool_calls",
		"reasoning",
		"service_tier",
		"text",
		"previous_response_id",
	} {
		value := gjson.GetBytes(body, field)
		if !value.Exists() {
			continue
		}
		next, err := sjson.SetRawBytes(normalized, field, []byte(value.Raw))
		if err != nil {
			return body, false, fmt.Errorf("normalize compact body %s: %w", field, err)
		}
		normalized = next
	}
	if next, removed, err := normalizeOpenAIParallelToolCallsWithoutTools(normalized, false); err != nil {
		return body, false, err
	} else if removed {
		normalized = next
	}

	if bytes.Equal(bytes.TrimSpace(body), bytes.TrimSpace(normalized)) {
		return body, false, nil
	}
	return normalized, true, nil
}

func isOpenAIPlaceholderToolType(name string) bool {
	name = strings.TrimSpace(name)
	return name == "" || strings.EqualFold(name, "none") || strings.EqualFold(name, "null")
}

// Some clients emit placeholder entries alongside real tools. Limit cleanup
// to explicit top-level declarations. In particular, tool_choice:"none" is
// meaningful, and a tool without a type may still be a legacy definition.
func dropOpenAIPlaceholderTools(body []byte) ([]byte, bool, error) {
	if !bytes.Contains(body, []byte(`"tools"`)) && !JSONMayEscapePlainASCII(body) {
		return body, false, nil
	}
	tools := parseRawJSONView(body).Get("tools")
	if !tools.IsArray() {
		return body, false, nil
	}
	isPlaceholder := func(tool gjson.Result) bool {
		if tool.Type == gjson.Null {
			return true
		}
		kind := tool.Get("type")
		return (kind.Type == gjson.Null && kind.Exists()) ||
			(kind.Type == gjson.String && isOpenAIPlaceholderToolType(kind.Str))
	}
	// Do not allocate a replacement or re-encode a normal payload.
	found := false
	tools.ForEach(func(_, tool gjson.Result) bool {
		found = isPlaceholder(tool)
		return !found
	})
	if !found {
		return body, false, nil
	}
	kept := make([]byte, 0, len(tools.Raw))
	kept = append(kept, '[')
	tools.ForEach(func(_, tool gjson.Result) bool {
		if !isPlaceholder(tool) {
			if len(kept) > 1 {
				kept = append(kept, ',')
			}
			kept = append(kept, tool.Raw...)
		}
		return true
	})
	out, err := sjson.SetRawBytes(body, "tools", append(kept, ']'))
	if err != nil {
		return body, false, fmt.Errorf("remove placeholder Responses tools: %w", err)
	}
	return out, true, nil
}

func normalizeOpenAIParallelToolCallsWithoutTools(body []byte, responsesLite bool) ([]byte, bool, error) {
	if responsesLite {
		return body, false, nil
	}
	parallel := gjson.GetBytes(body, "parallel_tool_calls")
	if !parallel.Exists() {
		return body, false, nil
	}
	if openAIRequestBodyHasTools(body) {
		return body, false, nil
	}
	normalized, err := sjson.DeleteBytes(body, "parallel_tool_calls")
	if err != nil {
		return body, false, fmt.Errorf("normalize parallel_tool_calls without tools: %w", err)
	}
	return normalized, true, nil
}

// openAIRequestBodyHasTools 同时识别顶层 tools 和 input[].additional_tools。
// additional_tools 类型字符串只有在字面出现、或被能拼出可见 ASCII 的 \u 转义
// 拼出时才可能匹配，其余请求体跳过对 input 的结构扫描。
func openAIRequestBodyHasTools(body []byte) bool {
	root := parseRawJSONView(body)
	if gjsonArrayHasElements(root.Get("tools")) {
		return true
	}
	if !bytes.Contains(body, []byte("additional_tools")) && !JSONMayEscapePlainASCII(body) {
		return false
	}
	found := false
	isAdditionalToolsWithTools := func(item gjson.Result) bool {
		return strings.TrimSpace(item.Get("type").String()) == "additional_tools" && gjsonArrayHasElements(item.Get("tools"))
	}
	input := root.Get("input")
	if !input.IsArray() {
		// gjson 把非数组的值当作只含它自身的数组。
		return input.Type != gjson.Null && isAdditionalToolsWithTools(input)
	}
	input.ForEach(func(_, item gjson.Result) bool {
		found = isAdditionalToolsWithTools(item)
		return !found
	})
	return found
}

// gjsonArrayHasElements 不分配结果切片地判断数组是否非空。
func gjsonArrayHasElements(value gjson.Result) bool {
	if !value.IsArray() {
		return false
	}
	nonEmpty := false
	value.ForEach(func(_, _ gjson.Result) bool {
		nonEmpty = true
		return false
	})
	return nonEmpty
}

// normalizeOpenAIResponsesReasoningContentReplay removes non-portable
// reasoning.content arrays before history is sent to a real OpenAI Responses
// endpoint. Compatible providers may return visible reasoning blocks there,
// while OpenAI accepts only an empty array when the item is replayed.
//
// Keep the reasoning item and its portable fields (summary, encrypted_content,
// ids, and opaque extensions). Callers scope this normalization to OpenAI
// destinations; compatible providers may still consume their own content.
// shouldNormalizeOpenAIResponsesReasoningContentReplay reports whether account
// targets an official OpenAI Responses endpoint (api.openai.com or ChatGPT
// OAuth). Custom/self-hosted OpenAI-compatible base URLs keep reasoning.content
// intact; if a custom relay forwards to official OpenAI and rejects it with
// array_above_max_length, reactive retry still strips the rejected field.
func shouldNormalizeOpenAIResponsesReasoningContentReplay(account *Account) bool {
	if account == nil || !account.IsOpenAI() {
		return false
	}
	if account.IsOpenAIOAuthLike() {
		return true
	}
	if !account.IsOpenAIApiKey() {
		return false
	}
	if account.IsMultiProtocolAPIKey() || (account.UsesNativeCNResponses() && account.IsAdaptiveAPIProtocol()) {
		return false
	}
	baseURL := strings.TrimSpace(account.GetOpenAIBaseURL())
	if baseURL == "" {
		return true
	}
	return isOfficialOpenAIModelsBaseURL(baseURL)
}

func normalizeOpenAIResponsesReasoningContentReplay(body []byte) ([]byte, bool, error) {
	input := parseRawJSONView(body).Get("input")
	if !input.IsArray() {
		return body, false, nil
	}
	return normalizeOpenAIResponsesReasoningContentReplayWithInput(body, input)
}

func normalizeOpenAIResponsesReasoningContentReplayWithInput(body []byte, input gjson.Result) ([]byte, bool, error) {
	if !input.IsArray() {
		return body, false, nil
	}
	inputBytes := unsafe.Slice(unsafe.StringData(input.Raw), len(input.Raw))
	if !bytes.Contains(inputBytes, []byte("reasoning")) && !JSONMayEscapePlainASCII(inputBytes) {
		return body, false, nil
	}

	needsNormalization := false
	input.ForEach(func(_, item gjson.Result) bool {
		if strings.TrimSpace(item.Get("type").String()) != "reasoning" {
			return true
		}
		content := item.Get("content")
		if content.IsArray() && gjsonArrayHasElements(content) {
			needsNormalization = true
			return false
		}
		return true
	})
	if !needsNormalization {
		return body, false, nil
	}

	var reqBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &reqBody); err != nil {
		return body, false, fmt.Errorf("normalize OpenAI reasoning content replay: %w", err)
	}
	items, ok := reqBody["input"].([]any)
	if !ok {
		return body, false, nil
	}
	changed := false
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok || strings.TrimSpace(firstNonEmptyString(item["type"])) != "reasoning" {
			continue
		}
		content, ok := item["content"].([]any)
		if !ok || len(content) == 0 {
			continue
		}
		delete(item, "content")
		changed = true
	}
	if !changed {
		return body, false, nil
	}
	normalized, err := marshalOpenAIUpstreamJSON(reqBody)
	if err != nil {
		return body, false, fmt.Errorf("serialize normalized OpenAI reasoning content replay: %w", err)
	}
	return normalized, true, nil
}

// A stateless replay can carry a self-contained reasoning item. Keep its
// original ID for upstream history matching, but never invent a missing ID.
func preserveOpenAIReasoningID(cfg *config.Config) bool {
	return cfg == nil || cfg.Gateway.OpenAIPreserveReasoningID
}

func normalizeOpenAIAPIKeyStoreFalseReasoningReplay(body []byte, knownStoreFalse, preserveID bool) ([]byte, bool, error) {
	if !knownStoreFalse && gjson.GetBytes(body, "store").Type != gjson.False {
		return body, false, nil
	}
	root := parseRawJSONView(body)
	input := root.Get("input")
	if !input.IsArray() {
		return body, false, nil
	}
	if !root.IsObject() || !gjson.ValidBytes(body) || !utf8.Valid(body) || hasDuplicateJSONObjectKeys(root) {
		return normalizeOpenAIAPIKeyStoreFalseReasoningReplayDecoded(body, knownStoreFalse, preserveID)
	}

	// Only reasoning metadata needs decoding. Keep large image/tool results as
	// slices of the original JSON and copy them once into the final request.
	items := make([]string, 0)
	changed := false
	fallback := false
	var itemErr error
	input.ForEach(func(_, item gjson.Result) bool {
		if !item.IsObject() {
			items = append(items, item.Raw)
			return true
		}
		if hasDuplicateJSONObjectKeys(item) {
			fallback = true
			return false
		}
		typ := strings.TrimSpace(item.Get("type").String())
		id := strings.TrimSpace(item.Get("id").String())
		encrypted := item.Get("encrypted_content")
		if (typ == "reasoning" && (encrypted.Type != gjson.String || strings.TrimSpace(encrypted.Str) == "")) ||
			(typ == "item_reference" && strings.HasPrefix(id, "rs_")) {
			changed = true
			return true
		}
		stripID := typ == "reasoning" && !preserveID && strings.HasPrefix(id, "rs_")
		addSummary := typ == "reasoning" && item.Get("summary").Type == gjson.Null
		stripCallID := shouldStripOpenAIResponsesNonPairCallID(typ) && item.Get("call_id").Exists()
		if !stripID && !addSummary && !stripCallID {
			items = append(items, item.Raw)
			return true
		}
		var decoded map[string]any
		if err := decodeOpenAIJSONUseNumber([]byte(item.Raw), &decoded); err != nil {
			itemErr = err
			return false
		}
		if stripID {
			delete(decoded, "id")
		}
		if addSummary {
			decoded["summary"] = []any{}
		}
		if stripCallID {
			delete(decoded, "call_id")
		}
		encoded, err := marshalOpenAIUpstreamJSON(decoded)
		if err != nil {
			itemErr = err
			return false
		}
		items = append(items, string(encoded))
		changed = true
		return true
	})
	if fallback {
		return normalizeOpenAIAPIKeyStoreFalseReasoningReplayDecoded(body, knownStoreFalse, preserveID)
	}
	if itemErr != nil {
		return body, false, fmt.Errorf("normalize API-key store=false reasoning replay: %w", itemErr)
	}
	if !changed {
		return body, false, nil
	}
	return replaceOpenAIRawInput(body, input, items), true, nil
}

// Preserve the decoder's handling of unusual or duplicate-key input objects.
func normalizeOpenAIAPIKeyStoreFalseReasoningReplayDecoded(body []byte, knownStoreFalse, preserveID bool) ([]byte, bool, error) {
	if !knownStoreFalse && gjson.GetBytes(body, "store").Type != gjson.False {
		return body, false, nil
	}
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return body, false, nil
	}

	var reqBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &reqBody); err != nil {
		return body, false, fmt.Errorf("normalize API-key store=false reasoning replay: %w", err)
	}
	items, ok := reqBody["input"].([]any)
	if !ok {
		return body, false, nil
	}
	filtered := make([]any, 0, len(items))
	changed := false
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			filtered = append(filtered, rawItem)
			continue
		}
		typ := strings.TrimSpace(firstNonEmptyString(item["type"]))
		id := strings.TrimSpace(firstNonEmptyString(item["id"]))
		switch typ {
		case "reasoning":
			encryptedContent, hasEncryptedContent := item["encrypted_content"].(string)
			if !hasEncryptedContent || strings.TrimSpace(encryptedContent) == "" {
				changed = true
				continue
			}
			if !preserveID && strings.HasPrefix(id, "rs_") {
				delete(item, "id")
				changed = true
			}
			if summary, ok := item["summary"]; !ok || summary == nil {
				item["summary"] = []any{}
				changed = true
			}
		case "item_reference":
			if strings.HasPrefix(id, "rs_") {
				changed = true
				continue
			}
		}
		if shouldStripOpenAIResponsesNonPairCallID(typ) {
			if _, hasCallID := item["call_id"]; hasCallID {
				delete(item, "call_id")
				changed = true
			}
		}
		filtered = append(filtered, item)
	}
	if !changed {
		return body, false, nil
	}
	reqBody["input"] = filtered
	normalized, err := marshalOpenAIUpstreamJSON(reqBody)
	if err != nil {
		return body, false, fmt.Errorf("serialize API-key store=false reasoning replay: %w", err)
	}
	return normalized, true, nil
}

func normalizeOpenAICodexCompactReasoningEffortForAccount(c *gin.Context, account *Account, body []byte) ([]byte, bool, error) {
	if account == nil || !account.IsOpenAIOAuthLike() || !isOpenAIResponsesCompactPath(c) {
		return body, false, nil
	}

	requestedModel := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	effectiveModel := account.GetMappedModel(requestedModel)
	return normalizeOpenAICodexCompactReasoningEffort(body, effectiveModel)
}

func normalizeOpenAICodexCompactReasoningEffort(body []byte, effectiveModel string) ([]byte, bool, error) {
	if !isOpenAIGPT56Model(effectiveModel) ||
		!strings.EqualFold(strings.TrimSpace(gjson.GetBytes(body, "reasoning.effort").String()), "max") {
		return body, false, nil
	}

	// Codex Ultra 在客户端编排层会下发 max；ChatGPT compact 端点目前只接受到
	// xhigh。这里只降级 OpenAI OAuth 的 GPT-5.6 compact 子请求，普通 Responses、
	// API Key 请求和其他平台的 OAuth 请求保留 max。
	normalized, err := sjson.SetBytes(body, "reasoning.effort", "xhigh")
	if err != nil {
		return body, false, fmt.Errorf("normalize codex compact reasoning effort: %w", err)
	}
	return normalized, true, nil
}

func resolveOpenAICompactSessionID(c *gin.Context) string {
	if c != nil {
		if sessionID := strings.TrimSpace(c.GetHeader("session_id")); sessionID != "" {
			return sessionID
		}
		if conversationID := strings.TrimSpace(c.GetHeader("conversation_id")); conversationID != "" {
			return conversationID
		}
		if seed, ok := c.Get(openAICompactSessionSeedKey); ok {
			if seedStr, ok := seed.(string); ok && strings.TrimSpace(seedStr) != "" {
				return strings.TrimSpace(seedStr)
			}
		}
	}
	return uuid.NewString()
}

// openAIResponsesRequestPathSuffix 返回可拼接到上游 /responses URL 后面的子路径。
// 不可转发的子路径返回空串（退化为裸 /responses）；真正的拒绝由入口守卫
// IsForwardableOpenAIResponsesRequestPath 负责。这样即便将来新增路由漏挂守卫，
// 拼进上游 URL 的也只会是合规片段。
func openAIResponsesRequestPathSuffix(c *gin.Context) string {
	suffix, ok := sanitizedUpstreamPathSuffix(rawOpenAIResponsesRequestPathSuffix(c))
	if !ok {
		return ""
	}
	return suffix
}

// IsForwardableOpenAIResponsesRequestPath 判断入站请求携带的 /responses 子路径
// 是否可以安全转发。路由层用它在鉴权后、调度前直接拒绝畸形子路径。
func IsForwardableOpenAIResponsesRequestPath(c *gin.Context) bool {
	_, ok := sanitizedUpstreamPathSuffix(rawOpenAIResponsesRequestPathSuffix(c))
	return ok
}

// IsOpenAIResponsesInputTokensRequestPath reports whether the request targets
// the native Responses input-token counting endpoint.
func IsOpenAIResponsesInputTokensRequestPath(c *gin.Context) bool {
	return openAIResponsesRequestPathSuffix(c) == "/input_tokens"
}

// rawOpenAIResponsesRequestPathSuffix 仅做提取，不做任何安全判断。
func rawOpenAIResponsesRequestPathSuffix(c *gin.Context) string {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return ""
	}
	normalizedPath := strings.TrimRight(strings.TrimSpace(c.Request.URL.Path), "/")
	if normalizedPath == "" {
		return ""
	}
	idx := strings.LastIndex(normalizedPath, "/responses")
	if idx < 0 {
		return ""
	}
	suffix := normalizedPath[idx+len("/responses"):]
	if suffix == "" || suffix == "/" {
		return ""
	}
	if !strings.HasPrefix(suffix, "/") {
		return ""
	}
	return suffix
}

func appendOpenAIResponsesRequestPathSuffix(baseURL, suffix string) string {
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	// 兜底：调用方漏了校验时，这里也不会把不合规的片段拼进上游 URL。
	trimmedSuffix, ok := sanitizedUpstreamPathSuffix(suffix)
	if !ok || trimmedBase == "" || trimmedSuffix == "" {
		return trimmedBase
	}
	return trimmedBase + trimmedSuffix
}

func (s *OpenAIGatewayService) replaceModelInResponseBody(body []byte, fromModel, toModel string) []byte {
	// A mapped request must retain its public name even when upstream uses an alias.
	if fromModel == "" || toModel == "" || fromModel == toModel || !gjson.ValidBytes(body) {
		return body
	}
	if m := gjson.GetBytes(body, "model"); m.Type == gjson.String {
		newBody, err := sjson.SetBytes(body, "model", toModel)
		if err != nil {
			return body
		}
		return newBody
	}
	return body
}

func getOpenAIReasoningEffortFromReqBody(reqBody map[string]any, requestedModel string) (value string, present bool) {
	if reqBody == nil {
		return "", false
	}
	if strings.TrimSpace(requestedModel) == "" {
		if m, ok := reqBody["model"].(string); ok {
			requestedModel = strings.TrimSpace(m)
		}
	}

	if effort := latestResponsesInputEffortFromMap(reqBody, recognizedResponsesEffort(requestedModel)); effort != "" {
		return normalizeOpenAIUsageReasoningEffort(effort, requestedModel), true
	}

	if openai.GPT63ModelID(requestedModel) != "" && hasExperimentalPersistentInMap(reqBody) {
		return ReasoningEffortPersistent, true
	}

	// Primary: reasoning.effort
	if reasoning, ok := reqBody["reasoning"].(map[string]any); ok {
		if effort, ok := reasoning["effort"].(string); ok && strings.TrimSpace(effort) != "" {
			return normalizeOpenAIUsageReasoningEffort(effort, requestedModel), true
		}
	}

	// Fallback: some clients may use a flat field.
	if effort, ok := reqBody["reasoning_effort"].(string); ok && strings.TrimSpace(effort) != "" {
		return normalizeOpenAIUsageReasoningEffort(effort, requestedModel), true
	}

	return "", false
}

func deriveOpenAIReasoningEffortFromModel(model string) string {
	if strings.TrimSpace(model) == "" {
		return ""
	}

	modelID := strings.TrimSpace(model)
	if strings.Contains(modelID, "/") {
		parts := strings.Split(modelID, "/")
		modelID = parts[len(parts)-1]
	}

	parts := strings.FieldsFunc(strings.ToLower(modelID), func(r rune) bool {
		switch r {
		case '-', '_', ' ':
			return true
		default:
			return false
		}
	})
	if len(parts) == 0 {
		return ""
	}

	return normalizeOpenAIReasoningEffortForModel(parts[len(parts)-1], modelID)
}

// deriveOpenAIReasoningEffortFromModelCandidates 依次对每个候选模型做后缀推导，
// 返回第一个非空结果。
func deriveOpenAIReasoningEffortFromModelCandidates(models []string) string {
	for _, model := range models {
		if value := deriveOpenAIReasoningEffortFromModel(model); value != "" {
			return value
		}
	}
	return ""
}

type openAIRequestView struct {
	body                      []byte
	Model                     string
	Stream                    bool
	PromptCacheKey            string
	PreviousResponseID        string
	HasPreviousResponseID     bool
	ServiceTier               string
	ReasoningEffort           string
	ReasoningEffortTop        string
	HasExperimentalPersistent bool
	MetadataUserID            string
	HasInstructions           bool
	InstructionsEmpty         bool
	InstructionsRaw           string
	StoreIsFalse              bool
	HasParallelToolCalls      bool
	HasTextVerbosity          bool
	TextFormatType            string
	ResponseFormatType        string
	MaxOutputTokens           gjson.Result
	MaxTokens                 gjson.Result
	HasMaxCompletionTokens    bool
	HasPromptCacheRetention   bool
	HasSafetyIdentifier       bool
	HasPromptCacheOptions     bool
	Input                     gjson.Result
	patches                   []openAIRequestPatch
	patchesDisabled           bool
}

type openAIRequestPatch struct {
	path   string
	delete bool
	value  any
}

func newOpenAIRequestView(body []byte) openAIRequestView {
	if len(body) == 0 {
		return openAIRequestView{InstructionsEmpty: true}
	}

	const (
		modelField uint32 = 1 << iota
		streamField
		promptCacheKeyField
		previousResponseIDField
		serviceTierField
		reasoningField
		reasoningEffortTopField
		metadataField
		instructionsField
		storeField
		parallelToolCallsField
		textVerbosityField
		textFormatTypeField
		responseFormatField
		maxOutputTokensField
		maxTokensField
		maxCompletionTokensField
		promptCacheRetentionField
		safetyIdentifierField
		promptCacheOptionsField
		inputField
		allRequestViewFields = modelField | streamField | promptCacheKeyField |
			previousResponseIDField | serviceTierField | reasoningField | reasoningEffortTopField |
			metadataField | instructionsField | storeField | parallelToolCallsField |
			textVerbosityField | textFormatTypeField | responseFormatField |
			maxOutputTokensField | maxTokensField |
			maxCompletionTokensField | promptCacheRetentionField | safetyIdentifierField |
			promptCacheOptionsField | inputField
	)

	view := openAIRequestView{body: body, InstructionsEmpty: true}
	root := parseRawJSONView(body)
	if !root.IsObject() {
		return view
	}
	var seen uint32
	// parseRawJSONView reads body without copying, so extracted strings alias the
	// body. They flow into usage logs and async tasks that outlive the request, so
	// clone them; otherwise a multi-MB body stays alive after its budget is freed.
	field := func(value gjson.Result) string {
		return strings.Clone(strings.TrimSpace(value.String()))
	}
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "model":
			if seen&modelField == 0 {
				view.Model = field(value)
				seen |= modelField
			}
		case "stream":
			if seen&streamField == 0 {
				view.Stream = value.Bool()
				seen |= streamField
			}
		case "prompt_cache_key":
			if seen&promptCacheKeyField == 0 {
				view.PromptCacheKey = field(value)
				seen |= promptCacheKeyField
			}
		case "previous_response_id":
			if seen&previousResponseIDField == 0 {
				view.HasPreviousResponseID = true
				view.PreviousResponseID = field(value)
				seen |= previousResponseIDField
			}
		case "service_tier":
			if seen&serviceTierField == 0 {
				view.ServiceTier = field(value)
				seen |= serviceTierField
			}
		case "reasoning":
			if seen&reasoningField == 0 {
				if effort := value.Get("effort"); effort.Exists() {
					view.ReasoningEffort = field(effort)
					seen |= reasoningField
				}
			}
			if !view.HasExperimentalPersistent && value.Get("experimental.persistent").IsObject() {
				view.HasExperimentalPersistent = true
			}
		case "reasoning_effort":
			if seen&reasoningEffortTopField == 0 {
				view.ReasoningEffortTop = field(value)
				seen |= reasoningEffortTopField
			}
		case "metadata":
			if seen&metadataField == 0 {
				if uid := value.Get("user_id"); uid.Exists() {
					view.MetadataUserID = field(uid)
					seen |= metadataField
				}
			}
		case "instructions":
			if seen&instructionsField == 0 {
				view.HasInstructions = true
				view.InstructionsRaw = value.Raw
				view.InstructionsEmpty = value.Type != gjson.String || strings.TrimSpace(value.String()) == ""
				seen |= instructionsField
			}
		case "store":
			if seen&storeField == 0 {
				view.StoreIsFalse = value.Type == gjson.False
				seen |= storeField
			}
		case "parallel_tool_calls":
			if seen&parallelToolCallsField == 0 {
				view.HasParallelToolCalls = true
				seen |= parallelToolCallsField
			}
		case "text":
			if value.IsObject() {
				if seen&textVerbosityField == 0 && value.Get("verbosity").Exists() {
					view.HasTextVerbosity = true
					seen |= textVerbosityField
				}
				if seen&textFormatTypeField == 0 {
					if ft := value.Get("format.type"); ft.Exists() {
						view.TextFormatType = field(ft)
						seen |= textFormatTypeField
					}
				}
			}
		case "response_format":
			if seen&responseFormatField == 0 && value.IsObject() {
				if rt := value.Get("type"); rt.Exists() {
					view.ResponseFormatType = field(rt)
					seen |= responseFormatField
				}
			}
		case "max_output_tokens":
			if seen&maxOutputTokensField == 0 {
				view.MaxOutputTokens = value
				seen |= maxOutputTokensField
			}
		case "max_tokens":
			if seen&maxTokensField == 0 {
				view.MaxTokens = value
				seen |= maxTokensField
			}
		case "max_completion_tokens":
			if seen&maxCompletionTokensField == 0 {
				view.HasMaxCompletionTokens = true
				seen |= maxCompletionTokensField
			}
		case "prompt_cache_retention":
			if seen&promptCacheRetentionField == 0 {
				view.HasPromptCacheRetention = true
				seen |= promptCacheRetentionField
			}
		case "safety_identifier":
			if seen&safetyIdentifierField == 0 {
				view.HasSafetyIdentifier = true
				seen |= safetyIdentifierField
			}
		case "prompt_cache_options":
			if seen&promptCacheOptionsField == 0 {
				view.HasPromptCacheOptions = true
				seen |= promptCacheOptionsField
			}
		case "input":
			if seen&inputField == 0 {
				view.Input = value
				seen |= inputField
			}
		}
		return seen != allRequestViewFields
	})
	return view
}

// Decode 保留阶段一既有 full-map 行为；后续阶段会把调用点下沉到复杂分支。
func (v openAIRequestView) Decode(c *gin.Context) (map[string]any, error) {
	return getOpenAIRequestBodyMap(c, v.body)
}

func (v *openAIRequestView) MarkPatchSet(path string, value any) {
	if v == nil || v.patchesDisabled {
		return
	}
	path = strings.TrimSpace(path)
	if !isSimpleOpenAIRequestPatchPath(path) {
		v.DisablePatches()
		return
	}
	v.patches = append(v.patches, openAIRequestPatch{path: path, value: value})
}

func (v *openAIRequestView) MarkPatchDelete(path string) {
	if v == nil || v.patchesDisabled {
		return
	}
	path = strings.TrimSpace(path)
	if !isSimpleOpenAIRequestPatchPath(path) {
		v.DisablePatches()
		return
	}
	v.patches = append(v.patches, openAIRequestPatch{path: path, delete: true})
}

func isSimpleOpenAIRequestPatchPath(path string) bool {
	if path == "" || strings.ContainsRune(path, '\\') {
		return false
	}
	for _, part := range strings.Split(path, ".") {
		if strings.TrimSpace(part) == "" {
			return false
		}
	}
	return true
}

func (v *openAIRequestView) DisablePatches() {
	if v == nil {
		return
	}
	v.patchesDisabled = true
	v.patches = nil
}

// MovePatchesTo replays pending raw patches onto reqBody, decoded from the same
// unpatched body, when they cannot be applied as raw edits. Later edits must go
// to reqBody directly, so patching is disabled afterwards.
func (v *openAIRequestView) MovePatchesTo(reqBody map[string]any) {
	if v == nil {
		return
	}
	for _, patch := range v.patches {
		if patch.delete {
			deleteOpenAIRequestMapPath(reqBody, patch.path)
		} else {
			setOpenAIRequestMapPath(reqBody, patch.path, patch.value)
		}
	}
	v.DisablePatches()
}

func (v openAIRequestView) HasPatches() bool {
	return !v.patchesDisabled && len(v.patches) > 0
}

func (v openAIRequestView) ApplyPatches(ctx context.Context) ([]byte, error) {
	if v.patchesDisabled || len(v.patches) == 0 {
		return nil, errors.New("openai request patches disabled")
	}
	// Every strategy materializes one full output. Reserve the input size before
	// editing so an exhausted budget rejects without wasted work, then settle the
	// reservation to the exact output length.
	reserved := int64(len(v.body))
	if err := httputil.ReserveRequestBodyMemory(ctx, reserved); err != nil {
		return nil, err
	}
	out, err := v.materializePatches()
	if err != nil {
		httputil.ReleaseRequestBodyMemory(ctx, reserved)
		return nil, err
	}
	if extra := int64(len(out)) - reserved; extra > 0 {
		if err := httputil.ReserveRequestBodyMemory(ctx, extra); err != nil {
			httputil.ReleaseRequestBodyMemory(ctx, reserved)
			return nil, err
		}
	} else {
		httputil.ReleaseRequestBodyMemory(ctx, -extra)
	}
	return out, nil
}

func (v openAIRequestView) materializePatches() ([]byte, error) {
	// A single edit already needs only one output buffer. Keep sjson's exact
	// behavior for it and for inputs outside ojson's compatibility contract.
	if len(v.patches) == 1 || !v.canBatchPatches() {
		return v.applyPatchesSequential()
	}

	// Doc borrows the immutable request body only within this call. Materialize
	// once into owned storage; neither Doc nor its borrowed results escape.
	doc := ojson.NewDoc(v.body)
	for _, patch := range v.patches {
		var err error
		if patch.delete {
			err = doc.Delete(patch.path)
		} else {
			err = doc.Set(patch.path, patch.value)
		}
		if err != nil {
			// Doc rejects some edits sjson accepts (e.g. a key under an array).
			// Only scalar values reach here, so retrying runs no marshaler twice.
			return v.applyPatchesSequential()
		}
	}
	return doc.Bytes(), nil
}

func (v openAIRequestView) canBatchPatches() bool {
	// Doc indexes members of containers traversed by edits. Bound that scratch
	// metadata independently of body size; a large opaque input is fine, but a
	// dense object must not amplify memory before the output reservation.
	const maxBatchPatches = 16
	if len(v.patches) > maxBatchPatches {
		return false
	}
	for _, patch := range v.patches {
		if !patch.delete {
			switch patch.value.(type) {
			case nil, bool, string, json.Number, int, int8, int16, int32, int64,
				uint, uint8, uint16, uint32, uint64, float32, float64:
			default:
				// Container/custom values could introduce an unbounded object
				// for a later child edit, or run a marshaler twice on fallback.
				return false
			}
		}
		if !isOpenAIBatchPatchPath(patch.path) {
			return false
		}
	}
	for _, ancestor := range v.patches {
		for _, patch := range v.patches {
			// An ancestor edit can replace the checked object or expose a second
			// duplicate key. Keep those batches on the existing path.
			if len(patch.path) > len(ancestor.path) && patch.path[len(ancestor.path)] == '.' &&
				strings.HasPrefix(patch.path, ancestor.path) {
				return false
			}
		}
	}
	body := bytes.TrimSpace(v.body)
	if len(body) == 0 || body[0] != '{' {
		return false
	}
	// Borrow the body rather than copying it into a string. The scans below do
	// not retain results or materialize member maps.
	root := ojson.Parse(openAIWSPayloadStringView(body))
	for _, patch := range v.patches {
		for i := 0; i < len(patch.path); i++ {
			if patch.path[i] != '.' {
				continue
			}
			parent := root.Get(patch.path[:i])
			// sjson edits inside string parents differently. Inspect only the
			// original raw input: Doc.Get can copy an already edited container.
			if parent.Type == ojson.String || !openAIRequestPatchObjectIsSmall(parent) {
				return false
			}
		}
	}
	// Reject unsuitable shapes before paying for full validation. Only a valid
	// document reaches Doc; both borrowed readers tolerate malformed input.
	return openAIRequestPatchObjectIsSmall(root) && ojson.ValidBytes(body)
}

// isOpenAIBatchPatchPath narrows isSimpleOpenAIRequestPatchPath to what ojson
// and sjson address identically. Production paths are host-owned identifiers;
// queries, array indices, modifiers and non-ASCII keys retain sjson semantics.
func isOpenAIBatchPatchPath(path string) bool {
	start := true
	depth := 1
	for i := 0; i < len(path); i++ {
		c := path[i]
		if c == '.' && !start {
			depth++
			if depth > 4 {
				return false
			}
			start = true
			continue
		}
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') &&
			(start || c < '0' || c > '9') {
			return false
		}
		start = false
	}
	return !start
}

func openAIRequestPatchObjectIsSmall(value ojson.Result) bool {
	const maxMembers = 64
	if !value.IsObject() {
		return true
	}
	members := 0
	value.ForEach(func(_, _ ojson.Result) bool {
		members++
		return members <= maxMembers
	})
	return members <= maxMembers
}

func (v openAIRequestView) applyPatchesSequential() ([]byte, error) {
	body := v.body
	for _, patch := range v.patches {
		var err error
		if patch.delete {
			body, err = sjson.DeleteBytes(body, patch.path)
		} else {
			body, err = sjson.SetBytes(body, patch.path, patch.value)
		}
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

func setOpenAIRequestMapPath(reqBody map[string]any, path string, value any) {
	path = strings.TrimSpace(path)
	if reqBody == nil || path == "" {
		return
	}
	parts := strings.Split(path, ".")
	current := reqBody
	for _, part := range parts[:len(parts)-1] {
		part = strings.TrimSpace(part)
		if part == "" {
			return
		}
		next, _ := current[part].(map[string]any)
		if next == nil {
			next = map[string]any{}
			current[part] = next
		}
		current = next
	}
	last := strings.TrimSpace(parts[len(parts)-1])
	if last != "" {
		current[last] = value
	}
}

func deleteOpenAIRequestMapPath(reqBody map[string]any, path string) {
	path = strings.TrimSpace(path)
	if reqBody == nil || path == "" {
		return
	}
	parts := strings.Split(path, ".")
	current := reqBody
	for _, part := range parts[:len(parts)-1] {
		part = strings.TrimSpace(part)
		if part == "" {
			return
		}
		next, _ := current[part].(map[string]any)
		if next == nil {
			return
		}
		current = next
	}
	last := strings.TrimSpace(parts[len(parts)-1])
	if last != "" {
		delete(current, last)
	}
}

func extractOpenAIRequestMetaFromBody(body []byte) (model string, stream bool, promptCacheKey string) {
	view := newOpenAIRequestView(body)
	return view.Model, view.Stream, view.PromptCacheKey
}

func collectOpenAIContentBreakpointEdits(content gjson.Result, edits *[]jsonSpanEdit) error {
	if !content.IsArray() {
		return nil
	}
	var editErr error
	content.ForEach(func(_, part gjson.Result) bool {
		if !part.IsObject() || !part.Get("prompt_cache_breakpoint").Exists() {
			return true
		}
		cleaned, err := sjson.Delete(part.Raw, "prompt_cache_breakpoint")
		if err != nil {
			editErr = err
			return false
		}
		edit, ok := newJSONSpanEdit(part, cleaned)
		if !ok {
			editErr = fmt.Errorf("locate prompt_cache_breakpoint content part")
			return false
		}
		*edits = append(*edits, edit)
		return true
	})
	return editErr
}

func stripOpenAIInputFieldsAndContentBreakpoints(body []byte, itemKeys ...string) ([]byte, bool, error) {
	input := parseRawJSONView(body).Get("input")
	if !input.IsArray() {
		return body, false, nil
	}
	var edits []jsonSpanEdit
	var editErr error
	input.ForEach(func(_, item gjson.Result) bool {
		if !item.IsObject() {
			return true
		}
		raw := item.Raw
		itemChanged := false
		for _, key := range itemKeys {
			if !item.Get(key).Exists() {
				continue
			}
			var err error
			raw, err = sjson.Delete(raw, key)
			if err != nil {
				editErr = err
				return false
			}
			itemChanged = true
		}
		if itemChanged {
			var innerEdits []jsonSpanEdit
			if err := collectOpenAIContentBreakpointEdits(gjson.Parse(raw).Get("content"), &innerEdits); err != nil {
				editErr = err
				return false
			}
			if len(innerEdits) > 0 {
				next, ok := applyJSONSpanEdits([]byte(raw), innerEdits)
				if !ok {
					editErr = fmt.Errorf("apply prompt_cache_breakpoint edits on content")
					return false
				}
				raw = string(next)
			}
			edit, ok := newJSONSpanEdit(item, raw)
			if !ok {
				editErr = fmt.Errorf("locate input item edit")
				return false
			}
			edits = append(edits, edit)
			return true
		}
		if err := collectOpenAIContentBreakpointEdits(item.Get("content"), &edits); err != nil {
			editErr = err
			return false
		}
		return true
	})
	if editErr != nil {
		return nil, false, editErr
	}
	if len(edits) == 0 {
		return body, false, nil
	}
	out, ok := applyJSONSpanEdits(body, edits)
	if !ok {
		return nil, false, fmt.Errorf("apply input field edits")
	}
	return out, true, nil
}

func normalizeOpenAIOAuthResponsesCompatibilityFields(reqBody map[string]any) bool {
	if reqBody == nil {
		return false
	}
	changed := false
	if prompt, exists := reqBody["prompt"]; exists {
		if input, hasInput := reqBody["input"]; !hasInput || input == nil {
			if prompt != nil {
				reqBody["input"] = prompt
			}
		}
		delete(reqBody, "prompt")
		changed = true
	}
	if _, exists := reqBody["commands"]; exists {
		delete(reqBody, "commands")
		changed = true
	}
	// ChatGPT's Codex endpoint rejects explicit prompt_cache_breakpoint hints.
	if _, exists := reqBody["prompt_cache_breakpoint"]; exists {
		delete(reqBody, "prompt_cache_breakpoint")
		changed = true
	}
	// Codex can attach internal message metadata when a custom provider is
	// named OpenAI. ChatGPT rejects this field on input items (#7066).
	input, _ := reqBody["input"].([]any)
	for _, value := range input {
		item, ok := value.(map[string]any)
		if !ok {
			continue
		}
		if _, exists := item["internal_chat_message_metadata_passthrough"]; exists {
			delete(item, "internal_chat_message_metadata_passthrough")
			changed = true
		}
		if _, exists := item["prompt_cache_breakpoint"]; exists {
			delete(item, "prompt_cache_breakpoint")
			changed = true
		}
		content, _ := item["content"].([]any)
		for _, partValue := range content {
			part, ok := partValue.(map[string]any)
			if !ok {
				continue
			}
			if _, exists := part["prompt_cache_breakpoint"]; exists {
				delete(part, "prompt_cache_breakpoint")
				changed = true
			}
		}
	}
	return changed
}

func normalizeOpenAIOAuthResponsesCompatibilityBody(body []byte) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}
	normalized := body
	changed := false
	prompt := parseRawJSONView(normalized).Get("prompt")
	if prompt.Exists() {
		input := parseRawJSONView(normalized).Get("input")
		if prompt.Type != gjson.Null && (!input.Exists() || input.Type == gjson.Null) {
			next, err := sjson.SetRawBytes(normalized, "input", []byte(prompt.Raw))
			if err != nil {
				return body, false, fmt.Errorf("normalize oauth responses prompt: %w", err)
			}
			normalized = next
		}
		next, err := sjson.DeleteBytes(normalized, "prompt")
		if err != nil {
			return body, false, fmt.Errorf("normalize oauth responses delete prompt: %w", err)
		}
		normalized = next
		changed = true
	}
	if parseRawJSONView(normalized).Get("commands").Exists() {
		next, err := sjson.DeleteBytes(normalized, "commands")
		if err != nil {
			return body, false, fmt.Errorf("normalize oauth responses delete commands: %w", err)
		}
		normalized = next
		changed = true
	}
	mayEscape := JSONMayEscapePlainASCII(normalized)
	hasBreakpoint := mayEscape || bytes.Contains(normalized, []byte("prompt_cache_breakpoint"))
	if hasBreakpoint && parseRawJSONView(normalized).Get("prompt_cache_breakpoint").Exists() {
		next, err := sjson.DeleteBytes(normalized, "prompt_cache_breakpoint")
		if err != nil {
			return body, false, fmt.Errorf("normalize oauth responses delete prompt_cache_breakpoint: %w", err)
		}
		normalized = next
		changed = true
	}
	// Only remove compatibility fields on input items (and prompt_cache_breakpoint on content parts), never same-named user content.
	if hasBreakpoint || bytes.Contains(normalized, []byte("internal_chat_message_metadata_passthrough")) {
		next, inputChanged, err := stripOpenAIInputFieldsAndContentBreakpoints(
			normalized,
			"internal_chat_message_metadata_passthrough",
			"prompt_cache_breakpoint",
		)
		if err != nil {
			return body, false, fmt.Errorf("normalize oauth input compatibility fields: %w", err)
		}
		if inputChanged {
			return next, true, nil
		}
	}
	return normalized, changed, nil
}

func normalizeGPT63ResponsesRequest(body []byte, model string) ([]byte, error) {
	if openai.GPT63ModelID(model) == "" {
		return body, nil
	}
	if err := validateGPT61RawEffort(body, model); err != nil {
		return body, err
	}
	normalized, _, err := normalizeGPT6ResponsesSampling(body, model)
	return normalized, err
}

func normalizeGPT6ResponsesSampling(body []byte, model string) ([]byte, bool, error) {
	if (!openai.IsGPT6SolOrLunaModelSpelling(model) && !openai.IsGPT61SolModelSpelling(model) && openai.GPT62ModelID(model) == "" && openai.GPT63ModelID(model) == "") || gjson.GetBytes(body, "reasoning.effort").String() == "none" {
		return body, false, nil
	}
	out := body
	changed := false
	for _, key := range []string{"temperature", "top_p", "top_logprobs", "logprobs"} {
		if !gjson.GetBytes(out, key).Exists() {
			continue
		}
		var err error
		out, err = sjson.DeleteBytes(out, key)
		if err != nil {
			return body, false, fmt.Errorf("remove GPT-6 sampling parameter %s: %w", key, err)
		}
		changed = true
	}
	if include := parseRawJSONView(out).Get("include"); include.IsArray() {
		var kept []string
		removed := false
		include.ForEach(func(_, item gjson.Result) bool {
			if item.String() == "message.output_text.logprobs" {
				removed = true
				return true
			}
			kept = append(kept, item.Raw)
			return true
		})
		if removed {
			rewrittenInclude := "[" + strings.Join(kept, ",") + "]"
			edit, ok := newJSONSpanEdit(include, rewrittenInclude)
			if !ok {
				return body, false, fmt.Errorf("remove GPT-6 logprobs include: invalid span")
			}
			next, applied := applyJSONSpanEdits(out, []jsonSpanEdit{edit})
			if !applied {
				return body, false, fmt.Errorf("remove GPT-6 logprobs include: splice failed")
			}
			out = next
			changed = true
		}
	}
	return out, changed, nil
}

func normalizeOpenAIResponsesReasoningMode(body []byte, model string) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}
	// GPT-6 treats reasoning.mode and reasoning.effort as independent
	// official fields. Preserve both verbatim; earlier models retain the
	// established mode stripping and pro-to-max compatibility behavior.
	if model == "" {
		model = gjson.GetBytes(body, "model").String()
	}
	if isOpenAIGPT6Model(model) {
		return normalizeGPT6ResponsesSampling(body, model)
	}
	mode := gjson.GetBytes(body, "reasoning.mode")
	if !mode.Exists() || mode.Type != gjson.String {
		return body, false, nil
	}
	updated := body
	effort := gjson.GetBytes(body, "reasoning.effort")
	if (!effort.Exists() || effort.Type == gjson.Null || strings.TrimSpace(effort.String()) == "") &&
		strings.EqualFold(strings.TrimSpace(mode.String()), "pro") {
		var err error
		updated, err = sjson.SetBytes(updated, "reasoning.effort", "max")
		if err != nil {
			return body, false, fmt.Errorf("set reasoning effort for mode=pro: %w", err)
		}
	}
	updated, err := sjson.DeleteBytes(updated, "reasoning.mode")
	if err != nil {
		return body, false, fmt.Errorf("delete unsupported reasoning.mode: %w", err)
	}
	if reasoning := gjson.GetBytes(updated, "reasoning"); reasoning.Exists() && reasoning.IsObject() && len(reasoning.Map()) == 0 {
		updated, err = sjson.DeleteBytes(updated, "reasoning")
		if err != nil {
			return body, false, fmt.Errorf("delete empty reasoning object: %w", err)
		}
	}
	return updated, true, nil
}

func normalizeOpenAIResponseFormatSchemasBody(body []byte) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}
	textFormat := strings.TrimSpace(gjson.GetBytes(body, "text.format.type").String())
	responseFormat := strings.TrimSpace(gjson.GetBytes(body, "response_format.type").String())
	if textFormat != "json_schema" && responseFormat != "json_schema" {
		return body, false, nil
	}
	var reqBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &reqBody); err != nil {
		return body, false, fmt.Errorf("normalize responses schema body: %w", err)
	}
	if !normalizeOpenAIResponseFormatSchemas(reqBody) {
		return body, false, nil
	}
	normalized, err := json.Marshal(reqBody)
	if err != nil {
		return body, false, fmt.Errorf("serialize normalized responses schema body: %w", err)
	}
	return normalized, true, nil
}

func normalizeOpenAIResponsesWebSocketCompatibilityBody(body []byte, account *Account, responsesLite bool) ([]byte, bool, error) {
	return normalizeOpenAIResponsesCompatibilityBodyWithOptions(body, account, openAIResponsesCompatibilityOptions{ResponsesLite: responsesLite, WebSocket: true})
}

func normalizeOpenAIResponsesWebSocketCompatibilityBodyWithConfig(cfg *config.Config, body []byte, account *Account, responsesLite bool) ([]byte, bool, error) {
	return normalizeOpenAIResponsesCompatibilityBodyWithOptions(body, account, openAIResponsesCompatibilityOptions{Config: cfg, ResponsesLite: responsesLite, WebSocket: true})
}

type openAIResponsesCompatibilityOptions struct {
	Config        *config.Config
	ResponsesLite bool
	// Compact marks the /responses/compact wire shape, which is left as-is
	// by request-shape compatibility rewrites such as web_search history.
	Compact bool
	// WebSocket marks a response.create frame forwarded on an upstream
	// Responses WebSocket. additional_tools declaration ids are kept exactly as
	// the client sent them there: after a generate:false prewarm on the same
	// socket, the upstream closes the turn whose ids were compacted. Frames the
	// HTTP bridge sends over HTTP get the HTTP compaction again (see
	// compactOpenAIWSHTTPBridgeAdditionalToolsIDs).
	WebSocket bool
}

func normalizeOpenAIResponsesCompatibilityBodyWithOptions(body []byte, account *Account, opts openAIResponsesCompatibilityOptions) ([]byte, bool, error) {
	responsesLite := opts.ResponsesLite
	if account == nil || !account.IsOpenAI() {
		return body, false, nil
	}
	normalized := body
	changed := false
	if account.IsOpenAIOAuthLike() {
		var err error
		normalized, changed, err = normalizeOpenAIResponsesLegacyIngressWithConfig(opts.Config, body)
		if err != nil {
			return body, false, err
		}
		if !opts.WebSocket {
			if next, idsChanged, err := normalizeCodexAdditionalToolsIDsBody(normalized); err != nil {
				return body, false, err
			} else if idsChanged {
				normalized = next
				changed = true
			}
		}
	}
	if next, dropped, err := dropOpenAIPlaceholderTools(normalized); err != nil {
		return body, false, err
	} else if dropped {
		normalized = next
		changed = true
	}
	if shouldNormalizeOpenAIResponsesReasoningContentReplay(account) {
		if next, normalizedReasoningContent, err := normalizeOpenAIResponsesReasoningContentReplay(normalized); err != nil {
			return body, false, err
		} else if normalizedReasoningContent {
			normalized = next
			changed = true
		}
	}
	if account.IsOpenAIApiKey() {
		if next, normalizedParallel, err := normalizeOpenAIParallelToolCallsWithoutTools(normalized, responsesLite); err != nil {
			return body, false, err
		} else if normalizedParallel {
			normalized = next
			changed = true
		}
		if next, normalizedReasoning, err := normalizeOpenAIAPIKeyStoreFalseReasoningReplay(normalized, opts.Compact, preserveOpenAIReasoningID(opts.Config)); err != nil {
			return body, false, err
		} else if normalizedReasoning {
			normalized = next
			changed = true
		}
	}
	if sanitized, idsChanged, err := sanitizeOpenAIResponsesInputItemIDs(normalized); err != nil {
		return body, false, fmt.Errorf("sanitize websocket Responses input item IDs: %w", err)
	} else if idsChanged {
		normalized = sanitized
		changed = true
	}
	if account != nil && account.IsOpenAI() && account.IsOAuth() {
		if reasoningBody, reasoningChanged, err := normalizeOpenAIResponsesReasoningMode(normalized, account.GetMappedModel(gjson.GetBytes(normalized, "model").String())); err != nil {
			return body, false, err
		} else if reasoningChanged {
			normalized = reasoningBody
			changed = true
		}
	}
	if account != nil && account.IsOpenAIOAuthLike() {
		oauthBody, oauthChanged, err := normalizeOpenAIOAuthResponsesCompatibilityBody(normalized)
		if err != nil {
			return body, false, err
		}
		normalized = oauthBody
		changed = changed || oauthChanged
		for _, field := range openAIChatGPTInternalUnsupportedFields {
			if !gjson.GetBytes(normalized, field).Exists() {
				continue
			}
			next, deleteErr := sjson.DeleteBytes(normalized, field)
			if deleteErr != nil {
				return body, false, fmt.Errorf("normalize websocket body delete %s: %w", field, deleteErr)
			}
			normalized = next
			changed = true
		}
		if !opts.Compact {
			webSearchBody, webSearchChanged, err := ensureOpenAIOAuthWebSearchToolForHistoryBody(normalized, responsesLite)
			if err != nil {
				return body, false, fmt.Errorf("normalize websocket body: %w", err)
			}
			normalized = webSearchBody
			changed = changed || webSearchChanged
		}
	}
	needsOrphanCleanup := account != nil && account.IsOpenAIOAuthLike() &&
		openAIResponsesInputMayNeedOrphanCleanup(normalized)
	if needsOrphanCleanup || openAIResponsesInputMayNeedTruncation(normalized) {
		var reqBody map[string]any
		if err := decodeOpenAIJSONUseNumber(normalized, &reqBody); err != nil {
			return body, false, fmt.Errorf("normalize websocket Responses body: %w", err)
		}
		mapChanged := false
		if needsOrphanCleanup {
			if input, ok := reqBody["input"].([]any); ok && sanitizeOpenAIResponsesOrphanToolOutputs(
				reqBody,
				input,
				strings.TrimSpace(firstNonEmptyString(reqBody["previous_response_id"])) != "",
			) {
				mapChanged = true
			}
		}
		if truncateOpenAIResponsesInputText(reqBody) {
			mapChanged = true
		}
		if mapChanged {
			next, err := marshalOpenAIUpstreamJSON(reqBody)
			if err != nil {
				return body, false, fmt.Errorf("serialize normalized websocket Responses body: %w", err)
			}
			normalized = next
			changed = true
		}
	}
	if schemaBody, schemaChanged, err := normalizeOpenAIResponseFormatSchemasBody(normalized); err != nil {
		return body, false, err
	} else if schemaChanged {
		normalized = schemaBody
		changed = true
	}
	if openAIRequestBodyImageGenerationToolNeedsNormalization(normalized) {
		var reqBody map[string]any
		if err := json.Unmarshal(normalized, &reqBody); err != nil {
			return body, false, fmt.Errorf("normalize websocket image tool body: %w", err)
		}
		if normalizeOpenAIResponsesImageGenerationTools(reqBody) {
			next, err := json.Marshal(reqBody)
			if err != nil {
				return body, false, fmt.Errorf("serialize normalized websocket image tool body: %w", err)
			}
			normalized = next
			changed = true
		}
	}
	if account != nil {
		if schemaBody, schemaChanged, err := sanitizeOpenAIResponsesToolSchemasForPlatform(normalized, account.Platform); err != nil {
			return body, false, fmt.Errorf("normalize websocket tool schemas: %w", err)
		} else if schemaChanged {
			normalized = schemaBody
			changed = true
		}
	}
	// Keep this last: earlier compatibility passes may filter or rebuild input.
	// Remote compaction v2 requires one trigger as the final input item.
	if triggerBody, triggerChanged, err := NormalizeCompactionTriggerInputOrder(normalized); err != nil {
		return body, false, fmt.Errorf("normalize websocket compaction trigger order: %w", err)
	} else if triggerChanged {
		normalized = triggerBody
		changed = true
	}
	return normalized, changed, nil
}

// normalizeOpenAIPassthroughOAuthBody 将透传 OAuth 请求体收敛为旧链路关键行为：
// 1) 删除 ChatGPT internal API 不支持的顶层 Responses 参数
// 2) store=false 3) 非 compact 保持 stream=true；compact 强制 stream=false
func normalizeOpenAIPassthroughOAuthBody(body []byte, compact bool) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}

	normalized, changed, err := normalizeOpenAIOAuthResponsesCompatibilityBody(body)
	if err != nil {
		return body, false, err
	}
	if reasoningBody, reasoningChanged, reasoningErr := normalizeOpenAIResponsesReasoningMode(normalized, ""); reasoningErr != nil {
		return body, false, reasoningErr
	} else if reasoningChanged {
		normalized = reasoningBody
		changed = true
	}

	for _, field := range openAIChatGPTInternalUnsupportedFields {
		if value := gjson.GetBytes(normalized, field); !value.Exists() {
			continue
		}
		next, err := sjson.DeleteBytes(normalized, field)
		if err != nil {
			return body, false, fmt.Errorf("normalize passthrough body delete %s: %w", field, err)
		}
		normalized = next
		changed = true
	}
	if schemaBody, schemaChanged, schemaErr := normalizeOpenAIResponseFormatSchemasBody(normalized); schemaErr != nil {
		return body, false, schemaErr
	} else if schemaChanged {
		normalized = schemaBody
		changed = true
	}

	if inputResult := parseRawJSONView(normalized).Get("input"); inputResult.Exists() {
		switch {
		case inputResult.Type == gjson.String:
			text := inputResult.String()
			var inputValue any
			if strings.TrimSpace(text) != "" {
				inputValue = []any{map[string]any{
					"type": "message", "role": "user", "content": text,
				}}
			} else {
				inputValue = []any{}
			}
			next, err := sjson.SetBytes(normalized, "input", inputValue)
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body input string: %w", err)
			}
			normalized = next
			changed = true
		case inputResult.Type == gjson.JSON && !inputResult.IsArray():
			next, err := sjson.SetRawBytes(normalized, "input", []byte("["+inputResult.Raw+"]"))
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body input object: %w", err)
			}
			normalized = next
			changed = true
		}
	}

	if compact {
		if store := gjson.GetBytes(normalized, "store"); store.Exists() {
			next, err := sjson.DeleteBytes(normalized, "store")
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body delete store: %w", err)
			}
			normalized = next
			changed = true
		}
		if stream := gjson.GetBytes(normalized, "stream"); stream.Exists() {
			next, err := sjson.DeleteBytes(normalized, "stream")
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body delete stream: %w", err)
			}
			normalized = next
			changed = true
		}
	} else {
		if store := gjson.GetBytes(normalized, "store"); !store.Exists() || store.Type != gjson.False {
			next, err := sjson.SetBytes(normalized, "store", false)
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body store=false: %w", err)
			}
			normalized = next
			changed = true
		}
		if stream := gjson.GetBytes(normalized, "stream"); !stream.Exists() || stream.Type != gjson.True {
			next, err := sjson.SetBytes(normalized, "stream", true)
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body stream=true: %w", err)
			}
			normalized = next
			changed = true
		}
	}

	return normalized, changed, nil
}

func isOpenAICodexModel(model string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(model)), "codex")
}

func extractOpenAIReasoningEffortFromView(view openAIRequestView, modelCandidates ...string) *string {
	model := firstNonEmpty(modelCandidates...)
	if model == "" {
		model = view.Model
	}
	if _, inputEffort := latestResponsesInputEffort(view.body, recognizedResponsesEffort(model)); inputEffort != "" {
		normalized := normalizeOpenAIUsageReasoningEffort(inputEffort, model)
		if normalized == "" {
			return nil
		}
		return &normalized
	}
	if openai.GPT63ModelID(model) != "" && view.HasExperimentalPersistent {
		value := ReasoningEffortPersistent
		return &value
	}
	reasoningEffort := view.ReasoningEffort
	if reasoningEffort == "" {
		reasoningEffort = view.ReasoningEffortTop
	}
	if reasoningEffort != "" {
		normalized := normalizeOpenAIUsageReasoningEffort(reasoningEffort, model)
		if normalized == "" {
			return nil
		}
		return &normalized
	}

	value := deriveOpenAIReasoningEffortFromModelCandidates(modelCandidates)
	if value == "" {
		return nil
	}
	return &value
}

// extractOpenAIReasoningEffortFromBody 按优先级传入模型候选（如 upstreamModel,
// billingModel, originalModel）：显式 effort 的模型归一化（max 保留判定）用第一个
// 非空候选；body 未携带 effort 时的模型后缀推导依次尝试每个候选——OAuth 的
// normalizeCodexModel 会剥掉 upstreamModel 的 effort 后缀，只有原始模型名还留着。
func extractOpenAIReasoningEffortFromBody(body []byte, modelCandidates ...string) *string {
	model := firstNonEmpty(modelCandidates...)
	if model == "" {
		model = strings.TrimSpace(gjson.GetBytes(body, "model").String())
	}
	if _, inputEffort := latestResponsesInputEffort(body, recognizedResponsesEffort(model)); inputEffort != "" {
		normalized := normalizeOpenAIUsageReasoningEffort(inputEffort, model)
		if normalized == "" {
			return nil
		}
		return &normalized
	}
	if openai.GPT63ModelID(model) != "" && hasResponsesExperimentalPersistent(body) {
		value := ReasoningEffortPersistent
		return &value
	}
	reasoningEffort := strings.TrimSpace(gjson.GetBytes(body, "reasoning.effort").String())
	if reasoningEffort == "" {
		reasoningEffort = strings.TrimSpace(gjson.GetBytes(body, "reasoning_effort").String())
	}
	if reasoningEffort != "" {
		normalized := normalizeOpenAIUsageReasoningEffort(reasoningEffort, model)
		if normalized == "" {
			return nil
		}
		return &normalized
	}

	value := deriveOpenAIReasoningEffortFromModelCandidates(modelCandidates)
	if value == "" {
		return nil
	}
	return &value
}

const responsesConfigurationUpdate = "configuration_update"

// The policy and forwarded usage must select the same turn. A trailing unknown
// update cannot hide a recognized effort. Requested usage keeps the raw choice.
func recognizedResponsesEffort(model string) func(string) bool {
	return func(effort string) bool {
		return normalizeReasoningEffortMappingSource(effort) != "" || isGPT63PersistentEffort(model, effort)
	}
}

// Responses clients can pin the top-level effort for prompt caching. Return the
// index as well so policy only rewrites the active update, leaving history intact.
func latestResponsesInputEffort(body []byte, accept func(string) bool) (int, string) {
	if !bytes.Contains(body, []byte(responsesConfigurationUpdate)) && !JSONMayEscapePlainASCII(body) {
		return -1, ""
	}
	input := parseRawJSONView(body).Get("input")
	if !input.IsArray() {
		return -1, ""
	}
	idx, lastIdx := 0, -1
	var latest string
	input.ForEach(func(_, item gjson.Result) bool {
		if item.Get("type").Str == responsesConfigurationUpdate {
			if effort := strings.TrimSpace(item.Get("reasoning.effort").Str); effort != "" && (accept == nil || accept(effort)) {
				lastIdx, latest = idx, effort
			}
		}
		idx++
		return true
	})
	return lastIdx, latest
}

func hasResponsesExperimentalPersistent(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	if !bytes.Contains(body, []byte("persistent")) && !JSONMayEscapePlainASCII(body) {
		return false
	}
	return parseRawJSONView(body).Get("reasoning.experimental.persistent").IsObject()
}

func hasExperimentalPersistentInMap(reqBody map[string]any) bool {
	reasoning, _ := reqBody["reasoning"].(map[string]any)
	experimental, _ := reasoning["experimental"].(map[string]any)
	persistent, ok := experimental["persistent"].(map[string]any)
	return ok && persistent != nil
}

func explicitRequestedReasoningEffortFromBody(body []byte) string {
	fields := scanRequestedReasoningEffortFields(body)
	if fields.inputEffort != "" {
		return fields.inputEffort
	}
	if fields.topOpenAIEffort != "" {
		return fields.topOpenAIEffort
	}
	return fields.outputConfigEffort
}

type requestedReasoningEffortScan struct {
	bodyModel                 string
	inputEffort               string
	topOpenAIEffort           string
	outputConfigEffort        string
	hasExperimentalPersistent bool
}

func scanRequestedReasoningEffortFields(body []byte) requestedReasoningEffortScan {
	var scan requestedReasoningEffortScan
	if len(body) == 0 {
		return scan
	}
	_, scan.inputEffort = latestResponsesInputEffort(body, nil)
	needTopScan := bytes.Contains(body, []byte("reasoning")) ||
		bytes.Contains(body, []byte("output_config")) ||
		bytes.Contains(body, []byte("model")) ||
		JSONMayEscapePlainASCII(body)
	if !needTopScan {
		return scan
	}
	root := parseRawJSONView(body)
	if !root.IsObject() {
		return scan
	}
	var (
		reasoningEffort    string
		reasoningEffortTop string
		seenModel          bool
		seenReasoning      bool
		seenReasoningTop   bool
		seenOutputConfig   bool
	)
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "model":
			if !seenModel {
				seenModel = true
				scan.bodyModel = strings.Clone(strings.TrimSpace(value.String()))
			}
		case "reasoning":
			if !scan.hasExperimentalPersistent && value.Get("experimental.persistent").IsObject() {
				scan.hasExperimentalPersistent = true
			}
			if !seenReasoning {
				if effort := value.Get("effort"); effort.Exists() {
					seenReasoning = true
					reasoningEffort = strings.TrimSpace(effort.String())
				}
			}
		case "reasoning_effort":
			if !seenReasoningTop {
				seenReasoningTop = true
				reasoningEffortTop = strings.TrimSpace(value.String())
			}
		case "output_config":
			if !seenOutputConfig {
				if effort := value.Get("effort"); effort.Exists() {
					seenOutputConfig = true
					scan.outputConfigEffort = strings.Clone(strings.TrimSpace(effort.String()))
				}
			}
		}
		return true
	})
	if reasoningEffort != "" {
		scan.topOpenAIEffort = strings.Clone(reasoningEffort)
	} else if reasoningEffortTop != "" {
		scan.topOpenAIEffort = strings.Clone(reasoningEffortTop)
	}
	return scan
}

func evaluateRequestedReasoningEffort(
	inputEffort, topOpenAIEffort, outputConfigEffort string,
	hasExperimentalPersistent bool,
	bodyModel, effectiveTargetModel string,
	clientModelCandidates ...string,
) (effort *string, pendingPersistent bool) {
	clientIsGPT63 := hasGPT63ModelCandidate(bodyModel, clientModelCandidates...)
	targetKnown := strings.TrimSpace(effectiveTargetModel) != ""
	targetIsGPT63 := (!targetKnown && clientIsGPT63) || (targetKnown && openai.GPT63ModelID(effectiveTargetModel) != "")

	if inputEffort != "" {
		if strings.EqualFold(inputEffort, "disabled") {
			if targetIsGPT63 {
				value := ReasoningEffortPersistent
				return &value, false
			}
			return nil, !targetKnown && !clientIsGPT63
		}
		return optionalTrimmedStringPtr(normalizeReasoningEffortMappingSource(inputEffort)), false
	}

	if hasExperimentalPersistent {
		if targetIsGPT63 {
			value := ReasoningEffortPersistent
			return &value, false
		}
		if !targetKnown && !clientIsGPT63 {
			pendingPersistent = true
		}
	}

	if topOpenAIEffort != "" {
		if strings.EqualFold(topOpenAIEffort, "disabled") {
			if targetIsGPT63 {
				value := ReasoningEffortPersistent
				return &value, false
			}
			return nil, pendingPersistent || (!targetKnown && !clientIsGPT63)
		}
		return optionalTrimmedStringPtr(normalizeReasoningEffortMappingSource(topOpenAIEffort)), pendingPersistent
	}

	if outputConfigEffort != "" {
		return optionalTrimmedStringPtr(normalizeReasoningEffortMappingSource(outputConfigEffort)), pendingPersistent
	}

	for _, model := range clientModelCandidates {
		if value := canonicalReasoningEffortFromModelSuffix(model); value != "" {
			return &value, pendingPersistent
		}
	}
	if bodyModel != "" {
		if value := canonicalReasoningEffortFromModelSuffix(bodyModel); value != "" {
			return &value, pendingPersistent
		}
	}
	return nil, pendingPersistent
}

// InspectRequestedReasoningEffort extracts the client-requested effort and
// whether the request carries an unresolved persistent marker in a single scan.
func InspectRequestedReasoningEffort(body []byte, clientModel string) (effort *string, pendingPersistent bool) {
	scan := scanRequestedReasoningEffortFields(body)
	var candidates []string
	if strings.TrimSpace(clientModel) != "" {
		candidates = []string{clientModel}
	}
	return evaluateRequestedReasoningEffort(
		scan.inputEffort,
		scan.topOpenAIEffort,
		scan.outputConfigEffort,
		scan.hasExperimentalPersistent,
		scan.bodyModel,
		"",
		candidates...,
	)
}

// InspectRequestedReasoningEffortWithIngressFields consumes pre-scanned
// /v1/responses top-level fields without rescanning top-level JSON keys.
func InspectRequestedReasoningEffortWithIngressFields(
	body []byte,
	clientModel, reasoningEffort, reasoningEffortTop, outputConfigEffort string,
	hasExperimentalPersistent bool,
) (effort *string, pendingPersistent bool) {
	_, inputEffort := latestResponsesInputEffort(body, nil)
	topOpenAI := strings.TrimSpace(reasoningEffort)
	if topOpenAI == "" {
		topOpenAI = strings.TrimSpace(reasoningEffortTop)
	}
	bodyModel := strings.TrimSpace(clientModel)
	if bodyModel == "" && len(body) > 0 {
		bodyModel = strings.TrimSpace(gjson.GetBytes(body, "model").String())
	}
	var candidates []string
	if bodyModel != "" {
		candidates = []string{bodyModel}
	}
	return evaluateRequestedReasoningEffort(
		inputEffort,
		topOpenAI,
		strings.TrimSpace(outputConfigEffort),
		hasExperimentalPersistent,
		bodyModel,
		"",
		candidates...,
	)
}

// ResolveRequestedReasoningEffort extracts the client-requested effort when
// the target upstream model is already resolved (e.g. WebSocket turns): suffix
// derivation only inspects clientModel, while GPT-6.3 persistent markers check
// effectiveTargetModel (or clientModel when effectiveTargetModel is empty).
func ResolveRequestedReasoningEffort(body []byte, clientModel, effectiveTargetModel string) *string {
	scan := scanRequestedReasoningEffortFields(body)
	var candidates []string
	bodyModel := scan.bodyModel
	if trimmedClient := strings.TrimSpace(clientModel); trimmedClient != "" {
		candidates = []string{trimmedClient}
		bodyModel = ""
	}
	effort, _ := evaluateRequestedReasoningEffort(
		scan.inputEffort,
		scan.topOpenAIEffort,
		scan.outputConfigEffort,
		scan.hasExperimentalPersistent,
		bodyModel,
		effectiveTargetModel,
		candidates...,
	)
	return effort
}

// CanonicalRequestedReasoningEffortWithFields 与 CanonicalRequestedReasoningEffort 语义一致，
// 直接消费入口单次扫描已提取的顶层 effort 字段与模型名，避免对大请求体重复扫描。
func CanonicalRequestedReasoningEffortWithFields(body []byte, reasoningEffort, reasoningEffortTop, outputConfigEffort string, modelCandidates ...string) *string {
	_, inputEffort := latestResponsesInputEffort(body, nil)
	topOpenAI := strings.TrimSpace(reasoningEffort)
	if topOpenAI == "" {
		topOpenAI = strings.TrimSpace(reasoningEffortTop)
	}
	hasExperimentalPersistent := inputEffort == "" && hasResponsesExperimentalPersistent(body)
	bodyModel := ""
	if len(modelCandidates) == 0 && len(body) > 0 {
		bodyModel = strings.TrimSpace(gjson.GetBytes(body, "model").String())
	}
	effort, _ := evaluateRequestedReasoningEffort(
		inputEffort,
		topOpenAI,
		strings.TrimSpace(outputConfigEffort),
		hasExperimentalPersistent,
		bodyModel,
		"",
		modelCandidates...,
	)
	return effort
}

// CanonicalRequestedReasoningEffort extracts the client-requested effort before
// group policy rewriting and before model-family remapping (max -> xhigh).
// Empty or unknown values return nil. "max" is preserved even for models that
// later persist "xhigh".
func CanonicalRequestedReasoningEffort(body []byte, modelCandidates ...string) *string {
	scan := scanRequestedReasoningEffortFields(body)
	effort, _ := evaluateRequestedReasoningEffort(
		scan.inputEffort,
		scan.topOpenAIEffort,
		scan.outputConfigEffort,
		scan.hasExperimentalPersistent,
		scan.bodyModel,
		"",
		modelCandidates...,
	)
	return effort
}

func canonicalReasoningEffortFromModelSuffix(model string) string {
	if strings.TrimSpace(model) == "" {
		return ""
	}
	modelID := strings.TrimSpace(model)
	if strings.Contains(modelID, "/") {
		parts := strings.Split(modelID, "/")
		modelID = parts[len(parts)-1]
	}
	parts := strings.FieldsFunc(strings.ToLower(modelID), func(r rune) bool {
		switch r {
		case '-', '_', ' ':
			return true
		default:
			return false
		}
	})
	if len(parts) == 0 {
		return ""
	}
	return NormalizeMaxReasoningEffort(parts[len(parts)-1])
}

func extractOpenAIServiceTier(reqBody map[string]any) *string {
	if reqBody == nil {
		return nil
	}
	raw, ok := reqBody["service_tier"].(string)
	if !ok {
		return nil
	}
	return normalizeOpenAIServiceTier(raw)
}

func extractOpenAIServiceTierFromBody(body []byte) *string {
	if len(body) == 0 {
		return nil
	}
	return normalizeOpenAIServiceTier(gjson.GetBytes(body, "service_tier").String())
}

func normalizeOpenAIServiceTier(raw string) *string {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return nil
	}
	if value == "fast" {
		value = "priority"
	}
	// 放过 OpenAI 官方文档定义的合法 tier 值，以及 Codex/API 新增的 ultrafast。
	// Codex 客户端会发 priority、flex 或 ultrafast；直连 OpenAI SDK 的用户还会
	// 透传 auto/default/scale。真未知值仍返回 nil，由
	// normalizeResponsesBodyServiceTier 从 body 中删除。
	switch value {
	case "priority", "flex", "auto", "default", "scale", OpenAIFastTierUltrafast:
		return &value
	default:
		return nil
	}
}

// ErrInvalidOpenAIServiceTier indicates a request carried a service_tier value
// that is not a known OpenAI tier. HTTP handlers translate it into a 400
// invalid_request_error so malformed values are rejected up front instead of
// being silently stripped (which would mask the user's intent to use fast
// mode).
type ErrInvalidOpenAIServiceTier struct {
	Value string
}

func (e *ErrInvalidOpenAIServiceTier) Error() string {
	return fmt.Sprintf("invalid service_tier %q: must be one of auto, default, fast, flex, priority, scale, ultrafast", e.Value)
}

const invalidOpenAIServiceTierValueMaxLen = 64

func boundInvalidOpenAIServiceTierValue(raw string) string {
	if len(raw) <= invalidOpenAIServiceTierValueMaxLen {
		return raw
	}
	return raw[:invalidOpenAIServiceTierValueMaxLen] + "..."
}

// ValidateOpenAIServiceTierField validates the service_tier field of a raw
// OpenAI-compatible request body (/v1/responses and /v1/chat/completions).
//
//   - absent / null → valid, returns "" (field omitted keeps current behavior)
//   - "fast" → normalized to "priority" (the two are equivalent; the canonical
//     value is what reaches the OpenAI upstream)
//   - "priority" / "flex" / "auto" / "default" / "scale" / "ultrafast" → valid, returned as-is
//   - an explicitly present non-string value, an empty string, or any other
//     unknown value → *ErrInvalidOpenAIServiceTier (handler maps to HTTP 400),
//     matching OpenAI's enum validation semantics
func ValidateOpenAIServiceTierField(body []byte) (string, error) {
	if !bytes.Contains(body, []byte(`"service_tier"`)) && !JSONMayEscapePlainASCII(body) {
		return "", nil
	}
	return ValidateOpenAIServiceTierResult(parseRawJSONView(body).Get("service_tier"))
}

// ValidateOpenAIServiceTierResult 对已提取的 service_tier 字段值执行枚举校验。
func ValidateOpenAIServiceTierResult(tierResult gjson.Result) (string, error) {
	if !tierResult.Exists() || tierResult.Type == gjson.Null {
		return "", nil
	}
	if tierResult.Type != gjson.String {
		return "", &ErrInvalidOpenAIServiceTier{Value: "<non-string>"}
	}
	raw := strings.TrimSpace(tierResult.String())
	if raw == "" {
		return "", &ErrInvalidOpenAIServiceTier{Value: raw}
	}
	norm := normalizedOpenAIServiceTierValue(raw)
	if norm == "" {
		return "", &ErrInvalidOpenAIServiceTier{Value: strings.Clone(boundInvalidOpenAIServiceTierValue(raw))}
	}
	return norm, nil
}

// OpenAIFastBlockedError indicates a request was rejected by the OpenAI fast
// policy (action=block). Mirrors BetaBlockedError on the Claude side.
type OpenAIFastBlockedError struct {
	Message string
}

func (e *OpenAIFastBlockedError) Error() string { return e.Message }

// evaluateOpenAIFastPolicy returns the action and error message that should be
// applied for a request with the given account/model/service_tier. When the
// policy service is unavailable or no rule matches, it returns
// (BetaPolicyActionPass, "") so callers can short-circuit safely.
//
// Matching rules:
//   - Scope filters by account type (all / oauth / apikey / bedrock)
//   - UserIDs, when present, filters by the trusted Sub2API user that owns the API key
//   - ServiceTier must be empty (= any), "all", "missing", or equal the normalized tier
//   - ModelWhitelist narrows the rule to specific models; FallbackAction
//     handles the non-matching case (default: pass)
//   - User-specific rules take precedence over global rules; each group keeps
//     the configured first-match order
//
// 与 Claude BetaPolicy 的差异（保留首条匹配 short-circuit）：
//   - BetaPolicy 处理的是 anthropic-beta header 中的 token 集合，不同
//     规则可能针对不同 token，filter 需要累加成 set；block 则 first-match。
//   - OpenAI fast policy 操作的是单个字段 service_tier：filter 即删字段，
//     没有可累加的对象。一次请求只携带一个 service_tier，规则的 tier
//     维度天然互斥；同一 (scope, tier) 下若多条规则的 model whitelist
//     发生重叠，admin 可通过规则顺序明确意图。因此采用 first-match 而
//     非 BetaPolicy 那样的"block 覆盖 filter 覆盖 pass"语义。
func (s *OpenAIGatewayService) evaluateOpenAIFastPolicy(ctx context.Context, account *Account, model, serviceTier string) (action, errMsg string) {
	if s == nil || s.settingService == nil {
		return BetaPolicyActionPass, ""
	}
	tier := strings.ToLower(strings.TrimSpace(serviceTier))
	if tier == "" {
		return BetaPolicyActionPass, ""
	}
	settings := openAIFastPolicySettingsFromContext(ctx)
	if settings == nil {
		fetched, err := s.settingService.GetOpenAIFastPolicySettings(ctx)
		if err != nil || fetched == nil {
			return BetaPolicyActionPass, ""
		}
		settings = fetched
	}
	return evaluateOpenAIFastPolicyWithSettings(settings, openAIFastPolicyUserID(ctx), account, model, tier)
}

// shouldForceOpenAIFastPriorityForMissingTier reports whether a request that
// omitted service_tier should be upgraded to priority. This is opt-in through
// the dedicated "missing" tier matcher; legacy "all" rules continue to apply
// only to requests that explicitly selected a recognized tier.
func (s *OpenAIGatewayService) shouldForceOpenAIFastPriorityForMissingTier(ctx context.Context, account *Account, model string) bool {
	if account == nil || account.Platform != PlatformOpenAI {
		return false
	}
	action, _ := s.evaluateOpenAIFastPolicy(ctx, account, model, OpenAIFastTierMissing)
	return action == OpenAIFastPolicyActionForcePriority
}

// evaluateOpenAIFastPolicyWithSettings is the pure-function core extracted so
// long-lived sessions (e.g. WS) can prefetch settings once and avoid hitting
// the settingService on every frame. See WSSession entry and
// openAIFastPolicySettingsFromContext for the caching glue.
func evaluateOpenAIFastPolicyWithSettings(settings *OpenAIFastPolicySettings, userID int64, account *Account, model, tier string) (action, errMsg string) {
	if settings == nil {
		return BetaPolicyActionPass, ""
	}
	isOAuth := account != nil && account.IsOAuth()
	isBedrock := account != nil && account.IsBedrock()

	// 用户专属规则先于全局规则。规则组内仍按配置顺序首条命中，允许
	// 管理员为某位用户配置例外，而不被先出现的全局规则覆盖。
	for _, userScoped := range []bool{true, false} {
		for _, rule := range settings.Rules {
			if (len(rule.UserIDs) > 0) != userScoped || !openAIFastPolicyUserMatches(rule.UserIDs, userID) {
				continue
			}
			if !betaPolicyScopeMatches(rule.Scope, isOAuth, isBedrock) {
				continue
			}
			ruleTier := strings.ToLower(strings.TrimSpace(rule.ServiceTier))
			if tier == OpenAIFastTierMissing {
				if ruleTier != OpenAIFastTierMissing {
					continue
				}
			} else if ruleTier != "" && ruleTier != OpenAIFastTierAny && ruleTier != tier {
				continue
			}
			eff := BetaPolicyRule{
				Action:               rule.Action,
				ErrorMessage:         rule.ErrorMessage,
				ModelWhitelist:       rule.ModelWhitelist,
				FallbackAction:       rule.FallbackAction,
				FallbackErrorMessage: rule.FallbackErrorMessage,
			}
			return resolveRuleAction(eff, model)
		}
	}
	return BetaPolicyActionPass, ""
}

func openAIFastPolicyUserID(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	userID, _ := ctx.Value(ctxkey.UserID).(int64)
	if userID <= 0 {
		return 0
	}
	return userID
}

func openAIFastPolicyUserMatches(ruleUserIDs []int64, userID int64) bool {
	if len(ruleUserIDs) == 0 {
		return true
	}
	for _, ruleUserID := range ruleUserIDs {
		if ruleUserID == userID {
			return true
		}
	}
	return false
}

// openAIFastPolicyCtxKey 是 context 中预取的 OpenAIFastPolicySettings 缓存
// 键，仅用于 WebSocket 长会话内多帧复用同一份策略快照，避免每帧 DB 命中。
//
// Trade-off：策略变更不会影响当前 WS session（只影响新 session）。这是
// 有意为之 —— 对长会话来说，"策略一致性"比"立刻生效"更重要，且 Claude
// BetaPolicy 的 gin.Context 缓存也是同样取舍。需要 hot-reload 时管理员
// 可以通过踢断 session 强制刷新。
type openAIFastPolicyCtxKeyType struct{}

var openAIFastPolicyCtxKey = openAIFastPolicyCtxKeyType{}

// withOpenAIFastPolicyContext 将一份 settings 快照绑定到 context，供该 ctx
// 衍生 goroutine 中的 evaluateOpenAIFastPolicy 复用。
func withOpenAIFastPolicyContext(ctx context.Context, settings *OpenAIFastPolicySettings) context.Context {
	if ctx == nil || settings == nil {
		return ctx
	}
	return context.WithValue(ctx, openAIFastPolicyCtxKey, settings)
}

func openAIFastPolicySettingsFromContext(ctx context.Context) *OpenAIFastPolicySettings {
	if ctx == nil {
		return nil
	}
	if v, ok := ctx.Value(openAIFastPolicyCtxKey).(*OpenAIFastPolicySettings); ok {
		return v
	}
	return nil
}

// openAIModelSupportsUltrafast reports whether OpenAI offers the Ultrafast
// service tier for the model. It is the single
// source for both the group-forced tier gate and the Ultrafast billing
// multiplier, so a model can never be forced onto Ultrafast yet billed below it.
func openAIModelSupportsUltrafast(model string) bool {
	normalized := normalizeKnownOpenAICodexModel(model)
	return isOpenAIGPT6AstraModel(normalized) || normalized == "gpt-6.1-sol" || normalized == "gpt-6.2-sol" || normalized == "gpt-6.2-astra"
}

// openAIGroupForcedServiceTier returns the service_tier that the trusted request
// Group forces onto an OpenAI-account request for the given upstream model, or
// "" when the group forces nothing and the client's value is kept.
//
// The two group flags are independent and resolve as Ultrafast > Fast > client:
//   - ForceOpenAIUltrafast applies only to models that support Ultrafast
//     (openAIModelSupportsUltrafast) and yields "ultrafast".
//   - Otherwise ForceOpenAIFast yields "priority", for every model.
//
// So a group with only ForceOpenAIUltrafast leaves unsupported models to the
// client, and a group with both flags falls back to Fast for them.
func openAIGroupForcedServiceTier(ctx context.Context, account *Account, model string) string {
	if ctx == nil || account == nil || account.Platform != PlatformOpenAI {
		return ""
	}
	group, _ := ctx.Value(ctxkey.Group).(*Group)
	if !IsGroupContextValid(group) || !groupSupportsOpenAIFast(group.Platform) {
		return ""
	}
	if group.ForceOpenAIUltrafast && openAIModelSupportsUltrafast(model) {
		// Resolve the published Pro entitlement first, then account-specific grants.
		if base := openai.GPT62ModelID(model); base != "" && account.IsOpenAIOAuthLike() {
			if gpt62PlanIncludesUltrafast(account, base) {
				return OpenAIFastTierUltrafast
			}
			metadata, ok := account.GetUpstreamModelMetadata(base)
			if ok && gjson.GetBytes(metadata.CodexToolCapabilities["service_tiers"], `#(id=="ultrafast")`).Exists() {
				return OpenAIFastTierUltrafast
			}
		} else {
			return OpenAIFastTierUltrafast
		}
	}
	if group.ForceOpenAIFast {
		return OpenAIFastTierPriority
	}
	return ""
}

// applyOpenAIFastPolicyToBody applies the OpenAI fast policy to a raw request
// body. When action=filter it removes the service_tier field; when
// action=block it returns (body, *OpenAIFastBlockedError). On pass it
// normalizes the service_tier value (e.g. client alias "fast" → "priority").
// action=force_priority rewrites any matched known tier to "priority". Before
// the global policy is evaluated, a trusted request Group with
// ForceOpenAIFast enabled unconditionally sets service_tier to "priority";
// ForceOpenAIUltrafast sets it to "ultrafast" for models that support it and
// takes precedence there (see openAIGroupForcedServiceTier).
// The global policy remains authoritative and may still pass, filter, or block
// that final value.
//
// Rationale for normalize-on-pass: chat-completions / messages 入口在调用本
// 函数之前已经通过 normalizeResponsesBodyServiceTier 把 service_tier 归一化
// 到了上游可识别值；passthrough（OpenAI 自动透传） / native /responses 等
// 入口没有这一前置步骤，pass 路径下若不在此处归一化，"fast" 就会被原样
// 透传到 OpenAI 上游导致 400/拒绝。把归一化收敛到本函数，所有入口行为一致。
func (s *OpenAIGatewayService) applyOpenAIFastPolicyToBody(ctx context.Context, account *Account, model string, body []byte) ([]byte, error) {
	if len(body) == 0 {
		return body, nil
	}
	if forcedTier := openAIGroupForcedServiceTier(ctx, account, model); forcedTier != "" {
		updated, err := sjson.SetBytes(body, "service_tier", forcedTier)
		if err != nil {
			return body, fmt.Errorf("force group service_tier %s on body: %w", forcedTier, err)
		}
		body = updated
	}
	rawTier := gjson.GetBytes(body, "service_tier").String()
	if rawTier == "" {
		if s.shouldForceOpenAIFastPriorityForMissingTier(ctx, account, model) {
			updated, err := sjson.SetBytes(body, "service_tier", OpenAIFastTierPriority)
			if err != nil {
				return body, fmt.Errorf("force missing service_tier priority on body: %w", err)
			}
			return updated, nil
		}
		return body, nil
	}
	normTier := normalizedOpenAIServiceTierValue(rawTier)
	if normTier == "" {
		return body, nil
	}
	action, errMsg := s.evaluateOpenAIFastPolicy(ctx, account, model, normTier)
	switch action {
	case BetaPolicyActionBlock:
		msg := errMsg
		if msg == "" {
			msg = fmt.Sprintf("openai service_tier=%s is not allowed for model %s", normTier, model)
		}
		return body, &OpenAIFastBlockedError{Message: msg}
	case BetaPolicyActionFilter:
		trimmed, err := sjson.DeleteBytes(body, "service_tier")
		if err != nil {
			return body, fmt.Errorf("strip service_tier from body: %w", err)
		}
		return trimmed, nil
	case OpenAIFastPolicyActionForcePriority:
		updated, err := sjson.SetBytes(body, "service_tier", OpenAIFastTierPriority)
		if err != nil {
			return body, fmt.Errorf("force service_tier priority on body: %w", err)
		}
		return updated, nil
	default:
		// pass：把别名（如 "fast"）写回为规范值（"priority"）。
		if normTier == rawTier {
			return body, nil
		}
		updated, err := sjson.SetBytes(body, "service_tier", normTier)
		if err != nil {
			return body, fmt.Errorf("normalize service_tier on pass: %w", err)
		}
		return updated, nil
	}
}

// writeOpenAIFastPolicyBlockedResponse writes a 403 JSON response for a
// request blocked by the OpenAI fast policy.
func writeOpenAIFastPolicyBlockedResponse(c *gin.Context, err *OpenAIFastBlockedError) {
	if c == nil || err == nil {
		return
	}
	MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
	// body-signal compact 心跳可能已把响应头提交为 200（长排队后才进入
	// Forward），此时以 response.failed 终止事件回传；未提交时先停拍再写
	// JSON，保持原状态码语义（#3887）。
	if StopOpenAICompactSSEKeepaliveCommitted(c) {
		writeOpenAICompactSSEFailureMessage(c, http.StatusForbidden, "permission_error", err.Message)
		return
	}
	c.JSON(http.StatusForbidden, gin.H{
		"error": gin.H{
			"type":    "permission_error",
			"message": err.Message,
		},
	})
}

// writeOpenAIReasoningEffortPolicyDeniedResponse writes a 403 JSON response
// (or a Responses SSE failure event when compact/slot-wait keepalive already
// committed HTTP 200 text/event-stream headers) for a request denied by the
// group reasoning effort policy.
func writeOpenAIReasoningEffortPolicyDeniedResponse(c *gin.Context, err error) {
	if c == nil || err == nil {
		return
	}
	MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
	MarkResponseCommitted(c)
	if StopOpenAICompactSSEKeepaliveCommitted(c) ||
		(c.Writer != nil && c.Writer.Written() && strings.HasPrefix(c.Writer.Header().Get("Content-Type"), "text/event-stream")) {
		writeOpenAICompactSSEFailureMessage(c, http.StatusForbidden, "permission_error", err.Error())
		return
	}
	if c.Writer == nil {
		return
	}
	c.JSON(http.StatusForbidden, gin.H{
		"error": gin.H{
			"type":    "permission_error",
			"message": err.Error(),
		},
	})
}

// applyOpenAIFastPolicyToWSResponseCreate evaluates the OpenAI fast policy
// against a single client→upstream WebSocket frame whose top-level
// "type"=="response.create". It mirrors the HTTP-side
// applyOpenAIFastPolicyToBody contract but operates on a Realtime/Responses
// WS payload:
//
//   - pass: keeps service_tier, normalizing aliases such as "fast" to "priority"
//   - filter: returns a copy with top-level service_tier removed
//   - force_priority: keeps service_tier and rewrites it to "priority"
//   - block: returns (frame, *OpenAIFastBlockedError)
//   - Group ForceOpenAIFast / ForceOpenAIUltrafast: sets priority / ultrafast
//     (ultrafast only for models that support it) first, then applies the
//     global rule
//
// Only frames whose "type" field strictly equals "response.create" are
// inspected/mutated. Any other frame type — including the empty string —
// passes through untouched. The OpenAI Realtime client-event spec requires
// "type" to be set, so an empty type is treated as a malformed frame we do
// not police; the upstream is the source of truth for rejecting it.
//
// service_tier lives at the top level of response.create — same as the
// Responses HTTP body shape (see openai_gateway_chat_completions.go:304 +
// extractOpenAIServiceTierFromBody at line 5593, and the test fixture at
// openai_ws_forwarder_ingress_session_test.go:402). We therefore only need
// to inspect / strip the top-level field; there is no nested form in the
// schema today.
//
// The caller is responsible for choosing the upstream model passed in —
// this helper does not re-derive it.
func (s *OpenAIGatewayService) applyOpenAIFastPolicyToWSResponseCreate(
	ctx context.Context,
	account *Account,
	model string,
	frame []byte,
) ([]byte, *OpenAIFastBlockedError, error) {
	if len(frame) == 0 {
		return frame, nil, nil
	}
	if !gjson.ValidBytes(frame) {
		return frame, nil, nil
	}
	frameType := strings.TrimSpace(gjson.GetBytes(frame, "type").String())
	// Strict match: only response.create is policy-checked. Empty / other
	// types pass through untouched so we never accidentally strip fields
	// from response.cancel, conversation.item.create, or any future
	// client-event the spec adds. The Realtime spec requires "type" on
	// every client event, so an empty type is malformed input — let the
	// upstream reject it rather than guessing at our layer.
	if frameType != "response.create" {
		return frame, nil, nil
	}
	if forcedTier := openAIGroupForcedServiceTier(ctx, account, model); forcedTier != "" {
		updated, err := sjson.SetBytes(frame, "service_tier", forcedTier)
		if err != nil {
			return frame, nil, fmt.Errorf("force group service_tier %s in ws frame: %w", forcedTier, err)
		}
		frame = updated
	}
	rawTier := gjson.GetBytes(frame, "service_tier").String()
	if rawTier == "" {
		if s.shouldForceOpenAIFastPriorityForMissingTier(ctx, account, model) {
			updated, err := sjson.SetBytes(frame, "service_tier", OpenAIFastTierPriority)
			if err != nil {
				return frame, nil, fmt.Errorf("force missing service_tier priority in ws frame: %w", err)
			}
			return updated, nil, nil
		}
		return frame, nil, nil
	}
	normTier := normalizedOpenAIServiceTierValue(rawTier)
	if normTier == "" {
		return frame, nil, nil
	}
	action, errMsg := s.evaluateOpenAIFastPolicy(ctx, account, model, normTier)
	switch action {
	case BetaPolicyActionBlock:
		msg := errMsg
		if msg == "" {
			msg = fmt.Sprintf("openai service_tier=%s is not allowed for model %s", normTier, model)
		}
		return frame, &OpenAIFastBlockedError{Message: msg}, nil
	case BetaPolicyActionFilter:
		trimmed, err := sjson.DeleteBytes(frame, "service_tier")
		if err != nil {
			return frame, nil, fmt.Errorf("strip service_tier from ws frame: %w", err)
		}
		return trimmed, nil, nil
	case OpenAIFastPolicyActionForcePriority:
		updated, err := sjson.SetBytes(frame, "service_tier", OpenAIFastTierPriority)
		if err != nil {
			return frame, nil, fmt.Errorf("force service_tier priority in ws frame: %w", err)
		}
		return updated, nil, nil
	default:
		if normTier == rawTier {
			return frame, nil, nil
		}
		updated, err := sjson.SetBytes(frame, "service_tier", normTier)
		if err != nil {
			return frame, nil, fmt.Errorf("normalize service_tier in ws frame: %w", err)
		}
		return updated, nil, nil
	}
}

// newOpenAIFastPolicyWSEventID returns a Realtime-style event_id for a
// server-emitted error event. Matches the loose "evt_<rand>" convention used
// by upstream Realtime servers; the exact value is not load-bearing and is
// only required for client-side log correlation. We reuse the existing
// google/uuid dependency rather than pulling a new one.
func newOpenAIFastPolicyWSEventID() string {
	id, err := uuid.NewRandom()
	if err != nil {
		// Extremely unlikely; fall back to a fixed prefix so the field is
		// still non-empty and the schema stays self-consistent.
		return "evt_openai_fast_policy"
	}
	// Strip dashes so it visually matches "evt_<hex>" rather than UUID v4
	// canonical form, mirroring what real Realtime traces look like.
	return "evt_" + strings.ReplaceAll(id.String(), "-", "")
}

// buildOpenAIFastPolicyBlockedWSEvent renders an OpenAI Realtime/Responses
// style "error" event payload for a request blocked by the OpenAI fast
// policy. The shape mirrors Realtime error events as observed in upstream
// traces and per the spec's server "error" event:
//
//	{
//	  "event_id": "evt_<random>",
//	  "type": "error",
//	  "error": {
//	    "type": "invalid_request_error",
//	    "code": "policy_violation",
//	    "message": "..."
//	  }
//	}
//
// event_id lets clients correlate the rejection in their logs; "code" gives
// programmatic clients a stable identifier (HTTP-side equivalent is the
// 403 permission_error JSON body).
func buildOpenAIFastPolicyBlockedWSEvent(err *OpenAIFastBlockedError) []byte {
	if err == nil {
		return nil
	}
	eventID := newOpenAIFastPolicyWSEventID()
	payload, mErr := json.Marshal(map[string]any{
		"event_id": eventID,
		"type":     "error",
		"error": map[string]any{
			"type":    "invalid_request_error",
			"code":    "policy_violation",
			"message": err.Message,
		},
	})
	if mErr != nil {
		// Fallback to a minimal hand-rolled payload; Marshal of the literal
		// shape above should never fail in practice.
		return []byte(`{"event_id":"` + eventID + `","type":"error","error":{"type":"invalid_request_error","code":"policy_violation","message":"openai fast policy blocked this request"}}`)
	}
	return payload
}

func openAIRequestBodyMayContainImageInput(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	root := parseRawJSONView(body)
	input := root.Get("input")
	messages := root.Get("messages.#-1")
	return openAIJSONValueMayContainImageInput(input) || openAIJSONValueMayContainImageInput(messages)
}

func openAIJSONValueMayContainImageInput(value gjson.Result) bool {
	if !value.Exists() {
		return false
	}
	if value.IsArray() {
		found := false
		value.ForEach(func(_, item gjson.Result) bool {
			if openAIJSONValueMayContainImageInput(item) {
				found = true
				return false
			}
			return true
		})
		return found
	}
	if value.IsObject() {
		if strings.TrimSpace(value.Get("type").String()) == "input_image" || value.Get("image_url").Exists() {
			return true
		}
		return openAIJSONValueMayContainImageInput(value.Get("content"))
	}
	return false
}

var openAIBase64PrefixBytes = []byte("base64,")

func openAIRequestBodyMayContainEmptyBase64InputImage(body []byte) bool {
	if len(body) == 0 || !openAIRequestBodyMayContainEmptyBase64DataURI(body) || !openAIRequestBodyMayContainInputImageToken(body) {
		return false
	}
	input := parseRawJSONView(body).Get("input")
	if !input.Exists() {
		return false
	}
	return openAIJSONValueMayContainEmptyBase64InputImage(input)
}

// openAIRequestBodyMayContainEmptyBase64DataURI 检查请求体是否存在可能解码为空 base64 data URI 的候选片段。
// 非空 base64 图片在 "base64," 后紧跟 ASCII base64 字符，单字节即可跳过；
// 仅当存在 \u 平面 ASCII 转义、或某个 "base64," 后紧跟纯空白/转义并以引号结束时返回 true。
func openAIRequestBodyMayContainEmptyBase64DataURI(body []byte) bool {
	if JSONMayEscapePlainASCII(body) {
		return true
	}
	rest := body
	for {
		idx := bytes.Index(rest, openAIBase64PrefixBytes)
		if idx < 0 {
			return false
		}
		i := idx + len(openAIBase64PrefixBytes)
		for i < len(rest) {
			b := rest[i]
			switch b {
			case '"':
				return true
			case ' ', '\t', '\n', '\r':
				i++
			case '\\':
				if i+1 >= len(rest) {
					return true
				}
				switch rest[i+1] {
				case 't', 'n', 'r', 'f', 'u':
					// 可能是转义空白（如 \n/\t/\u0020/\u3000），继续或保守放行
					if rest[i+1] == 'u' {
						return true
					}
					i += 2
				default:
					// 非空白转义（如 \/），不为空
					goto nextMatch
				}
			default:
				if b >= 0x80 {
					// 可能是多字节 Unicode 空白，保守交由结构扫描判定
					return true
				}
				goto nextMatch
			}
		}
		if i >= len(rest) {
			return true
		}
	nextMatch:
		rest = rest[idx+len(openAIBase64PrefixBytes):]
	}
}

func openAIRequestBodyMayContainInputImageToken(body []byte) bool {
	if bytes.Contains(body, []byte("input_image")) {
		return true
	}
	// JSON 字符串任意字符都可能被 unicode escape；只有能拼出可见 ASCII 字符的 \u
	// 才可能藏住 input_image，此时交给 gjson 解码后的结构扫描兜底。
	return JSONMayEscapePlainASCII(body)
}

func openAIJSONValueMayContainEmptyBase64InputImage(value gjson.Result) bool {
	if !value.Exists() {
		return false
	}
	if value.IsArray() {
		found := false
		value.ForEach(func(_, item gjson.Result) bool {
			if openAIJSONValueMayContainEmptyBase64InputImage(item) {
				found = true
				return false
			}
			return true
		})
		return found
	}
	if value.IsObject() {
		var (
			itemType     string
			imageURL     string
			content      gjson.Result
			seenType     bool
			seenImageURL bool
			seenContent  bool
		)
		value.ForEach(func(key, v gjson.Result) bool {
			switch key.Str {
			case "type":
				if !seenType {
					seenType = true
					itemType = strings.TrimSpace(v.String())
				}
			case "image_url":
				if !seenImageURL {
					seenImageURL = true
					imageURL = v.String()
				}
			case "content":
				if !seenContent {
					seenContent = true
					content = v
				}
			}
			return !seenType || !seenImageURL || !seenContent
		})
		if itemType == "input_image" && isEmptyBase64DataURI(imageURL) {
			return true
		}
		if seenContent {
			return openAIJSONValueMayContainEmptyBase64InputImage(content)
		}
		return false
	}
	return false
}

func sanitizeEmptyBase64InputImagesInOpenAIBody(body []byte) ([]byte, bool, error) {
	if !openAIRequestBodyMayContainEmptyBase64InputImage(body) {
		return body, false, nil
	}

	var reqBody map[string]any
	if err := json.Unmarshal(body, &reqBody); err != nil {
		return body, false, fmt.Errorf("sanitize request body: %w", err)
	}
	if !sanitizeEmptyBase64InputImagesInOpenAIRequestBodyMap(reqBody) {
		return body, false, nil
	}
	normalized, err := marshalOpenAIUpstreamJSON(reqBody)
	if err != nil {
		return body, false, fmt.Errorf("serialize sanitized request body: %w", err)
	}
	return normalized, true, nil
}

func sanitizeEmptyBase64InputImagesInOpenAIRequestBodyMap(reqBody map[string]any) bool {
	if reqBody == nil {
		return false
	}
	input, ok := reqBody["input"]
	if !ok {
		return false
	}
	normalizedInput, changed := sanitizeEmptyBase64InputImagesInOpenAIInput(input)
	if !changed {
		return false
	}
	reqBody["input"] = normalizedInput
	return true
}

func sanitizeEmptyBase64InputImagesInOpenAIInput(input any) (any, bool) {
	items, ok := input.([]any)
	if !ok {
		return input, false
	}

	normalizedItems := make([]any, 0, len(items))
	changed := false
	for _, item := range items {
		itemMap, ok := item.(map[string]any)
		if !ok {
			normalizedItems = append(normalizedItems, item)
			continue
		}
		if shouldDropEmptyBase64InputImagePart(itemMap) {
			changed = true
			continue
		}
		content, ok := itemMap["content"]
		if !ok {
			normalizedItems = append(normalizedItems, itemMap)
			continue
		}
		parts, ok := content.([]any)
		if !ok {
			normalizedItems = append(normalizedItems, itemMap)
			continue
		}

		normalizedParts := make([]any, 0, len(parts))
		itemChanged := false
		for _, part := range parts {
			if shouldDropEmptyBase64InputImagePart(part) {
				changed = true
				itemChanged = true
				continue
			}
			normalizedParts = append(normalizedParts, part)
		}
		if itemChanged {
			if len(normalizedParts) == 0 {
				continue
			}
			itemMap["content"] = normalizedParts
		}
		normalizedItems = append(normalizedItems, itemMap)
	}
	if !changed {
		return input, false
	}
	return normalizedItems, true
}

func shouldDropEmptyBase64InputImagePart(part any) bool {
	partMap, ok := part.(map[string]any)
	if !ok {
		return false
	}
	typeValue, _ := partMap["type"].(string)
	if strings.TrimSpace(typeValue) != "input_image" {
		return false
	}
	imageURL, _ := partMap["image_url"].(string)
	return isEmptyBase64DataURI(imageURL)
}

func isEmptyBase64DataURI(raw string) bool {
	if !strings.HasPrefix(raw, "data:") {
		return false
	}
	rest := strings.TrimPrefix(raw, "data:")
	semicolonIdx := strings.Index(rest, ";")
	if semicolonIdx < 0 {
		return false
	}
	rest = rest[semicolonIdx+1:]
	if !strings.HasPrefix(rest, "base64,") {
		return false
	}
	payload := strings.TrimPrefix(rest, "base64,")
	for i := 0; i < len(payload); {
		if b := payload[i]; b < 0x80 {
			if b != ' ' && b != '\t' && b != '\n' && b != '\r' && b != '\v' && b != '\f' {
				return false
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(payload[i:])
		if !unicode.IsSpace(r) {
			return false
		}
		i += size
	}
	return true
}

func getOpenAIRequestBodyMap(_ *gin.Context, body []byte) (map[string]any, error) {
	var reqBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &reqBody); err != nil {
		return nil, fmt.Errorf("parse request: %w", err)
	}
	return reqBody, nil
}

// extractOpenAIReasoningEffort 的模型候选语义同 extractOpenAIReasoningEffortFromBody。
func extractOpenAIReasoningEffort(reqBody map[string]any, modelCandidates ...string) *string {
	if value, present := getOpenAIReasoningEffortFromReqBody(reqBody, firstNonEmpty(modelCandidates...)); present {
		if value == "" {
			return nil
		}
		return &value
	}

	value := deriveOpenAIReasoningEffortFromModelCandidates(modelCandidates)
	if value == "" {
		return nil
	}
	return &value
}

func CanonicalRequestedReasoningEffortFromReqBody(reqBody map[string]any, modelCandidates ...string) *string {
	if reqBody == nil {
		return CanonicalRequestedReasoningEffort(nil, modelCandidates...)
	}
	inputEffort := latestResponsesInputEffortFromMap(reqBody, nil)
	topOpenAI := ""
	if reasoning, ok := reqBody["reasoning"].(map[string]any); ok {
		if effort, ok := reasoning["effort"].(string); ok {
			topOpenAI = strings.TrimSpace(effort)
		}
	}
	if topOpenAI == "" {
		if effort, ok := reqBody["reasoning_effort"].(string); ok {
			topOpenAI = strings.TrimSpace(effort)
		}
	}
	outputConfigEffort := ""
	if outputCfg, ok := reqBody["output_config"].(map[string]any); ok {
		if effort, ok := outputCfg["effort"].(string); ok {
			outputConfigEffort = strings.TrimSpace(effort)
		}
	}
	bodyModel, _ := reqBody["model"].(string)
	bodyModel = strings.TrimSpace(bodyModel)
	effort, _ := evaluateRequestedReasoningEffort(
		inputEffort,
		topOpenAI,
		outputConfigEffort,
		hasExperimentalPersistentInMap(reqBody),
		bodyModel,
		"",
		modelCandidates...,
	)
	return effort
}

func latestResponsesInputEffortFromMap(reqBody map[string]any, accept func(string) bool) string {
	items, _ := reqBody["input"].([]any)
	for i := len(items) - 1; i >= 0; i-- {
		item, _ := items[i].(map[string]any)
		if item["type"] != responsesConfigurationUpdate {
			continue
		}
		reasoning, _ := item["reasoning"].(map[string]any)
		raw, _ := reasoning["effort"].(string)
		if effort := strings.TrimSpace(raw); effort != "" && (accept == nil || accept(effort)) {
			return effort
		}
	}
	return ""
}

func normalizeOpenAIUsageReasoningEffort(raw, model string) string {
	if isGPT63PersistentEffort(model, raw) {
		return ReasoningEffortPersistent
	}
	return normalizeOpenAIReasoningEffortForModel(raw, model)
}

func normalizeOpenAIReasoningEffortForModel(raw, model string) string {
	effort := normalizeReasoningEffortMappingSource(raw)
	if effort == "max" && usesLegacyOpenAIMaxEffort(model) {
		return "xhigh"
	}
	return effort
}

// 新模型默认保留 max。只匹配明确的旧型号及其已知后缀，避免把相似名称误判为旧模型。
func usesLegacyOpenAIMaxEffort(model string) bool {
	id := strings.TrimSuffix(canonicalizeOpenAIModelAliasSpelling(model), "-openai-compact")
	if i := strings.LastIndexByte(id, '-'); i >= 0 && isOpenAIGPT6EffortSuffix(id[i+1:]) {
		id = id[:i]
	}
	if n := len(id); n > 11 && id[n-11] == '-' && isCodexDateSuffix(id[n-10:]) {
		id = id[:n-11]
	}
	switch id {
	case "gpt-5", "gpt-5-mini", "gpt-5-nano", "gpt-5-codex", "codex-mini-latest",
		"gpt-5.1", "gpt-5.1-codex", "gpt-5.1-codex-mini",
		"gpt-5.2", "gpt-5.2-codex", "gpt-5.2-pro",
		"gpt-5.3", "gpt-5.3-codex", "gpt-5.3-codex-spark",
		"gpt-5.4", "gpt-5.4-mini", "gpt-5.4-nano", "gpt-5.4-pro", "gpt-5.4-chat-latest",
		"gpt-5.5", "gpt-5.5-pro":
		return true
	default:
		return false
	}
}

// validateGPT61CompatRequest validates the converted request after model
// mapping and reasoning effort policy application.
func validateGPT61CompatRequest(body []byte, model string) error {
	if err := validateGPT61RawEffort(body, model); err != nil {
		return err
	}
	if gjson.GetBytes(body, "thinking.type").String() == "disabled" {
		return openai.ValidateGPT61ReasoningEffort(model, "none")
	}
	return nil
}

func validateGPT61RawEffort(body []byte, model string) error {
	if !openai.IsGPT61SolModelSpelling(model) && !openai.IsGPT61TerraModelSpelling(model) && openai.GPT62ModelID(model) == "" && openai.GPT63ModelID(model) == "" {
		return nil
	}
	for _, path := range []string{"reasoning.effort", "reasoning_effort", "output_config.effort"} {
		if err := openai.ValidateGPT61ReasoningEffort(model, gjson.GetBytes(body, path).String()); err != nil {
			return err
		}
	}
	requestedModel := openai.CanonicalizeOpenAIModelAliasSpelling(gjson.GetBytes(body, "model").String())
	for _, effort := range []string{"none", "minimal"} {
		if strings.HasSuffix(strings.ToLower(requestedModel), "-"+effort) {
			return openai.ValidateGPT61ReasoningEffort(model, effort)
		}
	}
	return nil
}
