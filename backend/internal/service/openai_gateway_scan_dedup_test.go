package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIRequestBodyMayContainEmptyBase64DataURI(t *testing.T) {
	largeB64 := strings.Repeat("AAAA", 16*1024)
	tests := []struct {
		name      string
		body      string
		prefilter bool
		emptyImg  bool
	}{
		{
			name:      "non-empty valid base64 images",
			body:      `{"model":"gpt-6.2-astra","input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + largeB64 + `"}]}]}`,
			prefilter: false,
			emptyImg:  false,
		},
		{
			name:      "non-empty escaped slash base64",
			body:      `{"model":"gpt-6.2-astra","input":[{"type":"input_image","image_url":"data:image/jpeg;base64,\/9j\/4AAQ"}]}`,
			prefilter: false,
			emptyImg:  false,
		},
		{
			name:      "empty base64 data uri",
			body:      `{"model":"gpt-6.2-astra","input":[{"type":"input_image","image_url":"data:image/png;base64,"}]}`,
			prefilter: true,
			emptyImg:  true,
		},
		{
			name:      "ascii whitespace only base64",
			body:      `{"model":"gpt-6.2-astra","input":[{"type":"input_image","image_url":"data:image/png;base64,  \t\n\r "}]}`,
			prefilter: true,
			emptyImg:  true,
		},
		{
			name:      "unicode whitespace escape base64",
			body:      `{"model":"gpt-6.2-astra","input":[{"type":"input_image","image_url":"data:image/png;base64,\u00a0\u3000"}]}`,
			prefilter: true,
			emptyImg:  true,
		},
		{
			name:      "raw utf8 nbsp whitespace base64",
			body:      "{\"model\":\"gpt-6.2-astra\",\"input\":[{\"type\":\"input_image\",\"image_url\":\"data:image/png;base64,\u00a0\"}]}",
			prefilter: true,
			emptyImg:  true,
		},
		{
			name:      "unicode escaped base64 keyword",
			body:      `{"model":"gpt-6.2-astra","input":[{"type":"input_image","image_url":"data:image/png;\u0062ase64,"}]}`,
			prefilter: true,
			emptyImg:  true,
		},
		{
			name:      "fourth image empty after three valid images",
			body:      `{"model":"gpt-6.2-astra","input":[{"type":"input_image","image_url":"data:image/png;base64,QUFB"},{"type":"input_image","image_url":"data:image/png;base64,QkJC"},{"type":"input_image","image_url":"data:image/png;base64,Q0ND"},{"type":"input_image","image_url":"data:image/png;base64,   "}]}`,
			prefilter: true,
			emptyImg:  true,
		},
		{
			name:      "input_image with valid image_url but nested empty content",
			body:      `{"model":"gpt-6.2-astra","input":[{"type":"input_image","image_url":"data:image/png;base64,QUFB","content":[{"type":"input_image","image_url":"data:image/png;base64,"}]}]}`,
			prefilter: true,
			emptyImg:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)
			require.Equal(t, tc.prefilter, openAIRequestBodyMayContainEmptyBase64DataURI(raw))
			require.Equal(t, tc.emptyImg, openAIRequestBodyMayContainEmptyBase64InputImage(raw))
		})
	}
}

func TestOpenAIRequestViewExpandedFields(t *testing.T) {
	body := []byte(`{
		"model": " gpt-6.2-astra ",
		"stream": true,
		"prompt_cache_key": " pck-1 ",
		"previous_response_id": " resp_123 ",
		"service_tier": " priority ",
		"reasoning": {"effort": " minimal "},
		"reasoning_effort": " high ",
		"metadata": {"user_id": " user_99 "},
		"instructions": " follow rules ",
		"store": false,
		"parallel_tool_calls": true,
		"text": {"verbosity": "low", "format": {"type": "json_schema"}},
		"response_format": {"type": "json_object"},
		"max_output_tokens": 4096,
		"max_tokens": 2048,
		"max_completion_tokens": 1024,
		"prompt_cache_retention": "24h",
		"safety_identifier": "safe-1",
		"prompt_cache_options": {"enabled": true},
		"input": [{"type": "message", "role": "user", "content": "hi"}]
	}`)

	view := newOpenAIRequestView(body)
	require.Equal(t, "gpt-6.2-astra", view.Model)
	require.True(t, view.Stream)
	require.Equal(t, "pck-1", view.PromptCacheKey)
	require.True(t, view.HasPreviousResponseID)
	require.Equal(t, "resp_123", view.PreviousResponseID)
	require.Equal(t, "priority", view.ServiceTier)
	require.Equal(t, "minimal", view.ReasoningEffort)
	require.Equal(t, "high", view.ReasoningEffortTop)
	require.Equal(t, "user_99", view.MetadataUserID)
	require.True(t, view.HasInstructions)
	require.False(t, view.InstructionsEmpty)
	require.Equal(t, `" follow rules "`, view.InstructionsRaw)
	require.True(t, view.StoreIsFalse)
	require.True(t, view.HasParallelToolCalls)
	require.True(t, view.HasTextVerbosity)
	require.Equal(t, "json_schema", view.TextFormatType)
	require.Equal(t, "json_object", view.ResponseFormatType)
	require.True(t, view.MaxOutputTokens.Exists())
	require.Equal(t, float64(4096), view.MaxOutputTokens.Value())
	require.True(t, view.MaxTokens.Exists())
	require.Equal(t, float64(2048), view.MaxTokens.Value())
	require.True(t, view.HasMaxCompletionTokens)
	require.True(t, view.HasPromptCacheRetention)
	require.True(t, view.HasSafetyIdentifier)
	require.True(t, view.HasPromptCacheOptions)
	require.True(t, view.Input.IsArray())

	// Escaped keys and first-key precedence match gjson.GetBytes.
	escaped := []byte(`{"\u006dodel":"first","model":"second","\u0073tore":false,"instructions":"   "}`)
	ev := newOpenAIRequestView(escaped)
	require.Equal(t, "first", ev.Model)
	require.True(t, ev.StoreIsFalse)
	require.True(t, ev.HasInstructions)
	require.True(t, ev.InstructionsEmpty)

	// Non-object root and empty body return safe zero views with InstructionsEmpty=true.
	arrView := newOpenAIRequestView([]byte(`[{"model":"x"}]`))
	require.Empty(t, arrView.Model)
	require.True(t, arrView.InstructionsEmpty)
	emptyView := newOpenAIRequestView(nil)
	require.True(t, emptyView.InstructionsEmpty)

	// Duplicate parent keys: nested lookups follow gjson.GetBytes and continue until child exists.
	dupParent := []byte(`{
		"model": "gpt-6.2-astra",
		"reasoning": {},
		"reasoning": {"effort": "high"},
		"metadata": {},
		"metadata": {"user_id": "sess-1"},
		"text": {},
		"text": {"verbosity": "low"},
		"text": {"format": {"type": "json_schema"}},
		"response_format": {},
		"response_format": {"type": "json_schema"}
	}`)
	dv := newOpenAIRequestView(dupParent)
	require.Equal(t, "high", dv.ReasoningEffort)
	require.Equal(t, "sess-1", dv.MetadataUserID)
	require.True(t, dv.HasTextVerbosity)
	require.Equal(t, "json_schema", dv.TextFormatType)
	require.Equal(t, "json_schema", dv.ResponseFormatType)
}

func TestFilterOpenAIResponsesNoneReasoningEffortForAccountFastPath(t *testing.T) {
	acct := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"base_url": "https://compat.example.com/v1",
		},
	}

	unchanged := []byte(`{"model":"gpt-6.2-astra","reasoning":{"effort":"medium"},"input":[{"type":"message","role":"user","content":"hello"}]}`)
	out, err := filterOpenAIResponsesNoneReasoningEffortForAccount(acct, unchanged)
	require.NoError(t, err)
	require.Equal(t, string(unchanged), string(out))

	noneNested := []byte(`{"model":"gpt-6.2-astra","reasoning":{"effort":"none"}}`)
	out, err = filterOpenAIResponsesNoneReasoningEffortForAccount(acct, noneNested)
	require.NoError(t, err)
	require.NotContains(t, string(out), "reasoning")

	noneTop := []byte(`{"model":"gpt-6.2-astra","reasoning_effort":"NONE"}`)
	out, err = filterOpenAIResponsesNoneReasoningEffortForAccount(acct, noneTop)
	require.NoError(t, err)
	require.NotContains(t, string(out), "reasoning_effort")

	escapedKey := []byte(`{"model":"gpt-6.2-astra","\u0072easoning":{"effort":"none"}}`)
	out, err = filterOpenAIResponsesNoneReasoningEffortForAccount(acct, escapedKey)
	require.NoError(t, err)
	require.NotContains(t, string(out), "none")

	dupParentEmpty := []byte(`{"model":"gpt-6.2-astra","reasoning":{},"reasoning":{"effort":"none"}}`)
	out, err = filterOpenAIResponsesNoneReasoningEffortForAccount(acct, dupParentEmpty)
	require.NoError(t, err)
	require.Equal(t, `{"model":"gpt-6.2-astra","reasoning":{"effort":"none"}}`, string(out))
}

func TestOpenAIResponsesRejectedFieldRetryStateLazyHash(t *testing.T) {
	initial := []byte(`{"model":"gpt-6.2-astra","max_output_tokens":100}`)
	state := newOpenAIResponsesRejectedFieldRetryState(initial)
	require.Nil(t, state.seenBodyHashes)
	require.NotNil(t, state.initialBody)

	// Re-submitting initial body hashes lazily and is rejected.
	require.False(t, state.Allow(initial))
	require.Nil(t, state.initialBody)
	require.Len(t, state.seenBodyHashes, 1)

	retry1 := []byte(`{"model":"gpt-6.2-astra"}`)
	require.True(t, state.Allow(retry1))
	require.False(t, state.Allow(retry1))

	retry2 := []byte(`{"model":"gpt-6.2-astra","stream":true}`)
	require.True(t, state.Allow(retry2))

	// remember() also initializes initialBody hash lazily.
	state2 := newOpenAIResponsesRejectedFieldRetryState(initial)
	state2.remember(retry1)
	require.Nil(t, state2.initialBody)
	require.False(t, state2.Allow(initial))
	require.False(t, state2.Allow(retry1))
	require.True(t, state2.Allow(retry2))
}

func TestSetOpenAICodexRoutingHintFromBodyNonOAuthStripsHeader(t *testing.T) {
	acct := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
	}
	headers := http.Header{}
	headers.Set("X-Codex-Routing-Hint", "stale-hint")

	setOpenAICodexRoutingHintFromBody(headers, acct, []byte(`{"model":"gpt-6.2-astra","service_tier":"priority"}`))
	require.Empty(t, headers.Get("X-Codex-Routing-Hint"))
}

func TestRememberOpenCodeInboundSessionFromView(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name string
		body string
	}{
		{name: "prompt_cache_key", body: `{"model":"m","prompt_cache_key":"sess-pck"}`},
		{name: "plain_metadata_user_id", body: `{"model":"m","metadata":{"user_id":"user-plain"}}`},
		{name: "json_metadata_user_id", body: `{"model":"m","metadata":{"user_id":"{\"session_id\":\"sess-json\"}"}}`},
		{name: "empty_body", body: ``},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c1, _ := gin.CreateTestContext(httptest.NewRecorder())
			c2, _ := gin.CreateTestContext(httptest.NewRecorder())
			raw := []byte(tc.body)

			rememberOpenCodeInboundBody(c1, raw)
			rememberOpenCodeInboundSessionFromView(c2, newOpenAIRequestView(raw))

			require.Equal(t, openCodeInboundBodies(c1), openCodeInboundBodies(c2))
		})
	}
}

func TestCanonicalRequestedReasoningEffortWithFields(t *testing.T) {
	body := []byte(`{"model":"gpt-6.2-astra-high","reasoning":{"effort":"medium"},"reasoning_effort":"low","output_config":{"effort":"xhigh"}}`)
	got := CanonicalRequestedReasoningEffortWithFields(body, "medium", "low", "xhigh", "gpt-6.2-astra-high")
	require.NotNil(t, got)
	require.Equal(t, "medium", *got)

	got2 := CanonicalRequestedReasoningEffortWithFields(body, "", "low", "xhigh", "gpt-6.2-astra-high")
	require.NotNil(t, got2)
	require.Equal(t, "low", *got2)

	got3 := CanonicalRequestedReasoningEffortWithFields(body, "", "", "xhigh", "gpt-6.2-astra-high")
	require.NotNil(t, got3)
	require.Equal(t, "xhigh", *got3)

	got4 := CanonicalRequestedReasoningEffortWithFields([]byte(`{"model":"gpt-6.2-astra-high"}`), "", "", "", "gpt-6.2-astra-high")
	require.NotNil(t, got4)
	require.Equal(t, "high", *got4)

	cfgUpdate := []byte(`{"model":"gpt-6.2-astra","reasoning":{"effort":"low"},"input":[{"type":"configuration_update","reasoning":{"effort":"max"}}]}`)
	got5 := CanonicalRequestedReasoningEffortWithFields(cfgUpdate, "low", "", "", "gpt-6.2-astra")
	require.NotNil(t, got5)
	require.Equal(t, "max", *got5)

	// Duplicate parent keys in explicitRequestedReasoningEffortFromBody match gjson.GetBytes.
	require.Equal(t, "high", explicitRequestedReasoningEffortFromBody([]byte(`{"reasoning":{},"reasoning":{"effort":"high"}}`)))
	require.Equal(t, "xhigh", explicitRequestedReasoningEffortFromBody([]byte(`{"output_config":{},"output_config":{"effort":"xhigh"}}`)))
}

func TestNormalizeOpenAIResponsesLegacyIngressValidatedNonObjectRoot(t *testing.T) {
	_, _, err := normalizeOpenAIResponsesLegacyIngressValidated(nil, []byte(`[]`), true, "")
	require.Error(t, err)
}
