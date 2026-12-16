//go:build unit

package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// jsonBodyWithUsage 模拟「上游把纯 JSON 响应标成 text/event-stream」的现场。
// 2026-11-20 实测：A6 某些渠道/模型（gpt-5.6-terra 走直通）就是这么回的 ——
// Content-Type 说是 SSE，body 却是 JSON，里面自带 usage。
const jsonBodyWithUsage = `{"id":"resp_json_sse","object":"response","model":"gpt-5.6-terra","status":"completed","output":[],"usage":{"input_tokens":18467,"input_tokens_details":{"cached_tokens":18464},"output_tokens":5,"total_tokens":18472}}`

func newMislabeledSSEResponse() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
	}
}

// 修前：body 是 JSON 时 extractCodexFinalResponse 失败 ⇒ usage 保持空 ⇒ 落库 0（漏收）。
func TestHandleSSEToJSON_JSONBodyMislabeledAsSSEStillParsesUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	result, err := svc.handleSSEToJSON(newMislabeledSSEResponse(), c, nil, []byte(jsonBodyWithUsage), "gpt-5.6-terra", "gpt-5.6-terra")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 18467, result.InputTokens, "上游标错 Content-Type 也必须把用量解析出来")
	require.Equal(t, 5, result.OutputTokens)
}

// 透传分支同样要有兜底（线上账号绝大多数是 passthrough）。
func TestHandlePassthroughSSEToJSON_JSONBodyMislabeledAsSSEStillParsesUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	result, err := svc.handlePassthroughSSEToJSON(newMislabeledSSEResponse(), c, nil, []byte(jsonBodyWithUsage), "gpt-5.6-terra", "gpt-5.6-terra")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 18467, result.InputTokens, "透传分支也要把用量解析出来")
	require.Equal(t, 5, result.OutputTokens)
}
