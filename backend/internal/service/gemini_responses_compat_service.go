package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// OpenAI Responses 客户端（Codex 等）经 Gemini 号转发。
//
// 链路与 Chat Completions 相同，只是两头少转一步：
//
//	Responses 请求 → Claude 格式 → Gemini generateContent
//	Gemini 回包 → Claude 事件 → Responses 事件
//
// Responses 专有的两件事在这里处理：
//
//  1. Codex 的客户端工具（namespace 分组的 MCP 工具、custom/freeform 工具如 apply_patch、
//     tool_search）Gemini 都不认：先降成普通函数（与 Anthropic Responses 链路同一套），
//     回包里的调用再还原成客户端声明的形态。
//  2. thoughtSignature 往返。Gemini 3 起，带工具调用的一轮要把上游给的 thoughtSignature
//     原样带回 functionCall，否则只能填占位签名、模型丢掉调用前的推理。Codex 用 store=false，
//     下一轮会把 reasoning 项的 encrypted_content 原样带回来，所以签名就放在工具调用前面的
//     reasoning 项里：encrypted_content = "gsig1." + base64url(JSON{账号指纹, 工具 ID, 签名})。
//     签名只在发它的账号上有效，下一轮换了号就不带（退回占位签名）。

const geminiResponsesSignaturePrefix = "gsig1."

var (
	errGeminiResponsesBadBody = errors.New("failed to parse request body")
	// Gemini 号不存 Responses 会话，previous_response_id 接不上，直接说清楚。
	errGeminiResponsesPreviousResponseID = errors.New("previous_response_id is not supported for this model; send the full conversation in input with store=false")
)

type geminiResponsesSignature struct {
	// Account 是账号指纹（不直接暴露账号 ID）。
	Account string `json:"a"`
	// ToolID 是这次工具调用的 call_id（= Claude tool_use id）。
	ToolID string `json:"t"`
	// Signature 是 Gemini 给的 thoughtSignature。
	Signature string `json:"s"`
}

// geminiResponsesAccountFingerprint 给签名标账号用：同一个号得到同一个值，看不出账号 ID。
func geminiResponsesAccountFingerprint(account *Account) string {
	if account == nil {
		return ""
	}
	sum := sha256.Sum256([]byte("gemini-responses-signature-account:" + strconv.FormatInt(account.ID, 10)))
	return hex.EncodeToString(sum[:8])
}

func encodeGeminiResponsesSignature(accountFingerprint, toolID, thoughtSignature string) string {
	payload, err := json.Marshal(geminiResponsesSignature{Account: accountFingerprint, ToolID: toolID, Signature: thoughtSignature})
	if err != nil {
		return ""
	}
	return geminiResponsesSignaturePrefix + base64.RawURLEncoding.EncodeToString(payload)
}

func decodeGeminiResponsesSignature(encrypted string) (geminiResponsesSignature, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(encrypted), geminiResponsesSignaturePrefix)
	if !ok || rest == "" {
		return geminiResponsesSignature{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return geminiResponsesSignature{}, false
	}
	var sig geminiResponsesSignature
	if err := json.Unmarshal(raw, &sig); err != nil {
		return geminiResponsesSignature{}, false
	}
	if sig.ToolID == "" || strings.TrimSpace(sig.Signature) == "" {
		return geminiResponsesSignature{}, false
	}
	return sig, true
}

// collectGeminiResponsesToolSignatures 从 Responses input 里找我们发出的签名 reasoning 项，
// 返回 工具 ID → thoughtSignature。不是这个账号发的签名不要（换号后带过去会被上游拒）。
func collectGeminiResponsesToolSignatures(input any, accountFingerprint string) map[string]string {
	items, ok := input.([]any)
	if !ok || accountFingerprint == "" {
		return nil
	}
	var out map[string]string
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok || stringValueOf(item["type"]) != "reasoning" {
			continue
		}
		sig, ok := decodeGeminiResponsesSignature(stringValueOf(item["encrypted_content"]))
		if !ok || sig.Account != accountFingerprint {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[sig.ToolID] = sig.Signature
	}
	return out
}

func stringValueOf(v any) string {
	s, _ := v.(string)
	return s
}

// applyGeminiResponsesToolSignatures 把签名挂到 Claude 请求里对应的 tool_use 块上
// （convertClaudeMessagesToGeminiGenerateContent 读 tool_use.signature 填 thoughtSignature）。
func applyGeminiResponsesToolSignatures(req *apicompat.AnthropicRequest, signatures map[string]string) error {
	if req == nil || len(signatures) == 0 {
		return nil
	}
	for i := range req.Messages {
		msg := &req.Messages[i]
		if msg.Role != "assistant" || len(msg.Content) == 0 || msg.Content[0] != '[' {
			continue
		}
		var blocks []apicompat.AnthropicContentBlock
		if err := json.Unmarshal(msg.Content, &blocks); err != nil {
			return err
		}
		changed := false
		for j := range blocks {
			if blocks[j].Type != "tool_use" {
				continue
			}
			if sig, ok := signatures[blocks[j].ID]; ok {
				blocks[j].Signature = sig
				changed = true
			}
		}
		if !changed {
			continue
		}
		content, err := json.Marshal(blocks)
		if err != nil {
			return err
		}
		msg.Content = content
	}
	return nil
}

// insertGeminiToolCallSignatureBlocks 在非流式 Claude 回包里，给带 thoughtSignature 的
// functionCall 对应的 tool_use 块前面插一个只带 signature 的 thinking 块。
// convertGeminiToClaudeMessage 按 part 顺序产出 tool_use，所以按顺序一一对应。
func insertGeminiToolCallSignatureBlocks(claudeResp map[string]any, parts []map[string]any, signToolCall func(toolID, thoughtSignature string) string) {
	if claudeResp == nil || signToolCall == nil {
		return
	}
	blocks, ok := claudeResp["content"].([]any)
	if !ok || len(blocks) == 0 {
		return
	}
	var signatures []string
	for _, part := range parts {
		if fc, ok := part["functionCall"].(map[string]any); ok && fc != nil {
			sig, _ := part["thoughtSignature"].(string)
			signatures = append(signatures, strings.TrimSpace(sig))
		}
	}
	out := make([]any, 0, len(blocks)+len(signatures))
	toolIndex := 0
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if ok && block["type"] == "tool_use" {
			if toolIndex < len(signatures) && signatures[toolIndex] != "" {
				toolID, _ := block["id"].(string)
				out = append(out, map[string]any{
					"type":      "thinking",
					"thinking":  "",
					"signature": signToolCall(toolID, signatures[toolIndex]),
				})
			}
			toolIndex++
		}
		out = append(out, raw)
	}
	claudeResp["content"] = out
}

// geminiResponseToResponses 把完整的 Gemini 回包转成 Responses 回包。
func geminiResponseToResponses(
	geminiResp map[string]any,
	originalModel string,
	rawData []byte,
	usageOverride *ClaudeUsage,
	client *geminiOpenAICompatClient,
) (*apicompat.ResponsesResponse, *ClaudeUsage, error) {
	anthropicResp, usage, err := geminiResponseToAnthropic(geminiResp, originalModel, rawData, usageOverride, client.signToolCall)
	if err != nil {
		return nil, nil, err
	}
	resp := apicompat.AnthropicToResponsesResponseWithOptions(anthropicResp, apicompat.AnthropicToResponsesOptions{
		ThinkingSignatureAsEncryptedContent: client.signToolCall != nil,
	})
	resp.Model = originalModel
	return resp, usage, nil
}

// prepareGeminiResponsesRequest 把 Responses 请求体转成 Claude 请求体。工具先走和 Anthropic
// Responses 链路同一套客户端工具降级（adaptResponsesClientToolsForAnthropic：additional_tools 提升、
// custom/freeform 工具降成单参数 input 的函数、tool_search 代理、namespace 摊平，历史里的
// custom_tool_call / tool_search_call 一并改写），再把本账号签发的签名挂回 tool_use。
// 返回的 mapping 用来把回包里的调用还原成客户端声明的形态。
func prepareGeminiResponsesRequest(body []byte, accountFingerprint string, clientStream bool) ([]byte, apicompat.ResponsesClientToolMapping, error) {
	var none apicompat.ResponsesClientToolMapping
	if prev := strings.TrimSpace(gjsonString(body, "previous_response_id")); prev != "" {
		return nil, none, errGeminiResponsesPreviousResponseID
	}
	adapted, mapping, err := adaptResponsesClientToolsForAnthropic(body)
	if err != nil {
		var syntaxErr *json.SyntaxError
		if errors.As(err, &syntaxErr) {
			return nil, none, errGeminiResponsesBadBody
		}
		return nil, none, err
	}

	dec := json.NewDecoder(bytes.NewReader(adapted))
	dec.UseNumber()
	var reqMap map[string]any
	if err := dec.Decode(&reqMap); err != nil || reqMap == nil {
		return nil, none, errGeminiResponsesBadBody
	}
	signatures := collectGeminiResponsesToolSignatures(reqMap["input"], accountFingerprint)

	var responsesReq apicompat.ResponsesRequest
	if err := json.Unmarshal(adapted, &responsesReq); err != nil {
		return nil, none, errGeminiResponsesBadBody
	}
	anthropicReq, err := apicompat.ResponsesToAnthropicRequest(&responsesReq)
	if err != nil {
		return nil, none, err
	}
	anthropicReq.Stream = clientStream
	// 转 Claude 时没给 max_output_tokens 会补默认 8192，到 Gemini 就成了 maxOutputTokens=8192
	// （含思考 token），高思考档的长回答会被截断。客户端没限制就不给上游加限制。
	if responsesReq.MaxOutputTokens == nil || *responsesReq.MaxOutputTokens <= 0 {
		anthropicReq.MaxTokens = 0
	}
	if err := applyGeminiResponsesToolSignatures(anthropicReq, signatures); err != nil {
		return nil, none, errGeminiResponsesBadBody
	}
	claudeBody, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, none, fmt.Errorf("marshal responses compat request: %w", err)
	}
	return claudeBody, mapping, nil
}

func gjsonString(body []byte, path string) string {
	return gjson.GetBytes(body, path).String()
}

// ForwardAsResponses serves OpenAI Responses clients (Codex and others) through
// Gemini accounts. The client-facing protocol stays Responses while the
// upstream call goes through Gemini native endpoints.
func (s *GeminiMessagesCompatService) ForwardAsResponses(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
) (*ForwardResult, error) {
	startTime := time.Now()

	var head struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		return nil, s.writeResponsesCompatError(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
	}
	if strings.TrimSpace(head.Model) == "" {
		return nil, s.writeResponsesCompatError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
	}

	fingerprint := geminiResponsesAccountFingerprint(account)
	claudeBody, toolMapping, err := prepareGeminiResponsesRequest(body, fingerprint, head.Stream)
	if err != nil {
		return nil, s.writeResponsesCompatError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
	}

	client := &geminiOpenAICompatClient{
		responses:    true,
		originalBody: body,
		toolMapping:  toolMapping,
		signToolCall: func(toolID, thoughtSignature string) string {
			return encodeGeminiResponsesSignature(fingerprint, toolID, thoughtSignature)
		},
	}
	return s.forwardClaudeBodyAsOpenAICompat(ctx, c, account, claudeBody, head.Model, head.Stream, startTime, client)
}

// geminiRequestForEstimateFromResponses 走和 ForwardAsResponses 相同的转换链得到 generateContent
// 请求体，只给缺用量时的输入 token 估算用。
func geminiRequestForEstimateFromResponses(responsesBody []byte) []byte {
	claudeBody, _, err := prepareGeminiResponsesRequest(responsesBody, "", false)
	if err != nil {
		return nil
	}
	return geminiRequestForEstimateFromClaude(claudeBody)
}
