//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type streamFailedTempUnschedRepo struct {
	mockAccountRepoForGemini
	tempCalls        int
	tempReason       string
	modelScopes      []string
	rateLimitedCalls int
	errorCalls       int
}

func (r *streamFailedTempUnschedRepo) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, reason string) error {
	r.tempCalls++
	r.tempReason = reason
	return nil
}

func (r *streamFailedTempUnschedRepo) SetModelRateLimit(_ context.Context, _ int64, scope string, _ time.Time, _ ...string) error {
	r.modelScopes = append(r.modelScopes, scope)
	return nil
}

func (r *streamFailedTempUnschedRepo) SetRateLimited(_ context.Context, _ int64, _ time.Time) error {
	r.rateLimitedCalls++
	return nil
}

func (r *streamFailedTempUnschedRepo) SetError(_ context.Context, _ int64, _ string) error {
	r.errorCalls++
	return nil
}

func streamFailedTempUnschedAccount(platform string, rules ...map[string]any) *Account {
	account := &Account{ID: 8307, Platform: platform, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{}}
	if len(rules) > 0 {
		ruleList := make([]any, 0, len(rules))
		for _, rule := range rules {
			ruleList = append(ruleList, rule)
		}
		account.Credentials["temp_unschedulable_enabled"] = true
		account.Credentials["temp_unschedulable_rules"] = ruleList
	}
	return account
}

func streamFailedTempUnschedRule(status int, keyword, scope string) map[string]any {
	rule := map[string]any{"error_code": status, "keywords": []any{keyword}, "duration_minutes": 10}
	if scope != "" {
		rule["scope"] = scope
	}
	return rule
}

func newStreamFailedTempUnschedService() (*OpenAIGatewayService, *streamFailedTempUnschedRepo) {
	repo := &streamFailedTempUnschedRepo{}
	return &OpenAIGatewayService{rateLimitService: NewRateLimitService(repo, nil, &config.Config{}, nil, nil)}, repo
}

// Issue #8307: a relay reports an upstream 503 inside an HTTP 200 stream.
const streamFailed503Payload = `{"type":"response.failed","response":{"status":"failed","instructions":"never match on instructions",` +
	`"error":{"status_code":503,"type":"upstream_error","message":"Upstream service temporarily unavailable"}}}`

func TestOpenAIStreamFailedTempUnschedRule_UpstreamStatusMatchesRule(t *testing.T) {
	svc, repo := newStreamFailedTempUnschedService()
	account := streamFailedTempUnschedAccount(PlatformOpenAI,
		streamFailedTempUnschedRule(http.StatusServiceUnavailable, "temporarily unavailable", TempUnschedScopeAccount))

	status, handled := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, account, []byte(streamFailed503Payload),
		"Upstream service temporarily unavailable", nil, "gpt-5.4")

	require.Equal(t, http.StatusBadGateway, status, "the mapped failover status is unchanged")
	require.True(t, handled)
	require.Equal(t, 1, repo.tempCalls)
	require.Empty(t, repo.modelScopes)
	var state TempUnschedState
	require.NoError(t, json.Unmarshal([]byte(repo.tempReason), &state))
	require.Equal(t, http.StatusServiceUnavailable, state.StatusCode, "rules see the upstream status, not the mapped 502")
	require.Equal(t, "temporarily unavailable", state.MatchedKeyword)
	require.NotContains(t, state.ErrorMessage, "instructions", "only the error fields are matched and persisted")
}

func TestOpenAIStreamFailedTempUnschedRule_DefaultScopeCoolsModel(t *testing.T) {
	svc, repo := newStreamFailedTempUnschedService()
	account := streamFailedTempUnschedAccount(PlatformOpenAI,
		streamFailedTempUnschedRule(http.StatusServiceUnavailable, "temporarily unavailable", ""))

	_, handled := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, account, []byte(streamFailed503Payload), "", nil, "gpt-5.4")

	require.True(t, handled)
	require.Zero(t, repo.tempCalls)
	require.Equal(t, []string{"gpt-5.4"}, repo.modelScopes)
}

func TestOpenAIStreamFailedTempUnschedRule_NoMatchLeavesAccountAlone(t *testing.T) {
	for name, account := range map[string]*Account{
		"no_rules":         streamFailedTempUnschedAccount(PlatformOpenAI),
		"keyword_mismatch": streamFailedTempUnschedAccount(PlatformOpenAI, streamFailedTempUnschedRule(http.StatusServiceUnavailable, "quota exhausted", TempUnschedScopeAccount)),
		"status_mismatch":  streamFailedTempUnschedAccount(PlatformOpenAI, streamFailedTempUnschedRule(http.StatusBadGateway, "temporarily unavailable", TempUnschedScopeAccount)),
	} {
		t.Run(name, func(t *testing.T) {
			svc, repo := newStreamFailedTempUnschedService()

			status, handled := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, account, []byte(streamFailed503Payload), "", nil, "gpt-5.4")

			require.Equal(t, http.StatusBadGateway, status)
			require.False(t, handled)
			require.Zero(t, repo.tempCalls)
			require.Empty(t, repo.modelScopes)
			require.Zero(t, repo.rateLimitedCalls)
			require.Zero(t, repo.errorCalls)
		})
	}
}

func TestOpenAIStreamFailedTempUnschedRule_NoStatusUsesMappedStatus(t *testing.T) {
	payload := []byte(`{"type":"response.failed","response":{"error":{"type":"server_error","message":"upstream connection reset"}}}`)
	for _, tc := range []struct {
		name    string
		rule    int
		matched bool
	}{
		{"rule_502_matches", http.StatusBadGateway, true},
		{"rule_503_ignored", http.StatusServiceUnavailable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo := newStreamFailedTempUnschedService()
			account := streamFailedTempUnschedAccount(PlatformOpenAI, streamFailedTempUnschedRule(tc.rule, "connection reset", TempUnschedScopeAccount))

			status, handled := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, account, payload, "", nil, "gpt-5.4")

			require.Equal(t, http.StatusBadGateway, status)
			require.Equal(t, tc.matched, handled)
			require.Equal(t, map[bool]int{true: 1}[tc.matched], repo.tempCalls)
		})
	}
}

func TestOpenAIStreamFailedTempUnschedRule_RequestScoped403(t *testing.T) {
	for _, tc := range []struct {
		name, platform, payload string
		status                  int
		rule                    map[string]any
	}{
		{"request_scoped_403", PlatformOpenAI,
			`{"type":"response.failed","response":{"error":{"status_code":403,"type":"permission_error","message":"region not supported"}}}`,
			http.StatusForbidden, streamFailedTempUnschedRule(http.StatusForbidden, "region not supported", TempUnschedScopeAccount)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo := newStreamFailedTempUnschedService()
			status, handled := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, streamFailedTempUnschedAccount(tc.platform),
				[]byte(tc.payload), "", nil, "gpt-5.4")
			require.Equal(t, tc.status, status)
			require.False(t, handled, "no rule configured keeps the no-op default")
			require.Zero(t, repo.tempCalls)

			status, handled = svc.handleOpenAIStreamTerminalAccountSideEffects(nil, streamFailedTempUnschedAccount(tc.platform, tc.rule),
				[]byte(tc.payload), "", nil, "gpt-5.4")
			require.Equal(t, tc.status, status)
			require.True(t, handled)
			require.Equal(t, 1, repo.tempCalls)
		})
	}
}

func TestOpenAIStreamFailedTempUnschedRule_ExistingStatusHandlingUnchanged(t *testing.T) {
	const (
		payload429 = `{"type":"response.failed","response":{"error":{"status_code":429,"type":"rate_limit_error","message":"Rate limit reached"}}}`
		payload401 = `{"type":"response.failed","response":{"error":{"status_code":401,"code":"invalid_api_key","message":"Incorrect API key"}}}`
	)
	t.Run("429_without_rule_rate_limits", func(t *testing.T) {
		svc, repo := newStreamFailedTempUnschedService()
		status, _ := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, streamFailedTempUnschedAccount(PlatformOpenAI), []byte(payload429), "", nil, "gpt-5.4")
		require.Equal(t, http.StatusTooManyRequests, status)
		require.Equal(t, 1, repo.rateLimitedCalls)
		require.Zero(t, repo.tempCalls)
	})
	t.Run("429_matching_rule_applies_once", func(t *testing.T) {
		svc, repo := newStreamFailedTempUnschedService()
		account := streamFailedTempUnschedAccount(PlatformOpenAI, streamFailedTempUnschedRule(http.StatusTooManyRequests, "rate limit", TempUnschedScopeAccount))
		status, handled := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, account, []byte(payload429), "", nil, "gpt-5.4")
		require.Equal(t, http.StatusTooManyRequests, status)
		require.True(t, handled)
		require.Equal(t, 1, repo.tempCalls, "the rule applies exactly once through the existing upstream-error path")
		require.Zero(t, repo.rateLimitedCalls)
	})
	t.Run("401_without_rule_marks_error", func(t *testing.T) {
		svc, repo := newStreamFailedTempUnschedService()
		status, _ := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, streamFailedTempUnschedAccount(PlatformOpenAI), []byte(payload401), "", nil, "gpt-5.4")
		require.Equal(t, http.StatusUnauthorized, status)
		require.Equal(t, 1, repo.errorCalls)
		require.Zero(t, repo.tempCalls)
	})
}

func TestOpenAIStreamFailedTempUnschedRule_StreamReaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	readers := map[string]func(*OpenAIGatewayService, *gin.Context, *http.Response, *Account) error{
		"stream": func(s *OpenAIGatewayService, c *gin.Context, r *http.Response, a *Account) error {
			_, err := s.handleStreamingResponse(c.Request.Context(), r, c, a, time.Now(), "gpt-5.4", "gpt-5.4")
			return err
		},
		"passthrough": func(s *OpenAIGatewayService, c *gin.Context, r *http.Response, a *Account) error {
			_, err := s.handleStreamingResponsePassthrough(c.Request.Context(), r, c, a, time.Now(), "gpt-5.4", "gpt-5.4")
			return err
		},
	}
	for name, run := range readers {
		t.Run(name, func(t *testing.T) {
			svc, repo := newStreamFailedTempUnschedService()
			account := streamFailedTempUnschedAccount(PlatformOpenAI,
				streamFailedTempUnschedRule(http.StatusServiceUnavailable, "temporarily unavailable", TempUnschedScopeAccount))
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader("data: " + streamFailed503Payload + "\n\n"))}

			err := run(svc, c, resp, account)

			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, 1, repo.tempCalls)
		})
	}
}

func TestOpenAIStreamFailedTempUnschedRule_DeterministicClient400DoesNotDisableAccount(t *testing.T) {
	payload := []byte(`{"type":"response.failed","response":{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'."}}}`)
	svc, repo := newStreamFailedTempUnschedService()
	account := streamFailedTempUnschedAccount(PlatformOpenAI,
		streamFailedTempUnschedRule(http.StatusBadRequest, "json_object", TempUnschedScopeAccount),
		streamFailedTempUnschedRule(http.StatusBadGateway, "json_object", TempUnschedScopeAccount))

	status, handled := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, account, payload,
		"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'.", nil, "gpt-5.4")

	require.Equal(t, http.StatusBadGateway, status)
	require.False(t, handled)
	require.Zero(t, repo.tempCalls)
	require.Empty(t, repo.modelScopes)
}
