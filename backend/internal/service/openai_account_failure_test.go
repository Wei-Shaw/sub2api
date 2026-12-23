//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type accountFailureRepo struct {
	stubOpenAIAccountRepo
	modelCooldowns, tempUnschedules, disables int
}

func (r *accountFailureRepo) SetModelRateLimit(context.Context, int64, string, time.Time, ...string) error {
	r.modelCooldowns++
	return nil
}

func (r *accountFailureRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	r.tempUnschedules++
	return nil
}

func (r *accountFailureRepo) SetError(context.Context, int64, string) error {
	r.disables++
	return nil
}

func (r *accountFailureRepo) UpdateExtra(context.Context, int64, map[string]any) error { return nil }

func (r *accountFailureRepo) state() string {
	switch {
	case r.disables > 0:
		return "disabled"
	case r.tempUnschedules > 0:
		return "paused"
	case r.modelCooldowns > 0:
		return "model_cooldown"
	default:
		return ""
	}
}

type accountFailure403Counter struct{ count int64 }

func (c *accountFailure403Counter) IncrementOpenAI403Count(context.Context, int64, int) (int64, error) {
	c.count++
	return c.count, nil
}

func (c *accountFailure403Counter) ResetOpenAI403Count(context.Context, int64) error { return nil }

type accountFailureDialer struct {
	status int
	body   string
}

func (d *accountFailureDialer) Dial(context.Context, string, http.Header, string) (openAIWSClientConn, int, http.Header, error) {
	return nil, d.status, http.Header{}, &openAIWSHandshakeError{Body: []byte(d.body), Err: errors.New("bad handshake")}
}

type accountFailureCase struct {
	name   string
	status int
	body   string
	// state is the expected account state; failover is the expected switch.
	state    string
	failover bool
	// eventIgnored marks a code that providers also use to refuse the content of
	// one request, so it says nothing about the account once a request was sent.
	eventIgnored bool
}

var accountFailureCases = []accountFailureCase{
	{name: "plan gated model", status: 400, state: "model_cooldown", failover: true,
		body: `{"error":{"code":"model_not_found","type":"invalid_request_error","message":"The 'gpt-5.4' model is not supported when using Codex with a ChatGPT account."}}`},
	{name: "token revoked", status: 401, state: "disabled", failover: true,
		body: `{"error":{"code":"token_revoked","message":"Encountered invalidated oauth token for user, failing request"}}`},
	{name: "token expired", status: 401, state: "paused", failover: true,
		body: `{"error":{"code":"token_expired","type":"invalid_request_error","message":"Your authentication token has expired. Please try refreshing it."}}`},
	{name: "auth service unavailable", status: 401, state: "", failover: true,
		body: `{"error":{"message":"authentication failed (status=503): {\"error\":\"Too many concurrent requests\"}"}}`},
	{name: "workspace deactivated", status: 402, state: "disabled", failover: true,
		body: `{"error":{"code":"deactivated_workspace","message":"Workspace is deactivated"}}`},
	{name: "forbidden", status: 403, state: "paused", failover: true, eventIgnored: true,
		body: `{"error":{"code":"forbidden","message":"You do not have access to this resource"}}`},
	{name: "insufficient scope", status: 403, state: "paused", failover: true,
		body: `{"error":{"code":"insufficient_scope","message":"The credential lacks the required scope"}}`},
	{name: "permission denied", status: 403, state: "paused", failover: true,
		body: `{"error":{"code":"permission_denied","message":"The account cannot use this endpoint"}}`},
	{name: "organization disabled", status: 400, state: "disabled", failover: true,
		body: `{"error":{"type":"invalid_request_error","message":"Your organization has been disabled."}}`},
	{name: "identity verification required", status: 400, state: "disabled", failover: true,
		body: `{"error":{"type":"invalid_request_error","message":"Identity verification is required to continue."}}`},
	{name: "content rejection", status: 403,
		body: `{"error":{"code":"content_policy_violation","message":"This request was blocked by our safety systems."}}`},
	{name: "cyber policy", status: 403,
		body: `{"error":{"code":"cyber_policy","message":"Flagged for possible cybersecurity risk."}}`},
	{name: "safety review", status: 403,
		body: `{"error":{"code":"forbidden","message":"blocked","misalignment":{"detailed_explanation":"synthetic"}}}`},
	{name: "invalid parameter", status: 400,
		body: `{"error":{"type":"invalid_request_error","code":"invalid_value","message":"Invalid value: 'foo'."}}`},
	{name: "echoed plan phrase in parameter", status: 400,
		body: `{"error":{"type":"invalid_request_error","code":"invalid_value","message":"Invalid value.","param":"organization has been disabled"}}`},
	{name: "audio unsupported", status: 400,
		body: `{"error":{"type":"invalid_request_error","message":"Audio input is not supported by this model."}}`},
}

func newAccountFailureService(mode string) (*OpenAIGatewayService, *accountFailureRepo, *Account) {
	cfg := newOpenAIWSV2TestConfig()
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.IngressModeDefault = mode
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 2
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 2
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 2
	account := &Account{
		ID: 1, Name: "synthetic", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{
			"access_token": "synthetic-at", "refresh_token": "synthetic-rt", "chatgpt_account_id": "synthetic",
			"expires_at": time.Now().Add(48 * time.Hour).Format(time.RFC3339),
		},
		Extra: map[string]any{
			"openai_passthrough":                           true,
			"openai_oauth_responses_websockets_v2_enabled": true,
			"openai_oauth_responses_websockets_v2_mode":    mode,
		},
	}
	repo := &accountFailureRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{*account}}}
	svc := &OpenAIGatewayService{
		accountRepo: repo, httpUpstream: &httpUpstreamRecorder{}, cache: &stubGatewayCache{}, cfg: cfg,
		rateLimitService: &RateLimitService{accountRepo: repo, cfg: cfg, openAI403CounterCache: &accountFailure403Counter{}},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
	}
	return svc, repo, account
}

const accountFailureRequest = `{"type":"response.create","model":"gpt-5.4","stream":true,"instructions":"x","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`

// runAccountFailureWS sends turns client messages, one after each terminal
// event, and returns everything the client received plus the proxy error.
func runAccountFailureWS(t *testing.T, svc *OpenAIGatewayService, account *Account, turns int) ([]string, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	errCh := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			errCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = r.Clone(r.Context())
		c.Request.Header.Set("User-Agent", "codex_cli_rs/0.0.0")
		c.Request.Header.Set("session_id", "synthetic-session")
		_, first, err := conn.Read(r.Context())
		if err != nil {
			errCh <- err
			return
		}
		errCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), c, conn, account, "synthetic-at", first, nil)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	defer func() { _ = client.CloseNow() }()
	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(accountFailureRequest)))
	var received []string
	for sent := 1; ; {
		_, message, readErr := client.Read(ctx)
		if readErr != nil {
			break
		}
		received = append(received, string(message))
		switch gjson.GetBytes(message, "type").String() {
		case "response.completed", "response.failed":
			if sent == turns {
				_ = client.Close(coderws.StatusNormalClosure, "done")
				continue
			}
			sent++
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(accountFailureRequest)))
		}
	}
	select {
	case err := <-errCh:
		return received, err
	case <-ctx.Done():
		t.Fatal("websocket proxy did not finish")
		return nil, nil
	}
}

func accountFailureEvent(tc accountFailureCase, eventType string) []byte {
	var body map[string]any
	_ = json.Unmarshal([]byte(tc.body), &body)
	event := map[string]any{"type": eventType, "status": tc.status, "error": body["error"]}
	if eventType == "response.failed" {
		event = map[string]any{"type": eventType, "status": tc.status, "response": map[string]any{
			"id": "resp_failed", "status": "failed", "error": body["error"],
			"instructions": "echo: organization has been disabled; model is not supported when using codex",
		}}
	}
	raw, _ := json.Marshal(event)
	return raw
}

var accountFailureLifecycle = [][]byte{
	[]byte(`{"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[]}}`),
	[]byte(`{"type":"response.in_progress","response":{"id":"resp_1","status":"in_progress","output":[]}}`),
	[]byte(`{"type":"response.output_item.added","item":{"id":"rs_1","type":"reasoning","summary":[]}}`),
}

const accountFailureCompleted = `{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}`

func accountFailureConnDialer(events ...[]byte) *openAIWSCaptureDialer {
	return &openAIWSCaptureDialer{conn: &openAIWSCaptureConn{events: events}}
}

func TestOpenAIAccountFailure_HTTPPassthrough(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range accountFailureCases {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo, account := newAccountFailureService(OpenAIWSIngressModeCtxPool)
			svc.httpUpstream = &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: tc.status, Header: http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(tc.body)),
			}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.0.0")
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
			_, err := svc.Forward(context.Background(), c, account, []byte(accountFailureRequest))
			require.Error(t, err)
			var failoverErr *UpstreamFailoverError
			require.Equal(t, tc.failover, errors.As(err, &failoverErr))
			require.Equal(t, tc.state, repo.state())
			if tc.failover {
				require.True(t, failoverErr.ShouldRetryNextAccount())
				require.False(t, failoverErr.RetryableOnSameAccount)
				require.Empty(t, rec.Body.String(), "nothing may reach the client before failover")
			} else {
				require.NotEmpty(t, rec.Body.String())
			}
		})
	}
}

// Plain forwarding and the HTTP bridge must recognize the same account failures
// as passthrough.
func TestOpenAIAccountFailure_HTTPForwardAndBridge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range accountFailureCases {
		for _, bridge := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "/forward", true: "/bridge"}[bridge], func(t *testing.T) {
				mode := OpenAIWSIngressModeCtxPool
				if bridge {
					mode = OpenAIWSIngressModeHTTPBridge
				}
				svc, repo, account := newAccountFailureService(mode)
				account.Extra["openai_passthrough"] = false
				svc.httpUpstream = &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: tc.status, Header: http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(strings.NewReader(tc.body)),
				}}
				var err error
				if bridge {
					_, err = runAccountFailureWS(t, svc, account, 1)
				} else {
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
					_, err = svc.Forward(context.Background(), c, account, []byte(accountFailureRequest))
				}
				require.Error(t, err)
				var failoverErr *UpstreamFailoverError
				require.Equal(t, tc.failover, errors.As(err, &failoverErr))
				require.Equal(t, tc.state, repo.state())
			})
		}
	}
}

func TestOpenAIAccountFailure_WebSocketEvent(t *testing.T) {
	for _, transport := range []struct {
		name, mode string
		lifecycle  [][]byte
	}{
		{"ctx_pool", OpenAIWSIngressModeCtxPool, nil},
		{"ctx_pool after lifecycle events", OpenAIWSIngressModeCtxPool, accountFailureLifecycle},
		{"passthrough", OpenAIWSIngressModePassthrough, nil},
	} {
		for _, eventType := range []string{"error", "response.failed"} {
			for _, tc := range accountFailureCases {
				t.Run(transport.name+"/"+eventType+"/"+tc.name, func(t *testing.T) {
					svc, repo, account := newAccountFailureService(transport.mode)
					dialer := accountFailureConnDialer(append(append([][]byte(nil), transport.lifecycle...), accountFailureEvent(tc, eventType))...)
					svc.getOpenAIWSConnPool().setClientDialerForTest(dialer)
					svc.openaiWSPassthroughDialer = dialer
					received, err := runAccountFailureWS(t, svc, account, 1)
					var failoverErr *UpstreamFailoverError
					isFailover := errors.As(err, &failoverErr)
					if !tc.failover || tc.eventIgnored {
						require.False(t, isFailover)
						require.Empty(t, repo.state())
						require.Len(t, received, len(transport.lifecycle)+1, "the rejection must reach the client after the events before it")
						require.Equal(t, eventType, gjson.Get(received[len(received)-1], "type").String())
						return
					}
					require.True(t, isFailover, "err=%v", err)
					require.True(t, failoverErr.ShouldRetryNextAccount())
					require.Empty(t, received, "nothing may reach the client before failover")
					require.Equal(t, tc.state, repo.state())
				})
			}
		}
	}
}

func TestOpenAIAccountFailure_WebSocketHandshake(t *testing.T) {
	for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModePassthrough} {
		for _, tc := range accountFailureCases {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				svc, repo, account := newAccountFailureService(mode)
				dialer := &accountFailureDialer{status: tc.status, body: tc.body}
				svc.getOpenAIWSConnPool().setClientDialerForTest(dialer)
				svc.openaiWSPassthroughDialer = dialer
				received, err := runAccountFailureWS(t, svc, account, 1)
				require.Error(t, err)
				require.Empty(t, received)
				var failoverErr *UpstreamFailoverError
				require.Equal(t, tc.failover, errors.As(err, &failoverErr), "err=%v", err)
				require.Equal(t, tc.state, repo.state())
			})
		}
	}
}

func TestOpenAIAccountFailure_WebSocketAfterOutputKeepsStreamAndStateOnce(t *testing.T) {
	svc, repo, account := newAccountFailureService(OpenAIWSIngressModeCtxPool)
	revoked := accountFailureCases[1]
	svc.getOpenAIWSConnPool().setClientDialerForTest(accountFailureConnDialer(
		[]byte(`{"type":"response.output_text.delta","delta":"partial"}`),
		accountFailureEvent(revoked, "error"),
		accountFailureEvent(revoked, "response.failed"),
	))
	received, err := runAccountFailureWS(t, svc, account, 1)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "output already started, the request must not be replayed")
	require.Len(t, received, 3)
	require.Equal(t, 1, repo.disables)
}

func TestOpenAIAccountFailure_WebSocketLaterTurnClosesForReconnect(t *testing.T) {
	svc, repo, account := newAccountFailureService(OpenAIWSIngressModeCtxPool)
	svc.getOpenAIWSConnPool().setClientDialerForTest(accountFailureConnDialer(
		[]byte(`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}`),
		accountFailureEvent(accountFailureCases[0], "error"),
	))
	received, err := runAccountFailureWS(t, svc, account, 2)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	payload, currentTurn := OpenAIWSCurrentTurnRetryPayload(err)
	require.True(t, currentTurn)
	require.Empty(t, payload)
	require.Len(t, received, 1)
	require.Equal(t, "model_cooldown", repo.state())
}

func TestOpenAIAccountFailure_WebSocketFailoverDropsAccountRoutingState(t *testing.T) {
	svc, _, account := newAccountFailureService(OpenAIWSIngressModeCtxPool)
	dialer := accountFailureConnDialer(accountFailureEvent(accountFailureCases[0], "error"))
	dialer.handshake = http.Header{}
	dialer.handshake.Set(openAIWSTurnStateHeader, "state-of-failed-account")
	svc.getOpenAIWSConnPool().setClientDialerForTest(dialer)
	store := &accountFailureStateStore{OpenAIWSStateStore: svc.getOpenAIWSStateStore()}
	svc.openaiWSStateStore = store
	_, err := runAccountFailureWS(t, svc, account, 1)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.NotEmpty(t, store.bound)
	_, found := store.GetSessionTurnState(0, store.bound)
	require.False(t, found, "the next account must not inherit the routing state")
}

type accountFailureStateStore struct {
	OpenAIWSStateStore
	bound string
}

func (s *accountFailureStateStore) BindSessionTurnState(groupID int64, sessionHash, turnState string, ttl time.Duration) {
	s.bound = sessionHash
	s.OpenAIWSStateStore.BindSessionTurnState(groupID, sessionHash, turnState, ttl)
}

type accountFailureRefreshRepo struct {
	refreshAPIAccountRepo
	disabled []string
}

func (r *accountFailureRefreshRepo) SetError(_ context.Context, _ int64, reason string) error {
	r.disabled = append(r.disabled, reason)
	return nil
}

func TestOpenAIRejectedAccessToken_DisablesOnlyWhenRefreshTokenIsRejected(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		disabled bool
	}{
		{"refresh token invalidated", errors.New(`token refresh failed: status 401, body: {"error":{"code":"refresh_token_invalidated"}}`), true},
		{"temporary failure", errors.New("token refresh failed: status 503"), false},
		{"shared client misconfigured", errors.New("invalid_client"), false},
		{"refresh denied without judging the token", errors.New(`token refresh failed: status 403, body: {"error":"access_denied"}`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, account := newAccountFailureService(OpenAIWSIngressModeCtxPool)
			repo := &accountFailureRefreshRepo{refreshAPIAccountRepo: refreshAPIAccountRepo{account: account}}
			cache := newOpenAITokenCacheStub()
			provider := NewOpenAITokenProvider(repo, cache, nil)
			executor := &refreshAPIExecutorStub{err: tc.err}
			provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)
			_, err := provider.refreshRejectedAccessToken(context.Background(), account, "synthetic-at")
			require.Error(t, err)
			require.Equal(t, 1, executor.refreshCalls)
			require.Equal(t, tc.disabled, len(repo.disabled) == 1)
		})
	}
}

func TestOpenAIRejectedAccessToken_AuthServiceOutageNeverRefreshes(t *testing.T) {
	svc, _, account := newAccountFailureService(OpenAIWSIngressModeCtxPool)
	repo := &accountFailureRefreshRepo{refreshAPIAccountRepo: refreshAPIAccountRepo{account: account}}
	executor := &refreshAPIExecutorStub{credentials: map[string]any{"access_token": "fresh"}}
	provider := NewOpenAITokenProvider(repo, newOpenAITokenCacheStub(), nil)
	provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, newOpenAITokenCacheStub()), executor)
	svc.openAITokenProvider = provider
	_, refreshed := svc.tryRefreshOpenAIOAuth401(context.Background(), account, http.StatusUnauthorized, []byte(accountFailureCases[3].body), "synthetic-at")
	require.False(t, refreshed)
	require.Zero(t, executor.refreshCalls)
}

// accountFailureSequenceDialer hands out one scripted connection per dial.
type accountFailureSequenceDialer struct {
	mu     sync.Mutex
	conns  []*openAIWSCaptureConn
	tokens []string
}

func (d *accountFailureSequenceDialer) Dial(_ context.Context, _ string, headers http.Header, _ string) (openAIWSClientConn, int, http.Header, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tokens = append(d.tokens, strings.TrimPrefix(headers.Get("Authorization"), "Bearer "))
	if len(d.tokens) > len(d.conns) {
		return nil, 0, nil, errors.New("unexpected dial")
	}
	return d.conns[len(d.tokens)-1], http.StatusSwitchingProtocols, http.Header{}, nil
}

func accountFailureTypes(received []string) []string {
	types := make([]string, 0, len(received))
	for _, message := range received {
		types = append(types, gjson.Get(message, "type").String())
	}
	return types
}

func TestOpenAIAccountFailure_WebSocketEventRefreshesExpiredToken(t *testing.T) {
	expired := accountFailureCases[2]
	require.Equal(t, "token expired", expired.name)
	for _, eventType := range []string{"error", "response.failed"} {
		for _, tc := range []struct {
			name        string
			secondFails bool
			refreshErr  error
			state       string
			tokens      []string
		}{
			{name: "refreshed", tokens: []string{"synthetic-at", "fresh-at"}},
			{name: "rejected again", secondFails: true, state: "paused", tokens: []string{"synthetic-at", "fresh-at"}},
			{name: "refresh unavailable", refreshErr: errors.New("token refresh failed: status 503"), state: "paused", tokens: []string{"synthetic-at"}},
		} {
			t.Run(eventType+"/"+tc.name, func(t *testing.T) {
				svc, repo, account := newAccountFailureService(OpenAIWSIngressModeCtxPool)
				executor := installOpenAIOAuthRecovery(t, svc, account)
				executor.err = tc.refreshErr
				rejected := append(append([][]byte(nil), accountFailureLifecycle...), accountFailureEvent(expired, eventType))
				second := append(append([][]byte(nil), accountFailureLifecycle...), []byte(accountFailureCompleted))
				if tc.secondFails {
					second = rejected
				}
				dialer := &accountFailureSequenceDialer{conns: []*openAIWSCaptureConn{
					{events: rejected}, {events: append([][]byte(nil), second...)},
				}}
				svc.getOpenAIWSConnPool().setClientDialerForTest(dialer)
				received, err := runAccountFailureWS(t, svc, account, 1)
				require.Equal(t, 1, executor.refreshCalls)
				require.Equal(t, tc.tokens, dialer.tokens)
				require.Equal(t, tc.state, repo.state())
				var failoverErr *UpstreamFailoverError
				if tc.state != "" {
					require.ErrorAs(t, err, &failoverErr)
					require.Empty(t, received)
					return
				}
				require.False(t, errors.As(err, &failoverErr))
				require.Equal(t, []string{"response.created", "response.in_progress", "response.output_item.added", "response.completed"}, accountFailureTypes(received),
					"the client must see one uninterrupted turn")
			})
		}
	}
}

func TestOpenAIAccountFailure_WebSocketLaterTurnRefreshesBeforeReconnect(t *testing.T) {
	svc, repo, account := newAccountFailureService(OpenAIWSIngressModeCtxPool)
	executor := installOpenAIOAuthRecovery(t, svc, account)
	dialer := &accountFailureSequenceDialer{conns: []*openAIWSCaptureConn{
		{events: [][]byte{[]byte(accountFailureCompleted), accountFailureLifecycle[0], accountFailureEvent(accountFailureCases[2], "error")}},
		{events: [][]byte{[]byte(accountFailureCompleted)}},
	}}
	svc.getOpenAIWSConnPool().setClientDialerForTest(dialer)
	received, _ := runAccountFailureWS(t, svc, account, 2)
	require.Equal(t, 1, executor.refreshCalls)
	require.Empty(t, repo.state(), "a refreshed account stays schedulable")
	require.NotContains(t, accountFailureTypes(received), "error")
}

func TestOpenAIAccountFailure_WebSocketHandshakeDetailUnauthorizedRefreshesFirst(t *testing.T) {
	for _, tc := range []struct {
		name       string
		refreshErr error
		state      string
	}{
		{name: "refreshed"},
		{name: "refresh unavailable", refreshErr: errors.New("token refresh failed: status 503"), state: "paused"},
		{name: "refresh denied", refreshErr: errors.New(`token refresh failed: status 403, body: {"error":"access_denied"}`), state: "paused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo, account := newAccountFailureService(OpenAIWSIngressModeCtxPool)
			executor := installOpenAIOAuthRecovery(t, svc, account)
			executor.err = tc.refreshErr
			svc.getOpenAIWSConnPool().setClientDialerForTest(&openAIOAuthRecoveryDialer{
				conn: &openAIWSCaptureConn{events: [][]byte{[]byte(accountFailureCompleted)}}, body: `{"detail":"Unauthorized"}`,
			})
			received, err := runAccountFailureWS(t, svc, account, 1)
			require.Equal(t, 1, executor.refreshCalls)
			require.Equal(t, tc.state, repo.state(), "only a rejected refresh token disables the account")
			var failoverErr *UpstreamFailoverError
			require.Equal(t, tc.state != "", errors.As(err, &failoverErr))
			require.Equal(t, tc.state == "", len(received) == 1)
		})
	}
}

// Holding back lifecycle events must not make an accepted request look unsent.
func TestOpenAIAccountFailure_WebSocketDropAfterCreatedIsNotResent(t *testing.T) {
	svc, repo, account := newAccountFailureService(OpenAIWSIngressModeCtxPool)
	dialer := &accountFailureSequenceDialer{conns: []*openAIWSCaptureConn{
		{events: append([][]byte(nil), accountFailureLifecycle...)},
		{events: [][]byte{[]byte(accountFailureCompleted)}},
	}}
	svc.getOpenAIWSConnPool().setClientDialerForTest(dialer)
	_, err := runAccountFailureWS(t, svc, account, 1)
	require.Error(t, err)
	require.Len(t, dialer.tokens, 1)
	require.Empty(t, repo.state())
}

func TestOpenAIAccountFailure_HTTPBridgeRefreshesExpiredToken(t *testing.T) {
	svc, repo, account := newAccountFailureService(OpenAIWSIngressModeHTTPBridge)
	executor := installOpenAIOAuthRecovery(t, svc, account)
	respond := func(status int, contentType, body string) *http.Response {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	completed := "data: " + accountFailureCompleted + "\n\n"
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		respond(http.StatusUnauthorized, "application/json", accountFailureCases[2].body),
		respond(http.StatusOK, "text/event-stream", completed),
		respond(http.StatusOK, "text/event-stream", completed),
	}}
	svc.httpUpstream = upstream
	received, _ := runAccountFailureWS(t, svc, account, 2)
	require.Equal(t, []string{"response.completed", "response.completed"}, accountFailureTypes(received))
	require.Equal(t, 1, executor.refreshCalls)
	require.Empty(t, repo.state())
	require.Len(t, upstream.requests, 3, "later turns must start with the new token")
	require.Equal(t, "Bearer fresh-at", upstream.requests[2].Header.Get("Authorization"))
}

// scriptedHandshakeDialer rejects the handshake for some dials and serves a
// scripted connection for the others.
type scriptedHandshakeDialer struct {
	mu     sync.Mutex
	steps  [][][]byte // nil rejects the handshake
	tokens []string
}

func (d *scriptedHandshakeDialer) Dial(_ context.Context, _ string, headers http.Header, _ string) (openAIWSClientConn, int, http.Header, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tokens = append(d.tokens, strings.TrimPrefix(headers.Get("Authorization"), "Bearer "))
	if len(d.tokens) > len(d.steps) {
		return nil, 0, nil, errors.New("unexpected dial")
	}
	events := d.steps[len(d.tokens)-1]
	if events == nil {
		return nil, http.StatusUnauthorized, http.Header{}, &openAIWSHandshakeError{Body: []byte(`{"detail":"Unauthorized"}`), Err: errors.New("bad handshake")}
	}
	return &openAIWSCaptureConn{events: append([][]byte(nil), events...)}, http.StatusSwitchingProtocols, http.Header{}, nil
}

// One turn refreshes the token at most once, wherever the rejections arrive.
func TestOpenAIAccountFailure_WebSocketTurnRefreshesOnceAcrossHandshakeAndEvents(t *testing.T) {
	expired := [][]byte{accountFailureLifecycle[0], accountFailureEvent(accountFailureCases[2], "error")}
	for _, tc := range []struct {
		name, mode string
		steps      [][][]byte
	}{
		{"handshake then event", OpenAIWSIngressModeCtxPool, [][][]byte{nil, expired}},
		{"event then handshake", OpenAIWSIngressModeCtxPool, [][][]byte{expired, nil}},
		{"passthrough handshake then event", OpenAIWSIngressModePassthrough, [][][]byte{nil, expired[1:]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo, account := newAccountFailureService(tc.mode)
			executor := installOpenAIOAuthRecovery(t, svc, account)
			executor.onRefresh = func() {
				executor.credentials = map[string]any{
					"access_token": fmt.Sprintf("fresh-at-%d", executor.refreshCalls), "refresh_token": "rotated-rt",
					"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
				}
			}
			dialer := &scriptedHandshakeDialer{steps: append(tc.steps, [][]byte{[]byte(accountFailureCompleted)})}
			svc.getOpenAIWSConnPool().setClientDialerForTest(dialer)
			svc.openaiWSPassthroughDialer = dialer
			received, err := runAccountFailureWS(t, svc, account, 1)
			require.Equal(t, 1, executor.refreshCalls)
			require.Len(t, dialer.tokens, 2)
			require.Equal(t, "paused", repo.state())
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Empty(t, received)
		})
	}
}

// The limit is per turn: a later turn may refresh again.
func TestOpenAIAccountFailure_WebSocketLaterTurnMayRefreshAgain(t *testing.T) {
	svc, repo, account := newAccountFailureService(OpenAIWSIngressModeCtxPool)
	executor := installOpenAIOAuthRecovery(t, svc, account)
	executor.onRefresh = func() {
		executor.credentials = map[string]any{
			"access_token": fmt.Sprintf("fresh-at-%d", executor.refreshCalls), "refresh_token": "rotated-rt",
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
		}
	}
	dialer := &scriptedHandshakeDialer{steps: [][][]byte{
		nil,
		{[]byte(accountFailureCompleted), accountFailureEvent(accountFailureCases[2], "error")},
		{[]byte(accountFailureCompleted)},
	}}
	svc.getOpenAIWSConnPool().setClientDialerForTest(dialer)
	received, _ := runAccountFailureWS(t, svc, account, 2)
	require.Equal(t, 2, executor.refreshCalls)
	require.Empty(t, repo.state())
	require.Equal(t, []string{"response.completed", "response.completed"}, accountFailureTypes(received))
}
