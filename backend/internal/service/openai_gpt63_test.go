//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGPT63IdentityEffortAndSampling(t *testing.T) {
	const base = "gpt-6.3-astra"
	require.Contains(t, openai.DefaultModelIDs(), base)
	require.NotEmpty(t, openai.CodexBaseInstructionsForModel(base))
	require.Equal(t, openai.CodexBaseInstructionsForModel(base), openai.CodexBaseInstructionsForModel("openai/GPT-6.3-ASTRA-persistent"))

	for _, effort := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent", "openai-compact"} {
		model := "openai/" + strings.ToUpper(base) + "-" + effort
		require.Equal(t, base, normalizeKnownOpenAICodexModel(model))
		require.Equal(t, base, normalizeCodexModel(model))
		require.Equal(t, base, NormalizeOpenAICompatRequestedModel(model))
		require.True(t, shouldAutoInjectPromptCacheKeyForCompat(model))
		require.True(t, openai.RequiresResponsesForToolCalls(model))
		require.False(t, openai.IsGPT61SolModelSpelling(model))
		require.False(t, isOpenAIGPT6AstraModel(model))
		require.True(t, configuredCodexSupportsPriorityServiceTier(model))
	}

	for _, effort := range []string{"none", "minimal"} {
		for _, body := range []string{
			`{"reasoning":{"effort":"` + effort + `"}}`,
			`{"reasoning_effort":"` + effort + `"}`,
			`{"output_config":{"effort":"` + effort + `"}}`,
			`{"model":"` + base + `-` + effort + `"}`,
		} {
			require.ErrorContains(t, validateGPT61CompatRequest([]byte(body), base), "does not support reasoning effort")
		}
		_, err := apicompat.ChatCompletionsToResponses(&apicompat.ChatCompletionsRequest{Model: base, ReasoningEffort: effort})
		require.Error(t, err)
		_, err = apicompat.AnthropicToResponses(&apicompat.AnthropicRequest{Model: base, OutputConfig: &apicompat.AnthropicOutputConfig{Effort: effort}})
		require.Error(t, err)
	}

	sampling := 0.7
	for _, effort := range []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"} {
		req := &apicompat.AnthropicRequest{Model: base + "-" + effort, Temperature: &sampling, TopP: &sampling}
		applyOpenAICompatModelNormalization(req)
		converted, err := apicompat.AnthropicToResponses(req)
		require.NoError(t, err)
		require.Equal(t, effort, converted.Reasoning.Effort)
		require.Nil(t, converted.Temperature)
		require.Nil(t, converted.TopP)
		require.NoError(t, validateGPT61CompatRequest([]byte(`{"reasoning":{"effort":"`+effort+`"}}`), base))
		require.Equal(t, effort, normalizeOpenAIReasoningEffortForModel(effort, base))
	}

	body, changed, err := normalizeGPT6ResponsesSampling([]byte(`{"temperature":0.7,"top_p":0.9,"logprobs":true,"top_logprobs":3,"include":["reasoning.encrypted_content","message.output_text.logprobs"]}`), base)
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"include":["reasoning.encrypted_content"]}`, string(body))

	require.Equal(t, "ultrafast", openAIGroupForcedServiceTier(
		context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, ForceOpenAIUltrafast: true}),
		&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		base,
	))

	// OAuth accounts must explicitly advertise ultrafast in upstream metadata.
	oauthAccount := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	require.Equal(t, "", openAIGroupForcedServiceTier(
		context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, ForceOpenAIUltrafast: true}),
		oauthAccount,
		base,
	))

	for _, model := range []string{"gpt-6.3", "gpt-6.3-foo", "gpt-6.3-astra-preview"} {
		require.Empty(t, normalizeKnownOpenAICodexModel(model))
		require.False(t, openAIModelSupportsUltrafast(model))
	}
}

func TestGPT63CompatHTTPRejectsDisabledReasoning(t *testing.T) {
	const model = "gpt-6.3-astra"
	for _, protocol := range []string{"chat", "responses", "messages"} {
		for _, effort := range []string{"none", "minimal"} {
			t.Run(protocol+"_"+effort, func(t *testing.T) {
				var body string
				switch protocol {
				case "chat":
					body = fmt.Sprintf(`{"model":"public","reasoning_effort":%q,"messages":[{"role":"user","content":"hi"}]}`, effort)
				case "responses":
					body = fmt.Sprintf(`{"model":"public","reasoning":{"effort":%q},"input":"hi"}`, effort)
				case "messages":
					body = fmt.Sprintf(`{"model":"public","output_config":{"effort":%q},"messages":[{"role":"user","content":"hi"}],"max_tokens":100}`, effort)
				}
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+protocol, strings.NewReader(body))
				account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"public": model}}}
				svc := &OpenAIGatewayService{cfg: &config.Config{}}
				var err error
				switch protocol {
				case "chat":
					_, err = svc.forwardAsRawChatCompletions(context.Background(), c, account, []byte(body), "")
				case "responses":
					_, err = svc.forwardResponsesViaRawChatCompletions(context.Background(), c, account, []byte(body), time.Now())
				case "messages":
					_, err = svc.forwardAnthropicViaRawChatCompletions(context.Background(), c, account, []byte(body), "")
				}
				require.ErrorContains(t, err, "does not support reasoning effort")
				require.Equal(t, http.StatusBadRequest, recorder.Code)
			})
		}
	}
}

func TestGPT63PricingAndDescriptor(t *testing.T) {
	const model = "gpt-6.3-astra"
	descriptor := newConfiguredCodexModelDescriptor(model)
	require.Equal(t, model, descriptor.Slug)
	require.Equal(t, int64(272000), descriptor.ContextWindow)
	require.NotEmpty(t, descriptor.officialMetadata)

	var raw map[string]any
	require.NoError(t, json.Unmarshal(descriptor.officialMetadata, &raw))
	require.Equal(t, model, raw["slug"])

	svc := newTestBillingService()
	enabled := true
	tokens := UsageTokens{InputTokens: 100, OutputTokens: 50, CacheCreationTokens: 40, CacheReadTokens: 20}
	standard, err := svc.CalculateCostUnified(CostInput{
		Model:                     model,
		Tokens:                    tokens,
		RateMultiplier:            1,
		LongContextBillingEnabled: &enabled,
	})
	require.NoError(t, err)
	// $8/1M input + $40/1M output + $10/1M cache create + $0.4/1M cache read
	require.InDelta(t, 100*8e-6+50*40e-6+40*10e-6+20*0.4e-6, standard.TotalCost, 1e-12)

	priority, err := svc.CalculateCostUnified(CostInput{
		Model:                     model,
		Tokens:                    tokens,
		RateMultiplier:            1,
		ServiceTier:               OpenAIFastTierPriority,
		LongContextBillingEnabled: &enabled,
	})
	require.NoError(t, err)
	require.InDelta(t, standard.TotalCost*2, priority.TotalCost, 1e-12)

	ultrafast, err := svc.CalculateCostUnified(CostInput{
		Model:                     model,
		Tokens:                    tokens,
		RateMultiplier:            1,
		ServiceTier:               OpenAIFastTierUltrafast,
		LongContextBillingEnabled: &enabled,
	})
	require.NoError(t, err)
	require.InDelta(t, standard.TotalCost*6, ultrafast.TotalCost, 1e-12)

	// Catalog fallback through PricingService and ModelPricingResolver.
	catalogSvc := NewBillingService(nil, newStubPricingServiceFromJSON(t, `{"other":{"input_cost_per_token":1}}`))
	catalogCost, err := catalogSvc.CalculateCostUnified(CostInput{
		Model:                     model,
		Tokens:                    tokens,
		RateMultiplier:            1,
		Resolver:                  NewModelPricingResolver(nil, catalogSvc),
		LongContextBillingEnabled: &enabled,
	})
	require.NoError(t, err)
	require.InDelta(t, standard.TotalCost, catalogCost.TotalCost, 1e-12)

	// Subscription long-context exemption and effort suffix derivation.
	oauthAccount := &Account{ID: 10, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	require.True(t, openAISubscriptionLongContextExempt(oauthAccount, &OpenAIForwardResult{UpstreamModel: model}))
	require.Equal(t, "ultra", deriveOpenAIReasoningEffortFromModel("gpt-6.3-astra-ultra"))
	require.Equal(t, "persistent", deriveOpenAIReasoningEffortFromModel("gpt-6.3-astra-persistent"))

	// Tool capabilities: official API key disables responses_lite and advertises 6x Ultrafast;
	// OAuth defaults to code_mode_only + responses_lite.
	apiKeyAccount := &Account{ID: 11, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	apiCaps := accountCodexToolCapabilities(apiKeyAccount, model)
	require.Equal(t, "false", string(apiCaps["use_responses_lite"]))
	require.Contains(t, string(apiCaps["service_tiers"]), `"id":"ultrafast"`)
	require.Contains(t, string(apiCaps["service_tiers"]), "6x Standard")

	oauthCaps := accountCodexToolCapabilities(oauthAccount, model)
	require.Equal(t, "true", string(oauthCaps["use_responses_lite"]))
	require.Equal(t, `"code_mode_only"`, string(oauthCaps["tool_mode"]))
}
