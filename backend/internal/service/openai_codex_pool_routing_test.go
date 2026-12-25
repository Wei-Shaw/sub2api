package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func codexRestrictedPoolAccount() Account {
	return Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"pool_mode": true}, Extra: map[string]any{"codex_cli_only": true}}
}

func TestCodexPoolRoutingClientPolicy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name, ua                     string
		fingerprint, appServer, want bool
		settings                     map[string]string
	}{
		{name: "official", ua: "codex_cli_rs/0.99.0", fingerprint: true, want: true},
		{name: "curl", ua: "curl/8.0", fingerprint: true},
		{name: "missing fingerprint", ua: "codex_cli_rs/0.99.0"},
		{name: "unrecognized version", ua: "codex_cli_rs/invalid", fingerprint: true},
		{name: "account app server", ua: "third-party/1.0", fingerprint: true, appServer: true, want: true},
		{name: "app server still needs fingerprint", ua: "third-party/1.0", appServer: true},
		{name: "minimum version", ua: "codex_cli_rs/0.99.0", fingerprint: true, settings: map[string]string{SettingKeyMinCodexVersion: "1.0.0"}},
		{name: "blacklist", ua: "codex_cli_rs/0.99.0", fingerprint: true, settings: map[string]string{SettingKeyCodexCLIOnlyBlacklist: `[{"ua_contains":["codex_cli_rs/"]}]`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := &OpenAIGatewayService{}
			if tt.settings != nil {
				svc.settingService = NewSettingService(&openAIAdvancedSchedulerSettingRepoStub{values: tt.settings}, &config.Config{})
			}
			c := newCodexDetectorTestContext(tt.ua, "")
			if tt.fingerprint {
				c.Request.Header.Set("X-Codex-Turn-Metadata", "test")
			}
			account := codexRestrictedPoolAccount()
			account.Extra["codex_cli_only_allow_app_server"] = tt.appServer
			ctx := svc.WithCodexClientRestriction(context.Background(), c, nil)
			require.Equal(t, tt.want, codexPoolAllowsRequest(ctx, &account))
			result := svc.detectCodexClientRestriction(c, &account, nil)
			require.Equal(t, tt.want, result.Enabled && result.Matched)
		})
	}
	t.Run("missing request evidence fails closed", func(t *testing.T) {
		account := codexRestrictedPoolAccount()
		require.False(t, codexPoolAllowsRequest(context.Background(), &account))
		require.False(t, codexPoolAllowsRequest(nil, &account))
		account.Extra["codex_cli_only"] = false
		require.True(t, codexPoolAllowsRequest(context.Background(), &account))
	})
}

func TestCodexPoolRoutingSchedulers(t *testing.T) {
	testCodexPoolRoutingSchedulers(t, false)
}

func TestNonCodexPoolRoutingSchedulers(t *testing.T) {
	testCodexPoolRoutingSchedulers(t, true)
}

func testCodexPoolRoutingSchedulers(t *testing.T, nonCodexOnly bool) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"legacy", "legacy_batch", "advanced"} {
		for _, affinity := range []string{"none", "session", "previous_response"} {
			for _, official := range []bool{false, true} {
				name := mode + "/" + affinity + "/non_codex"
				if official {
					name = mode + "/" + affinity + "/codex"
				}
				t.Run(name, func(t *testing.T) {
					pool := codexRestrictedPoolAccount()
					if nonCodexOnly {
						pool.Extra = map[string]any{"non_codex_only": true}
					}
					allowed := official != nonCodexOnly
					regular := Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 100}
					cfg := &config.Config{}
					cfg.Gateway.Scheduling.LoadBatchEnabled = mode == "legacy_batch"
					cfg.Gateway.OpenAIWS.LBTopK = 1
					cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{}}
					var acquired []int64
					enabled := "false"
					if mode == "advanced" {
						enabled = "true"
					}
					svc := &OpenAIGatewayService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{pool, regular}}, cache: cache,
						concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquiredIDs: &acquired}),
						rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService(enabled)}
					c := newCodexDetectorTestContext("curl/8.0", "")
					if official {
						c.Request.Header.Set("User-Agent", "codex_cli_rs/0.99.0")
						c.Request.Header.Set("X-Codex-Turn-Metadata", "test")
					}
					ctx := svc.WithCodexClientRestriction(context.Background(), c, nil)
					session, previous := "", ""
					if affinity == "session" {
						session = "pool-session"
						cache.sessionBindings[session] = pool.ID
					}
					if affinity == "previous_response" {
						previous = "resp_pool"
						require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, 0, previous, pool.ID, time.Hour))
					}
					selection, _, err := svc.SelectAccountWithScheduler(ctx, nil, previous, session, "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
					require.NoError(t, err)
					require.NotNil(t, selection)
					if selection.ReleaseFunc != nil {
						defer selection.ReleaseFunc()
					}
					if allowed {
						require.Equal(t, pool.ID, selection.Account.ID)
					} else {
						require.Equal(t, regular.ID, selection.Account.ID)
						require.NotContains(t, acquired, pool.ID)
					}
					// A failover that exhausts the ordinary accounts must never reopen the restricted pool.
					if !allowed {
						_, _, err = svc.SelectAccountWithScheduler(ctx, nil, previous, session, "gpt-5.1", map[int64]struct{}{regular.ID: {}}, OpenAIUpstreamTransportAny, false)
						require.ErrorIs(t, err, ErrNoAvailableAccounts)
					}
				})
			}
		}
	}
}

func TestCodexPoolForwardRejectsBeforeUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, chat := range []bool{false, true} {
		t.Run(map[bool]string{false: "responses", true: "chat_completions"}[chat], func(t *testing.T) {
			upstream := &pluginRoutingHTTPUpstream{}
			svc := &OpenAIGatewayService{httpUpstream: upstream}
			account := codexRestrictedPoolAccount()
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "curl/8.0")
			body := []byte(`{"model":"gpt-5.1","input":"hello"}`)
			var err error
			if chat {
				_, err = svc.ForwardAsChatCompletions(context.Background(), c, &account, body, "", "")
			} else {
				_, err = svc.Forward(context.Background(), c, &account, body)
			}
			require.Error(t, err)
			require.Equal(t, http.StatusForbidden, rec.Code)
			require.Contains(t, rec.Body.String(), CodexOfficialClientsOnlyMessage)
			require.Zero(t, upstream.doCalls)
		})
	}
}

func TestCodexPoolWebSocketRejectsBeforeUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModePassthrough, OpenAIWSIngressModeHTTPBridge} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			upstream := newStagedPassthroughConn()
			svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
			account := passthroughLifecycleAccount()
			account.Credentials["pool_mode"] = true
			account.Extra["codex_cli_only"] = true
			account.Extra["openai_apikey_responses_websockets_v2_mode"] = mode
			server, done := startPassthroughHookRecordingServer(t, ctx, svc, account, nil)
			defer server.Close()
			conn := dialPassthroughLifecycleClient(t, server)
			defer conn.CloseNow()
			select {
			case err := <-done:
				require.ErrorContains(t, err, CodexOfficialClientsOnlyMessage)
			case <-ctx.Done():
				t.Fatal("restricted WebSocket request did not terminate")
			}
			select {
			case payload := <-upstream.writes:
				t.Fatalf("restricted request reached upstream: %s", payload)
			default:
			}
		})
	}
}

func TestCodexPoolDiscoveryKeepsIdentityChecks(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{}
	pool := codexRestrictedPoolAccount()
	official := newCodexDetectorTestContext("codex_exec/0.180.0", "codex_exec")
	require.True(t, codexPoolAllowsRequest(svc.WithCodexClientDiscoveryRestriction(context.Background(), official), &pool))
	require.False(t, codexPoolAllowsRequest(svc.WithCodexClientRestriction(context.Background(), official, nil), &pool), "generation still needs a fingerprint")
	require.False(t, codexPoolAllowsRequest(svc.WithCodexClientDiscoveryRestriction(context.Background(), newCodexDetectorTestContext("curl/8.0", "")), &pool))
	require.NotEmpty(t, svc.codexPoolRestrictionPolicy(context.Background()).EngineFingerprintSignals, "discovery must not mutate the shared policy")
}

func TestIsNonCodexOnlyEnabled(t *testing.T) {
	account := codexRestrictedPoolAccount()
	account.Extra = map[string]any{"non_codex_only": true}
	require.True(t, account.IsNonCodexOnlyEnabled())
	require.False(t, codexPoolAllowsRequest(context.Background(), &account), "missing request evidence fails closed")

	account.Extra["codex_cli_only"] = true
	require.False(t, account.IsNonCodexOnlyEnabled(), "codex_cli_only wins when both are set")

	account.Extra["codex_cli_only"] = false
	account.Credentials["pool_mode"] = false
	require.False(t, account.IsNonCodexOnlyEnabled())
	require.True(t, codexPoolAllowsRequest(context.Background(), &account))
	require.False(t, (*Account)(nil).IsNonCodexOnlyEnabled())
	require.True(t, codexPoolAllowsRequest(context.Background(), nil))
}
