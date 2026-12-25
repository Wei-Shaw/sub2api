package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestModelsDiscoveryCodexOnlyPoolRouting(t *testing.T) {
	for _, route := range []struct {
		name     string
		path     string
		fallback bool
		ordinary bool
	}{
		{name: "codex", path: "/v1/models?client_version=0.144.0"},
		{name: "codex_backend", path: "/backend-api/codex/models?client_version=0.144.0"},
		{name: "codex_scheduler_fallback", path: "/v1/models?client_version=0.144.0", fallback: true},
		{name: "ordinary_scheduler_fallback", path: "/v1/models", fallback: true, ordinary: true},
	} {
		t.Run(route.name, func(t *testing.T) {
			for _, tc := range []struct {
				name           string
				userAgent      string
				fingerprint    bool
				regularAccount bool
				wantStatus     int
				wantAccountIDs []int64
				wantModel      string
			}{
				{name: "official_client", userAgent: "codex_cli_rs/0.144.0", fingerprint: true, wantStatus: http.StatusOK, wantAccountIDs: []int64{1}, wantModel: "gpt-5.6"},
				{name: "non_codex_client", userAgent: "curl/8.0", fingerprint: true, wantStatus: http.StatusServiceUnavailable},
				// Real Codex clients send no x-codex-* headers on GET /models.
				{name: "official_client_without_fingerprint", userAgent: "codex_cli_rs/0.144.0", wantStatus: http.StatusOK, wantAccountIDs: []int64{1}, wantModel: "gpt-5.6"},
				{name: "unrecognized_version", userAgent: "codex_cli_rs/invalid", wantStatus: http.StatusServiceUnavailable},
				{name: "non_codex_uses_regular_account", userAgent: "curl/8.0", fingerprint: true, regularAccount: true, wantStatus: http.StatusOK, wantAccountIDs: []int64{2}, wantModel: "gpt-5.5"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					pool := newPinnedCodexAccount(1, service.StatusActive, true, false)
					pool.Credentials["pool_mode"] = true
					pool.Extra = map[string]any{"codex_cli_only": true}
					accounts := []service.Account{pool}
					if tc.regularAccount {
						accounts = append(accounts, newPinnedCodexAccount(2, service.StatusActive, true, false))
					}
					upstream := &codexModelsPinnedHTTPUpstream{bodies: map[int64]string{
						1: `{"data":[{"id":"gpt-5.6"}]}`,
						2: `{"data":[{"id":"gpt-5.5"}]}`,
					}}
					h := newPinnedCodexTestHandler(accounts, upstream, 3)
					group := &service.Group{ID: 43, Platform: service.PlatformOpenAI}
					if route.fallback {
						// The pinned account is absent, so discovery must use the scheduler.
						group.CodexModelsManifestConfig = service.GroupCodexModelsManifestConfig{
							Enabled: true, AccountIDs: []int64{99}, FallbackToScheduler: true,
						}
					}
					recorder := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(recorder)
					c.Request = httptest.NewRequest(http.MethodGet, route.path, nil)
					c.Request.Header.Set("User-Agent", tc.userAgent)
					if tc.fingerprint {
						c.Request.Header.Set("X-Codex-Window-Id", "test-window")
					}
					c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{GroupID: &group.ID, Group: group})
					if route.ordinary {
						gateway := &GatewayHandler{openAIGatewayService: h.gatewayService, maxAccountSwitches: 3}
						gateway.Models(c)
					} else {
						h.CodexModels(c)
					}

					require.Equal(t, tc.wantStatus, recorder.Code, recorder.Body.String())
					require.Equal(t, tc.wantAccountIDs, upstream.accountIDs())
					if tc.wantStatus == http.StatusOK {
						if route.ordinary {
							require.Equal(t, []string{tc.wantModel}, ordinaryPinnedModelIDs(t, recorder))
						} else {
							require.Equal(t, []string{tc.wantModel}, codexHandlerManifestSlugs(t, recorder))
						}
					} else {
						require.Contains(t, recorder.Body.String(), "No available OpenAI")
					}
				})
			}
		})
	}
}
