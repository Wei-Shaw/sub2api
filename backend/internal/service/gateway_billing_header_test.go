package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func TestSyncBillingHeaderVersion(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		userAgent string
		wantSub   string // substring expected in result
		unchanged bool   // expect body to remain the same
	}{
		{
			name:      "replaces cc_version and recomputes message-derived suffix",
			body:      `{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.81.df2; cc_entrypoint=cli; cch=00000;"},{"type":"text","text":"You are Claude Code.","cache_control":{"type":"ephemeral"}}],"messages":[]}`,
			userAgent: "claude-cli/2.1.22 (external, cli)",
			wantSub:   "cc_version=2.1.22." + computeClaudeCodeFingerprint([]byte(`{"messages":[]}`), "2.1.22"),
		},
		{
			name:      "no billing header in system",
			body:      `{"system":[{"type":"text","text":"You are Claude Code."}],"messages":[]}`,
			userAgent: "claude-cli/2.1.22",
			unchanged: true,
		},
		{
			name:      "no system field",
			body:      `{"messages":[]}`,
			userAgent: "claude-cli/2.1.22",
			unchanged: true,
		},
		{
			name:      "user-agent without version",
			body:      `{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.81; cc_entrypoint=cli; cch=00000;"}],"messages":[]}`,
			userAgent: "Mozilla/5.0",
			unchanged: true,
		},
		{
			name:      "empty user-agent",
			body:      `{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.81; cc_entrypoint=cli; cch=00000;"}],"messages":[]}`,
			userAgent: "",
			unchanged: true,
		},
		{
			name:      "version already matches",
			body:      `{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.22; cc_entrypoint=cli; cch=00000;"}],"messages":[]}`,
			userAgent: "claude-cli/2.1.22",
			unchanged: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := syncBillingHeaderVersion([]byte(tt.body), tt.userAgent)
			if tt.unchanged {
				assert.Equal(t, tt.body, string(result), "body should remain unchanged")
			} else {
				assert.Contains(t, string(result), tt.wantSub)
				// Ensure old semver is gone
				assert.NotContains(t, string(result), "cc_version=2.1.81")
			}
		})
	}
}

func TestSyncBillingHeaderVersion_RecomputesSuffixAndIsIdempotent(t *testing.T) {
	body := []byte(`{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.81.df2; cc_entrypoint=cli;"}],"messages":[{"role":"user","content":"hello world"}]}`)
	version := "2.1.22"
	result := syncBillingHeaderVersion(body, "claude-cli/"+version)
	require.Contains(t, gjson.GetBytes(result, "system.0.text").String(),
		"cc_version="+version+"."+computeClaudeCodeFingerprint(body, version)+";")
	require.Equal(t, string(result), string(syncBillingHeaderVersion(result, "claude-cli/"+version)))
	require.JSONEq(t, gjson.GetBytes(body, "messages").Raw, gjson.GetBytes(result, "messages").Raw)
}

func TestSyncBillingHeaderVersion_UnicodeSuffix(t *testing.T) {
	for _, initialVersion := range []string{"2.1.81.df2", "2.1.283.000", "2.1.283.c7e"} {
		t.Run(initialVersion, func(t *testing.T) {
			body := []byte(`{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=` + initialVersion + `; cc_entrypoint=cli;"},{"type":"text","text":"Keep this prompt."}],"messages":[{"role":"user","content":"这是一个用于验证中文指纹计算的测试消息，请保持一致。"}],"unknown":{"keep":true}}`)
			result := syncBillingHeaderVersion(body, "claude-cli/2.1.283")
			// Node.js reference output; do not derive this from the helper under test.
			require.Equal(t, "x-anthropic-billing-header: cc_version=2.1.283.c7e; cc_entrypoint=cli;", gjson.GetBytes(result, "system.0.text").String())
			require.Equal(t, result, syncBillingHeaderVersion(result, "claude-cli/2.1.283"))
			if initialVersion == "2.1.283.c7e" {
				require.Equal(t, body, result)
			}
			for _, path := range []string{"messages", "system.1", "unknown"} {
				require.Equal(t, gjson.GetBytes(body, path).Raw, gjson.GetBytes(result, path).Raw)
			}
		})
	}
}

func TestBuildOAuthRequest_BillingMatchesWireUserAgent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, endpoint := range []string{"messages", "count_tokens"} {
		for _, tc := range []struct {
			name      string
			mimic     bool
			identity  bool
			disableFP bool
		}{
			{name: "mimic_overrides_cached_version", mimic: true, identity: true},
			{name: "mimic_without_identity", mimic: true},
			{name: "mimic_with_fingerprint_disabled", mimic: true, identity: true, disableFP: true},
			{name: "passthrough_uses_cached_version", identity: true},
		} {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				resetGatewayForwardingSettingsCacheForTest(t)
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				body := []byte(`{"model":"claude-haiku-4-5","system":[{"type":"text","text":""}],"messages":[{"role":"user","content":"这是一个用于验证中文指纹计算的测试消息，请保持一致。"}]}`)
				billing, err := buildBillingAttributionText(body, "2.1.81")
				require.NoError(t, err)
				body, err = sjson.SetBytes(body, "system.0.text", billing)
				require.NoError(t, err)

				cfg := &config.Config{}
				svc := &GatewayService{cfg: cfg}
				cachedUA := "claude-cli/2.9.0 (external, cli)"
				if tc.identity {
					svc.identityService = NewIdentityService(&stubIdentityCache{fingerprint: &Fingerprint{
						UserAgent: cachedUA, ClientID: "test-client", UpdatedAt: time.Now().Unix(),
					}})
				}
				if tc.disableFP {
					svc.settingService = NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{
						SettingKeyEnableFingerprintUnification: "false",
					}}, cfg)
				}
				account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
				var req *http.Request
				var wireBody []byte
				if endpoint == "messages" {
					req, wireBody, err = svc.buildUpstreamRequest(context.Background(), c, account,
						body, "test-token", "oauth", "claude-haiku-4-5", false, tc.mimic)
				} else {
					req, wireBody, err = svc.buildCountTokensRequest(context.Background(), c, account,
						body, "test-token", "oauth", "claude-haiku-4-5", tc.mimic)
				}
				require.NoError(t, err)
				defer func() { require.NoError(t, req.Body.Close()) }()
				wantUA := cachedUA
				if tc.mimic {
					wantUA = claude.DefaultHeaders()["User-Agent"]
				}
				require.Equal(t, wantUA, getHeaderRaw(req.Header, "User-Agent"))
				version := ExtractCLIVersion(wantUA)
				require.Contains(t, gjson.GetBytes(wireBody, "system.0.text").String(),
					"cc_version="+version+"."+computeClaudeCodeFingerprint(wireBody, version)+";")
				if !tc.mimic {
					// Independently calculated with Node.js for the cached 2.9.0 UA.
					require.Contains(t, gjson.GetBytes(wireBody, "system.0.text").String(), "cc_version=2.9.0.ac8;")
				}
				actualBody, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.Equal(t, wireBody, actualBody)
			})
		}
	}
}

func TestBuildRequest_OAuthSanitizesThirdPartyDesktopMarkers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const desktop3pUA = "claude-cli/2.1.330 (external, claude-desktop-3p, agent-sdk/0.3.330)"
	const rawBody = `{"model":"claude-sonnet-4-5","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.330.abc; cc_entrypoint=claude-desktop-3p; cch=00000;"},{"type":"text","text":"Keep claude-desktop-3p in prompt"}],"messages":[{"role":"user","content":"hello"}]}`

	build := func(t *testing.T, svc *GatewayService, endpoint string, account *Account, token, tokenType, ua, body string) (*http.Request, []byte) {
		t.Helper()
		reqPath := "/v1/messages"
		if endpoint == "count_tokens" {
			reqPath = "/v1/messages/count_tokens"
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, reqPath, nil)
		c.Request.Header.Set("User-Agent", ua)
		var (
			req      *http.Request
			wireBody []byte
			err      error
		)
		if endpoint == "messages" {
			req, wireBody, err = svc.buildUpstreamRequest(context.Background(), c, account,
				[]byte(body), token, tokenType, "claude-sonnet-4-5", false, false)
		} else {
			req, wireBody, err = svc.buildCountTokensRequest(context.Background(), c, account,
				[]byte(body), token, tokenType, "claude-sonnet-4-5", false)
		}
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, req.Body.Close()) })
		return req, wireBody
	}

	for _, endpoint := range []string{"messages", "count_tokens"} {
		for _, disableFP := range []bool{false, true} {
			name := endpoint + "/fp_enabled"
			if disableFP {
				name = endpoint + "/fp_disabled"
			}
			t.Run(name, func(t *testing.T) {
				resetGatewayForwardingSettingsCacheForTest(t)
				cfg := &config.Config{}
				cache := &stubIdentityCache{}
				svc := &GatewayService{
					cfg:             cfg,
					identityService: NewIdentityService(cache),
				}
				if disableFP {
					svc.settingService = NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{
						SettingKeyEnableFingerprintUnification: "false",
					}}, cfg)
				}
				account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
				req, wireBody := build(t, svc, endpoint, account, "test-token", "oauth", desktop3pUA, rawBody)

				gotUA := getHeaderRaw(req.Header, "User-Agent")
				require.NotContains(t, gotUA, "claude-desktop-3p")
				if disableFP {
					require.Equal(t, "claude-cli/2.1.330 (external, cli)", gotUA)
				} else {
					require.Equal(t, defaultFingerprint().UserAgent, gotUA)
				}
				require.NotContains(t, cache.lastSet.UserAgent, "claude-desktop-3p")

				billingText := gjson.GetBytes(wireBody, "system.0.text").String()
				if disableFP {
					require.Contains(t, billingText, "cc_version=2.1.330.abc;")
				} else {
					ver := ExtractCLIVersion(gotUA)
					require.Contains(t, billingText, "cc_version="+ver+"."+computeClaudeCodeFingerprint(wireBody, ver)+";")
				}
				require.Contains(t, billingText, "cc_entrypoint=cli;")
				require.NotContains(t, billingText, "claude-desktop-3p")
				require.Equal(t, "Keep claude-desktop-3p in prompt", gjson.GetBytes(wireBody, "system.1.text").String())
			})
		}

		t.Run(endpoint+"/fp_disabled_malformed_3p_version_syncs_billing", func(t *testing.T) {
			resetGatewayForwardingSettingsCacheForTest(t)
			cfg := &config.Config{}
			svc := &GatewayService{
				cfg: cfg,
				settingService: NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{
					SettingKeyEnableFingerprintUnification: "false",
				}}, cfg),
			}
			account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
			malformedBody := `{"model":"claude-sonnet-4-5","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.9.0.abc; cc_entrypoint=claude-desktop-3p"}],"messages":[{"role":"user","content":"hello"}]}`

			req, wireBody := build(t, svc, endpoint, account, "test-token", "oauth",
				"claude-cli/2.9.0-local (external, claude-desktop-3p)", malformedBody)

			wantUA := claude.DefaultUserAgent()
			wantVer := ExtractCLIVersion(wantUA)
			require.Equal(t, wantUA, getHeaderRaw(req.Header, "User-Agent"))
			billingText := gjson.GetBytes(wireBody, "system.0.text").String()
			require.Contains(t, billingText, "cc_version="+wantVer+"."+computeClaudeCodeFingerprint(wireBody, wantVer)+";")
			require.Contains(t, billingText, "cc_entrypoint=cli")
			require.NotContains(t, billingText, "claude-desktop-3p")
		})
	}

	t.Run("oauth_keeps_first_party_vscode_entrypoint", func(t *testing.T) {
		resetGatewayForwardingSettingsCacheForTest(t)
		svc := &GatewayService{cfg: &config.Config{}}
		account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
		vscodeBody := `{"model":"claude-sonnet-4-5","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.330.abc; cc_entrypoint=claude-vscode;"}],"messages":[{"role":"user","content":"hello"}]}`
		req, wireBody := build(t, svc, "messages", account, "test-token", "oauth",
			"claude-cli/2.1.330 (external, claude-vscode)", vscodeBody)

		require.Equal(t, "claude-cli/2.1.330 (external, claude-vscode)", getHeaderRaw(req.Header, "User-Agent"))
		require.Contains(t, gjson.GetBytes(wireBody, "system.0.text").String(), "cc_entrypoint=claude-vscode;")
	})

	t.Run("apikey_preserves_third_party_markers", func(t *testing.T) {
		resetGatewayForwardingSettingsCacheForTest(t)
		svc := &GatewayService{cfg: &config.Config{}}
		account := &Account{ID: 2, Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
		req, wireBody := build(t, svc, "messages", account, "sk-ant-test", "apikey", desktop3pUA, rawBody)

		require.Equal(t, desktop3pUA, getHeaderRaw(req.Header, "User-Agent"))
		require.Contains(t, gjson.GetBytes(wireBody, "system.0.text").String(), "cc_entrypoint=claude-desktop-3p;")
	})
}
