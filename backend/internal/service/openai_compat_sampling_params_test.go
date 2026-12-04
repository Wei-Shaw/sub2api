//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// The apicompat converters judge sampling parameters by the client's model
// name, but the request is renamed to the mapped upstream model only after
// conversion. A client alias mapped onto gpt-6-luna / gpt-6.2-sol must still
// lose temperature/top_p before the request leaves, or the upstream answers
// "Unsupported parameter: 'top_p'".

func samplingParamsResponsesAPIKeyAccount(mapping map[string]any) *Account {
	return &Account{
		ID:          2,
		Name:        "openai-compatible",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":       "sk-compatible",
			"model_mapping": mapping,
		},
		Extra: map[string]any{
			"openai_responses_supported": true,
		},
	}
}

func samplingParamsStopUpstream() *httpUpstreamRecorder {
	return &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"rid_sampling"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"stop before response parsing"}}`)),
	}}
}

func TestForwardAsChatCompletions_AliasMappedToReasoningModelStripsSamplingParams(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, upstreamModel := range []string{"gpt-6-luna", "gpt-6.2-sol"} {
		t.Run(upstreamModel, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			body := []byte(`{"model":"teamo-alias","messages":[{"role":"user","content":"hello"}],"temperature":0.3,"top_p":0.9,"stream":false}`)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set("api_key", &APIKey{ID: 99})

			upstream := samplingParamsStopUpstream()
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := samplingParamsResponsesAPIKeyAccount(map[string]any{"teamo-alias": upstreamModel})

			_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
			require.Error(t, err)
			require.Equal(t, upstreamModel, gjson.GetBytes(upstream.lastBody, "model").String())
			require.False(t, gjson.GetBytes(upstream.lastBody, "temperature").Exists(), "temperature must be stripped for %s", upstreamModel)
			require.False(t, gjson.GetBytes(upstream.lastBody, "top_p").Exists(), "top_p must be stripped for %s", upstreamModel)
		})
	}
}

func TestForwardAsChatCompletions_AliasMappedToNonReasoningModelKeepsSamplingParams(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, upstreamModel := range []string{"gpt-oss-120b", "gpt-4.1"} {
		t.Run(upstreamModel, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			body := []byte(`{"model":"teamo-alias","messages":[{"role":"user","content":"hello"}],"temperature":0.3,"top_p":0.9,"stream":false}`)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set("api_key", &APIKey{ID: 99})

			upstream := samplingParamsStopUpstream()
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := samplingParamsResponsesAPIKeyAccount(map[string]any{"teamo-alias": upstreamModel})

			_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
			require.Error(t, err)
			require.Equal(t, upstreamModel, gjson.GetBytes(upstream.lastBody, "model").String())
			require.InDelta(t, 0.3, gjson.GetBytes(upstream.lastBody, "temperature").Float(), 1e-9)
			require.InDelta(t, 0.9, gjson.GetBytes(upstream.lastBody, "top_p").Float(), 1e-9)
		})
	}
}

func TestForwardAsAnthropic_AliasMappedToReasoningModelStripsSamplingParams(t *testing.T) {
	gin.SetMode(gin.TestMode)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"teamo-alias","max_tokens":16,"temperature":0.3,"top_p":0.9,"messages":[{"role":"user","content":"hello"}],"stream":false}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	upstreamBody := strings.Join([]string{
		`data: {"type":"response.completed","response":{"id":"resp_1","object":"response","model":"gpt-6.2-sol","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_sampling_messages"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := &OpenAIGatewayService{
		httpUpstream: upstream,
		cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}
	account := samplingParamsResponsesAPIKeyAccount(map[string]any{"teamo-alias": "gpt-6.2-sol"})

	result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "gpt-6.2-sol", gjson.GetBytes(upstream.lastBody, "model").String())
	require.False(t, gjson.GetBytes(upstream.lastBody, "temperature").Exists(), "temperature must be stripped for gpt-6.2-sol")
	require.False(t, gjson.GetBytes(upstream.lastBody, "top_p").Exists(), "top_p must be stripped for gpt-6.2-sol")
}

func TestForwardAsAnthropic_ForceChatCompletionsAliasMappedToReasoningModelStripsSamplingParams(t *testing.T) {
	gin.SetMode(gin.TestMode)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"teamo-alias","max_tokens":16,"temperature":0.3,"top_p":0.9,"messages":[{"role":"user","content":"hello"}],"stream":false}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(
			`{"id":"chatcmpl_sampling","object":"chat.completion","model":"gpt-6-luna","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`,
		)),
	}}
	account := forceChatMessagesFallbackAccount()
	account.Credentials["model_mapping"] = map[string]any{"teamo-alias": "gpt-6-luna"}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}

	result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "gpt-6-luna", gjson.GetBytes(upstream.lastBody, "model").String())
	require.False(t, gjson.GetBytes(upstream.lastBody, "temperature").Exists(), "temperature must be stripped for gpt-6-luna")
	require.False(t, gjson.GetBytes(upstream.lastBody, "top_p").Exists(), "top_p must be stripped for gpt-6-luna")
}
