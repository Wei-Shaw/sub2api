package repository

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestFilterSchedulerCredentialsKeepsSubscriptionPlanType(t *testing.T) {
	filtered := filterSchedulerCredentials(map[string]any{
		"plan_type":     "plus",
		"access_token":  "secret-access-token",
		"refresh_token": "secret-refresh-token",
	})

	require.Equal(t, "plus", filtered["plan_type"])
	require.NotContains(t, filtered, "access_token")
	require.NotContains(t, filtered, "refresh_token")
}

func TestFilterSchedulerCredentialsKeepsGeminiExplicitCacheKeys(t *testing.T) {
	filtered := filterSchedulerCredentials(map[string]any{
		"api_key":              "k",
		"base_url":             "https://gw.example.com",
		"auth_mode":            "apikey",
		"service_account_json": "secret",
		service.GeminiExplicitCacheUpstreamCredentialKey:       true,
		service.GeminiExplicitCacheUpstreamMaxTTLCredentialKey: 3600,
	})

	require.Equal(t, "https://gw.example.com", filtered["base_url"])
	require.Equal(t, "apikey", filtered["auth_mode"])
	require.Equal(t, true, filtered[service.GeminiExplicitCacheUpstreamCredentialKey])
	require.Equal(t, 3600, filtered[service.GeminiExplicitCacheUpstreamMaxTTLCredentialKey])
	require.NotContains(t, filtered, "service_account_json")
}

func TestSchedulerMetadataAccountKeepsOpenAISubscriptionIdentity(t *testing.T) {
	account := service.Account{
		ID:       24,
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"plan_type":    "plus",
			"access_token": "secret-access-token",
		},
	}

	metadata := buildSchedulerMetadataAccount(account)

	require.True(t, metadata.IsOpenAIChatGPTSubscription())
	require.Empty(t, metadata.GetCredential("access_token"))
}

func TestSchedulerMetadataAccountKeepsOpenAIVideoReadBridgeProjection(t *testing.T) {
	account := service.Account{
		ID:       26,
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"chatgpt_account_id": "acct_video_123",
			"access_token":       "secret-access-token",
			"refresh_token":      "secret-refresh-token",
		},
		Extra: map[string]any{
			service.PlatformOpenAI: map[string]any{
				service.CodexVideoReadBridgeExtraKey: true,
			},
		},
	}

	_, payload, err := marshalSchedulerCacheAccount(account)
	require.NoError(t, err)
	var metadata service.Account
	require.NoError(t, json.Unmarshal([]byte(payload), &metadata))

	require.Equal(t, "acct_video_123", metadata.GetChatGPTAccountID())
	require.Empty(t, metadata.GetCredential("access_token"))
	require.Empty(t, metadata.GetCredential("refresh_token"))
	require.True(t, metadata.SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityCodexVideoRead))
	override := metadata.CodexVideoReadBridgeOverride()
	require.NotNil(t, override)
	require.True(t, *override)

	disabled := account
	disabled.Extra = map[string]any{service.CodexVideoReadBridgeExtraKey: false}
	disabledMeta := buildSchedulerMetadataAccount(disabled)
	require.False(t, disabledMeta.SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityCodexVideoRead))
	disabledOverride := disabledMeta.CodexVideoReadBridgeOverride()
	require.NotNil(t, disabledOverride)
	require.False(t, *disabledOverride)

	apiKeyOptIn := service.Account{
		ID:       27,
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "sk-relay-video",
			"base_url": "https://relay.example.com/v1",
		},
		Extra: map[string]any{
			service.CodexVideoReadBridgeExtraKey: true,
			"openai_passthrough":                 true,
		},
	}
	_, apiKeyPayload, err := marshalSchedulerCacheAccount(apiKeyOptIn)
	require.NoError(t, err)
	var apiKeyMeta service.Account
	require.NoError(t, json.Unmarshal([]byte(apiKeyPayload), &apiKeyMeta))
	require.True(t, apiKeyMeta.SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityCodexVideoRead))
	apiKeyOverride := apiKeyMeta.CodexVideoReadBridgeOverride()
	require.NotNil(t, apiKeyOverride)
	require.True(t, *apiKeyOverride)

	apiKeyDefault := apiKeyOptIn
	apiKeyDefault.Extra = nil
	apiKeyDefaultMeta := buildSchedulerMetadataAccount(apiKeyDefault)
	require.False(t, apiKeyDefaultMeta.SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityCodexVideoRead))

	apiKeyNoResponses := apiKeyOptIn
	apiKeyNoResponses.Extra = map[string]any{
		service.CodexVideoReadBridgeExtraKey: true,
		"openai_responses_mode":              "force_chat_completions",
	}
	apiKeyNoResponsesMeta := buildSchedulerMetadataAccount(apiKeyNoResponses)
	require.False(t, apiKeyNoResponsesMeta.SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityCodexVideoRead))

	apiKeyEmbeddingsOnly := apiKeyOptIn
	apiKeyEmbeddingsOnly.Credentials = map[string]any{
		"api_key":             "sk-relay-video",
		"openai_capabilities": []string{"embeddings"},
	}
	apiKeyEmbeddingsOnlyMeta := buildSchedulerMetadataAccount(apiKeyEmbeddingsOnly)
	require.False(t, apiKeyEmbeddingsOnlyMeta.SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityCodexVideoRead))
}

func TestSchedulerMetadataAccountKeepsProArgonQuotaIsolation(t *testing.T) {
	account := service.Account{
		ID: 25, Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true,
		Credentials: map[string]any{
			"plan_type": "Pro", "access_token": "secret-access-token", "refresh_token": "secret-refresh-token",
		},
		Extra: map[string]any{
			"model_rate_limits": map[string]any{
				"antigravity:gemini:argon": map[string]any{
					"rate_limit_reset_at": time.Now().Add(time.Hour).Format(time.RFC3339),
				},
			},
		},
	}
	_, payload, err := marshalSchedulerCacheAccount(account)
	require.NoError(t, err)
	var metadata service.Account
	require.NoError(t, json.Unmarshal([]byte(payload), &metadata))
	require.Equal(t, "Pro", metadata.GetCredential("plan_type"))
	require.Empty(t, metadata.GetCredential("access_token"))
	require.Empty(t, metadata.GetCredential("refresh_token"))
	require.False(t, metadata.IsSchedulableForModel("gemini-4-argon-low"))
	require.Positive(t, metadata.GetRateLimitRemainingTime("gemini-4-argon-low"))
	require.True(t, metadata.IsSchedulableForModel("gemini-3.8-flash"))
	require.Zero(t, metadata.GetRateLimitRemainingTime("gemini-3.8-flash"))
}

func TestSchedulerMetadataAccountProjectsUpstreamBillingProbe(t *testing.T) {
	lastError := strings.Repeat("upstream diagnostic ", 512)
	probe := map[string]any{
		"status": "ok",
		"data": map[string]any{
			"billing_scope":             "token",
			"resolved_rate_multiplier":  0.03,
			"peak_rate_enabled":         true,
			"peak_start":                "09:00",
			"peak_end":                  "18:00",
			"peak_rate_multiplier":      2.0,
			"timezone":                  "Asia/Shanghai",
			"effective_rate_multiplier": 0.03,
			"remote_diagnostic":         lastError,
		},
		"received_at":   "2026-07-13T10:00:00Z",
		"fresh_until":   "2026-07-13T11:00:00Z",
		"next_probe_at": "2026-07-13T10:30:00Z",
		"http_status":   502,
		"last_error":    lastError,
	}
	account := service.Account{
		ID: 42,
		Extra: map[string]any{
			"upstream_billing_probe": probe,
			"unused_large_field":     "drop-me",
		},
	}

	metadata := buildSchedulerMetadataAccount(account)
	fullPayload, metaPayload, err := marshalSchedulerCacheAccount(account)
	require.NoError(t, err)

	filtered, ok := metadata.Extra["upstream_billing_probe"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "ok", filtered["status"])
	require.Equal(t, "2026-07-13T10:00:00Z", filtered["received_at"])
	require.Equal(t, "2026-07-13T11:00:00Z", filtered["fresh_until"])
	require.Equal(t, "2026-07-13T10:30:00Z", filtered["next_probe_at"])
	require.NotContains(t, filtered, "http_status")
	require.NotContains(t, filtered, "last_error")
	filteredData, ok := filtered["data"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "token", filteredData["billing_scope"])
	require.Equal(t, 0.03, filteredData["resolved_rate_multiplier"])
	require.Equal(t, true, filteredData["peak_rate_enabled"])
	require.Equal(t, "09:00", filteredData["peak_start"])
	require.Equal(t, "18:00", filteredData["peak_end"])
	require.Equal(t, 2.0, filteredData["peak_rate_multiplier"])
	require.Equal(t, "Asia/Shanghai", filteredData["timezone"])
	require.NotContains(t, filteredData, "effective_rate_multiplier")
	require.NotContains(t, filteredData, "remote_diagnostic")
	require.NotContains(t, metadata.Extra, "unused_large_field")
	require.Contains(t, string(fullPayload), lastError)
	require.NotContains(t, string(metaPayload), "last_error")
	require.Less(t, len(metaPayload)*4, len(fullPayload))
}

func TestSchedulerMetadataAccountDropsInvalidUpstreamBillingProbe(t *testing.T) {
	for _, probe := range []any{
		"invalid",
		map[string]any{},
		map[string]any{"status": ""},
	} {
		metadata := buildSchedulerMetadataAccount(service.Account{
			Extra: map[string]any{service.UpstreamBillingProbeExtraKey: probe},
		})

		require.NotContains(t, metadata.Extra, service.UpstreamBillingProbeExtraKey)
	}
}

func TestSchedulerMetadataAccountPreservesEndpointCapabilities(t *testing.T) {
	for _, tt := range []struct {
		name         string
		capabilities any
		baseURL      string
		seedance     bool
		chat         bool
		embeddings   bool
	}{
		{name: "Seedance", capabilities: []string{"seedance"}, baseURL: "https://ark.example.com", seedance: true},
		{name: "JSON capabilities", capabilities: []any{"seedance", "embeddings"}, baseURL: "https://ark.example.com", seedance: true, embeddings: true},
		{name: "Seedance without URL", capabilities: []string{"seedance"}},
		{name: "Seedance with blank URL", capabilities: []string{"seedance"}, baseURL: "  "},
		{name: "embeddings only", capabilities: []string{"embeddings"}, embeddings: true},
		{name: "chat only", capabilities: []string{"chat_completions"}, chat: true},
		{name: "explicit disabled endpoints", capabilities: map[string]any{"chat_completions": true, "embeddings": false, "seedance": false}, chat: true},
		{name: "legacy unrestricted", chat: true, embeddings: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account := service.Account{
				ID:       25,
				Platform: service.PlatformOpenAI,
				Type:     service.AccountTypeAPIKey,
				Credentials: map[string]any{
					"base_url":      tt.baseURL,
					"access_token":  "secret-access-token",
					"refresh_token": "secret-refresh-token",
				},
			}
			if tt.capabilities != nil {
				account.Credentials["openai_capabilities"] = tt.capabilities
			}
			_, payload, err := marshalSchedulerCacheAccount(account)
			require.NoError(t, err)
			var metadata service.Account
			require.NoError(t, json.Unmarshal(payload, &metadata))
			require.NotContains(t, metadata.Credentials, "access_token")
			require.NotContains(t, metadata.Credentials, "refresh_token")
			for capability, want := range map[service.OpenAIEndpointCapability]bool{
				service.OpenAIEndpointCapabilitySeedance:        tt.seedance,
				service.OpenAIEndpointCapabilityChatCompletions: tt.chat,
				service.OpenAIEndpointCapabilityEmbeddings:      tt.embeddings,
			} {
				require.Equal(t, want, account.SupportsOpenAIEndpointCapability(capability), "full account: %s", capability)
				require.Equal(t, want, metadata.SupportsOpenAIEndpointCapability(capability), "cached metadata: %s", capability)
			}
		})
	}
}
