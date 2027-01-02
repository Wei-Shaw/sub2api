package routes

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func claudeCodeVersionSettings() *service.SettingService {
	return service.NewSettingService(&channelMonitorRouteSettingRepoStub{values: map[string]string{
		service.SettingKeyMinClaudeCodeVersion: "2.1.60",
		service.SettingKeyMaxClaudeCodeVersion: "2.1.80",
	}}, &config.Config{})
}

func TestGatewayRoutesClaudeCodeVersion(t *testing.T) {
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20}}
	settings := claudeCodeVersionSettings()
	for _, platform := range []string{service.PlatformAnthropic, service.PlatformOpenAI, service.PlatformComposite} {
		router := newGatewayRoutesTestRouterWithSettings(cfg, settings, platform)
		for _, tc := range []struct{ method, path string }{
			{"POST", "/v1/messages"}, {"POST", "/antigravity/v1/messages"},
			{"POST", "/v1/chat/completions"}, {"POST", "/chat/completions"},
			{"POST", "/v1/responses"}, {"POST", "/responses"},
			{"GET", "/v1/responses"}, {"GET", "/responses"},
		} {
			t.Run(platform+"/"+tc.method+tc.path, func(t *testing.T) {
				var body io.Reader
				if tc.method == http.MethodPost {
					body = strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":1}`)
				}
				req := httptest.NewRequest(tc.method, tc.path, body)
				req.Header.Set("User-Agent", "claude-cli/2.1.9 (external, cli)")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
				var result struct {
					Type  string
					Error struct{ Type, Message string }
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
				require.Equal(t, "invalid_request_error", result.Error.Type)
				require.Contains(t, result.Error.Message, "below the minimum required version (2.1.60)")
				if strings.HasSuffix(tc.path, "/messages") {
					require.Equal(t, "error", result.Type)
				} else {
					require.Empty(t, result.Type)
				}
			})
		}
	}
}

func TestGatewayRoutesClaudeCodeVersionExemptions(t *testing.T) {
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20}}
	router := newGatewayRoutesTestRouterWithSettings(cfg, claudeCodeVersionSettings(), service.PlatformComposite)
	for _, path := range []string{"/v1/messages/count_tokens", "/messages/count_tokens", "/antigravity/v1/messages/count_tokens", "/v1/models"} {
		method := http.MethodPost
		if path == "/v1/models" {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, path, strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":1}`))
		req.Header.Set("User-Agent", "claude-cli/2.1.9")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if method == http.MethodGet {
			require.Equal(t, http.StatusOK, w.Code, path)
		} else {
			// The test router supplies a key without a user. Reaching CountTokens
			// means the old client passed the version gate.
			require.Contains(t, w.Body.String(), "User context not found", path)
		}
	}
}

func TestClaudeCodeVersionCheckBodyErrors(t *testing.T) {
	check := middleware.ClaudeCodeVersionCheck(claudeCodeVersionSettings(), 1024)
	for _, tc := range []struct {
		name string
		want int
	}{
		{"cancelled", 499},
		{"memory limit", http.StatusServiceUnavailable},
		{"body limit", http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			ctx := t.Context()
			switch tc.want {
			case 499:
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case http.StatusServiceUnavailable:
				var release func()
				ctx, release = httputil.WithRequestBodyMemoryBudget(ctx, httputil.NewBodyMemoryBudget(32))
				defer release()
			}
			c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(strings.Repeat("x", 1025)))
			c.Request.Header.Set("User-Agent", "claude-cli/2.1.9")
			check(func(*gin.Context) { t.Fatal("unexpected dispatch") })(c)
			require.True(t, c.IsAborted())
			require.Equal(t, tc.want, c.Writer.Status())
		})
	}
}

func TestClaudeCodeVersionCheckPreservesIdentityAndBody(t *testing.T) {
	check := middleware.ClaudeCodeVersionCheck(claudeCodeVersionSettings(), 1<<20)
	const body = `{"model":"claude-sonnet-4-5","messages":[],"system":[{"text":"You are Claude Code, Anthropic's official CLI for Claude."}],"metadata":{"user_id":"user_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa_account__session_aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"}}`
	for _, tc := range []struct {
		name, path, ua        string
		fullHeaders, rejected bool
	}{
		{"minimum", "/v1/responses", "claude-cli/2.1.60", false, false},
		{"maximum", "/v1/chat/completions", "claude-cli/2.1.80", false, false},
		{"above maximum", "/v1/responses", "claude-cli/2.1.100", false, true},
		{"other client", "/v1/chat/completions", "codex_cli_rs/0.1.0", false, false},
		{"unrecognized UA", "/v1/responses", "claude-cli/unknown", false, false},
		{"messages requires more than UA", "/v1/messages", "claude-cli/2.1.100", false, false},
		{"messages strict match", "/v1/messages", "claude-cli/2.1.100", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(body))
			c.Request.Header.Set("User-Agent", tc.ua)
			if tc.fullHeaders {
				c.Request.Header.Set("X-App", "cli")
				c.Request.Header.Set("Anthropic-Beta", "test")
				c.Request.Header.Set("Anthropic-Version", "2023-06-01")
			}
			called := false
			check(func(c *gin.Context) {
				called = true
				got, err := io.ReadAll(c.Request.Body)
				require.NoError(t, err)
				require.Equal(t, body, string(got))
			})(c)
			require.Equal(t, !tc.rejected, called)
			require.Equal(t, tc.rejected, c.IsAborted())
			require.False(t, service.IsClaudeCodeClient(c.Request.Context()))
			require.Empty(t, service.GetClaudeCodeVersion(c.Request.Context()))
			if tc.rejected {
				require.Equal(t, http.StatusBadRequest, w.Code)
				require.Contains(t, w.Body.String(), "exceeds the maximum allowed version (2.1.80)")
			}
		})
	}
}
