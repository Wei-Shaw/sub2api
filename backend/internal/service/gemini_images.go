package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// OpenAI Images API（/v1/images/generations、/v1/images/edits）经 Gemini 号出图。
//
// 客户端用 OpenAI SDK 调 Gemini 生图模型（gemini-3-pro-image 等）时，以前 Gemini 分组直接回 404。
// 这里把请求转成 Gemini generateContent（提示词 + 参考图，responseModalities 带 IMAGE，
// size 映射成 imageConfig），复用 chat → Gemini 的整条转发链路（选号、重试、换号、内容拦截、
// 空回复换号），回包里的图片转成 OpenAI 的 {"created","data":[{"b64_json"}],"usage"}。
//
// Gemini 一次只出一张图：n>1 时同一个号顺序调 n 次，合并成一个回包。第一张就失败时整单换号；
// 已经出了图、后面某张失败时，回已出的图（少于 n 张），按实际张数计费。

// geminiImagesMaxN 是一次请求最多出几张图（每张一次上游调用，顺序执行）。
const geminiImagesMaxN = 4

// GeminiImagesNoImageReason：上游 200 但没有图片（只回了文字），按上游故障换号。
const GeminiImagesNoImageReason GatewayFailureReason = "image_missing"

// geminiImagesAspectRatios 是 Gemini imageConfig.aspectRatio 支持的比例。
var geminiImagesAspectRatios = []struct {
	label string
	value float64
}{
	{"1:1", 1}, {"2:3", 2.0 / 3}, {"3:2", 3.0 / 2}, {"3:4", 3.0 / 4}, {"4:3", 4.0 / 3},
	{"4:5", 4.0 / 5}, {"5:4", 5.0 / 4}, {"9:16", 9.0 / 16}, {"16:9", 16.0 / 9}, {"21:9", 21.0 / 9},
}

// geminiImageBlockFinishReasons 是 Gemini 因内容安全不出图时的结束原因（大写比较）。
var geminiImageBlockFinishReasons = map[string]struct{}{
	"SAFETY":                   {},
	"IMAGE_SAFETY":             {},
	"PROHIBITED_CONTENT":       {},
	"IMAGE_PROHIBITED_CONTENT": {},
	"BLOCKLIST":                {},
	"SPII":                     {},
	"RECITATION":               {},
	"IMAGE_RECITATION":         {},
}

type geminiImagesRequestKey struct{}

// WithGeminiImagesRequest 把解析好的 Images 请求挂到 ctx 上：handler 复用 chat 的选号 / 换号 / 计费流程，
// 到 Gemini 转发那一步再取出来走 ForwardAsImages。
func WithGeminiImagesRequest(ctx context.Context, req *OpenAIImagesRequest) context.Context {
	return context.WithValue(ctx, geminiImagesRequestKey{}, req)
}

// GeminiImagesRequestFromContext 取出 WithGeminiImagesRequest 挂上的请求；不是 Images 入口时返回 nil。
func GeminiImagesRequestFromContext(ctx context.Context) *OpenAIImagesRequest {
	if ctx == nil {
		return nil
	}
	req, _ := ctx.Value(geminiImagesRequestKey{}).(*OpenAIImagesRequest)
	return req
}

// ParseGeminiImagesRequest 解析发给 Gemini 分组的 OpenAI Images 请求（JSON 或 multipart）。
// 和 OpenAI 分组的区别：必须写明模型（不默认 gpt-image-2），不支持流式和遮罩（Gemini 没有遮罩编辑），n 最多 4。
func ParseGeminiImagesRequest(c *gin.Context, body []byte) (*OpenAIImagesRequest, error) {
	if c == nil || c.Request == nil {
		return nil, fmt.Errorf("missing request context")
	}
	endpoint := normalizeOpenAIImagesEndpointPath(c.Request.URL.Path)
	if endpoint == "" {
		return nil, fmt.Errorf("unsupported images endpoint")
	}
	contentType := strings.TrimSpace(c.GetHeader("Content-Type"))
	req := &OpenAIImagesRequest{Endpoint: endpoint, ContentType: contentType, N: 1, Body: body}

	mediaType, _, err := mime.ParseMediaType(contentType)
	if err == nil && strings.EqualFold(mediaType, "multipart/form-data") {
		req.Multipart = true
		if err := parseOpenAIImagesMultipartRequest(body, contentType, req); err != nil {
			return nil, err
		}
	} else {
		if len(body) == 0 {
			return nil, fmt.Errorf("request body is empty")
		}
		if !gjson.ValidBytes(body) {
			return nil, fmt.Errorf("failed to parse request body")
		}
		if err := parseOpenAIImagesJSONRequest(body, req); err != nil {
			return nil, err
		}
	}

	req.Model = strings.TrimSpace(req.Model)
	if req.Model == "" {
		return nil, fmt.Errorf("model is required")
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, fmt.Errorf("prompt is required")
	}
	if req.Stream {
		return nil, fmt.Errorf("streaming is not supported for Gemini image models")
	}
	if req.HasMask {
		return nil, fmt.Errorf("mask is not supported for Gemini image models; describe the area to change in the prompt instead")
	}
	if req.N <= 0 {
		req.N = 1
	}
	if req.N > geminiImagesMaxN {
		return nil, fmt.Errorf("n must be at most %d for Gemini image models", geminiImagesMaxN)
	}
	if _, _, err := geminiImagesImageConfig(req); err != nil {
		return nil, err
	}
	req.SizeTier = normalizeOpenAIImageSizeTier(req.Size)
	return req, nil
}

// GeminiImagesChatBody 生成与 Images 请求等价的 Chat Completions 请求体（提示词 + 参考图），
// 给 chat 流程的内容审核、会话哈希、选路特征用，也是转 Gemini 请求的来源。
func GeminiImagesChatBody(req *OpenAIImagesRequest) ([]byte, error) {
	return json.Marshal(geminiImagesChatRequest(req, req.Model))
}

func geminiImagesChatRequest(req *OpenAIImagesRequest, model string) *apicompat.ChatCompletionsRequest {
	parts := []apicompat.ChatContentPart{{Type: "text", Text: req.Prompt}}
	for _, up := range req.Uploads {
		if len(up.Data) == 0 {
			continue
		}
		mimeType := strings.TrimSpace(up.ContentType)
		if !strings.HasPrefix(strings.ToLower(mimeType), "image/") {
			mimeType = http.DetectContentType(up.Data)
		}
		parts = append(parts, apicompat.ChatContentPart{
			Type:     "image_url",
			ImageURL: &apicompat.ChatImageURL{URL: "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(up.Data)},
		})
	}
	for _, u := range req.InputImageURLs {
		parts = append(parts, apicompat.ChatContentPart{Type: "image_url", ImageURL: &apicompat.ChatImageURL{URL: u}})
	}
	content, _ := json.Marshal(parts)
	return &apicompat.ChatCompletionsRequest{
		Model:    model,
		Messages: []apicompat.ChatMessage{{Role: "user", Content: content}},
	}
}

// geminiImagesImageConfig 把请求里的尺寸换成 Gemini imageConfig，并返回计费档位（1K/2K/4K）。
//
//   - 扩展字段 aspect_ratio / image_size（JSON 请求体）优先，按原样交给 Gemini；
//   - size=WxH：比例取最接近的 Gemini 支持比例，档位按最长边（≤1024 → 1K，≤2048 → 2K，其余 4K），
//     和 Sub2API / TeamoRouter 的按张计费分档一致；
//   - size=1K/2K/4K：只定档位；不给或 auto：都不设，Gemini 默认 1K。
func geminiImagesImageConfig(req *OpenAIImagesRequest) (map[string]any, string, error) {
	cfg := map[string]any{}
	if !req.Multipart && len(req.Body) > 0 {
		if v := strings.TrimSpace(gjson.GetBytes(req.Body, "aspect_ratio").String()); v != "" {
			cfg["aspectRatio"] = v
		}
		if v := strings.ToUpper(strings.TrimSpace(gjson.GetBytes(req.Body, "image_size").String())); v != "" {
			if v != "1K" && v != "2K" && v != "4K" {
				return nil, "", fmt.Errorf("image_size must be one of 1K, 2K, 4K")
			}
			cfg["imageSize"] = v
		}
	}
	size := strings.TrimSpace(req.Size)
	if size != "" && !strings.EqualFold(size, "auto") {
		tier, ok := ClassifyImageBillingTier(size)
		if !ok {
			return nil, "", fmt.Errorf("invalid size %q: use WIDTHxHEIGHT, 1K, 2K, 4K or auto", size)
		}
		if _, set := cfg["imageSize"]; !set {
			cfg["imageSize"] = tier
		}
		if w, h, ok := parseImageBillingDimensions(size); ok {
			if _, set := cfg["aspectRatio"]; !set {
				cfg["aspectRatio"] = nearestGeminiAspectRatio(w, h)
			}
		}
	}
	billing := ImageBillingSize1K
	if v, ok := cfg["imageSize"].(string); ok && v != "" {
		billing = v
	}
	if len(cfg) == 0 {
		return nil, billing, nil
	}
	return cfg, billing, nil
}

func nearestGeminiAspectRatio(width, height int) string {
	ratio := float64(width) / float64(height)
	best, bestDiff := "1:1", math.MaxFloat64
	for _, ar := range geminiImagesAspectRatios {
		if diff := math.Abs(math.Log(ratio / ar.value)); diff < bestDiff {
			best, bestDiff = ar.label, diff
		}
	}
	return best
}

// geminiImagesCompatSource 在 chat 来源（提示词 + 参考图，复用其图片链接下载）之上，
// 补 responseModalities 和 imageConfig。
type geminiImagesCompatSource struct {
	chat        *chatGeminiCompatSource
	imageConfig map[string]any
	billingSize string
}

func (src *geminiImagesCompatSource) hasImageURL() bool { return src.chat.hasImageURL() }

func (src *geminiImagesCompatSource) inlineImageURLs(ctx context.Context, c *gin.Context) error {
	return src.chat.inlineImageURLs(ctx, c)
}

func (src *geminiImagesCompatSource) toGemini() ([]byte, error) {
	body, err := src.chat.toGemini()
	if err != nil {
		return nil, err
	}
	// TEXT 也带上：部分中转只认 ["TEXT","IMAGE"]；回包里的文字会被丢掉。
	if body, err = sjson.SetBytes(body, "generationConfig.responseModalities", []string{"TEXT", "IMAGE"}); err != nil {
		return nil, err
	}
	if len(src.imageConfig) > 0 {
		if body, err = sjson.SetBytes(body, "generationConfig.imageConfig", src.imageConfig); err != nil {
			return nil, err
		}
	}
	return body, nil
}

func (src *geminiImagesCompatSource) imageInputSize(*GeminiMessagesCompatService) string {
	return src.billingSize
}

// geminiImagesCollector 收集一次 Images 请求里每次上游调用出的图（不直接写给客户端）。
type geminiImagesCollector struct {
	// models 是客户端请求的模型名和渠道映射后的模型名，判断「这是不是生图模型」用。
	models     []string
	data       []map[string]any
	mimeType   string
	wantURL    bool
	lastBlock  string
	lastUsage  ClaudeUsage
	totalUsage ClaudeUsage
}

// collectGeminiImagesResponse 处理一次完整的 Gemini 回包：有图就收下；因内容安全没出图回 403 内容拦截；
// 只回了文字按上游故障换号。客户端回包由 ForwardAsImages 在全部调用完成后统一写。
func (s *GeminiMessagesCompatService) collectGeminiImagesResponse(
	c *gin.Context,
	account *Account,
	geminiResp map[string]any,
	rawData []byte,
	usageOverride *ClaudeUsage,
	collector *geminiImagesCollector,
) (*ClaudeUsage, error) {
	usage := usageOverride
	if usage == nil || (usage.InputTokens == 0 && usage.OutputTokens == 0) {
		usage = extractGeminiUsage(rawData)
	}
	if usage == nil {
		usage = &ClaudeUsage{}
	}
	collector.lastUsage = *usage

	images := 0
	for _, part := range extractGeminiParts(geminiResp) {
		if thought, _ := part["thought"].(bool); thought {
			continue // Gemini 3 Pro Image 的中间草图
		}
		inline, _ := part["inlineData"].(map[string]any)
		if inline == nil {
			continue
		}
		data, _ := inline["data"].(string)
		mimeType, _ := inline["mimeType"].(string)
		if strings.TrimSpace(data) == "" || (mimeType != "" && !strings.HasPrefix(strings.ToLower(mimeType), "image/")) {
			continue
		}
		if mimeType == "" {
			mimeType = "image/png"
		}
		item := map[string]any{"b64_json": data}
		if collector.wantURL {
			item["url"] = "data:" + mimeType + ";base64," + data
		}
		collector.data = append(collector.data, item)
		if collector.mimeType == "" {
			collector.mimeType = mimeType
		}
		images++
	}
	if images > 0 {
		return usage, nil
	}

	block := strings.TrimSpace(gjson.GetBytes(rawData, "promptFeedback.blockReason").String())
	if block == "" {
		for _, cand := range gjson.GetBytes(rawData, "candidates").Array() {
			fr := strings.ToUpper(strings.TrimSpace(cand.Get("finishReason").String()))
			if _, ok := geminiImageBlockFinishReasons[fr]; ok {
				block = fr
				break
			}
		}
	}
	if block != "" {
		msg := "finishReason=" + block
		setOpsUpstreamError(c, http.StatusOK, msg, "")
		if account != nil {
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account),
				Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
				UpstreamStatusCode: http.StatusOK, Kind: "content_blocked",
				Scope: string(GatewayFailureScopeRequest), Reason: string(GeminiContentBlockedReason), Message: msg,
			})
		}
		writeGeminiContentBlockedError(c, geminiContentBlockedChatCompletions, geminiContentBlockedClientMessage(msg))
		return nil, &UpstreamContentBlockedError{UpstreamStatusCode: http.StatusOK, Message: msg}
	}

	// 请求的不是生图模型（例如拿 gemini-2.5-pro 调 Images API）：只会回文字，换号也一样，
	// 直接回 400 告诉客户换模型，不逐个账号试、也不记成账号故障。
	if !collector.anyImageModel() {
		model := ""
		if len(collector.models) > 0 {
			model = collector.models[0]
		}
		message := fmt.Sprintf("model %q does not generate images; use an image model such as gemini-3-pro-image with the Images API", model)
		_ = s.writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", message)
		return nil, fmt.Errorf("%s", message)
	}

	text := strings.TrimSpace(gjson.GetBytes(rawData, "candidates.0.content.parts.#(text!=\"\").text").String())
	msg := "upstream returned no image"
	if text != "" {
		msg += ": " + sanitizeUpstreamErrorMessage(truncateString(text, 200))
	}
	if account != nil {
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account),
			Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
			UpstreamStatusCode: http.StatusOK, Kind: "failover",
			Stage: string(GatewayFailureStageInference), Scope: string(GatewayFailureScopeAccount),
			Reason: string(GeminiImagesNoImageReason), Message: msg,
		})
	}
	return nil, &UpstreamFailoverError{
		StatusCode:   http.StatusBadGateway,
		ResponseBody: []byte(`{"error":{"type":"upstream_error","message":"Upstream returned no image"}}`),
		Stage:        GatewayFailureStageInference,
		Scope:        GatewayFailureScopeAccount,
		Reason:       GeminiImagesNoImageReason,
	}
}

// readGeminiImagesResponse 读一次非流式 Gemini 回包并收图（见 collectGeminiImagesResponse）。
func (s *GeminiMessagesCompatService) readGeminiImagesResponse(c *gin.Context, account *Account, resp *http.Response, client *geminiOpenAICompatClient) (*ClaudeUsage, error) {
	respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, err
	}
	if account != nil && account.Type == AccountTypeOAuth {
		if unwrapped, uwErr := unwrapGeminiResponse(respBody); uwErr == nil {
			respBody = unwrapped
		}
	}
	var geminiResp map[string]any
	if err := json.Unmarshal(respBody, &geminiResp); err != nil {
		// 200 但回包不是 JSON：按上游故障换号（n>1 时由 ForwardAsImages 回已出的图），不直接写 502。
		msg := "failed to parse upstream image response"
		if account != nil {
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account),
				Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
				UpstreamStatusCode: http.StatusOK, Kind: "failover",
				Stage: string(GatewayFailureStageInference), Scope: string(GatewayFailureScopeAccount),
				Reason: string(GeminiImagesNoImageReason), Message: msg,
			})
		}
		return nil, &UpstreamFailoverError{
			StatusCode:   http.StatusBadGateway,
			ResponseBody: []byte(`{"error":{"type":"upstream_error","message":"Failed to parse upstream response"}}`),
			Stage:        GatewayFailureStageInference,
			Scope:        GatewayFailureScopeAccount,
			Reason:       GeminiImagesNoImageReason,
		}
	}
	return s.collectGeminiImagesResponse(c, account, geminiResp, respBody, nil, client.images)
}

// ForwardAsImages 用一个 Gemini 号完成一次 OpenAI Images 请求（n 张图顺序出），成功时写 OpenAI Images 回包。
// model 是渠道映射后的模型名（客户端原名在 req.Model）。
func (s *GeminiMessagesCompatService) ForwardAsImages(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	req *OpenAIImagesRequest,
	model string,
) (*ForwardResult, error) {
	startTime := time.Now()
	if strings.TrimSpace(model) == "" {
		model = req.Model
	}
	imageConfig, billingSize, err := geminiImagesImageConfig(req)
	if err != nil {
		return nil, s.writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
	}
	ccReq := geminiImagesChatRequest(req, model)
	chatBody, _ := json.Marshal(ccReq)
	src := &geminiImagesCompatSource{chat: &chatGeminiCompatSource{req: ccReq}, imageConfig: imageConfig, billingSize: billingSize}
	collector := &geminiImagesCollector{wantURL: req.ResponseFormat == "url", models: []string{req.Model, model}}
	client := &geminiOpenAICompatClient{originalBody: chatBody, images: collector}

	var last *ForwardResult
	n := req.N
	if n <= 0 {
		n = 1
	}
	for i := 0; i < n; i++ {
		collector.lastUsage = ClaudeUsage{}
		res, err := s.forwardClaudeBodyAsOpenAICompat(ctx, c, account, src, model, false, startTime, client)
		if err != nil {
			// 已经出了图、后面某张失败（只回文字、回包解析失败、传输失败等，客户端还没收到任何东西）：
			// 把已出的图交给客户，按实际张数计费，不换号重出——重出会让已花的上游成本漏记，客户也要再等一轮。
			// 只有内容拦截（已写 403）、客户端断开、已经写出回包这几种照常结束。
			if len(collector.data) > 0 && last != nil && !c.Writer.Written() && ctx.Err() == nil && !IsUpstreamContentBlocked(err) {
				collector.addUsage(collector.lastUsage)
				reason := err.Error()
				var failoverErr *UpstreamFailoverError
				if errors.As(err, &failoverErr) {
					reason = string(failoverErr.Reason)
				}
				logger.L().Warn("gemini.images.partial",
					zap.Int64("account_id", account.ID),
					zap.Int("requested", n),
					zap.Int("returned", len(collector.data)),
					zap.String("reason", reason),
				)
				break
			}
			return nil, err
		}
		collector.addUsage(collector.lastUsage)
		last = res
	}

	created := time.Now().Unix()
	out := map[string]any{
		"created": created,
		"data":    collector.data,
		"usage": map[string]any{
			"input_tokens":  collector.totalUsage.InputTokens,
			"output_tokens": collector.totalUsage.OutputTokens,
			"total_tokens":  collector.totalUsage.InputTokens + collector.totalUsage.OutputTokens,
		},
	}
	if format := geminiImagesOutputFormat(collector.mimeType); format != "" {
		out["output_format"] = format
	}
	c.JSON(http.StatusOK, out)

	return &ForwardResult{
		RequestID:       last.RequestID,
		UpstreamHeaders: last.UpstreamHeaders,
		Usage:           collector.totalUsage,
		Model:           model,
		UpstreamModel:   last.UpstreamModel,
		Stream:          false,
		Duration:        time.Since(startTime),
		ImageCount:      len(collector.data),
		ImageSize:       billingSize,
		ImageInputSize:  billingSize,
	}, nil
}

// anyImageModel：请求名或映射名里有一个像生图模型（已知型号，或名字带 image / banana / imagen）。
// 认名字而不是只认白名单，站长给生图模型起的别名（如 nano-banana-pro）照样能走换号。
func (col *geminiImagesCollector) anyImageModel() bool {
	if len(col.models) == 0 {
		return true
	}
	for _, m := range col.models {
		lower := strings.ToLower(strings.TrimSpace(m))
		if isImageGenerationModel(lower) || strings.Contains(lower, "image") || strings.Contains(lower, "banana") {
			return true
		}
	}
	return false
}

func (col *geminiImagesCollector) addUsage(u ClaudeUsage) {
	col.totalUsage.InputTokens += u.InputTokens
	col.totalUsage.OutputTokens += u.OutputTokens
	col.totalUsage.CacheReadInputTokens += u.CacheReadInputTokens
	col.totalUsage.ImageOutputTokens += u.ImageOutputTokens
}

func geminiImagesOutputFormat(mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/png":
		return "png"
	case "image/jpeg", "image/jpg":
		return "jpeg"
	case "image/webp":
		return "webp"
	default:
		return ""
	}
}
