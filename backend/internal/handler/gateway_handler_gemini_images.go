package handler

import (
	"bytes"
	"io"
	"net/http"
	"strconv"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// GeminiImages 处理 Gemini 分组上的 OpenAI Images API（/v1/images/generations、/v1/images/edits）。
//
// 解析 Images 请求（JSON 或 multipart）后，换成等价的 Chat Completions 请求体（提示词 + 参考图）交给
// ChatCompletions：鉴权后的计费检查、内容审核、选号 / 换号、并发、利润闸门和用量记录都和 chat 入口一样；
// 到 Gemini 转发那一步按 ctx 上挂的 Images 请求走 ForwardAsImages，回包是 OpenAI Images 格式。
func (h *GatewayHandler) GeminiImages(c *gin.Context) {
	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if maxErr, ok := extractMaxBytesError(err); ok {
			h.chatCompletionsErrorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", buildBodyTooLargeMessage(maxErr.Limit))
			return
		}
		h.chatCompletionsErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to read request body")
		return
	}
	if len(body) == 0 {
		h.chatCompletionsErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}
	parsed, err := service.ParseGeminiImagesRequest(c, body)
	if err != nil {
		h.chatCompletionsErrorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	chatBody, err := service.GeminiImagesChatBody(parsed)
	if err != nil {
		h.chatCompletionsErrorResponse(c, http.StatusInternalServerError, "api_error", "Failed to build image request")
		return
	}
	if parsed.Multipart {
		parsed.Body = nil // multipart 已解析完，参考图在 Uploads 里；JSON 体留着读 aspect_ratio / image_size。
	}

	c.Request = c.Request.WithContext(service.WithGeminiImagesRequest(c.Request.Context(), parsed))
	c.Request.Body = io.NopCloser(bytes.NewReader(chatBody))
	c.Request.ContentLength = int64(len(chatBody))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("Content-Length", strconv.Itoa(len(chatBody)))
	h.ChatCompletions(c)
}
