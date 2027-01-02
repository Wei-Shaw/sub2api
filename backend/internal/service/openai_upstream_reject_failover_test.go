//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Synthetic upstream error used throughout.
const rejectFailoverTestBody = `{"error":{"type":"channel_error","code":"channel_policy_rejected","param":"","message":"Channel policy rejected this request (request id: synthetic-0001)"}}`

func rejectFailoverTestAccount(rules ...any) *Account {
	credentials := map[string]any{"api_key": "sk-synthetic"}
	if rules != nil {
		credentials[UpstreamRejectFailoverRulesCredentialKey] = rules
	}
	return &Account{ID: 1, Name: "synthetic", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: credentials}
}

func TestGetUpstreamRejectFailoverRules(t *testing.T) {
	account := rejectFailoverTestAccount(
		map[string]any{"status_code": float64(400), "error_code": " channel_policy_rejected ", "description": "kept"},
		map[string]any{"status_code": "403", "error_type": "channel_error"},
		map[string]any{"status_code": float64(400)},                          // no structured field
		map[string]any{"status_code": float64(200), "error_code": "x"},       // not an error status
		map[string]any{"status_code": float64(600), "message_contains": "x"}, // out of range
		map[string]any{"error_code": "missing_status"},                       // no status
		"not-an-object",
	)
	require.Equal(t, []UpstreamRejectFailoverRule{
		{StatusCode: 400, ErrorCode: "channel_policy_rejected", Description: "kept"},
		{StatusCode: 403, ErrorType: "channel_error"},
	}, account.GetUpstreamRejectFailoverRules())

	rule := map[string]any{"status_code": float64(400), "error_code": "x"}
	for name, a := range map[string]*Account{
		"oauth":       {Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{UpstreamRejectFailoverRulesCredentialKey: []any{rule}}},
		"grok":        {Platform: PlatformGrok, Type: AccountTypeAPIKey, Credentials: map[string]any{UpstreamRejectFailoverRulesCredentialKey: []any{rule}}},
		"anthropic":   {Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{UpstreamRejectFailoverRulesCredentialKey: []any{rule}}},
		"wrong_shape": {Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{UpstreamRejectFailoverRulesCredentialKey: rule}},
		"none":        {Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
	} {
		require.Empty(t, a.GetUpstreamRejectFailoverRules(), name)
	}
}

func TestMatchUpstreamRejectFailoverRule(t *testing.T) {
	full := UpstreamRejectFailoverRule{StatusCode: 400, ErrorCode: "channel_policy_rejected", ErrorType: "channel_error", MessageContains: "CHANNEL POLICY REJECTED"}
	for _, tc := range []struct {
		name   string
		rule   UpstreamRejectFailoverRule
		status int
		body   string
		want   bool
	}{
		{"all_fields_case_insensitive", full, 400, rejectFailoverTestBody, true},
		{"status_mismatch", full, 403, rejectFailoverTestBody, false},
		{"code_mismatch", full, 400, `{"error":{"type":"channel_error","code":"other","message":"Channel policy rejected"}}`, false},
		{"type_mismatch", full, 400, `{"error":{"type":"invalid_request_error","code":"channel_policy_rejected","message":"Channel policy rejected"}}`, false},
		{"numeric_code", UpstreamRejectFailoverRule{StatusCode: 400, ErrorCode: "1301"}, 400, `{"error":{"code":1301,"message":"blocked"}}`, true},
		{"non_ascii_message", UpstreamRejectFailoverRule{StatusCode: 400, MessageContains: "渠道策略拒绝"}, 400, `{"error":{"message":"渠道策略拒绝了本次请求"}}`, true},
		{"phrase_only_in_param", UpstreamRejectFailoverRule{StatusCode: 400, MessageContains: "channel policy rejected"}, 400, `{"error":{"type":"invalid_request_error","param":"Channel policy rejected","message":"Invalid value"}}`, false},
		{"phrase_only_in_other_field", UpstreamRejectFailoverRule{StatusCode: 400, MessageContains: "channel policy rejected"}, 400, `{"error":{"message":"Invalid value"},"detail":"Channel policy rejected"}`, false},
		{"plain_text_body", UpstreamRejectFailoverRule{StatusCode: 400, MessageContains: "channel policy rejected"}, 400, `Channel policy rejected this request`, false},
		{"truncated_json", UpstreamRejectFailoverRule{StatusCode: 400, MessageContains: "channel policy rejected"}, 400, `{"error":{"message":"Channel policy rejected`, false},
		{"message_not_string", UpstreamRejectFailoverRule{StatusCode: 400, MessageContains: "channel"}, 400, `{"error":{"message":{"text":"channel"}}}`, false},
		{"error_not_object", UpstreamRejectFailoverRule{StatusCode: 400, MessageContains: "channel"}, 400, `{"error":"channel policy rejected"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := matchUpstreamRejectFailoverRule([]UpstreamRejectFailoverRule{tc.rule}, tc.status, []byte(tc.body))
			require.Equal(t, tc.want, ok)
		})
	}
}

type rejectFailoverServiceRepo struct {
	AccountRepository
}

func rejectFailoverResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"synthetic"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestOpenAIUpstreamRejectFailoverSignal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	broad := map[string]any{"status_code": float64(400), "error_type": "invalid_request_error"}
	rule := map[string]any{"status_code": float64(400), "error_code": "channel_policy_rejected"}
	svc := &OpenAIGatewayService{accountRepo: rejectFailoverServiceRepo{}}

	newContext := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		return c
	}

	t.Run("match_is_request_scoped", func(t *testing.T) {
		c := newContext()
		err := svc.openAIUpstreamRejectFailover(c, rejectFailoverTestAccount(rule), rejectFailoverResponse(400, rejectFailoverTestBody), []byte(rejectFailoverTestBody), "")
		require.NotNil(t, err)
		require.True(t, err.IsOpenAIUpstreamRejectFailover())
		require.Equal(t, http.StatusBadRequest, err.StatusCode)
		require.Equal(t, GatewayFailureScopeRequest, err.Scope)
		require.True(t, err.ShouldRetryNextAccount())
		require.False(t, err.RetryableOnSameAccount)
		require.False(t, err.RequestScopedTransient)
		require.False(t, err.ShouldReportAccountScheduleFailure())
		require.False(t, c.Writer.Written())
		status, _, eligible := classifyOpenAIAPIKeyHealthFailure(err)
		require.Equal(t, http.StatusBadRequest, status)
		require.False(t, eligible, "the health breaker must not count a request-scoped rejection")
	})

	for name, body := range map[string]string{
		"cyber_policy":   `{"error":{"type":"invalid_request_error","code":"cyber_policy","message":"flagged under the cyber policy"}}`,
		"context_window": `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"maximum context length exceeded"}}`,
	} {
		t.Run(name+"_never_qualifies", func(t *testing.T) {
			require.Nil(t, svc.openAIUpstreamRejectFailover(newContext(), rejectFailoverTestAccount(broad), rejectFailoverResponse(400, body), []byte(body), ""))
		})
	}

	t.Run("claude_safeguard_never_qualifies", func(t *testing.T) {
		account := rejectFailoverTestAccount(broad)
		marked := `{"error":{"type":"invalid_request_error","message":"This request triggered cyber-related safeguards"}}`
		require.Nil(t, svc.openAIUpstreamRejectFailover(newContext(), account, rejectFailoverResponse(400, marked), []byte(marked), ""))
		// A generic policy code is a safeguard only for Claude models.
		generic := `{"error":{"type":"invalid_request_error","code":"content_policy_violation","message":"Rejected"}}`
		require.Nil(t, svc.openAIUpstreamRejectFailover(newContext(), account, rejectFailoverResponse(400, generic), []byte(generic), "", "claude-synthetic"))
		require.NotNil(t, svc.openAIUpstreamRejectFailover(newContext(), account, rejectFailoverResponse(400, generic), []byte(generic), "", "gpt-synthetic"))
	})

	t.Run("committed_response_is_left_to_the_error_path", func(t *testing.T) {
		c := newContext()
		MarkResponseCommitted(c)
		require.Nil(t, svc.openAIUpstreamRejectFailover(c, rejectFailoverTestAccount(rule), rejectFailoverResponse(400, rejectFailoverTestBody), []byte(rejectFailoverTestBody), ""))
	})

	t.Run("bare_service_without_selector", func(t *testing.T) {
		bare := &OpenAIGatewayService{}
		require.Nil(t, bare.openAIUpstreamRejectFailover(newContext(), rejectFailoverTestAccount(rule), rejectFailoverResponse(400, rejectFailoverTestBody), []byte(rejectFailoverTestBody), ""))
	})

	t.Run("no_rules", func(t *testing.T) {
		require.Nil(t, svc.openAIUpstreamRejectFailover(newContext(), rejectFailoverTestAccount(), rejectFailoverResponse(400, rejectFailoverTestBody), []byte(rejectFailoverTestBody), ""))
	})
}

type rejectFailoverStickyCacheStub struct {
	GatewayCache
	sets    int
	deletes int
}

func (s *rejectFailoverStickyCacheStub) SetSessionAccountID(context.Context, int64, string, int64, time.Duration) error {
	s.sets++
	return nil
}

func (s *rejectFailoverStickyCacheStub) DeleteSessionAccountID(context.Context, int64, string) error {
	s.deletes++
	return nil
}

func TestOpenAIStickyBindingFrozen(t *testing.T) {
	cache := &rejectFailoverStickyCacheStub{}
	svc := &OpenAIGatewayService{cache: cache}
	groupID := int64(7)

	frozen := WithOpenAIStickyBindingFrozen(context.Background())
	require.NoError(t, svc.BindStickySession(frozen, &groupID, "synthetic-session", 2))
	require.NoError(t, svc.deleteStickySessionAccountID(frozen, &groupID, "synthetic-session"))
	require.Zero(t, cache.sets)
	require.Zero(t, cache.deletes)

	require.NoError(t, svc.BindStickySession(context.Background(), &groupID, "synthetic-session", 2))
	require.NoError(t, svc.deleteStickySessionAccountID(context.Background(), &groupID, "synthetic-session"))
	require.Equal(t, 1, cache.sets)
	require.Equal(t, 1, cache.deletes)
}

func TestOpenAIStreamRejectFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{accountRepo: rejectFailoverServiceRepo{}}
	account := rejectFailoverTestAccount(
		map[string]any{"status_code": 429, "error_code": "123", "error_type": "channel_error", "message_contains": "blocked"},
		map[string]any{"status_code": 502, "error_type": "invalid_request_error"},
	)
	const nested = `{"error":{"status":429,"code":123,"type":"channel_error","message":"Blocked by channel"}}`
	const failed = `{"type":"response.failed","response":` + nested + `,"metadata":"ignored"}`
	for _, tc := range []struct {
		name, event, payload string
	}{
		{"match", "response.failed", failed},
		{"bare_error", "error", nested},
		{"top_level_only", "response.failed", nested},
		{"truncated", "response.failed", strings.TrimSuffix(failed, "}")},
		{"status_mismatch", "response.failed", strings.Replace(failed, "429", "403", 1)},
		{"code_mismatch", "response.failed", strings.Replace(failed, "123", "456", 1)},
		{"type_mismatch", "response.failed", strings.Replace(failed, "channel_error", "other", 1)},
		{"param_only", "response.failed", strings.Replace(failed, "message", "param", 1)},
		{"cyber_policy", "response.failed", `{"response":{"error":{"type":"invalid_request_error","code":"cyber_policy"}}}`},
		{"context_window", "response.failed", `{"response":{"error":{"type":"invalid_request_error","code":"context_length_exceeded"}}}`},
		{"claude_safeguard", "response.failed", `{"response":{"error":{"type":"invalid_request_error","message":"This request triggered cyber-related safeguards"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Header("X-Synthetic", "preserved")
			before := openAIStreamRejectHeaders(c, account)
			c.Header("Content-Type", "text/event-stream")
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"X-Request-Id": {"synthetic"}}}
			payload := []byte(tc.payload)
			err := svc.openAIStreamRejectFailover(c, account, resp, before, tc.event, payload, extractOpenAISSEErrorMessage(payload))
			require.False(t, c.Writer.Written())
			require.Equal(t, "preserved", c.Writer.Header().Get("X-Synthetic"))
			if tc.name != "match" {
				require.Nil(t, err)
				require.Equal(t, "text/event-stream", c.Writer.Header().Get("Content-Type"))
				return
			}
			require.NotNil(t, err)
			require.True(t, err.IsOpenAIUpstreamRejectFailover())
			require.Equal(t, http.StatusTooManyRequests, err.StatusCode)
			require.JSONEq(t, nested, string(err.ResponseBody))
			require.Equal(t, GatewayFailureScopeRequest, err.Scope)
			require.Equal(t, NextAccountRetry, err.NextAccountAction)
			require.False(t, err.ShouldReportAccountScheduleFailure())
			_, _, eligible := classifyOpenAIAPIKeyHealthFailure(err)
			require.False(t, eligible)
			require.Empty(t, c.Writer.Header().Get("Content-Type"))
		})
	}
}
