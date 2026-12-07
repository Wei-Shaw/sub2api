//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// hoyorouter 的内容过滤拒绝原文（11-24 生产 ops_error_logs）。
const hoyoContentRejectBody = `{"error":{"code":400,"message":"Request was rejected by upstream policy; modify the prompt or context and try again. (ref: req_5edb238c8134)","status":"INVALID_ARGUMENT"}}`

// geminimodel 的拦截原文（11-26 生产 ops_error_logs，号 1131）。
const geminimodelProhibitedBody = `{"error":{"message":"PROHIBITED_CONTENT","type":"invalid_request_error"}}`

func withContentRejectFailover(acc *Account) *Account {
	if acc.Extra == nil {
		acc.Extra = map[string]any{}
	}
	acc.Extra[AccountContentRejectFailoverExtraKey] = true
	return acc
}

func TestClassifyGeminiAccountUpstreamError_ContentReject(t *testing.T) {
	flagged := withContentRejectFailover(geminiNonPoolAPIKeyAccount())
	plain := geminiNonPoolAPIKeyAccount()
	body := []byte(hoyoContentRejectBody)

	require.Equal(t, geminiErrorCapabilityMiss, classifyGeminiAccountUpstreamError(flagged, http.StatusBadRequest, body))
	require.Equal(t, geminiErrorDefault, classifyGeminiAccountUpstreamError(plain, http.StatusBadRequest, body), "only opted-in accounts fail over")
	require.Equal(t, geminiErrorDefault, classifyGeminiAccountUpstreamError(nil, http.StatusBadRequest, body))
	// 打开开关的号，别的 400（请求本身的错）照旧透传
	require.Equal(t, geminiErrorDefault, classifyGeminiAccountUpstreamError(flagged, http.StatusBadRequest,
		[]byte(`{"error":{"code":400,"message":"Invalid value at 'generation_config.temperature'"}}`)))
	// 同样文案但不是 400，不走这条
	require.Equal(t, geminiErrorDefault, classifyGeminiAccountUpstreamError(flagged, http.StatusForbidden, body))
	// 字符串 "true" 不算打开（extra 里要存 JSON 布尔）
	str := geminiNonPoolAPIKeyAccount()
	str.Extra = map[string]any{AccountContentRejectFailoverExtraKey: "true"}
	require.Equal(t, geminiErrorDefault, classifyGeminiAccountUpstreamError(str, http.StatusBadRequest, body))
	// 原有分类不受影响
	require.Equal(t, geminiErrorCapabilityMiss, classifyGeminiAccountUpstreamError(plain, http.StatusNotFound, []byte(`{}`)))
}

func TestClassifyGeminiAccountUpstreamError_ProhibitedContent(t *testing.T) {
	flagged := withContentRejectFailover(geminiNonPoolAPIKeyAccount())
	plain := geminiNonPoolAPIKeyAccount()
	body := []byte(geminimodelProhibitedBody)

	require.Equal(t, geminiErrorCapabilityMiss, classifyGeminiAccountUpstreamError(flagged, http.StatusBadRequest, body))
	require.Equal(t, geminiErrorDefault, classifyGeminiAccountUpstreamError(plain, http.StatusBadRequest, body), "only opted-in accounts fail over")
	require.Equal(t, geminiErrorDefault, classifyGeminiAccountUpstreamError(flagged, http.StatusOK, body))
}

func TestGeminiForwardNative_ProhibitedContentFailsOverOnOptedInAccount(t *testing.T) {
	svc, stub := newGeminiSkippedWriteService(http.StatusBadRequest, geminimodelProhibitedBody)
	c, _ := newGeminiNativeTestContext(t)
	_, err := svc.ForwardNative(context.Background(), c, withContentRejectFailover(geminiPoolModeAPIKeyAccount()), "gemini-3.8-flash", "generateContent", false, []byte(geminiUsageTestRequest))
	fe := requireGeminiImmediateFailover(t, c, err, http.StatusBadRequest, GeminiCapabilityMissReason)
	require.Equal(t, 1, stub.calls, "no same-account retry")
	require.JSONEq(t, geminimodelProhibitedBody, string(fe.ResponseBody))
}

func TestGeminiForwardNative_ContentRejectFailsOverOnOptedInAccount(t *testing.T) {
	for _, tc := range []struct {
		name string
		acc  *Account
	}{
		{"pool mode", withContentRejectFailover(geminiPoolModeAPIKeyAccount())},
		{"non pool", withContentRejectFailover(geminiNonPoolAPIKeyAccount())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, stub := newGeminiSkippedWriteService(http.StatusBadRequest, hoyoContentRejectBody)
			c, _ := newGeminiNativeTestContext(t)
			_, err := svc.ForwardNative(context.Background(), c, tc.acc, "gemini-3.8-flash", "generateContent", false, []byte(geminiUsageTestRequest))
			fe := requireGeminiImmediateFailover(t, c, err, http.StatusBadRequest, GeminiCapabilityMissReason)
			require.Equal(t, 1, stub.calls, "no same-account retry")
			// 所有号都拒时，客户端拿到的是这条原始 400
			require.JSONEq(t, hoyoContentRejectBody, string(fe.ResponseBody))
		})
	}
}

func TestGeminiForwardNative_ContentRejectPassesThroughWithoutOptIn(t *testing.T) {
	svc, _ := newGeminiSkippedWriteService(http.StatusBadRequest, hoyoContentRejectBody)
	c, rec := newGeminiNativeTestContext(t)
	_, err := svc.ForwardNative(context.Background(), c, geminiPoolModeAPIKeyAccount(), "gemini-3.8-flash", "streamGenerateContent", true, []byte(geminiUsageTestRequest))
	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr))
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestClassifyGeminiAccountUpstreamError_DealonContentError(t *testing.T) {
	flagged := withContentRejectFailover(dealonLikePoolAccount())
	plain := dealonLikePoolAccount()
	body := []byte(dealonContentErrorBody)

	for _, status := range []int{451, http.StatusBadRequest, http.StatusForbidden, http.StatusBadGateway} {
		require.Equal(t, geminiErrorCapabilityMiss, classifyGeminiAccountUpstreamError(flagged, status, body), "status %d", status)
		require.Equal(t, geminiErrorDefault, classifyGeminiAccountUpstreamError(plain, status, body), "status %d: only opted-in accounts fail over", status)
	}
	// 不带审核话术的 451 / 502 不受这条影响
	require.Equal(t, geminiErrorDefault, classifyGeminiAccountUpstreamError(flagged, 451, []byte(`{"error":{"message":"Unavailable For Legal Reasons"}}`)))
	require.Equal(t, geminiErrorDefault, classifyGeminiAccountUpstreamError(flagged, http.StatusBadGateway, []byte(`{"error":{"message":"bad gateway"}}`)))
}

// requireDealonBlockFailsOver：打开开关的号遇到审核话术，不回 403，按 capability_miss 换号、不同号重试、
// 不冷却，ResponseBody 保留上游原文（组里都被拦时交给 TeamoRouter 换渠道）。
func requireDealonBlockFailsOver(t *testing.T, c *gin.Context, svc *GeminiMessagesCompatService, stub *geminiCompatHTTPUpstreamStub, err error) {
	t.Helper()
	require.False(t, IsUpstreamContentBlocked(err), "opted-in account must not end the request as a content block")
	fe := requireGeminiImmediateFailover(t, c, err, http.StatusUnavailableForLegalReasons, GeminiCapabilityMissReason)
	require.Equal(t, 1, stub.calls, "no same-account retry")
	require.JSONEq(t, dealonContentErrorBody, string(fe.ResponseBody))
	repo := svc.rateLimitService.accountRepo.(*errorPolicyRepoStub)
	require.Zero(t, repo.tempCalls, "no temp-unschedulable cooldown")
	require.Zero(t, repo.setErrCalls, "account not marked as error")
	require.Empty(t, repo.modelRateLimitCalls, "no model rate limit")
}

func TestGeminiContentBlock_OptedInAccountFailsOver(t *testing.T) {
	t.Run("native", func(t *testing.T) {
		for _, action := range []string{"generateContent", "streamGenerateContent"} {
			svc, stub := newGeminiSkippedWriteService(http.StatusUnavailableForLegalReasons, dealonContentErrorBody)
			c, _ := newGeminiNativeTestContext(t)
			_, err := svc.ForwardNative(context.Background(), c, withContentRejectFailover(dealonLikePoolAccount()), "gemini-3-pro-image", action, action == "streamGenerateContent", []byte(geminiUsageTestRequest))
			requireDealonBlockFailsOver(t, c, svc, stub, err)
		}
	})
	t.Run("chat completions", func(t *testing.T) {
		for _, stream := range []string{"false", "true"} {
			svc, stub := newGeminiSkippedWriteService(http.StatusUnavailableForLegalReasons, dealonContentErrorBody)
			c, _ := newGeminiEmptyTestContext("/v1/chat/completions")
			_, err := svc.ForwardAsChatCompletions(context.Background(), c, withContentRejectFailover(dealonLikePoolAccount()), []byte(fmt.Sprintf(geminiChatTestBody, stream)))
			requireDealonBlockFailsOver(t, c, svc, stub, err)
		}
	})
	t.Run("responses", func(t *testing.T) {
		svc, stub := newGeminiSkippedWriteService(http.StatusUnavailableForLegalReasons, dealonContentErrorBody)
		c, _ := newGeminiEmptyTestContext("/v1/responses")
		_, err := svc.ForwardAsResponses(context.Background(), c, withContentRejectFailover(dealonLikePoolAccount()), []byte(`{"model":"gemini-3.8-flash","input":"draw a cat"}`))
		requireDealonBlockFailsOver(t, c, svc, stub, err)
	})
	t.Run("claude messages", func(t *testing.T) {
		svc, stub := newGeminiSkippedWriteService(http.StatusUnavailableForLegalReasons, dealonContentErrorBody)
		c, _ := newGeminiEmptyTestContext("/v1/messages")
		_, err := svc.Forward(context.Background(), c, withContentRejectFailover(dealonLikePoolAccount()), []byte(`{"model":"gemini-3.8-flash","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`))
		requireDealonBlockFailsOver(t, c, svc, stub, err)
	})
}
