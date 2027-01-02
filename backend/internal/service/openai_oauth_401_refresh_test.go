//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const oauth401Body = `{"model":"gpt-5.5","stream":true,"instructions":"test","input":[{"type":"message","role":"user","status":"completed","content":"hello"}]}`

type oauth401Repo struct {
	refreshAPIAccountRepo
	cooldowns int
	readDelay time.Duration
}

func (r *oauth401Repo) GetByID(ctx context.Context, id int64) (*Account, error) {
	time.Sleep(r.readDelay)
	return r.refreshAPIAccountRepo.GetByID(ctx, id)
}

func (r *oauth401Repo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	r.cooldowns++
	return nil
}

type oauth401Upstream struct {
	httpUpstreamRecorder
	afterSend func(int)
}

func (u *oauth401Upstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	resp, err := u.httpUpstreamRecorder.Do(req, proxy, id, concurrency)
	if u.afterSend != nil {
		u.afterSend(len(u.requests))
	}
	return resp, err
}

type oauth401Fixture struct {
	svc         *OpenAIGatewayService
	repo        *oauth401Repo
	executor    *refreshAPIExecutorStub
	upstream    *oauth401Upstream
	invalidator *tokenCacheInvalidatorRecorder
	account     *Account
}

func oauth401Response(code string) *http.Response {
	return newOpenAIRejectedFieldTestResponse(http.StatusUnauthorized, `{"error":{"message":"rejected","code":"`+code+`"}}`)
}

func oauth401Completed() *http.Response {
	resp := newOpenAIRejectedFieldTestResponse(http.StatusOK, `data: {"type":"response.completed","response":{"id":"resp_ok","model":"gpt-5.5","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}`+"\n\ndata: [DONE]\n\n")
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp
}

func newOAuth401Fixture(responses ...*http.Response) *oauth401Fixture {
	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"access_token": "A", "refresh_token": "rt", "chatgpt_account_id": "team", "chatgpt_user_id": "user", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}}
	stored := *account
	stored.Credentials = shallowCopyMap(account.Credentials)
	repo := &oauth401Repo{refreshAPIAccountRepo: refreshAPIAccountRepo{account: &stored}}
	executor := &refreshAPIExecutorStub{credentials: shallowCopyMap(account.Credentials)}
	executor.credentials["access_token"], executor.credentials["refresh_token"] = "B", "rotated"
	provider := NewOpenAITokenProvider(repo, nil, nil)
	provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil), executor)
	upstream := &oauth401Upstream{}
	upstream.responses = responses
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
	limits := NewRateLimitService(repo, nil, cfg, nil, nil)
	invalidator := &tokenCacheInvalidatorRecorder{}
	limits.SetTokenCacheInvalidator(invalidator)
	svc := &OpenAIGatewayService{cfg: cfg, accountRepo: repo, openAITokenProvider: provider, httpUpstream: upstream, rateLimitService: limits}
	return &oauth401Fixture{svc, repo, executor, upstream, invalidator, account}
}

func (f *oauth401Fixture) bridge(ctx context.Context, c *gin.Context, turn int, out *bytes.Buffer) error {
	_, err := f.svc.proxyOpenAIWSHTTPBridgeTurn(ctx, c, f.account, f.account.GetOpenAIAccessToken(), []byte(oauth401Body), len(oauth401Body), "gpt-5.5", "", "", "", "", turn, nil, func(event []byte) error {
		_, err := out.Write(event)
		return err
	})
	return err
}

func (f *oauth401Fixture) forward(ctx context.Context, rec *httptest.ResponseRecorder) error {
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", bytes.NewBufferString(oauth401Body))
	c.Request.Header.Set("Content-Type", "application/json")
	_, err := f.svc.Forward(ctx, c, f.account, []byte(oauth401Body))
	return err
}

func (f *oauth401Fixture) noPenalty(t *testing.T) {
	t.Helper()
	require.Zero(t, f.repo.cooldowns)
	require.Empty(t, f.invalidator.accounts)
	require.True(t, f.repo.account.IsActive())
}

func oauth401RejectedField() *http.Response {
	return newOpenAIRejectedFieldTestResponse(http.StatusBadRequest, `{"error":{"code":"unknown_parameter","message":"Unknown parameter: 'input[0].status'.","param":"input[0].status"}}`)
}

func TestOpenAIOAuth401FieldRetry(t *testing.T) {
	for _, path := range []string{"forward", "passthrough", "bridge"} {
		t.Run(path, func(t *testing.T) {
			f := newOAuth401Fixture(oauth401Response("token_expired"), oauth401RejectedField(), oauth401Completed())
			f.account.Extra = map[string]any{"openai_passthrough": path == "passthrough"}
			f.account.Credentials["access_token"] = " A "
			rec := httptest.NewRecorder()
			if path == "bridge" {
				require.NoError(t, f.bridge(t.Context(), newOpenAIRejectedFieldTestContext([]byte(oauth401Body)), 1, rec.Body))
			} else {
				require.NoError(t, f.forward(t.Context(), rec))
			}
			require.Contains(t, rec.Body.String(), `"type":"response.completed"`)
			require.Len(t, f.upstream.requests, 3)
			for i, header := range []string{"Bearer  A ", "Bearer B", "Bearer B"} {
				require.Equal(t, header, f.upstream.requests[i].Header.Get("Authorization"))
			}
			require.Equal(t, f.upstream.bodies[0], f.upstream.bodies[1])
			require.Contains(t, string(f.upstream.bodies[1]), `"status":"completed"`)
			require.NotContains(t, string(f.upstream.bodies[2]), `"status"`)
			require.Equal(t, 1, f.executor.refreshCalls)
			require.Equal(t, "rotated", f.repo.account.GetOpenAIRefreshToken())
			f.noPenalty(t)
		})
	}
}

func TestOpenAIOAuth401SecondRejection(t *testing.T) {
	f := newOAuth401Fixture(oauth401Response("token_expired"), oauth401Response("invalid_api_key"))
	err := f.forward(t.Context(), httptest.NewRecorder())
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusUnauthorized, failover.StatusCode)
	require.Contains(t, string(failover.ResponseBody), "invalid_api_key")
	require.Len(t, f.upstream.requests, 2)
	require.Equal(t, 1, f.repo.cooldowns)
	require.Len(t, f.invalidator.accounts, 1)
}

type oauth401Lock struct {
	refreshAPICacheStub
	onAcquire func()
}

func (l *oauth401Lock) AcquireRefreshLock(context.Context, string, time.Duration) (bool, error) {
	l.onAcquire()
	return true, nil
}

func TestOpenAIOAuth401RefreshGuard(t *testing.T) {
	for _, mode := range []string{OpenAIAuthModeAgentIdentity, OpenAIAuthModePersonalAccessToken, "missing refresh token", "empty access token", "stored replacement", "different user", "different workspace", "FedRAMP", "different proxy", "unknown external", "unknown own", "email", "organization_id"} {
		t.Run(mode, func(t *testing.T) {
			f := newOAuth401Fixture(oauth401Response("token_expired"), oauth401Completed())
			stored := f.repo.account
			if strings.HasPrefix(mode, "unknown") {
				for _, m := range []map[string]any{stored.Credentials, f.account.Credentials, f.executor.credentials} {
					delete(m, "chatgpt_user_id")
					delete(m, "chatgpt_account_id")
				}
			}
			lock := &oauth401Lock{onAcquire: func() {
				switch mode {
				case "unknown own":
					f.executor.credentials["email"] = "filled"
					f.executor.credentials["organization_id"] = "org"
					return
				case OpenAIAuthModeAgentIdentity, OpenAIAuthModePersonalAccessToken:
					stored.Credentials["auth_mode"] = mode
				case "missing refresh token":
					delete(stored.Credentials, "refresh_token")
				case "empty access token":
					f.executor.credentials["access_token"] = " "
				default:
					stored.Credentials["access_token"] = "B"
					switch mode {
					case "email", "organization_id":
						stored.Credentials[mode] = "changed"
					case "different user":
						stored.Credentials["chatgpt_user_id"] = "other"
					case "different workspace":
						stored.Credentials["chatgpt_account_id"] = "other"
					case "FedRAMP":
						stored.Credentials["chatgpt_account_is_fedramp"] = true
					case "different proxy":
						stored.ProxyID = new(int64(2))
					}
				}
			}}
			f.svc.openAITokenProvider.SetRefreshAPI(NewOAuthRefreshAPI(f.repo, lock), f.executor)
			err := f.forward(t.Context(), httptest.NewRecorder())
			require.Equal(t, 1, lock.releaseCalls)
			if mode == "stored replacement" || mode == "unknown own" {
				require.NoError(t, err)
				require.Len(t, f.upstream.requests, 2)
				require.Equal(t, "Bearer B", f.upstream.requests[1].Header.Get("Authorization"))
			} else {
				require.Error(t, err)
				require.Len(t, f.upstream.requests, 1)
				if stored.GetOpenAIAccessToken() == "B" {
					f.noPenalty(t)
				}
			}
			if mode == "unknown own" {
				require.Equal(t, 1, f.repo.updateCalls)
				return
			}
			if mode == "empty access token" {
				require.Equal(t, 1, f.executor.refreshCalls)
			} else {
				require.Zero(t, f.executor.refreshCalls)
			}
			require.Zero(t, f.repo.updateCalls)
		})
	}
}

func TestOpenAIOAuth401RecheckReplay(t *testing.T) {
	for _, change := range []string{"bridge rotation", "bridge workspace", "bridge unchanged", "pause", "workspace", "another 401"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newOAuth401Fixture(oauth401Response("token_expired"), oauth401RejectedField(), oauth401Completed())
				f.svc.cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 1
				if strings.HasPrefix(change, "bridge") {
					f.upstream.responses[1] = oauth401Completed()
					c := newOpenAIRejectedFieldTestContext([]byte(oauth401Body))
					require.NoError(t, f.bridge(t.Context(), c, 1, &bytes.Buffer{}))
					switch change {
					case "bridge unchanged":
						require.NoError(t, f.bridge(t.Context(), c, 2, &bytes.Buffer{}))
						require.Equal(t, "Bearer B", f.upstream.lastReq.Header.Get("Authorization"))
						return
					case "bridge workspace":
						f.repo.account.Credentials["chatgpt_account_id"] = "other"
					default:
						f.repo.account.Credentials["access_token"] = "C"
					}
					require.Error(t, f.bridge(t.Context(), c, 2, &bytes.Buffer{}))
				} else {
					f.upstream.afterSend = func(n int) {
						f.repo.readDelay = 2 * time.Second
						switch {
						case n == 2 && change == "another 401":
							f.upstream.responses = []*http.Response{oauth401Response("token_expired"), oauth401Completed()}
						case n == 2 && change == "pause":
							f.repo.account.Schedulable = false
						case n == 2:
							f.repo.account.Credentials["chatgpt_account_id"] = "other"
						case n == 3:
							f.repo.account.Credentials["access_token"] = "C"
						}
					}
					if change == "another 401" {
						require.NoError(t, f.forward(t.Context(), httptest.NewRecorder()))
						require.Equal(t, "Bearer C", f.upstream.lastReq.Header.Get("Authorization"))
						return
					}
					var failover *UpstreamFailoverError
					require.ErrorAs(t, f.forward(t.Context(), httptest.NewRecorder()), &failover)
					require.Equal(t, http.StatusBadGateway, failover.StatusCode)
				}
				require.Len(t, f.upstream.requests, 2)
				f.noPenalty(t)
			})
		})
	}
}

func TestOpenAIOAuth401SlowRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newOAuth401Fixture(oauth401Response("token_expired"), oauth401Completed())
		f.svc.cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 1
		f.executor.delay = 2 * time.Second
		err := f.forward(t.Context(), httptest.NewRecorder())
		time.Sleep(f.executor.delay)
		require.NoError(t, err)
		require.Len(t, f.upstream.requests, 2)
	})
}

func TestOpenAIOAuth401AbandonedRefresh(t *testing.T) {
	for _, outcome := range []string{"failure", "success", "rotated", "other waiter", "preflight"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newOAuth401Fixture(oauth401Response("token_expired"))
				if outcome == "preflight" {
					f.account.Credentials["expires_at"] = time.Now().Format(time.RFC3339)
					f.executor.needsRefresh = true
				}
				release := make(chan struct{})
				f.upstream.afterSend = func(int) {
					if outcome != "success" {
						f.executor.err = errors.New("503 unavailable")
					}
					f.executor.onRefresh = func() { <-release }
				}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- f.forward(ctx, httptest.NewRecorder()) }()
				synctest.Wait()
				survivor := make(chan error, 1)
				if outcome == "other waiter" {
					f.upstream.responses = []*http.Response{oauth401Response("token_expired")}
					go func() { survivor <- f.forward(t.Context(), httptest.NewRecorder()) }()
					synctest.Wait()
				}
				cancel()
				err := <-done
				if outcome == "rotated" {
					f.repo.account.Credentials["access_token"] = "C"
				}
				close(release)
				synctest.Wait()
				require.ErrorIs(t, err, context.Canceled)
				if outcome == "other waiter" {
					require.Error(t, <-survivor)
				}
				if outcome == "preflight" {
					require.Equal(t, "Bearer B", f.upstream.lastReq.Header.Get("Authorization"))
					require.Equal(t, "rotated", f.repo.account.GetOpenAIRefreshToken())
					require.Equal(t, 2, f.executor.refreshCalls)
				}
				if outcome == "failure" || outcome == "other waiter" || outcome == "preflight" {
					require.Equal(t, 1, f.repo.cooldowns)
					require.Len(t, f.invalidator.accounts, 1)
				} else {
					f.noPenalty(t)
				}
			})
		})
	}
}

func TestOpenAIOAuth401IncompleteErrors(t *testing.T) {
	for name, body := range map[string]io.Reader{
		"message":    strings.NewReader(`{"error":{"message":"Encountered invalidated OAuth token for user"}}`),
		"read error": passthroughErrReadCloser{},
		"over limit": strings.NewReader(strings.Repeat(" ", int(openAIUpstreamErrorBodyReadLimit)) + `{"error":{"code":"token_revoked"}}`),
	} {
		t.Run(name, func(t *testing.T) {
			f := newOAuth401Fixture(&http.Response{StatusCode: 401, Body: io.NopCloser(body)}, oauth401Completed())
			require.NoError(t, f.forward(t.Context(), httptest.NewRecorder()))
			require.Equal(t, 1, f.executor.refreshCalls)
			require.Len(t, f.upstream.requests, 2)
			require.Equal(t, "Bearer B", f.upstream.lastReq.Header.Get("Authorization"))
		})
	}
}

func TestOpenAIOAuth401SharedRefresh(t *testing.T) {
	gin.SetMode(gin.TestMode)
	synctest.Test(t, func(t *testing.T) {
		f := newOAuth401Fixture(oauth401Response("token_expired"), oauth401Response("token_expired"), oauth401Response("token_expired"), oauth401Completed())
		release := make(chan struct{})
		f.executor.onRefresh = func() { <-release }
		start := func(ctx context.Context, rec *httptest.ResponseRecorder) <-chan error {
			done := make(chan error, 1)
			go func() { done <- f.forward(ctx, rec) }()
			synctest.Wait()
			return done
		}
		rec := httptest.NewRecorder()
		survivor := start(t.Context(), rec)
		ctx, cancel := context.WithCancel(t.Context())
		leaving := start(ctx, httptest.NewRecorder())
		bridge := make(chan error, 1)
		c := newOpenAIRejectedFieldTestContext([]byte(oauth401Body))
		go func() { bridge <- f.bridge(ctx, c, 2, &bytes.Buffer{}) }()
		synctest.Wait()
		cancel()
		leftErr, bridgeErr := <-leaving, <-bridge
		close(release)
		err := <-survivor
		require.ErrorIs(t, leftErr, context.Canceled)
		require.ErrorIs(t, bridgeErr, context.Canceled)
		require.NoError(t, err)
		require.Contains(t, rec.Body.String(), "resp_ok")
		require.Equal(t, 1, f.executor.refreshCalls)
		require.Equal(t, "B", f.repo.account.GetOpenAIAccessToken())
		require.Equal(t, "rotated", f.repo.account.GetOpenAIRefreshToken())
		f.noPenalty(t)
	})
}

func TestOpenAIOAuth401RequestErrors(t *testing.T) {
	for _, code := range []string{"server_is_overloaded", "slow_down", "cyber_policy", "token_revoked", "token_invalidated", "missing_scope"} {
		t.Run(code, func(t *testing.T) {
			f := newOAuth401Fixture(oauth401Response(code), oauth401Completed())
			if code == "token_revoked" || code == "token_invalidated" || code == "missing_scope" {
				f.svc.rateLimitService = nil
			}
			rec := httptest.NewRecorder()
			err := f.forward(t.Context(), rec)
			require.Error(t, err)
			if code == "cyber_policy" {
				require.Contains(t, rec.Body.String(), code)
			}
			if code == "server_is_overloaded" || code == "slow_down" {
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.True(t, failover.RequestScopedTransient)
			}
			require.Zero(t, f.executor.refreshCalls)
			require.Len(t, f.upstream.requests, 1)
			f.noPenalty(t)
		})
	}
}

func TestOpenAIOAuth401ExcludedRoutes(t *testing.T) {
	for _, path := range []string{"shadow", "chat/completions", "messages", "images/generations", "alpha/search", "live", "responses/input_tokens", "messages/count_tokens"} {
		t.Run(path, func(t *testing.T) {
			f := newOAuth401Fixture(oauth401Response("token_expired"), oauth401Completed())
			f.svc.rateLimitService = nil
			account, ctx := f.account, t.Context()
			body := []byte(`{"model":"gpt-5.5","messages":[{"role":"user","content":"hello"}]}`)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+path, bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			var err error
			switch path {
			case "shadow":
				f.account = &Account{ID: 2, ParentAccountID: &account.ID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": defaultSparkShadowModelMapping()}}
				err = f.forward(ctx, httptest.NewRecorder())
			case "chat/completions":
				_, err = f.svc.ForwardAsChatCompletions(ctx, c, account, body, "", "")
			case "messages":
				_, err = f.svc.ForwardAsAnthropic(ctx, c, account, body, "", "")
			case "images/generations":
				body = []byte(`{"model":"gpt-image-2","prompt":"draw"}`)
				c, _ = newOpenAIImagesTestContext(t, body)
				parsed, parseErr := f.svc.ParseOpenAIImagesRequest(c, body)
				require.NoError(t, parseErr)
				_, err = f.svc.ForwardImages(ctx, c, account, body, parsed, "")
			case "alpha/search":
				_, err = f.svc.ForwardAlphaSearch(ctx, c, account, []byte(`{"model":"gpt-5.6-sol","commands":{"search_query":[{"q":"news"}]}}`))
			case "live":
				_, err = f.svc.createUpstreamLiveCall(ctx, account, &LiveCallRequest{SDP: "v=offer\r\n", Session: []byte(`{"model":"gpt-live-test"}`)}, "test")
			case "responses/input_tokens":
				err = f.svc.ForwardResponsesInputTokens(ctx, c, account, []byte(oauth401Body))
			case "messages/count_tokens":
				err = f.svc.ForwardCountTokensAsAnthropic(ctx, c, account, body, "gpt-5.4")
			}
			require.Error(t, err)
			require.Len(t, f.upstream.requests, 1)
			require.Zero(t, f.executor.refreshCalls)
			require.Zero(t, f.repo.updateCalls)
		})
	}
}
