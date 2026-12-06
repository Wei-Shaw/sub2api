//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// dealonhorizon（HK 号 1169）的审核拒绝原文（12-06 生产 ops_error_logs）。
const dealonContentErrorBody = `{"error":{"message":"[CONTENT ERROR] image or prompt unsafe","type":"upstream_error"}}`

// dealonLikePoolAccount 复刻 1169 的配置：池模式，同号重试 3 次，重试码 [429,500,502,503]。
func dealonLikePoolAccount() *Account {
	acc := geminiPoolAccountWithRetryCodes(429, 500, 502, 503)
	acc.Credentials["pool_mode_retry_count"] = float64(3)
	return acc
}

func TestIsGeminiUpstreamContentBlocked(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"451 dealon", 451, dealonContentErrorBody, true},
		// 不带审核话术的 451（地区 / 法律限制、账号被封）不算内容拦截。
		{"451 empty body", 451, ``, false},
		{"451 legal block", 451, `{"error":{"message":"Unavailable For Legal Reasons: not available in your region"}}`, false},
		{"400 content error text", 400, `{"error":{"message":"[CONTENT ERROR] image or prompt unsafe"}}`, true},
		{"500 content error text", 500, `{"error":{"message":"[content error] Image or Prompt Unsafe"}}`, true},
		{"plain text body", 422, `image or prompt unsafe`, true},
		{"200 is never a block", 200, dealonContentErrorBody, false},
		{"502 plain", 502, `{"error":{"message":"bad gateway"}}`, false},
		{"503 plain", 503, `{"error":{"code":503,"message":"The service is temporarily unavailable."}}`, false},
		{"400 plain", 400, `{"error":{"code":400,"message":"Invalid value at 'generation_config.temperature'"}}`, false},
		// 只看错误信封里的 message，不扫回显的请求内容。
		{"marker only in echoed request", 400, `{"error":{"message":"bad request"},"request":{"message":"image or prompt unsafe"}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isGeminiUpstreamContentBlocked(tc.status, []byte(tc.body)))
		})
	}
}

// requireGeminiContentBlocked 校验：一次上游调用、不换号、不冷却、ops 记了 content_blocked、回 403。
func requireGeminiContentBlocked(t *testing.T, c *gin.Context, rec *httptest.ResponseRecorder, svc *GeminiMessagesCompatService, stub *geminiCompatHTTPUpstreamStub, err error) gjson.Result {
	t.Helper()
	require.Error(t, err)
	require.True(t, IsUpstreamContentBlocked(err), "err=%v", err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "content block must not switch accounts")
	require.Equal(t, 1, stub.calls, "content block must not retry on the same account")

	repo := svc.rateLimitService.accountRepo.(*errorPolicyRepoStub)
	require.Zero(t, repo.tempCalls, "no temp-unschedulable cooldown")
	require.Zero(t, repo.setErrCalls, "account not marked as error")
	require.Empty(t, repo.modelRateLimitCalls, "no model rate limit")

	v, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	events := v.([]*OpsUpstreamErrorEvent)
	require.Len(t, events, 1)
	require.Equal(t, "content_blocked", events[0].Kind)
	require.Equal(t, 451, events[0].UpstreamStatusCode)
	require.Equal(t, string(GeminiContentBlockedReason), events[0].Reason)
	require.Equal(t, "[CONTENT ERROR] image or prompt unsafe", events[0].Message)

	require.Equal(t, http.StatusForbidden, rec.Code)
	body := rec.Body.String()
	require.True(t, gjson.Valid(body), body)
	msg := gjson.Get(body, "error.message").String()
	require.Contains(t, msg, "content filter", "TeamoRouter content-safety marker")
	require.Contains(t, msg, "[CONTENT ERROR] image or prompt unsafe", "upstream reason is kept")
	return gjson.Parse(body)
}

func TestGeminiContentBlock_ChatCompletions(t *testing.T) {
	for _, stream := range []string{"false", "true"} {
		t.Run("stream="+stream, func(t *testing.T) {
			svc, stub := newGeminiSkippedWriteService(http.StatusUnavailableForLegalReasons, dealonContentErrorBody)
			c, rec := newGeminiEmptyTestContext("/v1/chat/completions")
			res, err := svc.ForwardAsChatCompletions(context.Background(), c, dealonLikePoolAccount(), []byte(fmt.Sprintf(geminiChatTestBody, stream)))
			require.Nil(t, res)
			body := requireGeminiContentBlocked(t, c, rec, svc, stub, err)
			require.Equal(t, "invalid_request_error", body.Get("error.type").String())
			require.Equal(t, "content_policy_violation", body.Get("error.code").String())
		})
	}
}

func TestGeminiContentBlock_Responses(t *testing.T) {
	svc, stub := newGeminiSkippedWriteService(http.StatusUnavailableForLegalReasons, dealonContentErrorBody)
	c, rec := newGeminiEmptyTestContext("/v1/responses")
	res, err := svc.ForwardAsResponses(context.Background(), c, dealonLikePoolAccount(), []byte(`{"model":"gemini-3.8-flash","input":"draw a cat"}`))
	require.Nil(t, res)
	body := requireGeminiContentBlocked(t, c, rec, svc, stub, err)
	require.Equal(t, "content_policy_violation", body.Get("error.code").String())
}

func TestGeminiContentBlock_GeminiNative(t *testing.T) {
	for _, action := range []string{"generateContent", "streamGenerateContent"} {
		t.Run(action, func(t *testing.T) {
			svc, stub := newGeminiSkippedWriteService(http.StatusUnavailableForLegalReasons, dealonContentErrorBody)
			c, rec := newGeminiNativeTestContext(t)
			res, err := svc.ForwardNative(context.Background(), c, dealonLikePoolAccount(), "gemini-3-pro-image", action, action == "streamGenerateContent", []byte(geminiUsageTestRequest))
			require.Nil(t, res)
			body := requireGeminiContentBlocked(t, c, rec, svc, stub, err)
			require.Equal(t, int64(http.StatusForbidden), body.Get("error.code").Int())
			require.Equal(t, "PERMISSION_DENIED", body.Get("error.status").String())
		})
	}
}

func TestGeminiContentBlock_ClaudeMessages(t *testing.T) {
	svc, stub := newGeminiSkippedWriteService(http.StatusUnavailableForLegalReasons, dealonContentErrorBody)
	c, rec := newGeminiEmptyTestContext("/v1/messages")
	res, err := svc.Forward(context.Background(), c, dealonLikePoolAccount(), []byte(`{"model":"gemini-3.8-flash","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`))
	require.Nil(t, res)
	body := requireGeminiContentBlocked(t, c, rec, svc, stub, err)
	require.Equal(t, "error", body.Get("type").String())
	require.Equal(t, "invalid_request_error", body.Get("error.type").String())
}

// 管理员给号配了 451 的临时不可调度规则，也不应因为内容拦截冷却这个号。
func TestGeminiContentBlock_SkipsTempUnschedulableRule(t *testing.T) {
	for _, acc := range []*Account{dealonLikePoolAccount(), geminiNonPoolAPIKeyAccount()} {
		acc.Credentials["temp_unschedulable_enabled"] = true
		acc.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
			"error_code":       float64(451),
			"keywords":         []any{"unsafe"},
			"duration_minutes": float64(10),
		}}
		svc, stub := newGeminiSkippedWriteService(http.StatusUnavailableForLegalReasons, dealonContentErrorBody)
		c, rec := newGeminiEmptyTestContext("/v1/chat/completions")
		_, err := svc.ForwardAsChatCompletions(context.Background(), c, acc, []byte(fmt.Sprintf(geminiChatTestBody, "false")))
		_ = requireGeminiContentBlocked(t, c, rec, svc, stub, err)
	}
}

// 审核话术出现在会触发同号重试的状态码上（500）时，同样按内容拦截处理，不重试。
func TestGeminiContentBlock_MarkerOnRetryableStatus(t *testing.T) {
	svc, stub := newGeminiSkippedWriteService(http.StatusInternalServerError, dealonContentErrorBody)
	c, rec := newGeminiEmptyTestContext("/v1/chat/completions")
	_, err := svc.ForwardAsChatCompletions(context.Background(), c, geminiNonPoolAPIKeyAccount(), []byte(fmt.Sprintf(geminiChatTestBody, "false")))
	require.True(t, IsUpstreamContentBlocked(err))
	require.Equal(t, 1, stub.calls)
	require.Equal(t, http.StatusForbidden, rec.Code)
}

// 普通 502/503 照旧：池模式回可同号重试的换号错误，非池模式先同号重试一次再换号。
func TestGeminiContentBlock_PlainUpstreamFailuresUnchanged(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprintf("pool %d", status), func(t *testing.T) {
			svc, _ := newGeminiSkippedWriteService(status, `{"error":{"message":"upstream temporarily unavailable"}}`)
			c, rec := newGeminiEmptyTestContext("/v1/chat/completions")
			_, err := svc.ForwardAsChatCompletions(context.Background(), c, dealonLikePoolAccount(), []byte(fmt.Sprintf(geminiChatTestBody, "false")))
			require.False(t, IsUpstreamContentBlocked(err))
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, status, failoverErr.StatusCode)
			require.True(t, failoverErr.RetryableOnSameAccount)
			require.Empty(t, rec.Body.String())
		})
		t.Run(fmt.Sprintf("non-pool %d", status), func(t *testing.T) {
			svc, stub := newGeminiSkippedWriteService(status, `{"error":{"message":"upstream temporarily unavailable"}}`)
			c, _ := newGeminiNativeTestContext(t)
			_, err := svc.ForwardNative(context.Background(), c, geminiNonPoolAPIKeyAccount(), "gemini-3-pro-image", "generateContent", false, []byte(geminiUsageTestRequest))
			require.False(t, IsUpstreamContentBlocked(err))
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, 2, stub.calls, "one attempt plus one in-account retry")
		})
	}
}

func TestIsUpstreamContentBlocked_Wrapped(t *testing.T) {
	err := fmt.Errorf("forward: %w", &UpstreamContentBlockedError{UpstreamStatusCode: 451, Message: "x"})
	require.True(t, IsUpstreamContentBlocked(err))
	require.False(t, IsUpstreamContentBlocked(errors.New("upstream error: 451")))
	require.False(t, IsUpstreamContentBlocked(nil))
	require.True(t, strings.Contains(err.Error(), "content blocked"))
}

// 不带审核话术的 451 照旧走原有错误处理：错误策略（临时不可调度规则）会生效，回包不是内容拦截。
func TestGeminiContentBlock_Bare451NotIntercepted(t *testing.T) {
	acc := geminiNonPoolAPIKeyAccount()
	acc.Credentials["temp_unschedulable_enabled"] = true
	acc.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
		"error_code":       float64(451),
		"keywords":         []any{"region"},
		"duration_minutes": float64(10),
	}}
	svc, _ := newGeminiSkippedWriteService(http.StatusUnavailableForLegalReasons, `{"error":{"message":"not available in your region"}}`)
	c, rec := newGeminiEmptyTestContext("/v1/chat/completions")
	_, err := svc.ForwardAsChatCompletions(context.Background(), c, acc, []byte(fmt.Sprintf(geminiChatTestBody, "false")))
	require.Error(t, err)
	require.False(t, IsUpstreamContentBlocked(err))
	require.NotEqual(t, "content_policy_violation", gjson.Get(rec.Body.String(), "error.code").String())
	repo := svc.rateLimitService.accountRepo.(*errorPolicyRepoStub)
	require.NotEmpty(t, repo.modelRateLimitCalls, "the account's own 451 rule still cools it down")
}
