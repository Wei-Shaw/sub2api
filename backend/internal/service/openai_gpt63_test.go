//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestGPT63IdentityEffortSamplingAndNoUltrafast(t *testing.T) {
	const base = "gpt-6.3-astra"
	require.Contains(t, openai.DefaultModelIDs(), base)
	require.NotEmpty(t, openai.CodexBaseInstructionsForModel(base))
	require.Equal(t, openai.CodexBaseInstructionsForModel(base), openai.CodexBaseInstructionsForModel("openai/GPT-6.3-ASTRA-max"))

	for _, effort := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "openai-compact"} {
		model := "openai/" + strings.ToUpper(base) + "-" + effort
		require.Equal(t, base, normalizeKnownOpenAICodexModel(model))
		require.Equal(t, base, normalizeCodexModel(model))
		require.Equal(t, base, NormalizeOpenAICompatRequestedModel(model))
		require.True(t, shouldAutoInjectPromptCacheKeyForCompat(model))
		require.True(t, openai.RequiresResponsesForToolCalls(model))
		require.False(t, openai.IsGPT61SolModelSpelling(model))
		require.False(t, isOpenAIGPT6AstraModel(model))
		require.True(t, configuredCodexSupportsPriorityServiceTier(model))
		require.False(t, openAIModelSupportsUltrafast(model))
	}

	for _, effort := range []string{"none", "minimal"} {
		for _, body := range []string{
			`{"reasoning":{"effort":"` + effort + `"}}`,
			`{"reasoning_effort":"` + effort + `"}`,
			`{"output_config":{"effort":"` + effort + `"}}`,
			`{"model":"` + base + `-` + effort + `"}`,
		} {
			err := validateGPT61CompatRequest([]byte(body), base)
			require.ErrorContains(t, err, "does not support reasoning effort")
			require.ErrorContains(t, err, "use low, medium, high, xhigh or max")
		}
		_, err := apicompat.ChatCompletionsToResponses(&apicompat.ChatCompletionsRequest{Model: base, ReasoningEffort: effort})
		require.Error(t, err)
		_, err = apicompat.AnthropicToResponses(&apicompat.AnthropicRequest{Model: base, OutputConfig: &apicompat.AnthropicOutputConfig{Effort: effort}})
		require.Error(t, err)
	}

	sampling := 0.7
	for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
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

	// Codex CLI UI aliases ("ultra", "persistent") are resolved client-side and
	// must not be accepted as raw API effort spellings or bypass group policy.
	for _, alias := range []string{"ultra", "persistent"} {
		require.Empty(t, openai.GPT63ModelID(base+"-"+alias))
		require.Empty(t, normalizeOpenAIReasoningEffortForModel(alias, base))
	}
	capped, changed, err := ApplyOpenAIReasoningEffortPolicy(
		[]byte(`{"model":"gpt-6.3-astra","reasoning":{"effort":"max"}}`),
		"high",
		nil,
		ReasoningEffortOverLimitDowngrade,
	)
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"model":"gpt-6.3-astra","reasoning":{"effort":"high"}}`, string(capped))

	// Codex CLI sends reasoning.effort="disabled" for GPT-6.3 Persistent mode:
	// allowed when no ceiling is set, downgraded or denied when max_reasoning_effort is configured.
	persistentBody := []byte(`{"model":"gpt-6.3-astra","reasoning":{"effort":"disabled"}}`)
	require.NoError(t, validateGPT61CompatRequest(persistentBody, base))
	unbounded, changed, err := ApplyOpenAIReasoningEffortPolicy(persistentBody, "", nil, ReasoningEffortOverLimitDowngrade)
	require.NoError(t, err)
	require.False(t, changed)
	require.JSONEq(t, string(persistentBody), string(unbounded))

	downgradedPersistent, changed, err := ApplyOpenAIReasoningEffortPolicy(persistentBody, "max", nil, ReasoningEffortOverLimitDowngrade)
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"model":"gpt-6.3-astra","reasoning":{"effort":"max"}}`, string(downgradedPersistent))

	_, _, err = ApplyOpenAIReasoningEffortPolicy(persistentBody, "high", nil, ReasoningEffortOverLimitDeny)
	require.Error(t, err)
	require.True(t, IsReasoningEffortPolicyDenied(err))

	// Non-GPT-6.3 models keep existing "disabled" handling untouched.
	nonGPT63Body := []byte(`{"model":"gpt-6.2-astra","reasoning":{"effort":"disabled"}}`)
	unchangedNon63, changed, err := ApplyOpenAIReasoningEffortPolicy(nonGPT63Body, "high", nil, ReasoningEffortOverLimitDowngrade)
	require.NoError(t, err)
	require.False(t, changed)
	require.JSONEq(t, string(nonGPT63Body), string(unchangedNon63))

	// Dated snapshot gpt-6.3-astra-2026-12-11 preserves its pinned model ID on
	// compat requests (without turning the date into output_config.effort) while
	// sharing GPT-6.3 billing, instructions, sampling stripping, and effort rules.
	const dated = "gpt-6.3-astra-2026-12-11"
	require.Equal(t, base, normalizeKnownOpenAICodexModel(dated))
	require.Equal(t, base, normalizeCodexModel(dated))
	require.Equal(t, dated, NormalizeOpenAICompatRequestedModel(dated))
	require.True(t, isOpenAIGPT6Model(dated))
	require.True(t, isOpenAICodexImageInputModel(dated))
	require.True(t, shouldAutoInjectPromptCacheKeyForCompat(dated))
	require.True(t, openai.RequiresResponsesForToolCalls(dated))
	require.Equal(t, "max", normalizeOpenAIReasoningEffortForModel("max", dated))
	datedAnthropic := &apicompat.AnthropicRequest{Model: dated, Temperature: &sampling, TopP: &sampling}
	applyOpenAICompatModelNormalization(datedAnthropic)
	require.Equal(t, dated, datedAnthropic.Model)
	require.Nil(t, datedAnthropic.OutputConfig)
	datedConverted, err := apicompat.AnthropicToResponses(datedAnthropic)
	require.NoError(t, err)
	require.Equal(t, dated, datedConverted.Model)
	require.Equal(t, "medium", datedConverted.Reasoning.Effort)
	require.Nil(t, datedConverted.Temperature)
	require.Nil(t, datedConverted.TopP)
	datedBody, datedChanged, err := normalizeGPT6ResponsesSampling([]byte(`{"temperature":0.5,"top_p":0.9,"reasoning":{"effort":"disabled"}}`), dated)
	require.NoError(t, err)
	require.True(t, datedChanged)
	require.JSONEq(t, `{"reasoning":{"effort":"disabled"}}`, string(datedBody))

	body, changed, err := normalizeGPT6ResponsesSampling([]byte(`{"temperature":0.7,"top_p":0.9,"logprobs":true,"top_logprobs":3,"include":["reasoning.encrypted_content","message.output_text.logprobs"]}`), base)
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"include":["reasoning.encrypted_content"]}`, string(body))

	// GPT-6.3 Astra does not support Ultrafast: ForceOpenAIUltrafast alone must
	// not inject "ultrafast", and combined with ForceOpenAIFast falls back to "priority".
	for _, kind := range []string{AccountTypeAPIKey, AccountTypeOAuth} {
		account := &Account{ID: 1, Platform: PlatformOpenAI, Type: kind}
		ultraOnly := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, ForceOpenAIUltrafast: true})
		require.Empty(t, openAIGroupForcedServiceTier(ultraOnly, account, base))

		ultraAndFast := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, ForceOpenAIUltrafast: true, ForceOpenAIFast: true})
		require.Equal(t, OpenAIFastTierPriority, openAIGroupForcedServiceTier(ultraAndFast, account, base))
	}

	for _, model := range []string{"gpt-6.3", "gpt-6.3-foo", "gpt-6.3-astra-preview", "gpt-6.3-astra-ultra", "gpt-6.3-astra-persistent"} {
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

func TestGPT63ResponsesToChatDropsSamplingAfterMapping(t *testing.T) {
	account := passthroughArgsFallbackAccount()
	account.Credentials["model_mapping"] = map[string]any{"public": "gpt-6.3-astra"}
	body := []byte(`{"model":"public","input":"hi","temperature":0.3,"top_p":0.8,"reasoning":{"effort":"max"}}`)
	captured := &httpUpstreamRecorder{err: errors.New("capture outbound request")}
	svc := &OpenAIGatewayService{cfg: passthroughArgsTestConfig(), httpUpstream: captured}
	_, err := svc.forwardResponsesViaRawChatCompletions(context.Background(), adaptiveProtocolTestContext("/v1/responses", body), account, body, time.Now())
	require.Error(t, err)
	var outbound map[string]any
	require.NoError(t, json.Unmarshal(captured.lastBody, &outbound))
	require.Equal(t, "gpt-6.3-astra", outbound["model"])
	require.Equal(t, "max", outbound["reasoning_effort"])
	require.NotContains(t, outbound, "temperature")
	require.NotContains(t, outbound, "top_p")
}

func TestGPT63ChatFallbackRejectsToolCalls(t *testing.T) {
	const model = "gpt-6.3-astra"
	for _, body := range []string{
		`{"model":"public","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"ping","parameters":{"type":"object","properties":{}}}}]}`,
		`{"model":"public","messages":[{"role":"user","content":"hi"}],"functions":[{"name":"ping","parameters":{"type":"object","properties":{}}}]}`,
	} {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"public": model}}}
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		_, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, []byte(body), "")
		require.ErrorContains(t, err, "requires Responses for tool calls")
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	}
}

func TestGPT63PricingAcrossTiersCacheTTLAndLongContext(t *testing.T) {
	const model = "gpt-6.3-astra"
	const unit = 8e-6

	embeddedJSON, err := os.ReadFile("../../resources/model-pricing/model_prices_and_context_window.json")
	require.NoError(t, err)
	embeddedCatalog := &PricingService{}
	embeddedCatalog.pricingData, err = embeddedCatalog.parsePricingData(embeddedJSON)
	require.NoError(t, err)

	for name, svc := range map[string]*BillingService{
		"fallback":         newTestBillingService(),
		"catalog fallback": NewBillingService(nil, newStubPricingServiceFromJSON(t, `{"other":{"input_cost_per_token":1}}`)),
		"embedded catalog": NewBillingService(&config.Config{}, embeddedCatalog),
	} {
		t.Run(name, func(t *testing.T) {
			for _, billedModel := range []string{model, "gpt-6.3-astra-2026-12-11"} {
				for _, resolver := range []*ModelPricingResolver{nil, NewModelPricingResolver(nil, svc)} {
					enabled := true
					tokens := UsageTokens{
						InputTokens:            100,
						OutputTokens:           50,
						CacheCreationTokens:    60,
						CacheCreation30mTokens: 40,
						CacheCreation12hTokens: 20,
						CacheReadTokens:        30,
					}
					// Standard: $8/1M input, $40/1M output, $10/1M 30m cache write,
					// $20/1M 12h cache write, $0.40/1M cache read.
					standard, err := svc.CalculateCostUnified(CostInput{
						Model:                     billedModel,
						Tokens:                    tokens,
						RateMultiplier:            1,
						Resolver:                  resolver,
						LongContextBillingEnabled: &enabled,
					})
					require.NoError(t, err)
					require.InDelta(t, 100*unit, standard.InputCost, 1e-12)
					require.InDelta(t, 50*unit*5, standard.OutputCost, 1e-12)
					require.InDelta(t, 40*unit*1.25+20*unit*2.5, standard.CacheCreationCost, 1e-12)
					require.InDelta(t, 30*unit*0.05, standard.CacheReadCost, 1e-12)

					// Priority (Fast): 2x across all token buckets including 30m & 12h cache writes.
					priority, err := svc.CalculateCostUnified(CostInput{
						Model:                     billedModel,
						Tokens:                    tokens,
						RateMultiplier:            1,
						ServiceTier:               OpenAIFastTierPriority,
						Resolver:                  resolver,
						LongContextBillingEnabled: &enabled,
					})
					require.NoError(t, err)
					require.InDelta(t, standard.InputCost*2, priority.InputCost, 1e-12)
					require.InDelta(t, standard.OutputCost*2, priority.OutputCost, 1e-12)
					require.InDelta(t, standard.CacheCreationCost*2, priority.CacheCreationCost, 1e-12)
					require.InDelta(t, standard.CacheReadCost*2, priority.CacheReadCost, 1e-12)

					// Long-context threshold: 272k standard vs 272,001 -> 2x input / 1.5x output.
					lcInput := CostInput{
						Model:                     billedModel,
						Tokens:                    UsageTokens{InputTokens: 272000, OutputTokens: 50},
						RateMultiplier:            1,
						Resolver:                  resolver,
						LongContextBillingEnabled: &enabled,
					}
					atThreshold, err := svc.CalculateCostUnified(lcInput)
					require.NoError(t, err)
					require.InDelta(t, 272000*unit, atThreshold.InputCost, 1e-12)
					require.InDelta(t, 50*unit*5, atThreshold.OutputCost, 1e-12)

					lcInput.Tokens.InputTokens++
					overThreshold, err := svc.CalculateCostUnified(lcInput)
					require.NoError(t, err)
					require.InDelta(t, 272001*unit*2, overThreshold.InputCost, 1e-12)
					require.InDelta(t, 50*unit*5*1.5, overThreshold.OutputCost, 1e-12)

					// Subscription OAuth accounts are exempt from long-context surcharge; API keys are billed.
					for _, kind := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
						lcInput.DisableModelLongContextPricing = openAISubscriptionLongContextExempt(
							&Account{Platform: PlatformOpenAI, Type: kind},
							&OpenAIForwardResult{Model: "public", UpstreamModel: billedModel},
						)
						cost, err := svc.CalculateCostUnified(lcInput)
						require.NoError(t, err)
						factor := 2.0
						if kind == AccountTypeOAuth {
							factor = 1.0
						}
						require.InDelta(t, 272001*unit*factor, cost.InputCost, 1e-12)
					}
				}
			}
			// Request-specific calculation must not mutate shared fallback pricing.
			require.Zero(t, svc.fallbackPrices[model].UltrafastMultiplier)
		})
	}
}

func TestGPT63CodexCatalogPriorityAudioAndCapabilities(t *testing.T) {
	const model = "gpt-6.3-astra"
	descriptor := newConfiguredCodexModelDescriptor(model)
	require.Equal(t, model, descriptor.Slug)
	require.Equal(t, 1, descriptor.Priority)
	require.Equal(t, int64(272000), descriptor.ContextWindow)
	require.Equal(t, int64(872000), descriptor.MaxContextWindow)
	require.NotNil(t, descriptor.DefaultReasoningLevel)
	require.Equal(t, "low", *descriptor.DefaultReasoningLevel)
	require.NotEmpty(t, descriptor.officialMetadata)

	// Offline catalog priority slots align with openai/codex rust-v0.177.3 both on
	// the struct and after MarshalJSON (which merges officialMetadata).
	for _, tc := range []struct {
		slug     string
		priority int
	}{
		{"gpt-6.3-astra", 1},
		{"gpt-6.2-sol", 2},
		{"gpt-6.2-astra", 3},
		{"gpt-6.1-terra", 4},
		{"gpt-6.1-sol", 5},
	} {
		d := newConfiguredCodexModelDescriptor(tc.slug)
		require.Equal(t, tc.priority, d.Priority, tc.slug)
		encoded, err := json.Marshal(d)
		require.NoError(t, err)
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(encoded, &decoded))
		require.EqualValues(t, tc.priority, decoded["priority"], tc.slug)
	}

	// Synced upstream Codex catalog preserves "persistent" level and its description.
	syncedManifest, err := json.Marshal(map[string][]json.RawMessage{"models": {openai.CodexGPT63AstraMetadata}})
	require.NoError(t, err)
	_, syncedMeta, err := extractUpstreamModelCatalog(syncedManifest, false)
	require.NoError(t, err)
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}, syncedMeta[model].SupportedReasoningLevels)
	require.Equal(t, []string{"text", "image", "audio"}, syncedMeta[model].InputModalities)
	syncedOAuth := Account{ID: 10, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	syncedOAuth.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: syncedMeta})
	syncedBody, err := (&GatewayService{accountRepo: codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{1: {syncedOAuth}}}}).
		BuildCodexModelsManifestForGroup(context.Background(), &Group{ID: 1, Platform: PlatformOpenAI}, "", []string{model})
	require.NoError(t, err)
	syncedModel := decodeCodexManifestModels(t, syncedBody)[0]
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}, effortsFromManifestModel(t, syncedModel))
	syncedLevels := syncedModel["supported_reasoning_levels"].([]any)
	lastLevel := syncedLevels[len(syncedLevels)-1].(map[string]any)
	require.Equal(t, "persistent", lastLevel["effort"])
	require.Equal(t, "Keep working on long-running tasks", lastLevel["description"])
	require.Equal(t, []any{"text", "image", "audio"}, syncedModel["input_modalities"])

	var raw map[string]any
	require.NoError(t, json.Unmarshal(descriptor.officialMetadata, &raw))
	require.Equal(t, model, raw["slug"])
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}, effortsFromManifestModel(t, raw))
	require.Equal(t, "xhigh", raw["multi_agent_reasoning_effort"])
	require.Equal(t, "v2", raw["multi_agent_version"])
	require.Equal(t, true, raw["use_responses_lite"])
	require.Equal(t, "code_mode_only", raw["tool_mode"])

	// Neither OAuth nor official API key should synthesize an Ultrafast tier.
	for _, kind := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
		account := &Account{Platform: PlatformOpenAI, Type: kind}
		caps := accountCodexToolCapabilities(account, model)
		require.NotContains(t, string(caps["service_tiers"]), "ultrafast")
		if kind == AccountTypeAPIKey {
			require.Equal(t, "false", string(caps["use_responses_lite"]))
		} else {
			require.Equal(t, "true", string(caps["use_responses_lite"]))
		}
	}

	// Audio input modality preservation across group manifest and API-key manifest completion.
	oauthAcct := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	officialAPIKey := Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://api.openai.com/v1"}}
	officialChatBridge := Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://api.openai.com/v1"}, Extra: map[string]any{"openai_responses_mode": "force_chat_completions"}}
	officialProbedFallback := Account{ID: 6, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://api.openai.com/v1"}, Extra: map[string]any{"openai_responses_supported": false}}
	relayNoAudio := Account{ID: 4, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://relay.example/v1"}}
	relayWithAudio := Account{ID: 5, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://relay.example/v1"}}
	relayWithAudio.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{
		Models: map[string]UpstreamModelMetadata{
			model: {ID: model, InputModalities: []string{"text", "image", "audio"}},
		},
	})

	for _, tc := range []struct {
		name      string
		accounts  []Account
		wantAudio bool
		wantLite  bool
	}{
		{"OAuth subscription preserves bundled audio", []Account{oauthAcct}, true, true},
		{"official OpenAI API key preserves audio on Responses", []Account{officialAPIKey}, true, false},
		{"official OpenAI API key strips audio on Chat bridge", []Account{officialChatBridge}, false, false},
		{"official OpenAI API key strips audio on probed Chat fallback", []Account{officialProbedFallback}, false, false},
		{"third-party relay without audio metadata excludes audio and Responses Lite", []Account{relayNoAudio}, false, false},
		{"third-party relay declaring audio preserves audio without Responses Lite", []Account{relayWithAudio}, true, false},
		{"mixed official and chat-bridged accounts exclude audio", []Account{officialAPIKey, officialChatBridge}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &GatewayService{accountRepo: codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{1: tc.accounts}}}
			body, err := svc.BuildCodexModelsManifestForGroup(context.Background(), &Group{ID: 1, Platform: PlatformOpenAI}, "", []string{model})
			require.NoError(t, err)
			models := decodeCodexManifestModels(t, body)
			require.Len(t, models, 1)
			want := []any{"text", "image"}
			if tc.wantAudio {
				want = []any{"text", "image", "audio"}
			}
			require.Equal(t, want, models[0]["input_modalities"])
			require.Equal(t, tc.wantLite, models[0]["use_responses_lite"])
			tiers, ok := models[0]["service_tiers"].([]any)
			require.True(t, ok)
			require.Len(t, tiers, 1)
			require.Equal(t, "priority", tiers[0].(map[string]any)["id"])
		})
	}

	// Mapped public alias follows target account's audio & Responses Lite capabilities.
	aliasedOfficial := Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://api.openai.com/v1", "model_mapping": map[string]any{"public": model}}}
	aliasedRelay := Account{ID: 8, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://relay.example/v1", "model_mapping": map[string]any{"public": model}}}
	for _, tc := range []struct {
		name    string
		account Account
		want    []any
	}{
		{"official alias keeps audio", aliasedOfficial, []any{"text", "image", "audio"}},
		{"relay alias excludes audio", aliasedRelay, []any{"text", "image"}},
	} {
		t.Run("alias/"+tc.name, func(t *testing.T) {
			svc := &GatewayService{accountRepo: codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{1: {tc.account}}}}
			body, err := svc.BuildCodexModelsManifestForGroup(context.Background(), &Group{ID: 1, Platform: PlatformOpenAI}, "", []string{"public"})
			require.NoError(t, err)
			models := decodeCodexManifestModels(t, body)
			require.Len(t, models, 1)
			require.Equal(t, tc.want, models[0]["input_modalities"])
			require.Equal(t, false, models[0]["use_responses_lite"])
		})
	}

	// CompleteAPIKeyCodexModelsManifestForClient stays consistent for official API keys,
	// including dated snapshots and explicit upstream input_modalities overrides.
	for _, tc := range []struct {
		name      string
		source    string
		converted bool
		account   *Account
		want      []any
	}{
		{"official Responses keeps audio", `{"data":[{"id":"gpt-6.3-astra"}]}`, true, &officialAPIKey, []any{"text", "image", "audio"}},
		{"official dated snapshot keeps audio without Responses Lite", `{"data":[{"id":"gpt-6.3-astra-2026-12-11"}]}`, true, &officialAPIKey, []any{"text", "image", "audio"}},
		{"official explicit non-audio list is respected", `{"data":[{"id":"gpt-6.3-astra","input_modalities":["text","image"]}]}`, true, &officialAPIKey, []any{"text", "image"}},
		{"official explicit non-audio manifest is respected", `{"models":[{"slug":"gpt-6.3-astra","input_modalities":["text","image"]}]}`, false, &officialAPIKey, []any{"text", "image"}},
		{"official Chat bridge strips audio", `{"data":[{"id":"gpt-6.3-astra"}]}`, true, &officialChatBridge, []any{"text", "image"}},
		{"official probed Chat fallback strips audio", `{"data":[{"id":"gpt-6.3-astra"}]}`, true, &officialProbedFallback, []any{"text", "image"}},
		{"relay without audio strips audio", `{"data":[{"id":"gpt-6.3-astra"}]}`, true, &relayNoAudio, []any{"text", "image"}},
		{"relay with audio keeps audio", `{"data":[{"id":"gpt-6.3-astra"}]}`, true, &relayWithAudio, []any{"text", "image", "audio"}},
	} {
		t.Run("api_key_manifest/"+tc.name, func(t *testing.T) {
			source := []byte(tc.source)
			body := source
			if tc.converted {
				body = convertOpenAIModelListToCodexManifestForAccount(source, tc.account)
			}
			response := &OpenAIModelsResponse{
				Body:                         body,
				upstreamSourceBody:           source,
				convertedFromOpenAIModelList: tc.converted,
			}
			require.NoError(t, (&OpenAIGatewayService{}).CompleteAPIKeyCodexModelsManifestForClient(response, tc.account))
			models := decodeCodexManifestModels(t, response.Body)
			require.Len(t, models, 1)
			require.Equal(t, tc.want, models[0]["input_modalities"])
			require.Equal(t, false, models[0]["use_responses_lite"])
		})
	}
}
