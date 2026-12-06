package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
)

// geminiCompatRequestSource 是 OpenAI 兼容入口发往 Gemini 的请求来源：旧链路从 Claude 请求体转，
// 直转从 Chat Completions 请求转。转发、重试、图片链接下载重试都不关心来源，只通过这里取 Gemini 请求体。
type geminiCompatRequestSource interface {
	// hasImageURL 报告请求里有没有 http(s) 图片链接（上游拉不到时要下载成 base64 重试）。
	hasImageURL() bool
	// inlineImageURLs 把 http(s) 图片链接下载成 base64，原地替换。
	inlineImageURLs(ctx context.Context, c *gin.Context) error
	// toGemini 生成 Gemini generateContent 请求体（思考配置、结构化输出等由调用方再补）。
	toGemini() ([]byte, error)
	// imageInputSize 是计费用的出图尺寸，取不到返回空。
	imageInputSize(s *GeminiMessagesCompatService) string
}

// claudeGeminiCompatSource：旧链路，Claude 请求体 → Gemini。
type claudeGeminiCompatSource struct{ body []byte }

func (src *claudeGeminiCompatSource) hasImageURL() bool { return claudeBodyHasImageURL(src.body) }

func (src *claudeGeminiCompatSource) inlineImageURLs(ctx context.Context, c *gin.Context) error {
	inlined, err := inlineClaudeImageURLs(ctx, c, src.body)
	if err != nil {
		return err
	}
	src.body = inlined
	return nil
}

func (src *claudeGeminiCompatSource) toGemini() ([]byte, error) {
	return convertClaudeMessagesToGeminiGenerateContent(src.body)
}

func (src *claudeGeminiCompatSource) imageInputSize(s *GeminiMessagesCompatService) string {
	return s.extractImageInputSize(src.body)
}

// chatGeminiCompatSource：直转，Chat Completions 请求 → Gemini（见 gemini_chat_direct_request.go）。
type chatGeminiCompatSource struct {
	req *apicompat.ChatCompletionsRequest
}

func (src *chatGeminiCompatSource) hasImageURL() bool {
	return len(chatImageURLRefs(src.req)) > 0
}

func (src *chatGeminiCompatSource) toGemini() ([]byte, error) {
	return convertChatCompletionsToGeminiGenerateContent(src.req)
}

// imageInputSize 恒为空，和旧链路实际效果相同：旧链路读的是 Claude 请求体里的
// generationConfig.imageConfig，而 apicompat.AnthropicRequest 没有这个字段，序列化出来的 Claude
// 请求体永远读不到，所以 chat 入口的出图尺寸一直是空（直转没有改变计费）。
func (src *chatGeminiCompatSource) imageInputSize(*GeminiMessagesCompatService) string { return "" }

// chatImageURLRef 指向某条消息 content 数组里的一个 http(s) image_url 片段。
type chatImageURLRef struct {
	msg, part int
	url       string
}

func chatImageURLRefs(req *apicompat.ChatCompletionsRequest) []chatImageURLRef {
	if req == nil {
		return nil
	}
	var refs []chatImageURLRef
	for i, m := range req.Messages {
		if len(m.Content) == 0 || m.Content[0] != '[' {
			continue
		}
		var parts []apicompat.ChatContentPart
		if json.Unmarshal(m.Content, &parts) != nil {
			continue
		}
		for j, p := range parts {
			if p.Type != "image_url" || p.ImageURL == nil {
				continue
			}
			u := strings.TrimSpace(p.ImageURL.URL)
			lower := strings.ToLower(u)
			if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
				refs = append(refs, chatImageURLRef{msg: i, part: j, url: u})
			}
		}
	}
	return refs
}

func (src *chatGeminiCompatSource) inlineImageURLs(ctx context.Context, c *gin.Context) error {
	refs := chatImageURLRefs(src.req)
	if len(refs) == 0 {
		return nil
	}
	unique := make([]string, 0, len(refs))
	seen := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		if _, ok := seen[ref.url]; !ok {
			seen[ref.url] = struct{}{}
			unique = append(unique, ref.url)
		}
	}
	if len(unique) > imageURLInlineMaxCount {
		return &ImageURLInlineError{URL: unique[imageURLInlineMaxCount], Reason: fmt.Sprintf("too many image urls (max %d)", imageURLInlineMaxCount)}
	}
	images, _, err := fetchImageURLs(ctx, imageURLInlineCacheFromContext(c), unique)
	if err != nil {
		return err
	}
	total := 0
	for _, img := range images {
		total += img.size
	}
	if total > imageURLInlineMaxTotalBytes {
		return &ImageURLInlineError{URL: unique[0], Reason: fmt.Sprintf("images total %d bytes exceed %d", total, imageURLInlineMaxTotalBytes)}
	}

	// 按消息改写：同一条消息里的多个链接一次替换完再写回。
	byMsg := make(map[int][]chatImageURLRef)
	for _, ref := range refs {
		byMsg[ref.msg] = append(byMsg[ref.msg], ref)
	}
	for msgIdx, msgRefs := range byMsg {
		var parts []apicompat.ChatContentPart
		if err := json.Unmarshal(src.req.Messages[msgIdx].Content, &parts); err != nil {
			return fmt.Errorf("inline image url: %w", err)
		}
		for _, ref := range msgRefs {
			img := images[ref.url]
			parts[ref.part].ImageURL = &apicompat.ChatImageURL{
				URL:    "data:" + img.mediaType + ";base64," + img.data,
				Detail: parts[ref.part].ImageURL.Detail,
			}
		}
		raw, err := json.Marshal(parts)
		if err != nil {
			return fmt.Errorf("inline image url: %w", err)
		}
		src.req.Messages[msgIdx].Content = raw
	}
	return nil
}
