package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func forwardWithOpenAIPromptCacheOptions(t *testing.T, account *Account, model, userAgent string) *httpUpstreamRecorder {
	t.Helper()
	body := []byte(fmt.Sprintf(`{"model":%q,"stream":false,"prompt_cache_options":{"mode":"implicit","ttl":"12h"},"prompt_cache_retention":"24h","safety_identifier":"sid","input":"hi"}`, model))
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		newOpenAIRejectedFieldTestResponse(http.StatusOK, `{"output":[],"usage":{"input_tokens":1,"output_tokens":1}}`),
	}}
	c := newOpenAIRejectedFieldTestContext(body)
	c.Request.Header.Set("User-Agent", userAgent)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

	_, err := newOpenAIRejectedFieldTestService(upstream).Forward(context.Background(), c, account, body)

	require.NoError(t, err)
	require.Len(t, upstream.bodies, 1)
	return upstream
}

func TestOpenAIGatewayService_Forward_PromptCacheOptionsFollowHostAndModel(t *testing.T) {
	const (
		openAI     = "https://api.openai.com/v1"
		azure      = "https://res.services.ai.azure.com/openai/v1"
		compatible = "https://compat.example/v1"
	)
	tests := []struct {
		name    string
		baseURL string
		model   string
		mapping map[string]any
		sent    string
		kept    bool
	}{
		{name: "default host", model: "gpt-6.1-sol", kept: true},
		{name: "openai", baseURL: openAI, model: "gpt-6.1-sol", kept: true},
		{name: "openai regional", baseURL: "https://eu.api.openai.com/v1", model: "gpt-6.1-sol", kept: true},
		{name: "azure openai", baseURL: "https://res.openai.azure.com/openai/v1/", model: "gpt-6.1-sol", kept: true},
		{name: "azure foundry", baseURL: azure, model: "gpt-6.1-sol", kept: true},
		{name: "azure cognitive services", baseURL: "https://res.cognitiveservices.azure.com/openai/v1", model: "gpt-6.1-sol", kept: true},
		{name: "azure in other case", baseURL: "https://Res.OpenAI.Azure.com./openai/v1", model: "gpt-6.1-sol", kept: true},
		{name: "first model that takes them", baseURL: azure, model: "gpt-5.6-terra", kept: true},
		{name: "mapped to a newer model", baseURL: azure, model: "prod-chat", mapping: map[string]any{"prod-chat": "gpt-5.6-sol"}, sent: "gpt-5.6-sol", kept: true},

		{name: "compatible host", baseURL: compatible, model: "gpt-6.1-sol"},
		{name: "openai lookalike", baseURL: "https://api.openai.com.compat.example/v1", model: "gpt-6.1-sol"},
		{name: "azure lookalike", baseURL: "https://res.openai.azure.com.compat.example/v1", model: "gpt-6.1-sol"},
		{name: "azure name without a dot", baseURL: "https://myopenai.azure.com/v1", model: "gpt-6.1-sol"},
		{name: "older model on openai", baseURL: openAI, model: "gpt-5.5"},
		{name: "older model on azure", baseURL: azure, model: "gpt-5.4"},
		{name: "mapped to an older model", baseURL: azure, model: "gpt-6.1-sol", mapping: map[string]any{"gpt-6.1-sol": "gpt-5.4"}, sent: "gpt-5.4"},
		{name: "deployment name without the model", baseURL: azure, model: "prod-chat"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := newOpenAIRejectedFieldTestAccount()
			account.Credentials["base_url"] = tt.baseURL
			if tt.mapping != nil {
				account.Credentials["model_mapping"] = tt.mapping
			}

			sent := gjson.ParseBytes(forwardWithOpenAIPromptCacheOptions(t, account, tt.model, "curl/8.0").bodies[0])

			wantModel := tt.model
			if tt.sent != "" {
				wantModel = tt.sent
			}
			require.Equal(t, wantModel, sent.Get("model").String())
			if tt.kept {
				require.Equal(t, `{"mode":"implicit","ttl":"12h"}`, sent.Get("prompt_cache_options").Raw)
			} else {
				require.False(t, sent.Get("prompt_cache_options").Exists())
			}
			require.False(t, sent.Get("prompt_cache_retention").Exists())
			require.False(t, sent.Get("safety_identifier").Exists())
		})
	}
}

func TestOpenAIGatewayService_Forward_PromptCacheOptionsUnchangedForCodexAndChatGPT(t *testing.T) {
	t.Run("codex client keeps them on any host and model", func(t *testing.T) {
		upstream := forwardWithOpenAIPromptCacheOptions(t, newOpenAIRejectedFieldTestAccount(), "gpt-5.5", "codex_cli_rs/0.150.0")
		require.Equal(t, `{"mode":"implicit","ttl":"12h"}`, gjson.GetBytes(upstream.bodies[0], "prompt_cache_options").Raw)
	})
	t.Run("chatgpt account drops them", func(t *testing.T) {
		upstream := forwardWithOpenAIPromptCacheOptions(t, newOpenAIOAuthNamespaceTestAccount(), "gpt-6.1-sol", "curl/8.0")
		require.Equal(t, "chatgpt.com", upstream.lastReq.URL.Hostname())
		require.False(t, gjson.GetBytes(upstream.bodies[0], "prompt_cache_options").Exists())
	})
}

func TestOpenAIGatewayService_Forward_PromptCacheOptionsRemovedFromCompaction(t *testing.T) {
	body := []byte(`{"model":"gpt-6.1-sol","stream":true,"prompt_cache_options":{"mode":"implicit","ttl":"12h"},"input":[{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"}]}`)
	account := newOpenAIRejectedFieldTestAccount()
	account.Credentials["base_url"] = "https://api.openai.com/v1"
	account.Credentials["compact_model_mapping"] = map[string]any{"gpt-6.1-sol": "gpt-5.5"}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		newOpenAIRejectedFieldTestResponse(http.StatusNotFound, `{"error":{"message":"The model 'gpt-6.1-sol' does not exist","type":"invalid_request_error","param":"model","code":"model_not_found"}}`),
		{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader("event: response.completed\n" +
				`data: {"type":"response.completed","response":{"id":"resp_1","object":"response","model":"gpt-5.5","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n")),
		},
	}}
	c := newOpenAIRejectedFieldTestContext(body)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

	_, err := newOpenAIRejectedFieldTestService(upstream).Forward(context.Background(), c, account, body)

	require.NoError(t, err)
	require.Len(t, upstream.bodies, 2)
	for i, model := range []string{"gpt-6.1-sol", "gpt-5.5"} {
		require.Equal(t, model, gjson.GetBytes(upstream.bodies[i], "model").String())
		require.False(t, gjson.GetBytes(upstream.bodies[i], "prompt_cache_options").Exists())
	}
}
