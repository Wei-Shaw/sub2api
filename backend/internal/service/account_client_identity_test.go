package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAccount_IsClientIdentitySpoofEligible(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		account  *Account
		expected bool
	}{
		{name: "nil", account: nil, expected: false},
		{name: "anthropic apikey", account: &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey}, expected: true},
		{name: "openai apikey", account: &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, expected: true},
		{name: "deepseek apikey", account: &Account{Platform: PlatformDeepseek, Type: AccountTypeAPIKey}, expected: true},
		{name: "anthropic oauth", account: &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth}, expected: false},
		{name: "anthropic setup-token", account: &Account{Platform: PlatformAnthropic, Type: AccountTypeSetupToken}, expected: false},
		{name: "anthropic service_account", account: &Account{Platform: PlatformAnthropic, Type: AccountTypeServiceAccount}, expected: false},
		{name: "anthropic bedrock", account: &Account{Platform: PlatformAnthropic, Type: AccountTypeBedrock}, expected: false},
		{name: "openai oauth", account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, expected: false},
		{name: "grok oauth", account: &Account{Platform: PlatformGrok, Type: AccountTypeOAuth}, expected: false},
		{name: "gemini apikey", account: &Account{Platform: PlatformGemini, Type: AccountTypeAPIKey}, expected: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.expected, tc.account.IsClientIdentitySpoofEligible())
		})
	}
}

func TestNormalizeClientIdentityCredentials(t *testing.T) {
	t.Parallel()

	t.Run("noop when absent", func(t *testing.T) {
		creds := map[string]any{"api_key": "sk-test"}
		require.NoError(t, NormalizeClientIdentityCredentials(creds))
		require.Equal(t, map[string]any{"api_key": "sk-test"}, creds)
	})

	t.Run("claude_code valid with and without version", func(t *testing.T) {
		creds := map[string]any{
			credKeyClientIdentityPreset:  "  CLAUDE_CODE ",
			credKeyClientIdentityVersion: " 2.1.400 ",
		}
		require.NoError(t, NormalizeClientIdentityCredentials(creds))
		require.Equal(t, "claude_code", creds[credKeyClientIdentityPreset])
		require.Equal(t, "2.1.400", creds[credKeyClientIdentityVersion])

		credsDefault := map[string]any{
			credKeyClientIdentityPreset: "claude_code",
		}
		require.NoError(t, NormalizeClientIdentityCredentials(credsDefault))
		require.Equal(t, "claude_code", credsDefault[credKeyClientIdentityPreset])
		require.Equal(t, "", credsDefault[credKeyClientIdentityVersion])
	})

	t.Run("claude_code invalid version rejected", func(t *testing.T) {
		creds := map[string]any{
			credKeyClientIdentityPreset:  "claude_code",
			credKeyClientIdentityVersion: "2.1\r\nX-Inject: 1",
		}
		require.Error(t, NormalizeClientIdentityCredentials(creds))
	})

	t.Run("codex_cli valid and invalid version", func(t *testing.T) {
		creds := map[string]any{
			credKeyClientIdentityPreset:  "codex_cli",
			credKeyClientIdentityVersion: "0.147.0-alpha.4",
		}
		require.NoError(t, NormalizeClientIdentityCredentials(creds))
		require.Equal(t, "codex_cli", creds[credKeyClientIdentityPreset])
		require.Equal(t, "0.147.0-alpha.4", creds[credKeyClientIdentityVersion])

		bad := map[string]any{
			credKeyClientIdentityPreset:  "codex_cli",
			credKeyClientIdentityVersion: "not-a-version",
		}
		require.Error(t, NormalizeClientIdentityCredentials(bad))
	})

	t.Run("custom validation", func(t *testing.T) {
		creds := map[string]any{
			credKeyClientIdentityPreset:    "custom",
			credKeyClientIdentityUserAgent: "  MyRelayClient/1.2.3  ",
			credKeyClientIdentityVersion:   "ignored",
		}
		require.NoError(t, NormalizeClientIdentityCredentials(creds))
		require.Equal(t, "custom", creds[credKeyClientIdentityPreset])
		require.Equal(t, "MyRelayClient/1.2.3", creds[credKeyClientIdentityUserAgent])
		require.Equal(t, "", creds[credKeyClientIdentityVersion])

		// empty custom UA rejected
		require.Error(t, NormalizeClientIdentityCredentials(map[string]any{
			credKeyClientIdentityPreset:    "custom",
			credKeyClientIdentityUserAgent: "   ",
		}))

		// control byte rejected
		require.Error(t, NormalizeClientIdentityCredentials(map[string]any{
			credKeyClientIdentityPreset:    "custom",
			credKeyClientIdentityUserAgent: "bad\nua",
		}))

		// over length rejected
		require.Error(t, NormalizeClientIdentityCredentials(map[string]any{
			credKeyClientIdentityPreset:    "custom",
			credKeyClientIdentityUserAgent: strings.Repeat("a", maxClientIdentityUserAgentLength+1),
		}))
	})

	t.Run("explicit empty preset preserves empty strings for bulk JSONB clear", func(t *testing.T) {
		creds := map[string]any{
			credKeyClientIdentityPreset:    "",
			credKeyClientIdentityVersion:   "1.0.0",
			credKeyClientIdentityUserAgent: "old-ua",
		}
		require.NoError(t, NormalizeClientIdentityCredentials(creds))
		require.Equal(t, "", creds[credKeyClientIdentityPreset])
		require.Equal(t, "", creds[credKeyClientIdentityVersion])
		require.Equal(t, "", creds[credKeyClientIdentityUserAgent])

		// Even when bulk payload only sends preset="", sub-keys are cleared for JSONB merge.
		minimalClear := map[string]any{
			credKeyClientIdentityPreset: "",
		}
		require.NoError(t, NormalizeClientIdentityCredentials(minimalClear))
		require.Equal(t, "", minimalClear[credKeyClientIdentityPreset])
		require.Equal(t, "", minimalClear[credKeyClientIdentityVersion])
		require.Equal(t, "", minimalClear[credKeyClientIdentityUserAgent])

		// Switching preset without mentioning the other sub-key clears the stale sub-key.
		switchToCustom := map[string]any{
			credKeyClientIdentityPreset:    "custom",
			credKeyClientIdentityUserAgent: "Relay/1.0",
		}
		require.NoError(t, NormalizeClientIdentityCredentials(switchToCustom))
		require.Equal(t, "", switchToCustom[credKeyClientIdentityVersion])

		switchToCodex := map[string]any{
			credKeyClientIdentityPreset: "codex_cli",
		}
		require.NoError(t, NormalizeClientIdentityCredentials(switchToCodex))
		require.Equal(t, "", switchToCodex[credKeyClientIdentityUserAgent])
	})

	t.Run("unsupported preset rejected", func(t *testing.T) {
		require.Error(t, NormalizeClientIdentityCredentials(map[string]any{
			credKeyClientIdentityPreset: "unknown_preset",
		}))
	})
}

func TestAnthropicAPIKey_ClientIdentitySpoofing_BuildUpstreamRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)

	gw := &GatewayService{
		cfg: &config.Config{},
	}

	makeGinContext := func(headers map[string]string) *gin.Context {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		c.Request = req
		return c
	}

	body := []byte(`{"model":"claude-sonnet-4-6","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)

	t.Run("claude_code preset injects consistent companion headers (stream and non-stream)", func(t *testing.T) {
		account := &Account{
			ID:       101,
			Platform: PlatformAnthropic,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                    "sk-ant-test",
				credKeyClientIdentityPreset:  "claude_code",
				credKeyClientIdentityVersion: "2.1.400",
			},
		}

		// Stream request with conflicting inbound headers (e.g. Python SDK + Codex originator)
		cStream := makeGinContext(map[string]string{
			"User-Agent":                  "curl/8.5.0",
			"X-Stainless-Lang":            "python",
			"X-Stainless-Package-Version": "0.1.0",
			"Originator":                  "codex_cli_rs",
			"Version":                     "0.144.1",
		})
		reqStream, _, err := gw.buildUpstreamRequest(context.Background(), cStream, account, body, "sk-ant-test", "api_key", "claude-sonnet-4-6", true, false)
		require.NoError(t, err)
		require.Equal(t, "claude-cli/2.1.400 (external, cli)", getHeaderCaseInsensitive(reqStream.Header, "User-Agent"))
		require.Equal(t, "js", getHeaderCaseInsensitive(reqStream.Header, "X-Stainless-Lang"))
		// x-stainless-package-version 必须是 @anthropic-ai/sdk 版本（来自 claude.DefaultHeaders()），绝不能误填成 CLI 版本
		require.Equal(t, claude.DefaultHeaders()["X-Stainless-Package-Version"], getHeaderCaseInsensitive(reqStream.Header, "X-Stainless-Package-Version"))
		require.Equal(t, "cli", getHeaderCaseInsensitive(reqStream.Header, "x-app"))
		require.Equal(t, "application/json", getHeaderCaseInsensitive(reqStream.Header, "Accept"))
		require.Equal(t, "2023-06-01", getHeaderCaseInsensitive(reqStream.Header, "anthropic-version"))
		require.Equal(t, "stream", getHeaderCaseInsensitive(reqStream.Header, "x-stainless-helper-method"))
		require.Empty(t, getHeaderCaseInsensitive(reqStream.Header, "Originator"))
		require.Empty(t, getHeaderCaseInsensitive(reqStream.Header, "Version"))
		require.Equal(t, "claude-cli/2.1.400 (external, cli)", GetActualOutboundUserAgent(cStream))

		// Non-stream request strips inbound x-stainless-helper-method
		cNonStream := makeGinContext(map[string]string{
			"User-Agent":                "curl/8.5.0",
			"x-stainless-helper-method": "stream",
		})
		reqNonStream, _, err := gw.buildUpstreamRequest(context.Background(), cNonStream, account, body, "sk-ant-test", "api_key", "claude-sonnet-4-6", false, false)
		require.NoError(t, err)
		require.Equal(t, "claude-cli/2.1.400 (external, cli)", getHeaderCaseInsensitive(reqNonStream.Header, "User-Agent"))
		require.Empty(t, getHeaderCaseInsensitive(reqNonStream.Header, "x-stainless-helper-method"))
	})

	t.Run("claude_code preset follows default runtime version when version empty", func(t *testing.T) {
		account := &Account{
			ID:       102,
			Platform: PlatformAnthropic,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                   "sk-ant-test",
				credKeyClientIdentityPreset: "claude_code",
			},
		}
		c := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		req, _, err := gw.buildUpstreamRequest(context.Background(), c, account, body, "sk-ant-test", "api_key", "claude-sonnet-4-6", false, false)
		require.NoError(t, err)
		require.Equal(t, claude.DefaultUserAgent(), getHeaderCaseInsensitive(req.Header, "User-Agent"))
	})

	t.Run("header_overrides still takes final precedence over client identity preset", func(t *testing.T) {
		account := &Account{
			ID:       103,
			Platform: PlatformAnthropic,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                    "sk-ant-test",
				credKeyClientIdentityPreset:  "claude_code",
				credKeyClientIdentityVersion: "2.1.400",
				credKeyHeaderOverrideEnabled: true,
				credKeyHeaderOverrides: map[string]any{
					"x-stainless-os": "MacOS",
					"user-agent":     "override-ua/9.9.9",
				},
			},
		}
		c := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		req, _, err := gw.buildUpstreamRequest(context.Background(), c, account, body, "sk-ant-test", "api_key", "claude-sonnet-4-6", false, false)
		require.NoError(t, err)
		require.Equal(t, "MacOS", getHeaderCaseInsensitive(req.Header, "X-Stainless-OS"))
		require.Equal(t, "override-ua/9.9.9", getHeaderCaseInsensitive(req.Header, "User-Agent"))
		require.Equal(t, "override-ua/9.9.9", GetActualOutboundUserAgent(c))
	})

	t.Run("unconfigured api_key keeps passthrough behavior", func(t *testing.T) {
		account := &Account{
			ID:       104,
			Platform: PlatformAnthropic,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key": "sk-ant-test",
			},
		}
		c := makeGinContext(map[string]string{"User-Agent": "my-terminal-client/3.2.1"})
		req, _, err := gw.buildUpstreamRequest(context.Background(), c, account, body, "sk-ant-test", "api_key", "claude-sonnet-4-6", false, false)
		require.NoError(t, err)
		require.Equal(t, "my-terminal-client/3.2.1", getHeaderCaseInsensitive(req.Header, "User-Agent"))
		require.Equal(t, "my-terminal-client/3.2.1", GetActualOutboundUserAgent(c))
	})

	t.Run("oauth account ignores client_identity_preset", func(t *testing.T) {
		account := &Account{
			ID:       105,
			Platform: PlatformAnthropic,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"access_token":                 "oauth-tok",
				credKeyClientIdentityPreset:    "custom",
				credKeyClientIdentityUserAgent: "should-not-apply",
			},
		}
		c := makeGinContext(map[string]string{"User-Agent": "claude-cli/2.1.321 (external, cli)"})
		req, _, err := gw.buildUpstreamRequest(context.Background(), c, account, body, "oauth-tok", "oauth", "claude-sonnet-4-6", false, false)
		require.NoError(t, err)
		require.Equal(t, "claude-cli/2.1.321 (external, cli)", getHeaderCaseInsensitive(req.Header, "User-Agent"))
	})

	t.Run("anthropic passthrough path applies preset", func(t *testing.T) {
		account := &Account{
			ID:       106,
			Platform: PlatformAnthropic,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                    "sk-ant-test",
				credKeyClientIdentityPreset:  "claude_code",
				credKeyClientIdentityVersion: "2.1.350",
			},
		}
		c := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		streamBody := []byte(`{"model":"claude-sonnet-4-6","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)
		req, _, err := gw.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, streamBody, "sk-ant-test")
		require.NoError(t, err)
		require.Equal(t, "claude-cli/2.1.350 (external, cli)", getHeaderCaseInsensitive(req.Header, "User-Agent"))
		require.Equal(t, "stream", getHeaderCaseInsensitive(req.Header, "x-stainless-helper-method"))
		require.Equal(t, "claude-cli/2.1.350 (external, cli)", GetActualOutboundUserAgent(c))
	})
}

func TestOpenAIAPIKey_ClientIdentitySpoofing_AllPathsAndPriority(t *testing.T) {
	gin.SetMode(gin.TestMode)

	makeGinContext := func(headers map[string]string) *gin.Context {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		c.Request = req
		return c
	}

	body := []byte(`{"model":"gpt-5.2","input":"hello"}`)

	t.Run("codex_cli preset pairs UA, originator, version and beats global ForceCodexCLI", func(t *testing.T) {
		svc := &OpenAIGatewayService{
			cfg: &config.Config{
				Gateway: config.GatewayConfig{
					ForceCodexCLI: true,
				},
			},
		}
		account := &Account{
			ID:       201,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                    "sk-openai-test",
				"base_url":                   "https://api.openai.com",
				credKeyClientIdentityPreset:  "codex_cli",
				credKeyClientIdentityVersion: "0.145.2",
			},
		}
		c := makeGinContext(map[string]string{
			"User-Agent": "curl/8.5.0",
			"Originator": "wrong_originator",
		})
		req, err := svc.buildUpstreamRequest(context.Background(), c, account, body, "sk-openai-test", true, "", false)
		require.NoError(t, err)
		expectedUA := openai.CodexDefaultOriginator + "/0.145.2" + codexCLIUserAgentSuffix
		require.Equal(t, expectedUA, req.Header.Get("User-Agent"))
		require.Equal(t, openai.CodexDefaultOriginator, req.Header.Get("Originator"))
		require.Equal(t, "0.145.2", req.Header.Get("Version"))
		require.Equal(t, expectedUA, GetActualOutboundUserAgent(c))
	})

	t.Run("custom preset beats global ForceCodexCLI on HTTP, passthrough and WS", func(t *testing.T) {
		svc := &OpenAIGatewayService{
			cfg: &config.Config{
				Gateway: config.GatewayConfig{
					ForceCodexCLI: true,
				},
			},
		}
		account := &Account{
			ID:       202,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                      "sk-openai-test",
				"base_url":                     "https://api.openai.com",
				credKeyClientIdentityPreset:    "custom",
				credKeyClientIdentityUserAgent: "MyCustomRelay/2.0",
			},
		}

		// 1. Normal HTTP forward
		cHTTP := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		reqHTTP, err := svc.buildUpstreamRequest(context.Background(), cHTTP, account, body, "sk-openai-test", true, "", false)
		require.NoError(t, err)
		require.Equal(t, "MyCustomRelay/2.0", reqHTTP.Header.Get("User-Agent"))
		require.Equal(t, "MyCustomRelay/2.0", GetActualOutboundUserAgent(cHTTP))

		// 2. Passthrough
		cPT := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		reqPT, err := svc.buildUpstreamRequestOpenAIPassthrough(context.Background(), cPT, account, body, "sk-openai-test")
		require.NoError(t, err)
		require.Equal(t, "MyCustomRelay/2.0", reqPT.Header.Get("User-Agent"))
		require.Equal(t, "MyCustomRelay/2.0", GetActualOutboundUserAgent(cPT))

		// 3. WS handshake
		cWS := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		wsHeaders, _, err := svc.buildOpenAIWSHeaders(
			context.Background(), cWS, account, "sk-openai-test",
			OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2},
			false, "", "", "", "gpt-5.2", "",
		)
		require.NoError(t, err)
		require.Equal(t, "MyCustomRelay/2.0", wsHeaders.Get("User-Agent"))
		require.Equal(t, "MyCustomRelay/2.0", GetActualOutboundUserAgent(cWS))
	})

	t.Run("WS handshake codex_cli preset pairs headers and isolates pool compatibility key", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		acctV1 := &Account{
			ID:       203,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                    "sk-openai-test",
				credKeyClientIdentityPreset:  "codex_cli",
				credKeyClientIdentityVersion: "0.145.0",
			},
		}
		acctV2 := &Account{
			ID:       203,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                    "sk-openai-test",
				credKeyClientIdentityPreset:  "codex_cli",
				credKeyClientIdentityVersion: "0.146.0",
			},
		}
		acctOff := &Account{
			ID:       203,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key": "sk-openai-test",
			},
		}

		c := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		h1, _, err := svc.buildOpenAIWSHeaders(context.Background(), c, acctV1, "sk-openai-test", OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2}, false, "", "", "", "gpt-5.2", "")
		require.NoError(t, err)
		require.Equal(t, openai.CodexDefaultOriginator+"/0.145.0"+codexCLIUserAgentSuffix, h1.Get("User-Agent"))
		require.Equal(t, openai.CodexDefaultOriginator, h1.Get("Originator"))
		require.Equal(t, "0.145.0", h1.Get("Version"))

		h2, _, err := svc.buildOpenAIWSHeaders(context.Background(), c, acctV2, "sk-openai-test", OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2}, false, "", "", "", "gpt-5.2", "")
		require.NoError(t, err)
		hOff, _, err := svc.buildOpenAIWSHeaders(context.Background(), c, acctOff, "sk-openai-test", OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2}, false, "", "", "", "gpt-5.2", "")
		require.NoError(t, err)

		k1 := normalizeOpenAIWSHandshakeCompatibility(acctV1, h1)
		k2 := normalizeOpenAIWSHandshakeCompatibility(acctV2, h2)
		kOff := normalizeOpenAIWSHandshakeCompatibility(acctOff, hOff)
		require.NotEqual(t, k1, k2)
		require.NotEqual(t, k1, kOff)
		require.Empty(t, kOff.clientIdentity)
	})

	t.Run("unconfigured api_key falls back to ForceCodexCLI or passthrough", func(t *testing.T) {
		account := &Account{
			ID:       204,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "sk-openai-test",
				"base_url": "https://api.openai.com",
			},
		}
		svcForce := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{ForceCodexCLI: true}}}
		c1 := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		req1, err := svcForce.buildUpstreamRequest(context.Background(), c1, account, body, "sk-openai-test", true, "", false)
		require.NoError(t, err)
		require.Equal(t, CodexCanonicalUserAgent(), req1.Header.Get("User-Agent"))

		svcNormal := &OpenAIGatewayService{cfg: &config.Config{}}
		c2 := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		req2, err := svcNormal.buildUpstreamRequest(context.Background(), c2, account, body, "sk-openai-test", true, "", false)
		require.NoError(t, err)
		require.Equal(t, "curl/8.5.0", req2.Header.Get("User-Agent"))
	})

	t.Run("auxiliary requests (models and input_tokens) apply client identity", func(t *testing.T) {
		account := &Account{
			ID:       205,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                    "sk-openai-test",
				"base_url":                   "https://api.openai.com",
				credKeyClientIdentityPreset:  "codex_cli",
				credKeyClientIdentityVersion: "0.145.5",
			},
		}
		modelsReq, err := buildOpenAIAPIKeyModelsRequest(context.Background(), account, func(raw string) (string, error) {
			return raw, nil
		})
		require.NoError(t, err)
		require.Equal(t, openai.CodexDefaultOriginator+"/0.145.5"+codexCLIUserAgentSuffix, modelsReq.Header.Get("User-Agent"))
		require.Equal(t, openai.CodexDefaultOriginator, modelsReq.Header.Get("Originator"))
		require.Equal(t, "0.145.5", modelsReq.Header.Get("Version"))

		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		c := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		tokensReq, err := svc.buildInputTokensUpstreamRequest(context.Background(), c, account, body, "sk-openai-test")
		require.NoError(t, err)
		require.Equal(t, openai.CodexDefaultOriginator+"/0.145.5"+codexCLIUserAgentSuffix, tokensReq.Header.Get("User-Agent"))
		require.Equal(t, openai.CodexDefaultOriginator, tokensReq.Header.Get("Originator"))
		require.Equal(t, "0.145.5", tokensReq.Header.Get("Version"))
		require.Equal(t, openai.CodexDefaultOriginator+"/0.145.5"+codexCLIUserAgentSuffix, GetActualOutboundUserAgent(c))
	})

	t.Run("oauth account ignores client_identity_preset", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		account := &Account{
			ID:       206,
			Platform: PlatformOpenAI,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"access_token":                 "oauth-tok",
				"chatgpt_account_id":           "acct_123",
				credKeyClientIdentityPreset:    "custom",
				credKeyClientIdentityUserAgent: "should-not-apply",
			},
		}
		c := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		req, err := svc.buildUpstreamRequest(context.Background(), c, account, body, "oauth-tok", true, "", false)
		require.NoError(t, err)
		require.NotEqual(t, "should-not-apply", req.Header.Get("User-Agent"))
		require.Equal(t, CodexCanonicalUserAgent(), req.Header.Get("User-Agent"))
	})

	t.Run("raw chat completions pipeline applies client identity and records outbound UA", func(t *testing.T) {
		var capturedHeaders http.Header
		stubUpstream := &clientIdentityTestHTTPUpstream{
			handler: func(req *http.Request) (*http.Response, error) {
				capturedHeaders = req.Header.Clone()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       http.NoBody,
				}, nil
			},
		}
		svc := &OpenAIGatewayService{
			cfg:          &config.Config{},
			httpUpstream: stubUpstream,
		}
		account := &Account{
			ID:       207,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                    "sk-openai-test",
				"base_url":                   "https://relay.example.com",
				"user_agent":                 "LegacyUA/0.1",
				credKeyClientIdentityPreset:  "codex_cli",
				credKeyClientIdentityVersion: "0.146.1",
			},
		}
		c := makeGinContext(map[string]string{"User-Agent": "curl/8.5.0"})
		resp, err := svc.sendCCUpstreamRequest(
			context.Background(), c, account, "https://relay.example.com/v1/chat/completions",
			[]byte(`{"model":"gpt-5.2","messages":[{"role":"user","content":"hi"}]}`),
			false, "sk-openai-test", account.GetOpenAIUserAgent(), "",
		)
		require.NoError(t, err)
		require.NotNil(t, resp)
		expectedUA := openai.CodexDefaultOriginator + "/0.146.1" + codexCLIUserAgentSuffix
		require.Equal(t, expectedUA, capturedHeaders.Get("User-Agent"))
		require.Equal(t, openai.CodexDefaultOriginator, capturedHeaders.Get("Originator"))
		require.Equal(t, "0.146.1", capturedHeaders.Get("Version"))
		require.Equal(t, expectedUA, GetActualOutboundUserAgent(c))
	})
}

type clientIdentityTestHTTPUpstream struct {
	handler func(req *http.Request) (*http.Response, error)
}

func (r *clientIdentityTestHTTPUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return r.handler(req)
}

func (r *clientIdentityTestHTTPUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return r.handler(req)
}

func TestTruncateOutboundUserAgent_UTF8Safe(t *testing.T) {
	t.Parallel()
	// 3-byte UTF-8 rune repeated past 512 bytes must not produce invalid UTF-8
	raw := strings.Repeat("中", 200)
	truncated := truncateOutboundUserAgent(raw)
	require.LessOrEqual(t, len(truncated), maxClientIdentityUserAgentLength)
	require.True(t, utf8.ValidString(truncated))
}
