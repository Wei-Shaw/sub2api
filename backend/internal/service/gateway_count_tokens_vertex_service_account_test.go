//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Anthropic Vertex service_account 账号在 /v1/messages 走专属 Vertex builder，但
// count_tokens 没有 Vertex 分支：继续执行会把 Google access token 写进 x-api-key
// 发往 api.anthropic.com，401 后 HandleUpstreamError 还会永久禁用账号。守卫必须在
// 取 token、构造/发送上游请求、账号处罚之前返回 404，让客户端回落本地估算。
//
// 这里使用零值 GatewayService{}：没有 claudeTokenProvider、httpUpstream 与
// rateLimitService。若守卫缺失或失效，请求会进入 GetAccessToken 并因 token provider
// 未配置而写出 502（不是 panic）；因此 404 + nil 返回值本身即证明提前返回，未取 token、
// 未出站、未进入 HandleUpstreamError。
func TestForwardCountTokensVertexServiceAccountReturnsNotFoundWithoutUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil)

	account := &Account{
		ID:       9497,
		Platform: PlatformAnthropic,
		Type:     AccountTypeServiceAccount,
		Credentials: map[string]any{
			"project_id": "vertex-proj",
			"location":   "us-east5",
		},
	}
	parsed, err := ParseGatewayRequest(
		NewRequestBodyRef([]byte(`{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hello"}]}`)),
		PlatformAnthropic,
	)
	require.NoError(t, err)

	err = (&GatewayService{}).ForwardCountTokens(context.Background(), c, account, parsed)
	require.Equal(t, http.StatusNotFound, rec.Code, "body=%s", rec.Body.String())
	require.NoError(t, err)

	body := rec.Body.Bytes()
	require.Equal(t, "error", gjson.GetBytes(body, "type").String(), string(body))
	require.Equal(t, "not_found_error", gjson.GetBytes(body, "error.type").String(), string(body))
	require.Contains(t, gjson.GetBytes(body, "error.message").String(), "count_tokens", string(body))

	// 辅助断言：内存中的账号状态未被标记为错误、未写入错误信息。数据库侧未被写入
	// 由零值 rateLimitService 下 404 + nil 的早退事实佐证，不单独宣称已覆盖 DB。
	require.NotEqual(t, StatusError, account.Status)
	require.Empty(t, account.ErrorMessage)
}

// 守卫谓词必须带 PlatformAnthropic 限定：IsVertexServiceAccount() 只判 Type，裸用会
// 把 Gemini service_account 的既有拦截路径也提前。这里锁定 Gemini service_account
// 仍返回 404 且不出站，不被新守卫改变契约或误伤。
func TestForwardCountTokensVertexServiceAccountGuardKeepsGeminiServiceAccountNotFound(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil)

	account := &Account{
		ID:       9498,
		Platform: PlatformGemini,
		Type:     AccountTypeServiceAccount,
		Credentials: map[string]any{
			"project_id": "vertex-proj",
			"location":   "us-central1",
		},
	}
	parsed, err := ParseGatewayRequest(
		NewRequestBodyRef([]byte(`{"model":"my-model","messages":[{"role":"user","content":"hello"}]}`)),
		PlatformAnthropic,
	)
	require.NoError(t, err)

	require.NoError(t, (&GatewayService{}).ForwardCountTokens(context.Background(), c, account, parsed))
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Equal(t, "not_found_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String(), rec.Body.String())
}

// 守卫顺序回归：必须位于 validateClaude55Request 之后。既有契约要求 Anthropic 账号
// （含 service_account）的 Sonnet 5.5 非法参数优先得到 400 invalid_request_error；
// 若把 404 守卫挪到校验之前，这个用例会变成 404。
func TestForwardCountTokensVertexServiceAccountGuardPreservesSonnet55Validation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil)

	account := &Account{
		ID:       9499,
		Platform: PlatformAnthropic,
		Type:     AccountTypeServiceAccount,
		Credentials: map[string]any{
			"project_id": "vertex-proj",
			"location":   "us-east5",
		},
	}
	parsed, err := ParseGatewayRequest(
		NewRequestBodyRef([]byte(`{"model":"claude-sonnet-5-5","messages":[{"role":"user","content":"hello"}],"temperature":0.7}`)),
		PlatformAnthropic,
	)
	require.NoError(t, err)

	err = (&GatewayService{}).ForwardCountTokens(context.Background(), c, account, parsed)
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	body := rec.Body.Bytes()
	require.Equal(t, "error", gjson.GetBytes(body, "type").String(), string(body))
	require.Equal(t, "invalid_request_error", gjson.GetBytes(body, "error.type").String(), string(body))
	require.Contains(t, gjson.GetBytes(body, "error.message").String(), "temperature", string(body))
}
