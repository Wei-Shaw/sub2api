package handler

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func newGeminiImagesHandlerContext(body string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader([]byte(body)))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, rec
}

func TestGeminiImages_InvalidRequestIsOpenAI400(t *testing.T) {
	c, rec := newGeminiImagesHandlerContext(`{"model":"gemini-3-pro-image","prompt":"x","stream":true}`)
	(&GatewayHandler{}).GeminiImages(c)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
	require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "streaming is not supported")
}

// 合法请求被换成等价的 chat 请求体交给 ChatCompletions，Images 请求挂在 ctx 上。
// （这里没有鉴权上下文，ChatCompletions 在鉴权那一步就回 401，正好停在转发之前。）
func TestGeminiImages_HandsChatBodyToChatCompletions(t *testing.T) {
	c, rec := newGeminiImagesHandlerContext(`{"model":"gemini-3-pro-image","prompt":"a red fox","size":"1536x1024","n":2}`)
	(&GatewayHandler{}).GeminiImages(c)
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	imagesReq := service.GeminiImagesRequestFromContext(c.Request.Context())
	require.NotNil(t, imagesReq)
	require.Equal(t, "gemini-3-pro-image", imagesReq.Model)
	require.Equal(t, 2, imagesReq.N)
	require.Equal(t, "1536x1024", imagesReq.Size)
	require.Equal(t, "application/json", c.Request.Header.Get("Content-Type"))
	// 鉴权在读体之前，请求体原样留着：就是换好的 chat 请求。
	chatBody, _ := io.ReadAll(c.Request.Body)
	require.Equal(t, "gemini-3-pro-image", gjson.GetBytes(chatBody, "model").String())
	require.Equal(t, "a red fox", gjson.GetBytes(chatBody, "messages.0.content.0.text").String())
	require.Equal(t, int64(len(chatBody)), c.Request.ContentLength)
}
