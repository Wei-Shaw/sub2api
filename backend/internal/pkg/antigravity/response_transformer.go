package antigravity

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

var ErrMalformedFunctionCall = errors.New("upstream returned MALFORMED_FUNCTION_CALL")

// ErrInvalidOutputWithoutContent 表示上游以模型产出无效的结束原因结束，且没有 text 或 tool_use 内容，客户端应重试。
var ErrInvalidOutputWithoutContent = errors.New("upstream finished with an invalid-output reason and no content")

// refusalFinishReasons 是内容被过滤的结束原因，对应 Claude 的 refusal。
var refusalFinishReasons = map[string]bool{
	"SAFETY":             true,
	"PROHIBITED_CONTENT": true,
	"SPII":               true,
	"BLOCKLIST":          true,
	"IMAGE_SAFETY":       true,
	"RECITATION":         true,
}

// invalidOutputFinishReasons 是模型产出的调用或响应无效的结束原因。
var invalidOutputFinishReasons = map[string]bool{
	"MALFORMED_FUNCTION_CALL": true,
	"UNEXPECTED_TOOL_CALL":    true,
	"TOO_MANY_TOOL_CALLS":     true,
	"MALFORMED_RESPONSE":      true,
}

// hasVisibleContent 判断响应里是否有 text 或 tool_use 块（思考块不算）。
func hasVisibleContent(blocks []ClaudeContentItem) bool {
	for _, block := range blocks {
		if block.Type == "text" || block.Type == "tool_use" {
			return true
		}
	}
	return false
}

// claudeStopReason 把 Gemini finishReason 映射为 Claude stop_reason。
func claudeStopReason(finishReason string, usedTool bool) string {
	switch {
	case refusalFinishReasons[finishReason]:
		return "refusal"
	case usedTool:
		return "tool_use"
	case finishReason == "MAX_TOKENS":
		return "max_tokens"
	default:
		return "end_turn"
	}
}

// ResponseTransformOptions 调整 Gemini→Claude 非流式转换的输出；零值不改变输出。
type ResponseTransformOptions struct {
	// ThinkingSignaturePrefix 加在 thinking 块签名前；tool_use 的签名不加。
	ThinkingSignaturePrefix string
	// DropTextSignatures 丢弃 text part 上的签名，不再输出只为承载它的空 thinking 块。
	// Vertex 只强制校验 functionCall part 的签名，见
	// https://docs.cloud.google.com/vertex-ai/generative-ai/docs/thought-signatures
	DropTextSignatures bool
	// WebSearchBlocks 把搜索词和来源转成 Claude 内容块，代替正文末尾的文字脚注；为 nil 时仍输出脚注。
	WebSearchBlocks func(*GeminiGroundingMetadata) []map[string]any
}

// TransformGeminiToClaude 将 Gemini 响应转换为 Claude 格式（非流式）
func TransformGeminiToClaude(geminiResp []byte, originalModel string) ([]byte, *ClaudeUsage, error) {
	return TransformGeminiToClaudeWithOptions(geminiResp, originalModel, ResponseTransformOptions{})
}

// TransformGeminiToClaudeWithOptions 同 TransformGeminiToClaude，按 opts 调整输出。
func TransformGeminiToClaudeWithOptions(geminiResp []byte, originalModel string, opts ResponseTransformOptions) ([]byte, *ClaudeUsage, error) {
	// 解包 v1internal 响应
	var v1Resp V1InternalResponse
	if err := json.Unmarshal(geminiResp, &v1Resp); err != nil {
		// 尝试直接解析为 GeminiResponse
		var directResp GeminiResponse
		if err2 := json.Unmarshal(geminiResp, &directResp); err2 != nil {
			return nil, nil, fmt.Errorf("parse gemini response: %w", err)
		}
		v1Resp.Response = directResp
		v1Resp.ResponseID = directResp.ResponseID
		v1Resp.ModelVersion = directResp.ModelVersion
	} else if len(v1Resp.Response.Candidates) == 0 {
		// 第一次解析成功但 candidates 为空，说明是直接的 GeminiResponse 格式
		var directResp GeminiResponse
		if err2 := json.Unmarshal(geminiResp, &directResp); err2 != nil {
			return nil, nil, fmt.Errorf("parse gemini response as direct: %w", err2)
		}
		v1Resp.Response = directResp
		v1Resp.ResponseID = directResp.ResponseID
		v1Resp.ModelVersion = directResp.ModelVersion
	}

	// 使用处理器转换
	processor := NewNonStreamingProcessor()
	processor.dropTextSignatures = opts.DropTextSignatures
	processor.webSearchBlocks = opts.WebSearchBlocks
	claudeResp := processor.Process(&v1Resp.Response, v1Resp.ResponseID, originalModel)
	if len(v1Resp.Response.Candidates) > 0 && !hasVisibleContent(claudeResp.Content) {
		switch finishReason := v1Resp.Response.Candidates[0].FinishReason; {
		case finishReason == "MALFORMED_FUNCTION_CALL":
			return nil, nil, ErrMalformedFunctionCall
		case invalidOutputFinishReasons[finishReason]:
			return nil, nil, fmt.Errorf("%w: %s", ErrInvalidOutputWithoutContent, finishReason)
		}
	}
	if opts.ThinkingSignaturePrefix != "" {
		for i := range claudeResp.Content {
			if block := &claudeResp.Content[i]; block.Type == "thinking" && block.Signature != "" {
				block.Signature = opts.ThinkingSignaturePrefix + block.Signature
			}
		}
	}

	// 序列化
	respBytes, err := json.Marshal(claudeResp)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal claude response: %w", err)
	}

	return respBytes, &claudeResp.Usage, nil
}

// NonStreamingProcessor 非流式响应处理器
type NonStreamingProcessor struct {
	contentBlocks     []ClaudeContentItem
	textBuilder       string
	thinkingBuilder   string
	thinkingSignature string
	trailingSignature string
	hasToolCall       bool
	// dropTextSignatures 见 ResponseTransformOptions.DropTextSignatures。
	dropTextSignatures bool
	// webSearchBlocks 见 ResponseTransformOptions.WebSearchBlocks。
	webSearchBlocks func(*GeminiGroundingMetadata) []map[string]any
}

// NewNonStreamingProcessor 创建非流式响应处理器
func NewNonStreamingProcessor() *NonStreamingProcessor {
	return &NonStreamingProcessor{
		contentBlocks: make([]ClaudeContentItem, 0),
	}
}

// Process 处理 Gemini 响应
func (p *NonStreamingProcessor) Process(geminiResp *GeminiResponse, responseID, originalModel string) *ClaudeResponse {
	// 获取 parts
	var parts []GeminiPart
	if len(geminiResp.Candidates) > 0 && geminiResp.Candidates[0].Content != nil {
		parts = geminiResp.Candidates[0].Content.Parts
	}

	// 处理所有 parts
	for _, part := range parts {
		p.processPart(&part)
	}

	if len(geminiResp.Candidates) > 0 {
		if grounding := geminiResp.Candidates[0].GroundingMetadata; grounding != nil {
			p.processGrounding(grounding)
		}
	}

	// 刷新剩余内容
	p.flushThinking()
	p.flushText()

	// 处理 trailingSignature
	if p.trailingSignature != "" {
		p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{
			Type:      "thinking",
			Thinking:  "",
			Signature: p.trailingSignature,
		})
	}

	// 构建响应
	return p.buildResponse(geminiResp, responseID, originalModel)
}

// processPart 处理单个 part
func (p *NonStreamingProcessor) processPart(part *GeminiPart) {
	signature := part.ThoughtSignature

	// 1. FunctionCall 处理
	if part.FunctionCall != nil {
		p.flushThinking()
		p.flushText()

		// 处理 trailingSignature
		if p.trailingSignature != "" {
			p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{
				Type:      "thinking",
				Thinking:  "",
				Signature: p.trailingSignature,
			})
			p.trailingSignature = ""
		}

		p.hasToolCall = true

		// 生成 tool_use id
		toolID := part.FunctionCall.ID
		if toolID == "" {
			toolID = fmt.Sprintf("%s-%s", part.FunctionCall.Name, generateRandomID())
		}

		// 无参调用也要带 input 字段：Anthropic 的 tool_use 块要求 input 是对象。
		input := part.FunctionCall.Args
		if input == nil {
			input = map[string]any{}
		}
		item := ClaudeContentItem{
			Type:  "tool_use",
			ID:    toolID,
			Name:  part.FunctionCall.Name,
			Input: input,
		}

		if signature != "" {
			item.Signature = signature
		}

		p.contentBlocks = append(p.contentBlocks, item)
		return
	}

	// 2. Text 处理
	if part.Text != "" || part.Thought {
		if part.Thought {
			// Thinking part
			p.flushText()

			// 处理 trailingSignature
			if p.trailingSignature != "" {
				p.flushThinking()
				p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{
					Type:      "thinking",
					Thinking:  "",
					Signature: p.trailingSignature,
				})
				p.trailingSignature = ""
			}

			p.thinkingBuilder += part.Text
			if signature != "" {
				p.thinkingSignature = signature
			}
		} else {
			if p.dropTextSignatures {
				signature = ""
			}
			// 普通 Text
			if part.Text == "" {
				// 空 text 带签名 - 暂存
				if signature != "" {
					p.trailingSignature = signature
				}
				return
			}

			p.flushThinking()

			// 处理之前的 trailingSignature
			if p.trailingSignature != "" {
				p.flushText()
				p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{
					Type:      "thinking",
					Thinking:  "",
					Signature: p.trailingSignature,
				})
				p.trailingSignature = ""
			}

			// 非空 text 带签名 - 特殊处理：先输出 text，再输出空 thinking 块
			if signature != "" {
				p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{
					Type: "text",
					Text: part.Text,
				})
				p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{
					Type:      "thinking",
					Thinking:  "",
					Signature: signature,
				})
			} else {
				// 普通 text (无签名) - 累积到 builder
				p.textBuilder += part.Text
			}
		}
	}

	// 3. InlineData (Image) 处理
	if part.InlineData != nil && part.InlineData.Data != "" {
		p.flushThinking()
		markdownImg := fmt.Sprintf("![image](data:%s;base64,%s)",
			part.InlineData.MimeType, part.InlineData.Data)
		p.textBuilder += markdownImg
		p.flushText()
	}
}

func (p *NonStreamingProcessor) processGrounding(grounding *GeminiGroundingMetadata) {
	if p.webSearchBlocks != nil {
		p.flushThinking()
		p.flushText()
		// 和 Anthropic 一样排在正文之前。
		at := slices.IndexFunc(p.contentBlocks, func(block ClaudeContentItem) bool { return block.Type == "text" })
		if at < 0 {
			at = len(p.contentBlocks)
		}
		var searchBlocks []ClaudeContentItem
		for _, block := range p.webSearchBlocks(grounding) {
			searchBlocks = append(searchBlocks, ClaudeContentItem{webSearchBlock: block})
		}
		p.contentBlocks = slices.Insert(p.contentBlocks, at, searchBlocks...)
		return
	}
	groundingText := buildGroundingText(grounding)
	if groundingText == "" {
		return
	}

	p.flushThinking()
	p.flushText()
	p.textBuilder += groundingText
	p.flushText()
}

// flushText 刷新 text builder
func (p *NonStreamingProcessor) flushText() {
	if p.textBuilder == "" {
		return
	}

	p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{
		Type: "text",
		Text: p.textBuilder,
	})
	p.textBuilder = ""
}

// flushThinking 刷新 thinking builder
func (p *NonStreamingProcessor) flushThinking() {
	if p.thinkingBuilder == "" && p.thinkingSignature == "" {
		return
	}

	p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{
		Type:      "thinking",
		Thinking:  p.thinkingBuilder,
		Signature: p.thinkingSignature,
	})
	p.thinkingBuilder = ""
	p.thinkingSignature = ""
}

// buildResponse 构建最终响应
func (p *NonStreamingProcessor) buildResponse(geminiResp *GeminiResponse, responseID, originalModel string) *ClaudeResponse {
	var finishReason string
	if len(geminiResp.Candidates) > 0 {
		finishReason = geminiResp.Candidates[0].FinishReason
		if finishReason == "MALFORMED_FUNCTION_CALL" {
			log.Printf("[Antigravity] MALFORMED_FUNCTION_CALL detected in response for model %s", originalModel)
			if geminiResp.Candidates[0].Content != nil {
				if b, err := json.Marshal(geminiResp.Candidates[0].Content); err == nil {
					log.Printf("[Antigravity] Malformed content: %s", string(b))
				}
			}
		}
	}

	stopReason := claudeStopReason(finishReason, p.hasToolCall)
	if geminiResp.promptBlocked() {
		stopReason = "refusal"
	}

	// 注意：Gemini 的 promptTokenCount 包含 cachedContentTokenCount，
	// 但 Claude 的 input_tokens 不包含 cache_read_input_tokens，需要减去。
	// prompt 被拦截时上游可能只报 cachedContentTokenCount，差值下限为 0。
	usage := ClaudeUsage{}
	if geminiResp.UsageMetadata != nil {
		cached := geminiResp.UsageMetadata.CachedContentTokenCount
		usage.InputTokens = max(geminiResp.UsageMetadata.PromptTokenCount-cached, 0)
		usage.OutputTokens = geminiResp.UsageMetadata.CandidatesTokenCount + geminiResp.UsageMetadata.ThoughtsTokenCount
		usage.CacheReadInputTokens = cached
		usage.ImageOutputTokens = geminiResp.UsageMetadata.ImageOutputTokens()
	}

	// 生成响应 ID
	respID := responseID
	if respID == "" {
		respID = geminiResp.ResponseID
	}
	if respID == "" {
		respID = generateAnthropicMsgID()
	}

	return &ClaudeResponse{
		ID:         respID,
		Type:       "message",
		Role:       "assistant",
		Model:      originalModel,
		Content:    p.contentBlocks,
		StopReason: stopReason,
		Usage:      usage,
	}
}

func buildGroundingText(grounding *GeminiGroundingMetadata) string {
	if grounding == nil {
		return ""
	}

	var builder strings.Builder

	if len(grounding.WebSearchQueries) > 0 {
		_, _ = builder.WriteString("\n\n---\nWeb search queries: ")
		_, _ = builder.WriteString(strings.Join(grounding.WebSearchQueries, ", "))
	}

	if len(grounding.GroundingChunks) > 0 {
		var links []string
		for i, chunk := range grounding.GroundingChunks {
			if chunk.Web == nil {
				continue
			}
			title := strings.TrimSpace(chunk.Web.Title)
			if title == "" {
				title = "Source"
			}
			uri := strings.TrimSpace(chunk.Web.URI)
			if uri == "" {
				uri = "#"
			}
			links = append(links, fmt.Sprintf("[%d] [%s](%s)", i+1, title, uri))
		}

		if len(links) > 0 {
			_, _ = builder.WriteString("\n\nSources:\n")
			_, _ = builder.WriteString(strings.Join(links, "\n"))
		}
	}

	return builder.String()
}

// fallbackCounter 降级伪随机 ID 的全局计数器，混入 seed 避免高并发下 UnixNano 相同导致碰撞。
var fallbackCounter uint64

// generateRandomID 生成密码学安全的随机 ID
func generateRandomID() string {
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	id := make([]byte, 12)
	randBytes := make([]byte, 12)
	if _, err := rand.Read(randBytes); err != nil {
		// 避免在请求路径里 panic：极端情况下熵源不可用时降级为伪随机。
		// 这里主要用于生成响应/工具调用的临时 ID，安全要求不高但需尽量避免碰撞。
		cnt := atomic.AddUint64(&fallbackCounter, 1)
		seed := uint64(time.Now().UnixNano()) ^ cnt
		seed ^= uint64(len(err.Error())) << 32
		for i := range id {
			seed ^= seed << 13
			seed ^= seed >> 7
			seed ^= seed << 17
			id[i] = chars[int(seed)%len(chars)]
		}
		return string(id)
	}
	for i, b := range randBytes {
		id[i] = chars[int(b)%len(chars)]
	}
	return string(id)
}

// generateAnthropicMsgID 生成 Anthropic 官方格式的 message ID：msg_01 + 22 位 Base62
func generateAnthropicMsgID() string {
	const charset = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	const idLen = 22
	randomBytes := make([]byte, idLen)
	if _, err := rand.Read(randomBytes); err != nil {
		return "msg_01" + generateRandomID() + generateRandomID()[:10]
	}
	b := make([]byte, idLen)
	for i := range b {
		b[i] = charset[int(randomBytes[i])%len(charset)]
	}
	return "msg_01" + string(b)
}
