//go:build unit

package service

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/stretchr/testify/require"
)

func TestIsOfficialAnthropicAPIBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		want    bool
	}{
		{name: "empty defaults to official", baseURL: "", want: true},
		{name: "whitespace defaults to official", baseURL: "   ", want: true},
		{name: "official https", baseURL: "https://api.anthropic.com", want: true},
		{name: "official trailing slash", baseURL: "https://api.anthropic.com/", want: true},
		{name: "official with port", baseURL: "https://api.anthropic.com:443", want: true},
		{name: "official with custom port and path", baseURL: "https://api.anthropic.com:8443/v1", want: true},
		{name: "official uppercase with trailing dot", baseURL: "HTTPS://API.ANTHROPIC.COM.", want: true},
		{name: "third party relay", baseURL: "https://cc-relay.example.com", want: false},
		{name: "third party relay with path", baseURL: "https://relay.example.com/anthropic", want: false},
		{name: "lookalike suffix host", baseURL: "https://api.anthropic.com.evil.example", want: false},
		{name: "lookalike prefix host", baseURL: "https://not-api.anthropic.com", want: false},
		{name: "subdomain", baseURL: "https://sub.api.anthropic.com", want: false},
		{name: "cloudflare ai gateway", baseURL: "https://gateway.ai.cloudflare.com/v1/acc/gw/anthropic", want: false},
		{name: "missing scheme", baseURL: "api.anthropic.com", want: false},
		{name: "invalid url", baseURL: "://bad-url", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, isOfficialAnthropicAPIBaseURL(tt.baseURL))
		})
	}
}

func TestClaudeAccountTestAPIKeyUsesStandardAPI(t *testing.T) {
	for _, tt := range []struct {
		name        string
		credentials map[string]any
	}{
		{name: "explicit official base_url", credentials: map[string]any{"base_url": "https://api.anthropic.com"}},
		{name: "default empty base_url", credentials: map[string]any{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account := &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: tt.credentials}
			payload, err := createClaudeAccountTestPayload(account, "claude-fable-5-2")
			require.NoError(t, err)
			require.Equal(t, "claude-fable-5-2", payload["model"])
			require.Equal(t, true, payload["stream"])
			require.Equal(t, 128, payload["max_tokens"])
			require.NotContains(t, payload, "system")
			require.NotContains(t, payload, "metadata")
			require.NotContains(t, payload, "temperature")
			encoded, err := json.Marshal(payload)
			require.NoError(t, err)
			require.NotContains(t, string(encoded), "Claude Code")
			require.NotContains(t, string(encoded), "cache_control")

			req, err := http.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
			require.NoError(t, err)
			require.NoError(t, (&AccountTestService{}).applyClaudeAccountTestHeaders(req, account, "test-api-key", "claude-sonnet-4-6"))
			require.Equal(t, "application/json", req.Header.Get("Content-Type"))
			require.Equal(t, "2023-06-01", req.Header.Get("anthropic-version"))
			require.Equal(t, "test-api-key", req.Header.Get("x-api-key"))
			require.Empty(t, req.Header.Get("Authorization"))
			require.Empty(t, req.Header.Get("anthropic-beta"))
			require.Empty(t, req.Header.Get("X-App"))
			require.Empty(t, req.Header.Get("X-Stainless-Lang"))
			require.NotContains(t, req.Header.Get("User-Agent"), "claude-cli")
		})
	}
}

func TestClaudeAccountTestThirdPartyRelayAPIKeyPreservesClaudeCode(t *testing.T) {
	for _, baseURL := range []string{
		"https://cc-relay.example.com",
		"https://api.anthropic.com.evil.example",
	} {
		t.Run(baseURL, func(t *testing.T) {
			account := &Account{
				Platform:    PlatformAnthropic,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"base_url": baseURL},
			}
			payload, err := createClaudeAccountTestPayload(account, "claude-sonnet-4-6")
			require.NoError(t, err)
			require.Contains(t, payload, "metadata")
			require.Contains(t, payload, "system")
			encoded, err := json.Marshal(payload)
			require.NoError(t, err)
			require.Contains(t, string(encoded), claudeCodeSystemPrompt)

			req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/messages?beta=true", nil)
			require.NoError(t, err)
			require.NoError(t, (&AccountTestService{}).applyClaudeAccountTestHeaders(req, account, "relay-api-key", "claude-sonnet-4-6"))
			require.Equal(t, "relay-api-key", req.Header.Get("x-api-key"))
			require.Empty(t, req.Header.Get("Authorization"))
			require.Equal(t, claude.APIKeyBetaHeader, req.Header.Get("anthropic-beta"))
			for key, value := range claude.DefaultHeaders() {
				require.Equal(t, value, req.Header.Get(key))
			}

			// Verify a Claude Code-only relay (using the same validator as Sub2API's
			// claude_code_only group policy) accepts this probe.
			var decoded map[string]any
			require.NoError(t, json.Unmarshal(encoded, &decoded))
			require.True(t, NewClaudeCodeValidator().Validate(req, decoded))
		})
	}
}

func TestClaudeAccountTestOAuthPreservesClaudeCode(t *testing.T) {
	account := &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth}
	payload, err := createClaudeAccountTestPayload(account, "claude-fable-5-2")
	require.NoError(t, err)
	require.Contains(t, payload, "metadata")
	require.Contains(t, payload, "system")
	encoded, err := json.Marshal(payload)
	require.NoError(t, err)
	require.Contains(t, string(encoded), claudeCodeSystemPrompt)

	req, err := http.NewRequest(http.MethodPost, testClaudeAPIURL, nil)
	require.NoError(t, err)
	require.NoError(t, (&AccountTestService{}).applyClaudeAccountTestHeaders(req, account, "test-oauth-token", "claude-sonnet-4-6"))
	require.Equal(t, "Bearer test-oauth-token", req.Header.Get("Authorization"))
	require.Empty(t, req.Header.Get("x-api-key"))
	require.Equal(t, claude.DefaultBetaHeader, req.Header.Get("anthropic-beta"))
	for key, value := range claude.DefaultHeaders() {
		require.Equal(t, value, req.Header.Get(key))
	}
}

func TestClaudeAccountTestAPIKeyPreservesHeaderOverrides(t *testing.T) {
	t.Run("official api key", func(t *testing.T) {
		account := &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"base_url":                "https://api.anthropic.com",
			"header_override_enabled": true,
			"header_overrides":        map[string]any{"user-agent": "standard-api-test", "anthropic-beta": claude.BetaInterleavedThinking},
		}}
		req, err := http.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
		require.NoError(t, err)
		require.NoError(t, (&AccountTestService{}).applyClaudeAccountTestHeaders(req, account, "test-api-key", "claude-sonnet-4-6"))
		require.Equal(t, "standard-api-test", req.Header.Get("User-Agent"))
		require.Equal(t, claude.BetaInterleavedThinking, getHeaderRaw(req.Header, "anthropic-beta"))
		require.False(t, strings.Contains(getHeaderRaw(req.Header, "anthropic-beta"), claude.BetaClaudeCode))
	})

	t.Run("third party relay api key", func(t *testing.T) {
		account := &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"base_url":                "https://cc-relay.example.com",
			"header_override_enabled": true,
			"header_overrides":        map[string]any{"user-agent": "custom-relay-agent"},
		}}
		req, err := http.NewRequest(http.MethodPost, "https://cc-relay.example.com/v1/messages", nil)
		require.NoError(t, err)
		require.NoError(t, (&AccountTestService{}).applyClaudeAccountTestHeaders(req, account, "relay-api-key", "claude-sonnet-4-6"))
		require.Equal(t, "custom-relay-agent", req.Header.Get("User-Agent"))
		require.Equal(t, claude.APIKeyBetaHeader, getHeaderRaw(req.Header, "anthropic-beta"))
		require.Equal(t, "cli", req.Header.Get("X-App"))
	})
}

func TestClaudeConnectionTestUsesBetaPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, accountType, scope, action, model string
		override, wantBeta, wantError           string
		passthrough, mapped                     bool
	}{
		{name: "oauth filter", accountType: AccountTypeOAuth, scope: BetaPolicyScopeOAuth, action: BetaPolicyActionFilter,
			wantBeta: claude.BetaClaudeCode + "," + claude.BetaOAuth + "," + claude.BetaFineGrainedToolStreaming},
		{name: "relay block", accountType: AccountTypeAPIKey, scope: BetaPolicyScopeAPIKey, action: BetaPolicyActionBlock, wantError: "disabled for this model"},
		{name: "match before model mapping", accountType: AccountTypeAPIKey, scope: BetaPolicyScopeAPIKey, action: BetaPolicyActionBlock, mapped: true, wantError: "disabled for this model"},
		{name: "relay passthrough", accountType: AccountTypeAPIKey, scope: BetaPolicyScopeAll, action: BetaPolicyActionBlock, passthrough: true, wantBeta: claude.APIKeyBetaHeader},
		{name: "other scope", accountType: AccountTypeAPIKey, scope: BetaPolicyScopeOAuth, action: BetaPolicyActionBlock, wantBeta: claude.APIKeyBetaHeader},
		{name: "model fallback", accountType: AccountTypeAPIKey, scope: BetaPolicyScopeAll, action: BetaPolicyActionBlock, model: "claude-haiku-4-5", wantBeta: claude.APIKeyBetaHeader},
		{name: "account override wins over filter", accountType: AccountTypeAPIKey, scope: BetaPolicyScopeAll, action: BetaPolicyActionFilter,
			override: claude.BetaInterleavedThinking, wantBeta: claude.BetaInterleavedThinking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(BetaPolicySettings{Rules: []BetaPolicyRule{{
				BetaToken: claude.BetaInterleavedThinking, Scope: tc.scope, Action: tc.action,
				ModelWhitelist: []string{"claude-sonnet-*"}, FallbackAction: BetaPolicyActionPass,
				ErrorMessage: "disabled for this model",
			}}})
			require.NoError(t, err)
			account := &Account{ID: 104, Platform: PlatformAnthropic, Type: tc.accountType,
				Credentials: map[string]any{"api_key": "test", "access_token": "test", "base_url": "https://relay.example.com"},
			}
			if tc.mapped {
				account.Credentials["model_mapping"] = map[string]any{"claude-sonnet-4-6": "relay-model"}
				require.Equal(t, "relay-model", account.GetMappedModel("claude-sonnet-4-6"))
			}
			if tc.passthrough {
				account.Extra = map[string]any{"anthropic_passthrough": true}
			}
			if tc.override != "" {
				account.Credentials["header_override_enabled"] = true
				account.Credentials["header_overrides"] = map[string]any{"anthropic-beta": tc.override}
			}
			upstream := &anthropicHTTPUpstreamRecorder{resp: adaptiveCNAnthropicTestResponse()}
			svc := &AccountTestService{cfg: &config.Config{}, httpUpstream: upstream}
			svc.SetSettingService(NewSettingService(&betaPolicySettingRepoStub{values: map[string]string{
				SettingKeyBetaPolicySettings: string(raw),
			}}, svc.cfg))
			model := tc.model
			if model == "" {
				model = "claude-sonnet-4-6"
			}
			c, rec := newTestContext()
			err = svc.testClaudeAccountConnection(c, account, model)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				require.Contains(t, rec.Body.String(), tc.wantError)
				require.Nil(t, upstream.lastReq)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, tc.wantBeta, getHeaderRaw(upstream.lastReq.Header, "anthropic-beta"))
		})
	}
}

func TestAccountTestService_ClaudeConnectionTest_OfficialVsRelayEndToEnd(t *testing.T) {
	t.Run("official api key sends standard probe without claude code identity", func(t *testing.T) {
		account := &Account{
			ID:          101,
			Platform:    PlatformAnthropic,
			Type:        AccountTypeAPIKey,
			Concurrency: 1,
			Credentials: map[string]any{
				"api_key":  "sk-ant-official",
				"base_url": "https://api.anthropic.com",
			},
		}
		upstream := &anthropicHTTPUpstreamRecorder{resp: adaptiveCNAnthropicTestResponse()}
		svc := &AccountTestService{cfg: &config.Config{}, httpUpstream: upstream}
		c, rec := newTestContext()

		require.NoError(t, svc.testClaudeAccountConnection(c, account, "claude-sonnet-4-6"))
		require.Contains(t, rec.Body.String(), `"success":true`)
		require.NotNil(t, upstream.lastReq)
		require.Equal(t, "https://api.anthropic.com/v1/messages?beta=true", upstream.lastReq.URL.String())
		require.Equal(t, "sk-ant-official", upstream.lastReq.Header.Get("x-api-key"))
		require.Empty(t, upstream.lastReq.Header.Get("anthropic-beta"))
		require.Empty(t, upstream.lastReq.Header.Get("X-App"))
		require.NotContains(t, upstream.lastReq.Header.Get("User-Agent"), "claude-cli")
		require.NotContains(t, string(upstream.lastBody), claudeCodeSystemPrompt)
		require.NotContains(t, string(upstream.lastBody), "cache_control")
		require.NotContains(t, string(upstream.lastBody), "metadata")
	})

	t.Run("third party relay api key preserves claude code probe", func(t *testing.T) {
		account := &Account{
			ID:          102,
			Platform:    PlatformAnthropic,
			Type:        AccountTypeAPIKey,
			Concurrency: 1,
			Credentials: map[string]any{
				"api_key":  "sk-ant-relay",
				"base_url": "https://cc-relay.example.com",
			},
		}
		upstream := &anthropicHTTPUpstreamRecorder{resp: adaptiveCNAnthropicTestResponse()}
		svc := &AccountTestService{cfg: &config.Config{}, httpUpstream: upstream}
		c, rec := newTestContext()

		require.NoError(t, svc.testClaudeAccountConnection(c, account, "claude-sonnet-4-6"))
		require.Contains(t, rec.Body.String(), `"success":true`)
		require.NotNil(t, upstream.lastReq)
		require.Equal(t, "https://cc-relay.example.com/v1/messages?beta=true", upstream.lastReq.URL.String())
		require.Equal(t, "sk-ant-relay", upstream.lastReq.Header.Get("x-api-key"))
		require.Equal(t, claude.APIKeyBetaHeader, upstream.lastReq.Header.Get("anthropic-beta"))
		require.Equal(t, "cli", upstream.lastReq.Header.Get("X-App"))
		require.Contains(t, upstream.lastReq.Header.Get("User-Agent"), "claude-cli/")
		require.Contains(t, string(upstream.lastBody), claudeCodeSystemPrompt)

		var decoded map[string]any
		require.NoError(t, json.Unmarshal(upstream.lastBody, &decoded))
		require.True(t, NewClaudeCodeValidator().Validate(upstream.lastReq, decoded))
	})

	t.Run("oauth account preserves claude code probe", func(t *testing.T) {
		account := &Account{
			ID:          103,
			Platform:    PlatformAnthropic,
			Type:        AccountTypeOAuth,
			Concurrency: 1,
			Credentials: map[string]any{
				"access_token": "oauth-access-token",
			},
		}
		upstream := &anthropicHTTPUpstreamRecorder{resp: adaptiveCNAnthropicTestResponse()}
		svc := &AccountTestService{cfg: &config.Config{}, httpUpstream: upstream}
		c, rec := newTestContext()

		require.NoError(t, svc.testClaudeAccountConnection(c, account, "claude-sonnet-4-6"))
		require.Contains(t, rec.Body.String(), `"success":true`)
		require.NotNil(t, upstream.lastReq)
		require.Equal(t, testClaudeAPIURL, upstream.lastReq.URL.String())
		require.Equal(t, "Bearer oauth-access-token", upstream.lastReq.Header.Get("Authorization"))
		require.Equal(t, claude.DefaultBetaHeader, upstream.lastReq.Header.Get("anthropic-beta"))
		require.Equal(t, "cli", upstream.lastReq.Header.Get("X-App"))
		require.Contains(t, string(upstream.lastBody), claudeCodeSystemPrompt)
	})
}
