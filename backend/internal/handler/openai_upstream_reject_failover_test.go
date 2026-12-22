//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// All upstreams, accounts and messages below are synthetic.
const rejectFailoverChannelBody = `{"error":{"type":"channel_error","code":"channel_policy_rejected","param":"","message":"Channel policy rejected this request (request id: synthetic-0001)"}}`

func rejectFailoverRule() map[string]any {
	return map[string]any{
		"status_code":      float64(400),
		"error_type":       "channel_error",
		"error_code":       "channel_policy_rejected",
		"message_contains": "channel policy rejected",
		"description":      "synthetic channel rejection",
	}
}

// rejectFailoverRepo records every account state write the gateway could make.
// Unstubbed AccountRepository methods panic through the embedded nil interface.
type rejectFailoverRepo struct {
	openAIWSFailoverHandlerAccountRepoStub
	mu     sync.Mutex
	writes []string
}

func (r *rejectFailoverRepo) record(kind string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writes = append(r.writes, kind)
	return nil
}

func (r *rejectFailoverRepo) SetRateLimited(context.Context, int64, time.Time) error {
	return r.record("rate_limited")
}

func (r *rejectFailoverRepo) SetModelRateLimit(context.Context, int64, string, time.Time, ...string) error {
	return r.record("model_rate_limit")
}

func (r *rejectFailoverRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	return r.record("temp_unschedulable")
}

func (r *rejectFailoverRepo) SetOverloaded(context.Context, int64, time.Time) error {
	return r.record("overloaded")
}

func (r *rejectFailoverRepo) SetError(context.Context, int64, string) error {
	return r.record("error")
}

func (r *rejectFailoverRepo) SetSchedulable(context.Context, int64, bool) error {
	return r.record("schedulable")
}

func (r *rejectFailoverRepo) UpdateExtra(context.Context, int64, map[string]any) error {
	return r.record("extra")
}

func (r *rejectFailoverRepo) stateWrites() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.writes...)
}

// rejectFailoverStickyCache is an in-memory sticky-session store that records
// binding writes and deletions.
type rejectFailoverStickyCache struct {
	service.GatewayCache
	mu       sync.Mutex
	bindings map[string]int64
	changes  []string
}

func (s *rejectFailoverStickyCache) GetSessionAccountID(_ context.Context, _ int64, key string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.bindings[key]; ok {
		return id, nil
	}
	return 0, service.ErrStickySessionNotFound
}

// isSessionKey separates session bindings ("openai:<hash>") from the response
// ownership records that share the same cache.
func isSessionKey(key string) bool {
	return strings.HasPrefix(key, "openai:") && strings.Count(key, ":") == 1
}

func (s *rejectFailoverStickyCache) SetSessionAccountID(_ context.Context, _ int64, key string, accountID int64, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bindings[key] = accountID
	if isSessionKey(key) {
		s.changes = append(s.changes, "set")
	}
	return nil
}

func (s *rejectFailoverStickyCache) RefreshSessionTTL(context.Context, int64, string, time.Duration) error {
	return nil
}

func (s *rejectFailoverStickyCache) DeleteSessionAccountID(_ context.Context, _ int64, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.bindings, key)
	if isSessionKey(key) {
		s.changes = append(s.changes, "delete")
	}
	return nil
}

func (s *rejectFailoverStickyCache) SetReasoningContent(context.Context, string, string, time.Duration) error {
	return nil
}

func (s *rejectFailoverStickyCache) GetReasoningContent(context.Context, string) (string, error) {
	return "", service.ErrReasoningContentNotFound
}

func (s *rejectFailoverStickyCache) boundAccounts() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]int64, 0, len(s.bindings))
	for key, id := range s.bindings {
		if isSessionKey(key) {
			out = append(out, id)
		}
	}
	return out
}

// rejectFailoverUpstream answers per account: an account listed in reject
// returns that rejection, every other account succeeds in the requested shape.
type rejectFailoverUpstream struct {
	service.HTTPUpstream
	mu     sync.Mutex
	calls  []int64
	reject map[int64]rejectFailoverReply
}

type rejectFailoverReply struct {
	status int
	body   string
}

func (u *rejectFailoverUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func (u *rejectFailoverUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	raw, _ := io.ReadAll(req.Body)
	u.mu.Lock()
	u.calls = append(u.calls, accountID)
	u.mu.Unlock()
	if reply, ok := u.reject[accountID]; ok {
		header := http.Header{"Content-Type": {"application/json"}}
		if reply.status == http.StatusOK {
			header.Set("Content-Type", "text/event-stream")
			header.Set("X-Request-Id", "synthetic-rejected")
		}
		return &http.Response{
			StatusCode: reply.status,
			Header:     header,
			Body:       io.NopCloser(strings.NewReader(reply.body)),
		}, nil
	}
	if strings.HasSuffix(req.URL.Path, "/chat/completions") {
		body := `{"id":"chatcmpl_second_account","object":"chat.completion","model":"gpt-synthetic","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	if gjson.GetBytes(raw, "stream").Bool() {
		sse := strings.Join([]string{
			"event: response.created",
			`data: {"type":"response.created","response":{"id":"resp_second_account","status":"in_progress"}}`,
			"",
			"event: response.output_text.delta",
			`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"ok"}`,
			"",
			"event: response.completed",
			`data: {"type":"response.completed","response":{"id":"resp_second_account","object":"response","model":"gpt-synthetic","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
			"",
			"",
		}, "\n")
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
	}
	body := `{"id":"resp_second_account","object":"response","model":"gpt-synthetic","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (u *rejectFailoverUpstream) seen() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.calls...)
}

func rejectFailoverAccount(id int64, rules ...map[string]any) service.Account {
	credentials := map[string]any{
		"api_key":   "sk-synthetic",
		"base_url":  "https://relay.example.test/v1",
		"pool_mode": true,
	}
	if len(rules) > 0 {
		list := make([]any, 0, len(rules))
		for _, rule := range rules {
			list = append(list, rule)
		}
		credentials[service.UpstreamRejectFailoverRulesCredentialKey] = list
	}
	return service.Account{
		ID: id, Name: "synthetic", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: int(id), Concurrency: 0, Credentials: credentials,
	}
}

type rejectFailoverHarness struct {
	repo     *rejectFailoverRepo
	cache    *rejectFailoverStickyCache
	upstream *rejectFailoverUpstream
	handler  *OpenAIGatewayHandler
}

func newRejectFailoverHarness(t *testing.T, maxSwitches int, accounts []service.Account, reject map[int64]rejectFailoverReply) *rejectFailoverHarness {
	t.Helper()
	repo := &rejectFailoverRepo{}
	repo.accounts = accounts
	cache := &rejectFailoverStickyCache{bindings: map[string]int64{}}
	upstream := &rejectFailoverUpstream{reject: reject}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.MaxAccountSwitches = maxSwitches
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, cache, cfg,
		nil, nil, service.NewBillingService(cfg, nil), service.NewRateLimitService(repo, nil, cfg, nil, nil), billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	return &rejectFailoverHarness{repo: repo, cache: cache, upstream: upstream, handler: h}
}

func (hs *rejectFailoverHarness) serve(t *testing.T, path, payload string, call func(*OpenAIGatewayHandler, *gin.Context)) *httptest.ResponseRecorder {
	t.Helper()
	groupID := int64(7)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(payload))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("session_id", "synthetic-session")
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID: 11, GroupID: &groupID,
		User:  &service.User{ID: 11, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true},
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 11, Concurrency: 0})
	call(hs.handler, c)
	return rec
}

func TestOpenAIUpstreamRejectFailover_SecondAccountServesWithoutStateWrites(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name    string
		path    string
		payload string
		call    func(*OpenAIGatewayHandler, *gin.Context)
		check   func(*testing.T, *httptest.ResponseRecorder)
	}{
		{
			name: "responses_nonstream", path: "/v1/responses",
			payload: `{"model":"gpt-synthetic","input":"synthetic","stream":false}`,
			call:    (*OpenAIGatewayHandler).Responses,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				require.Equal(t, "resp_second_account", gjson.GetBytes(rec.Body.Bytes(), "id").String())
			},
		},
		{
			name: "responses_stream", path: "/v1/responses",
			payload: `{"model":"gpt-synthetic","input":"synthetic","stream":true}`,
			call:    (*OpenAIGatewayHandler).Responses,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				require.Contains(t, rec.Body.String(), "response.output_text.delta")
				require.Contains(t, rec.Body.String(), "resp_second_account")
			},
		},
		{
			name: "chat_completions_nonstream", path: "/v1/chat/completions",
			payload: `{"model":"gpt-synthetic","messages":[{"role":"user","content":"synthetic"}],"stream":false}`,
			call:    (*OpenAIGatewayHandler).ChatCompletions,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				require.Equal(t, "ok", gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.content").String())
			},
		},
		{
			name: "chat_completions_stream", path: "/v1/chat/completions",
			payload: `{"model":"gpt-synthetic","messages":[{"role":"user","content":"synthetic"}],"stream":true}`,
			call:    (*OpenAIGatewayHandler).ChatCompletions,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				require.Contains(t, rec.Body.String(), `"content":"ok"`)
			},
		},
		{
			name: "messages_nonstream", path: "/v1/messages",
			payload: `{"model":"gpt-synthetic","max_tokens":16,"messages":[{"role":"user","content":"synthetic"}],"stream":false}`,
			call:    (*OpenAIGatewayHandler).Messages,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				require.Equal(t, "ok", gjson.GetBytes(rec.Body.Bytes(), "content.0.text").String())
			},
		},
		{
			name: "messages_stream", path: "/v1/messages",
			payload: `{"model":"gpt-synthetic","max_tokens":16,"messages":[{"role":"user","content":"synthetic"}],"stream":true}`,
			call:    (*OpenAIGatewayHandler).Messages,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				require.Contains(t, rec.Body.String(), "content_block_delta")
				require.Contains(t, rec.Body.String(), `"text":"ok"`)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs := newRejectFailoverHarness(t, 10,
				[]service.Account{rejectFailoverAccount(1, rejectFailoverRule()), rejectFailoverAccount(2, rejectFailoverRule())},
				map[int64]rejectFailoverReply{1: {http.StatusBadRequest, rejectFailoverChannelBody}})
			rec := hs.serve(t, tc.path, tc.payload, tc.call)

			require.Equal(t, []int64{1, 2}, hs.upstream.seen())
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.NotContains(t, rec.Body.String(), "Channel policy rejected")
			tc.check(t, rec)
			require.Empty(t, hs.repo.stateWrites(), "a configured rejection must not touch account or model state")
			// The session was first bound to the rejecting account. The account
			// that served this one request does not take the session over.
			require.Equal(t, []int64{1}, hs.cache.boundAccounts())
		})
	}
}

func TestOpenAIUpstreamRejectFailover_ExistingStickyBindingIsKept(t *testing.T) {
	gin.SetMode(gin.TestMode)
	hs := newRejectFailoverHarness(t, 10,
		[]service.Account{rejectFailoverAccount(1, rejectFailoverRule()), rejectFailoverAccount(2, rejectFailoverRule())},
		map[int64]rejectFailoverReply{1: {http.StatusBadRequest, rejectFailoverChannelBody}})
	payload := `{"model":"gpt-synthetic","input":"synthetic","stream":false}`

	first := hs.serve(t, "/v1/responses", payload, (*OpenAIGatewayHandler).Responses)
	require.Equal(t, http.StatusOK, first.Code)
	setsAfterFirst := len(hs.cache.changes)

	// The second request of the same session goes to the bound account first.
	second := hs.serve(t, "/v1/responses", payload, (*OpenAIGatewayHandler).Responses)
	require.Equal(t, http.StatusOK, second.Code)
	require.Equal(t, []int64{1, 2, 1, 2}, hs.upstream.seen())
	require.Equal(t, []int64{1}, hs.cache.boundAccounts())
	for _, change := range hs.cache.changes[setsAfterFirst:] {
		require.NotEqual(t, "delete", change)
	}
	require.Empty(t, hs.repo.stateWrites())
}

func TestOpenAIUpstreamRejectFailover_UnmatchedErrorsKeepTheirBehavior(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// A broad rule on error.type alone still must not route cyber_policy, a
	// Claude Safeguard block or a context-window error, and a rejection phrase echoed in error.param is
	// never matched.
	broad := map[string]any{"status_code": float64(400), "error_type": "invalid_request_error"}
	phrase := map[string]any{"status_code": float64(400), "message_contains": "channel policy rejected"}
	for _, tc := range []struct {
		name string
		body string
		rule map[string]any
		want func(*testing.T, *httptest.ResponseRecorder)
	}{
		{
			name: "plain_parameter_error", rule: phrase,
			body: `{"error":{"type":"invalid_request_error","code":"invalid_value","param":"metadata","message":"Invalid value for metadata"}}`,
			want: func(t *testing.T, rec *httptest.ResponseRecorder) {
				require.Equal(t, "invalid_value", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
				require.Equal(t, "metadata", gjson.GetBytes(rec.Body.Bytes(), "error.param").String())
			},
		},
		{
			name: "phrase_echoed_in_param", rule: phrase,
			body: `{"error":{"type":"invalid_request_error","code":"invalid_value","param":"Channel policy rejected this request","message":"Invalid value"}}`,
			want: func(t *testing.T, rec *httptest.ResponseRecorder) {
				require.Equal(t, "invalid_value", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
			},
		},
		{
			name: "cyber_policy", rule: broad,
			body: `{"error":{"type":"invalid_request_error","code":"cyber_policy","message":"This request was flagged under the cyber policy"}}`,
			want: func(t *testing.T, rec *httptest.ResponseRecorder) {
				require.Equal(t, "cyber_policy", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
			},
		},
		{
			name: "claude_safeguard", rule: broad,
			body: `{"error":{"type":"invalid_request_error","message":"This request triggered cyber-related safeguards"}}`,
			want: func(t *testing.T, rec *httptest.ResponseRecorder) {
				require.Contains(t, rec.Body.String(), "safeguards")
			},
		},
		{
			name: "context_window", rule: broad,
			body: `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"This model's maximum context length is 8 tokens"}}`,
			want: func(t *testing.T, rec *httptest.ResponseRecorder) {
				require.Contains(t, rec.Body.String(), "context")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs := newRejectFailoverHarness(t, 10,
				[]service.Account{rejectFailoverAccount(1, tc.rule), rejectFailoverAccount(2, tc.rule)},
				map[int64]rejectFailoverReply{1: {http.StatusBadRequest, tc.body}})
			rec := hs.serve(t, "/v1/responses", `{"model":"gpt-synthetic","input":"synthetic","stream":false}`, (*OpenAIGatewayHandler).Responses)
			require.Equal(t, []int64{1}, hs.upstream.seen())
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			tc.want(t, rec)
		})
	}

	t.Run("no_rule_configured", func(t *testing.T) {
		hs := newRejectFailoverHarness(t, 10,
			[]service.Account{rejectFailoverAccount(1), rejectFailoverAccount(2)},
			map[int64]rejectFailoverReply{1: {http.StatusBadRequest, rejectFailoverChannelBody}})
		rec := hs.serve(t, "/v1/responses", `{"model":"gpt-synthetic","input":"synthetic","stream":false}`, (*OpenAIGatewayHandler).Responses)
		require.Equal(t, []int64{1}, hs.upstream.seen())
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Equal(t, "channel_policy_rejected", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
	})
}

func TestOpenAIUpstreamRejectFailover_BudgetExhaustedReturnsOne400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name        string
		maxSwitches int
		accounts    int
		wantCalls   []int64
	}{
		{name: "every_account_rejects", maxSwitches: 10, accounts: 2, wantCalls: []int64{1, 2}},
		{name: "switch_budget_used_up", maxSwitches: 1, accounts: 3, wantCalls: []int64{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := make([]service.Account, 0, tc.accounts)
			reject := map[int64]rejectFailoverReply{}
			for id := int64(1); id <= int64(tc.accounts); id++ {
				accounts = append(accounts, rejectFailoverAccount(id, rejectFailoverRule()))
				reject[id] = rejectFailoverReply{http.StatusBadRequest, rejectFailoverChannelBody}
			}
			hs := newRejectFailoverHarness(t, tc.maxSwitches, accounts, reject)

			rec := hs.serve(t, "/v1/responses", `{"model":"gpt-synthetic","input":"synthetic","stream":false}`, (*OpenAIGatewayHandler).Responses)
			require.Equal(t, tc.wantCalls, hs.upstream.seen())
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Equal(t, 1, strings.Count(rec.Body.String(), `"error"`), rec.Body.String())
			require.Equal(t, "channel_policy_rejected", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
			require.Contains(t, gjson.GetBytes(rec.Body.Bytes(), "error.message").String(), "Channel policy rejected")
			require.Empty(t, hs.repo.stateWrites())

			msgRec := hs.serve(t, "/v1/messages",
				`{"model":"gpt-synthetic","max_tokens":16,"messages":[{"role":"user","content":"synthetic"}],"stream":false}`,
				(*OpenAIGatewayHandler).Messages)
			require.Equal(t, http.StatusBadRequest, msgRec.Code)
			require.Equal(t, "invalid_request_error", gjson.GetBytes(msgRec.Body.Bytes(), "error.type").String())
			require.Contains(t, gjson.GetBytes(msgRec.Body.Bytes(), "error.message").String(), "Channel policy rejected")
			require.Empty(t, hs.repo.stateWrites())
		})
	}
}

func TestOpenAIUpstreamRejectFailover_NoReplayAfterSemanticOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	failoverErr := &service.UpstreamFailoverError{
		StatusCode:        http.StatusBadRequest,
		ResponseBody:      []byte(rejectFailoverChannelBody),
		Scope:             service.GatewayFailureScopeRequest,
		Reason:            service.OpenAIUpstreamRejectFailoverReason,
		NextAccountAction: service.NextAccountRetry,
	}
	before := c.Writer.Size()
	require.True(t, openAIForwardMayFailover(c, before, failoverErr))

	c.Writer.Header().Set("Content-Type", "text/event-stream")
	_, _ = c.Writer.WriteString("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n")
	c.Writer.Flush()
	require.False(t, openAIForwardMayFailover(c, before, failoverErr), "semantic output already reached the client")
	require.False(t, failoverErr.ShouldReportAccountScheduleFailure())
}

func TestOpenAIUpstreamRejectFailover_TakesPrecedenceOverTempUnschedulableRules(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tempRule := func(account service.Account) service.Account {
		account.Credentials["temp_unschedulable_enabled"] = true
		account.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
			"error_code": float64(400), "keywords": []any{"channel policy rejected"},
			"duration_minutes": float64(1), "scope": "model",
		}}
		return account
	}
	payload := `{"model":"gpt-synthetic","input":"synthetic","stream":false}`

	// Control: the cooldown rule alone writes a model cooldown, which shows the
	// repository stub observes state writes on this path.
	control := newRejectFailoverHarness(t, 10,
		[]service.Account{tempRule(rejectFailoverAccount(1)), tempRule(rejectFailoverAccount(2))},
		map[int64]rejectFailoverReply{1: {http.StatusBadRequest, rejectFailoverChannelBody}})
	control.serve(t, "/v1/responses", payload, (*OpenAIGatewayHandler).Responses)
	require.Contains(t, control.repo.stateWrites(), "model_rate_limit")

	hs := newRejectFailoverHarness(t, 10,
		[]service.Account{tempRule(rejectFailoverAccount(1, rejectFailoverRule())), tempRule(rejectFailoverAccount(2, rejectFailoverRule()))},
		map[int64]rejectFailoverReply{1: {http.StatusBadRequest, rejectFailoverChannelBody}})
	rec := hs.serve(t, "/v1/responses", payload, (*OpenAIGatewayHandler).Responses)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []int64{1, 2}, hs.upstream.seen())
	require.Empty(t, hs.repo.stateWrites())
}

func TestOpenAIUpstreamRejectFailover_PassthroughAccounts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	passthrough := func(account service.Account) service.Account {
		account.Extra = map[string]any{"openai_passthrough": true}
		return account
	}
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "nonstream", true: "stream"}[stream], func(t *testing.T) {
			hs := newRejectFailoverHarness(t, 10,
				[]service.Account{passthrough(rejectFailoverAccount(1, rejectFailoverRule())), passthrough(rejectFailoverAccount(2, rejectFailoverRule()))},
				map[int64]rejectFailoverReply{1: {http.StatusBadRequest, rejectFailoverChannelBody}})
			payload := `{"model":"gpt-synthetic","input":"synthetic","stream":false}`
			if stream {
				payload = `{"model":"gpt-synthetic","input":"synthetic","stream":true}`
			}
			rec := hs.serve(t, "/v1/responses", payload, (*OpenAIGatewayHandler).Responses)
			require.Equal(t, []int64{1, 2}, hs.upstream.seen())
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "resp_second_account")
			require.NotContains(t, rec.Body.String(), "Channel policy rejected")
			require.Empty(t, hs.repo.stateWrites())
			require.Equal(t, []int64{1}, hs.cache.boundAccounts())
		})
	}
}

func TestOpenAIUpstreamRejectFailover_ResponsesStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		payload  = `{"model":"gpt-synthetic","input":"synthetic","stream":true}`
		metadata = "event: response.created\ndata: " + `{"type":"response.created","response":{"id":"resp_rejected","status":"in_progress"}}` + "\n\n"
		output   = "event: response.output_text.delta\ndata: " + `{"type":"response.output_text.delta","delta":"partial"}` + "\n\n"
		body     = `{"created_at":1700000000,"error":{"type":"permission_error","code":"channel_policy_rejected","message":"Channel policy rejected this request"}}`
		failed   = "event: response.failed\ndata: " + `{"type":"response.failed","response":` + body + `}` + "\n\n"
	)
	for _, mode := range []string{"forward", "passthrough"} {
		t.Run(mode, func(t *testing.T) {
			rule := rejectFailoverRule()
			rule["status_code"] = float64(403)
			rule["error_type"] = "permission_error"
			serve := func(t *testing.T, firstRule map[string]any, replies map[int64]rejectFailoverReply) (*rejectFailoverHarness, *httptest.ResponseRecorder) {
				t.Helper()
				first := rejectFailoverAccount(1)
				if firstRule != nil {
					first = rejectFailoverAccount(1, firstRule)
				}
				accounts := []service.Account{first, rejectFailoverAccount(2, rule), rejectFailoverAccount(3)}
				if mode == "passthrough" {
					for i := range accounts {
						accounts[i].Extra = map[string]any{"openai_passthrough": true}
					}
				}
				hs := newRejectFailoverHarness(t, 1, accounts, replies)
				return hs, hs.serve(t, "/v1/responses", payload, (*OpenAIGatewayHandler).Responses)
			}

			for name, prefix := range map[string]string{"first_event": "", "after_metadata": metadata} {
				t.Run(name, func(t *testing.T) {
					hs, rec := serve(t, rule, map[int64]rejectFailoverReply{1: {http.StatusOK, prefix + failed}})
					require.Equal(t, []int64{1, 2}, hs.upstream.seen())
					require.Equal(t, http.StatusOK, rec.Code)
					require.Contains(t, rec.Body.String(), "resp_second_account")
					require.Contains(t, rec.Body.String(), "response.completed")
					require.Empty(t, rec.Header().Get("X-Request-Id"))
					require.NotContains(t, rec.Body.String(), "resp_rejected")
					require.NotContains(t, rec.Body.String(), "response.failed")
					require.Empty(t, hs.repo.stateWrites())
					require.Equal(t, []int64{1}, hs.cache.boundAccounts())
				})
			}

			for name, stream := range map[string]string{"after_output": output + failed, "unmatched": failed} {
				t.Run(name, func(t *testing.T) {
					replies := map[int64]rejectFailoverReply{1: {http.StatusOK, stream}}
					_, baseline := serve(t, nil, replies)
					configured := rule
					if name == "unmatched" {
						configured = map[string]any{"status_code": float64(403), "error_code": "different"}
					}
					hs, rec := serve(t, configured, replies)
					require.Equal(t, []int64{1}, hs.upstream.seen())
					require.Equal(t, baseline.Code, rec.Code)
					require.Equal(t, baseline.Body.String(), rec.Body.String())
					require.Contains(t, rec.Body.String(), "response.failed")
					if name == "after_output" {
						require.Equal(t, 1, strings.Count(rec.Body.String(), "partial"))
					}
				})
			}

			t.Run("switch_budget_exhausted", func(t *testing.T) {
				exhaust := func(reply rejectFailoverReply) *httptest.ResponseRecorder {
					t.Helper()
					hs, rec := serve(t, rule, map[int64]rejectFailoverReply{1: reply, 2: reply})
					require.Equal(t, []int64{1, 2}, hs.upstream.seen())
					require.Empty(t, hs.repo.stateWrites())
					require.Equal(t, []int64{1}, hs.cache.boundAccounts())
					return rec
				}
				want := exhaust(rejectFailoverReply{http.StatusForbidden, body})
				got := exhaust(rejectFailoverReply{http.StatusOK, metadata + failed})
				// The existing HTTP exhaustion policy maps forbidden to a gateway error.
				require.Equal(t, http.StatusBadGateway, want.Code)
				require.Equal(t, want.Code, got.Code)
				require.Equal(t, want.Header().Get("Content-Type"), got.Header().Get("Content-Type"))
				require.JSONEq(t, want.Body.String(), got.Body.String())
				require.Empty(t, got.Header().Get("X-Request-Id"))
			})
		})
	}
}
