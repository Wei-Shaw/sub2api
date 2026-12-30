package service

import (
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

func TestStripKimiFixedSamplingParams(t *testing.T) {
	kimiAccount := &Account{
		ID:       1,
		Platform: PlatformKimi,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "sk-kimi-test",
			"base_url": DefaultKimiCodingBaseURL,
		},
	}

	t.Run("strips locked sampling fields for active Kimi fixed-sampling models", func(t *testing.T) {
		models := []string{
			"k3",
			"k3-256k",
			"kimi-k3",
			"kimi-k3-256k",
			"k3.1-pro",
			"k3.1-pro-highspeed",
			"kimi-k3.1-pro",
			"kimi-k3.1-pro-highspeed",
			"k3.2-flash",
			"kimi-k3.2-flash",
			"K3.2-FLASH",
			"kimi-code/k3.2-flash",
			"moonshot/kimi-k3.2-flash",
			"kimi-for-coding",
			"kimi-for-coding-highspeed",
		}
		for _, model := range models {
			t.Run(model, func(t *testing.T) {
				raw := []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"temperature":0.7,"top_p":1,"presence_penalty":0.2,"frequency_penalty":0.3,"n":2,"reasoning_effort":"high","max_tokens":512,"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object","properties":{"temperature":{"type":"number"}}}}}]}`)
				orig := append([]byte(nil), raw...)

				got := stripKimiFixedSamplingParams(kimiAccount, "https://api.kimi.com/coding/v1/chat/completions", raw)

				require.Equal(t, orig, raw, "input slice must not be mutated in place")
				require.False(t, gjson.GetBytes(got, "temperature").Exists())
				require.False(t, gjson.GetBytes(got, "top_p").Exists())
				require.False(t, gjson.GetBytes(got, "presence_penalty").Exists())
				require.False(t, gjson.GetBytes(got, "frequency_penalty").Exists())
				require.Equal(t, int64(2), gjson.GetBytes(got, "n").Int(), "n must not be stripped silently")
				require.Equal(t, "high", gjson.GetBytes(got, "reasoning_effort").String())
				require.Equal(t, int64(512), gjson.GetBytes(got, "max_tokens").Int())
				require.Equal(t, "number", gjson.GetBytes(got, "tools.0.function.parameters.properties.temperature.type").String(), "nested temperature schema must stay intact")
			})
		}
	})

	t.Run("strips explicit temperature values including 0, 1, and null", func(t *testing.T) {
		for _, value := range []string{"0", "0.6", "1", "1.0", "null"} {
			body := []byte(`{"model":"k3.2-flash","temperature":` + value + `,"messages":[{"role":"user","content":"hi"}]}`)
			got := stripKimiFixedSamplingParams(kimiAccount, "https://api.kimi.com/coding/v1/chat/completions", body)
			require.False(t, gjson.GetBytes(got, "temperature").Exists(), "temperature=%s should be stripped", value)
		}
	})

	t.Run("preserves older, retired, and unknown models unchanged", func(t *testing.T) {
		for _, model := range []string{
			"kimi-k2",
			"kimi-k2-0711-preview",
			"kimi-k2-0905-preview",
			"kimi-k2-turbo-preview",
			"kimi-k2-thinking",
			"kimi-k2-thinking-turbo",
			"kimi-k2.5",
			"kimi-k2.6",
			"kimi-k2.7-code",
			"moonshot-v1-32k",
			"kimi-latest",
			"kimi-k30",
			"foo-k3",
			"gpt-5.4",
		} {
			body := []byte(`{"model":"` + model + `","temperature":0.7,"top_p":0.9,"messages":[{"role":"user","content":"hi"}]}`)
			got := stripKimiFixedSamplingParams(kimiAccount, "https://api.moonshot.cn/v1/chat/completions", body)
			require.Equal(t, body, got, "model %s should remain byte-identical", model)
		}
	})

	t.Run("returns body unchanged when no locked sampling fields are present or JSON is invalid", func(t *testing.T) {
		clean := []byte(`{"model":"k3.2-flash","messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, clean, stripKimiFixedSamplingParams(kimiAccount, "https://api.kimi.com/coding/v1/chat/completions", clean))

		invalid := []byte(`{"model":"k3.2-flash","temperature":0.7`)
		require.Equal(t, invalid, stripKimiFixedSamplingParams(kimiAccount, "https://api.kimi.com/coding/v1/chat/completions", invalid))

		require.Nil(t, stripKimiFixedSamplingParams(kimiAccount, "https://api.kimi.com/coding/v1/chat/completions", nil))
	})

	t.Run("scopes strictly to Kimi platform or official Kimi hosts", func(t *testing.T) {
		body := []byte(`{"model":"kimi-k3.2-flash","temperature":0.7,"top_p":0.9,"messages":[{"role":"user","content":"hi"}]}`)

		// PlatformKimi with a custom relay still strips.
		got := stripKimiFixedSamplingParams(kimiAccount, "https://kimi-relay.internal/v1/chat/completions", body)
		require.False(t, gjson.GetBytes(got, "temperature").Exists())

		// PlatformKimi mounted on third-party hosted gateways (Ollama Cloud, OpenCode Go/Zen) stays untouched.
		for _, hostedURL := range []string{
			"https://ollama.com/v1/chat/completions",
			"https://www.ollama.com/v1/messages",
			"https://opencode.ai/zen/go/v1/chat/completions",
			"https://opencode.ai/zen/v1/chat/completions",
		} {
			got = stripKimiFixedSamplingParams(kimiAccount, hostedURL, body)
			require.Equal(t, body, got, "third-party hosted gateway %s must remain byte-identical", hostedURL)
		}

		// OpenAI API-key account pointing at official Kimi hosts strips.
		openaiAPIKey := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		for _, u := range []string{
			"https://api.kimi.com/coding/v1/chat/completions",
			"https://api.kimi.ai:443/coding/v1/chat/completions",
			"https://api.moonshot.cn/v1/chat/completions",
			"https://api.moonshot.ai/v1/chat/completions",
		} {
			got = stripKimiFixedSamplingParams(openaiAPIKey, u, body)
			require.False(t, gjson.GetBytes(got, "temperature").Exists(), "official host %s should strip", u)
		}

		// Non-Kimi hosts and lookalike hostnames stay untouched.
		for _, u := range []string{
			"https://api.openai.com/v1/chat/completions",
			"https://openrouter.ai/api/v1/chat/completions",
			"https://evil-api.kimi.com/v1/chat/completions",
			"https://api.kimi.com.evil.example/v1/chat/completions",
		} {
			got = stripKimiFixedSamplingParams(openaiAPIKey, u, body)
			require.Equal(t, body, got, "non-Kimi host %s must remain byte-identical", u)
		}

		// Nil and OAuth accounts stay untouched.
		require.Equal(t, body, stripKimiFixedSamplingParams(nil, "https://api.kimi.com/coding/v1/chat/completions", body))
		oauthAccount := &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		require.Equal(t, body, stripKimiFixedSamplingParams(oauthAccount, "https://api.kimi.com/coding/v1/chat/completions", body))
	})
}

func TestKimiFixedSamplingStrippedAcrossGatewayOutboundPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("raw chat completions strips sampling after model mapping and keeps failover source intact", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"chatcmpl_1","object":"chat.completion","model":"k3.2-flash","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`)),
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		account := &Account{
			ID:       101,
			Name:     "kimi-coding",
			Platform: PlatformKimi,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":      "sk-kimi-coding",
				"api_protocol": APIProtocolChatCompletions,
				"base_url":     DefaultKimiCodingBaseURL,
				"model_mapping": map[string]any{
					"fast-kimi": "k3.2-flash",
				},
			},
		}
		payload := []byte(`{"model":"fast-kimi","stream":false,"temperature":0.7,"top_p":0.9,"presence_penalty":0.1,"frequency_penalty":0.2,"messages":[{"role":"user","content":"hello"}]}`)
		origPayload := append([]byte(nil), payload...)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(payload)))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, payload, "", "")
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, origPayload, payload, "original request body must stay unmodified for retries")
		require.NotNil(t, upstream.lastReq)
		require.Equal(t, "https://api.kimi.com/coding/v1/chat/completions", upstream.lastReq.URL.String())
		require.Equal(t, "k3.2-flash", gjson.GetBytes(upstream.lastBody, "model").String())
		require.False(t, gjson.GetBytes(upstream.lastBody, "temperature").Exists())
		require.False(t, gjson.GetBytes(upstream.lastBody, "top_p").Exists())
		require.False(t, gjson.GetBytes(upstream.lastBody, "presence_penalty").Exists())
		require.False(t, gjson.GetBytes(upstream.lastBody, "frequency_penalty").Exists())

		// Reusing the same payload on a non-Kimi OpenAI account preserves original sampling parameters.
		openaiUpstream := &httpUpstreamRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"chatcmpl_2","object":"chat.completion","model":"gpt-4.1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`)),
			},
		}
		openaiSvc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: openaiUpstream}
		openaiAccount := &Account{
			ID:       105,
			Name:     "openai-fallback",
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "sk-openai",
				"base_url": "https://relay.example.com/v1",
				"model_mapping": map[string]any{
					"fast-kimi": "gpt-4.1",
				},
			},
			Extra: map[string]any{
				"openai_responses_supported": false,
			},
		}
		c2, _ := gin.CreateTestContext(httptest.NewRecorder())
		c2.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(payload)))
		_, err = openaiSvc.ForwardAsChatCompletions(context.Background(), c2, openaiAccount, payload, "", "")
		require.NoError(t, err)
		require.InDelta(t, 0.7, gjson.GetBytes(openaiUpstream.lastBody, "temperature").Float(), 1e-9)
		require.InDelta(t, 0.9, gjson.GetBytes(openaiUpstream.lastBody, "top_p").Float(), 1e-9)
	})

	t.Run("reverse model mapping to variable-temperature model preserves sampling", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"chatcmpl_rev","object":"chat.completion","model":"kimi-k2-thinking","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`)),
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		account := &Account{
			ID:       106,
			Name:     "kimi-reverse-map",
			Platform: PlatformKimi,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":      "sk-kimi-coding",
				"api_protocol": APIProtocolChatCompletions,
				"base_url":     DefaultKimiPayGBaseURL,
				"model_mapping": map[string]any{
					"k3": "kimi-k2-thinking",
				},
			},
		}
		payload := []byte(`{"model":"k3","stream":false,"temperature":0.7,"top_p":0.9,"messages":[{"role":"user","content":"hello"}]}`)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(payload)))

		_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, payload, "", "")
		require.NoError(t, err)
		require.Equal(t, "kimi-k2-thinking", gjson.GetBytes(upstream.lastBody, "model").String())
		require.InDelta(t, 0.7, gjson.GetBytes(upstream.lastBody, "temperature").Float(), 1e-9)
		require.InDelta(t, 0.9, gjson.GetBytes(upstream.lastBody, "top_p").Float(), 1e-9)
	})

	t.Run("native responses and openai passthrough to official Kimi strip sampling and penalties", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		kimiAccount := &Account{
			ID:       102,
			Name:     "kimi-responses",
			Platform: PlatformKimi,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":      "sk-kimi-coding",
				"api_protocol": APIProtocolResponses,
				"base_url":     DefaultKimiCodingBaseURL,
			},
		}
		payload := []byte(`{"model":"k3.2-flash","input":"hello","stream":false,"temperature":0.5,"top_p":0.8,"presence_penalty":0.1,"frequency_penalty":0.2,"reasoning":{"effort":"high"}}`)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(payload)))

		req, err := svc.buildUpstreamRequest(context.Background(), c, kimiAccount, payload, "sk-kimi-coding", false, "", false)
		require.NoError(t, err)
		bodyBytes, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Equal(t, "https://api.kimi.com/coding/v1/responses", req.URL.String())
		require.False(t, gjson.GetBytes(bodyBytes, "temperature").Exists())
		require.False(t, gjson.GetBytes(bodyBytes, "top_p").Exists())
		require.False(t, gjson.GetBytes(bodyBytes, "presence_penalty").Exists())
		require.False(t, gjson.GetBytes(bodyBytes, "frequency_penalty").Exists())
		require.Equal(t, "high", gjson.GetBytes(bodyBytes, "reasoning.effort").String())

		// Real reachable OpenAI passthrough account pointing at official Kimi host via Forward.
		passthroughUpstream := &httpUpstreamRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"resp_1","object":"response","model":"k3.2-flash","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":2}}`)),
			},
		}
		passSvc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: passthroughUpstream}
		passthroughAccount := &Account{
			ID:       107,
			Name:     "openai-passthrough-kimi",
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "sk-kimi-coding",
				"base_url": DefaultKimiCodingBaseURL,
			},
			Extra: map[string]any{
				"openai_passthrough": true,
			},
		}
		cPass, _ := gin.CreateTestContext(httptest.NewRecorder())
		cPass.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(payload)))
		SetOpenAIClientTransport(cPass, OpenAIClientTransportHTTP)

		_, err = passSvc.Forward(context.Background(), cPass, passthroughAccount, payload)
		require.NoError(t, err)
		require.NotNil(t, passthroughUpstream.lastReq)
		require.Equal(t, "https://api.kimi.com/coding/v1/responses", passthroughUpstream.lastReq.URL.String())
		require.False(t, gjson.GetBytes(passthroughUpstream.lastBody, "temperature").Exists())
		require.False(t, gjson.GetBytes(passthroughUpstream.lastBody, "top_p").Exists())
		require.False(t, gjson.GetBytes(passthroughUpstream.lastBody, "presence_penalty").Exists())
		require.False(t, gjson.GetBytes(passthroughUpstream.lastBody, "frequency_penalty").Exists())
	})

	t.Run("native anthropic and anthropic gateway paths strip locked params and preserve top_k", func(t *testing.T) {
		payload := []byte(`{"model":"k3.2-flash","max_tokens":128,"temperature":0.4,"top_p":0.9,"top_k":40,"presence_penalty":0.1,"frequency_penalty":0.2,"messages":[{"role":"user","content":"hello"}]}`)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(payload)))

		// OpenAIGatewayService native Anthropic builder (PlatformKimi)
		openaiSvc := &OpenAIGatewayService{cfg: &config.Config{}}
		kimiAnthropicAccount := &Account{
			ID:       103,
			Name:     "kimi-anthropic",
			Platform: PlatformKimi,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":      "sk-kimi-coding",
				"api_protocol": APIProtocolAnthropic,
				"base_url":     DefaultKimiCodingAnthropicBaseURL,
			},
		}
		targetURL, err := openaiSvc.nativeAnthropicTargetURL(kimiAnthropicAccount)
		require.NoError(t, err)
		nativeReq, forwardedBody, err := openaiSvc.buildNativeAnthropicUpstreamRequest(context.Background(), c, kimiAnthropicAccount, payload, "sk-kimi-coding", targetURL)
		require.NoError(t, err)
		nativeBytes, err := io.ReadAll(nativeReq.Body)
		require.NoError(t, err)
		require.Equal(t, forwardedBody, nativeBytes)
		require.False(t, gjson.GetBytes(nativeBytes, "temperature").Exists())
		require.False(t, gjson.GetBytes(nativeBytes, "top_p").Exists())
		require.False(t, gjson.GetBytes(nativeBytes, "presence_penalty").Exists())
		require.False(t, gjson.GetBytes(nativeBytes, "frequency_penalty").Exists())
		require.Equal(t, int64(40), gjson.GetBytes(nativeBytes, "top_k").Int())

		// GatewayService standard & passthrough builders (PlatformAnthropic pointing at api.kimi.com)
		gatewaySvc := &GatewayService{cfg: &config.Config{}}
		anthropicKimiAccount := &Account{
			ID:       104,
			Name:     "anthropic-pointing-at-kimi",
			Platform: PlatformAnthropic,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "sk-kimi-coding",
				"base_url": DefaultKimiCodingAnthropicBaseURL,
			},
		}
		gwReq, gwWire, err := gatewaySvc.buildUpstreamRequest(context.Background(), c, anthropicKimiAccount, payload, "sk-kimi-coding", "apikey", "k3.2-flash", false, false)
		require.NoError(t, err)
		gwBytes, err := io.ReadAll(gwReq.Body)
		require.NoError(t, err)
		require.Equal(t, gwWire, gwBytes)
		require.False(t, gjson.GetBytes(gwBytes, "temperature").Exists())
		require.False(t, gjson.GetBytes(gwBytes, "top_p").Exists())
		require.False(t, gjson.GetBytes(gwBytes, "presence_penalty").Exists())
		require.False(t, gjson.GetBytes(gwBytes, "frequency_penalty").Exists())
		require.Equal(t, int64(40), gjson.GetBytes(gwBytes, "top_k").Int())

		passReq, passWire, err := gatewaySvc.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, anthropicKimiAccount, payload, "sk-kimi-coding")
		require.NoError(t, err)
		passBytes, err := io.ReadAll(passReq.Body)
		require.NoError(t, err)
		require.Equal(t, passWire, passBytes)
		require.False(t, gjson.GetBytes(passBytes, "temperature").Exists())
		require.False(t, gjson.GetBytes(passBytes, "top_p").Exists())
		require.False(t, gjson.GetBytes(passBytes, "presence_penalty").Exists())
		require.False(t, gjson.GetBytes(passBytes, "frequency_penalty").Exists())
		require.Equal(t, int64(40), gjson.GetBytes(passBytes, "top_k").Int())
	})

	t.Run("kimi anthropic account connection test omits temperature", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader(
					"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
						"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
				)),
			},
		}
		testSvc := &AccountTestService{
			cfg:          &config.Config{},
			httpUpstream: upstream,
		}
		account := &Account{
			ID:       108,
			Name:     "kimi-anthropic-test",
			Platform: PlatformKimi,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":      "sk-kimi-coding",
				"api_protocol": APIProtocolAnthropic,
				"base_url":     DefaultKimiCodingAnthropicBaseURL,
			},
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/108/test", nil)

		err := testSvc.testCNProviderAnthropicConnection(c, account, "k3.2-flash")
		require.NoError(t, err)
		require.NotNil(t, upstream.lastReq)
		require.Equal(t, "https://api.kimi.com/coding/v1/messages", upstream.lastReq.URL.String())
		require.False(t, gjson.GetBytes(upstream.lastBody, "temperature").Exists())
	})
}
