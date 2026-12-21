package service

import (
	"bytes"
	"context"
	"encoding/json"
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

func newCodexMaxOutputTokensTestOAuthAccount() *Account {
	return &Account{
		ID:          6101,
		Name:        "openai-codex-oauth",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{
			"access_token":       "oauth-token",
			"chatgpt_account_id": "chatgpt-acc",
		},
		Status:      StatusActive,
		Schedulable: true,
	}
}

func newCodexMaxOutputTokensIncompleteSSE(model string, outputTokens int) string {
	return "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"resp_trunc","object":"response","model":"` + model + `","status":"in_progress","output":[]}}` + "\n\n" +
		"event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","delta":"truncated output"}` + "\n\n" +
		"event: response.incomplete\n" +
		`data: {"type":"response.incomplete","response":{"id":"resp_trunc","object":"response","model":"` + model + `","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"truncated output"}]}],"usage":{"input_tokens":10,"output_tokens":` + gjson.Result{Type: gjson.Number, Num: float64(outputTokens)}.String() + `,"total_tokens":` + gjson.Result{Type: gjson.Number, Num: float64(10 + outputTokens)}.String() + `}}}` + "\n\n"
}

func TestApplyCodexOAuthTransform_PreservesMaxOutputTokensAndStripsCompactOrNull(t *testing.T) {
	t.Run("preserves positive max_output_tokens while stripping unsupported fields", func(t *testing.T) {
		reqBody := map[string]any{
			"model":                 "gpt-5.6-sol",
			"max_output_tokens":     json.Number("32"),
			"max_completion_tokens": json.Number("64"),
			"temperature":           0.7,
			"top_p":                 0.9,
			"input": []any{
				map[string]any{"role": "user", "content": "hi"},
			},
		}

		res := applyCodexOAuthTransform(reqBody, false, false)
		require.NoError(t, res.Error)
		require.Equal(t, json.Number("32"), reqBody["max_output_tokens"])
		require.NotContains(t, reqBody, "max_completion_tokens")
		require.NotContains(t, reqBody, "temperature")
		require.NotContains(t, reqBody, "top_p")
	})

	t.Run("strips explicit null max_output_tokens", func(t *testing.T) {
		reqBody := map[string]any{
			"model":             "gpt-5.6-sol",
			"max_output_tokens": nil,
			"input": []any{
				map[string]any{"role": "user", "content": "hi"},
			},
		}

		res := applyCodexOAuthTransform(reqBody, false, false)
		require.NoError(t, res.Error)
		require.True(t, res.Modified)
		require.NotContains(t, reqBody, "max_output_tokens")
	})

	t.Run("strips max_output_tokens for compact requests", func(t *testing.T) {
		reqBody := map[string]any{
			"model":             "gpt-5.6-sol",
			"max_output_tokens": 32,
			"store":             false,
			"stream":            true,
			"input": []any{
				map[string]any{"role": "user", "content": "hi"},
			},
		}

		res := applyCodexOAuthTransform(reqBody, true, true)
		require.NoError(t, res.Error)
		require.True(t, res.Modified)
		require.NotContains(t, reqBody, "max_output_tokens")
		require.NotContains(t, reqBody, "store")
		require.NotContains(t, reqBody, "stream")
	})
}

func TestOpenAIGatewayService_Forward_CodexOAuthPreservesMaxOutputTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name         string
		userAgent    string
		accountType  string
		body         string
		wantUpstream int64
	}{
		{
			name:         "non-codex client preserves max_output_tokens",
			userAgent:    "curl/8.0",
			accountType:  AccountTypeOAuth,
			body:         `{"model":"gpt-5.6-sol","input":"write a long essay","max_output_tokens":32,"stream":false}`,
			wantUpstream: 32,
		},
		{
			name:         "codex cli preserves max_output_tokens",
			userAgent:    CodexCanonicalUserAgent(),
			accountType:  AccountTypeOAuth,
			body:         `{"model":"gpt-5.6-sol","input":"write a long essay","max_output_tokens":32,"stream":false}`,
			wantUpstream: 32,
		},
		{
			name:         "openai setup_token preserves max_output_tokens",
			userAgent:    "curl/8.0",
			accountType:  AccountTypeSetupToken,
			body:         `{"model":"gpt-5.6-sol","input":"write a long essay","max_output_tokens":32,"stream":false}`,
			wantUpstream: 32,
		},
		{
			name:         "chat-style max_tokens normalizes to max_output_tokens",
			userAgent:    "curl/8.0",
			accountType:  AccountTypeOAuth,
			body:         `{"model":"gpt-5.6-sol","input":"write a long essay","max_tokens":32,"stream":false}`,
			wantUpstream: 32,
		},
		{
			name:         "null max_output_tokens falls back to max_tokens",
			userAgent:    "curl/8.0",
			accountType:  AccountTypeOAuth,
			body:         `{"model":"gpt-5.6-sol","input":"write a long essay","max_output_tokens":null,"max_tokens":32,"stream":false}`,
			wantUpstream: 32,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{
				resp: &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(newCodexMaxOutputTokensIncompleteSSE("gpt-5.6-sol", 32))),
				},
			}
			svc := &OpenAIGatewayService{
				cfg:          &config.Config{},
				httpUpstream: upstream,
			}
			account := newCodexMaxOutputTokensTestOAuthAccount()
			account.Type = tc.accountType

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(tc.body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("User-Agent", tc.userAgent)
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

			res, err := svc.Forward(context.Background(), c, account, []byte(tc.body))
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Len(t, upstream.bodies, 1)
			require.Equal(t, tc.wantUpstream, gjson.GetBytes(upstream.bodies[0], "max_output_tokens").Int())
			require.False(t, gjson.GetBytes(upstream.bodies[0], "max_tokens").Exists())
			require.Equal(t, "incomplete", gjson.GetBytes(rec.Body.Bytes(), "status").String())
			require.Equal(t, "max_output_tokens", gjson.GetBytes(rec.Body.Bytes(), "incomplete_details.reason").String())
			require.Equal(t, int64(32), gjson.GetBytes(rec.Body.Bytes(), "usage.output_tokens").Int())
		})
	}
}

func TestOpenAIGatewayService_Forward_CodexOAuthCompactStripsMaxOutputTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, body := range []string{
		`{"model":"gpt-5.6-sol","input":[{"type":"message","role":"user","content":"hi"}],"max_output_tokens":32}`,
		`{"model":"gpt-5.6-sol","input":[{"type":"message","role":"user","content":"hi"}],"max_tokens":32}`,
	} {
		upstream := &httpUpstreamRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"resp_cmp","object":"response.compaction","output":[],"usage":{"input_tokens":5,"output_tokens":2}}`)),
			},
		}
		svc := &OpenAIGatewayService{
			cfg:          &config.Config{},
			httpUpstream: upstream,
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Request.Header.Set("User-Agent", "curl/8.0")
		SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

		res, err := svc.Forward(context.Background(), c, newCodexMaxOutputTokensTestOAuthAccount(), []byte(body))
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Len(t, upstream.bodies, 1)
		require.False(t, gjson.GetBytes(upstream.bodies[0], "max_output_tokens").Exists())
		require.False(t, gjson.GetBytes(upstream.bodies[0], "max_tokens").Exists())
	}
}

func TestOpenAIGatewayService_Forward_CodexOAuthRetriesMaxOutputTokensRejection(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"gpt-5.6-sol","input":"hi","max_output_tokens":32,"stream":false}`)
	upstream := &httpUpstreamRecorder{
		responses: []*http.Response{
			newOpenAIRejectedFieldTestResponse(http.StatusBadRequest, `{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: max_output_tokens","param":"max_output_tokens","type":"invalid_request_error"}}`),
			{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"object\":\"response\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")),
			},
		},
	}
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{},
		httpUpstream: upstream,
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("User-Agent", "curl/8.0")
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

	res, err := svc.Forward(context.Background(), c, newCodexMaxOutputTokensTestOAuthAccount(), body)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Len(t, upstream.bodies, 2)
	require.Equal(t, int64(32), gjson.GetBytes(upstream.bodies[0], "max_output_tokens").Int())
	require.False(t, gjson.GetBytes(upstream.bodies[1], "max_output_tokens").Exists())
}

func TestForwardAsChatCompletions_CodexOAuthPreservesMaxOutputTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name            string
		minOutputTokens int
		body            string
		wantUpstream    int64
	}{
		{
			name:            "max_tokens=32 with min_output_tokens=16",
			minOutputTokens: 16,
			body:            `{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"write a long essay"}],"max_tokens":32,"stream":false}`,
			wantUpstream:    32,
		},
		{
			name:            "max_completion_tokens=32 preferred over max_tokens",
			minOutputTokens: 16,
			body:            `{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"write a long essay"}],"max_tokens":200,"max_completion_tokens":32,"stream":false}`,
			wantUpstream:    32,
		},
		{
			name:            "default floor keeps 128 for small max_tokens",
			minOutputTokens: 0,
			body:            `{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"write a long essay"}],"max_tokens":32,"stream":false}`,
			wantUpstream:    128,
		},
		{
			name:            "tiny probe max_tokens=1 raised to minimum floor 16",
			minOutputTokens: 16,
			body:            `{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"hi"}],"max_tokens":1,"stream":false}`,
			wantUpstream:    16,
		},
		{
			name:            "responses-shaped payload preserves max_output_tokens",
			minOutputTokens: 16,
			body:            `{"model":"gpt-5.6-sol","input":[{"role":"user","content":"hi"}],"max_output_tokens":32,"stream":false}`,
			wantUpstream:    32,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{
				resp: &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(newCodexMaxOutputTokensIncompleteSSE("gpt-5.6-sol", int(tc.wantUpstream)))),
				},
			}
			cfg := &config.Config{}
			cfg.Gateway.MinOutputTokens = tc.minOutputTokens
			svc := &OpenAIGatewayService{
				cfg:          cfg,
				httpUpstream: upstream,
			}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(tc.body))
			c.Request.Header.Set("Content-Type", "application/json")

			res, err := svc.ForwardAsChatCompletions(context.Background(), c, newCodexMaxOutputTokensTestOAuthAccount(), []byte(tc.body), "", "")
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Len(t, upstream.bodies, 1)
			require.Equal(t, tc.wantUpstream, gjson.GetBytes(upstream.bodies[0], "max_output_tokens").Int())
			require.False(t, gjson.GetBytes(upstream.bodies[0], "max_tokens").Exists())
			require.False(t, gjson.GetBytes(upstream.bodies[0], "max_completion_tokens").Exists())
			require.Equal(t, "length", gjson.GetBytes(rec.Body.Bytes(), "choices.0.finish_reason").String())
			require.Equal(t, tc.wantUpstream, gjson.GetBytes(rec.Body.Bytes(), "usage.completion_tokens").Int())
		})
	}
}

func TestForwardAsChatCompletions_CodexOAuthRetriesMaxOutputTokensRejection(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("strips rejected max_output_tokens and retries once", func(t *testing.T) {
		body := []byte(`{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"hi"}],"max_tokens":32,"stream":false}`)
		upstream := &httpUpstreamRecorder{
			responses: []*http.Response{
				newOpenAIRejectedFieldTestResponse(http.StatusBadRequest, `{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: max_output_tokens","param":"max_output_tokens","type":"invalid_request_error"}}`),
				{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"object\":\"response\",\"model\":\"gpt-5.6-sol\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")),
				},
			},
		}
		cfg := &config.Config{}
		cfg.Gateway.MinOutputTokens = 16
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")

		res, err := svc.ForwardAsChatCompletions(context.Background(), c, newCodexMaxOutputTokensTestOAuthAccount(), body, "", "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Len(t, upstream.bodies, 2)
		require.Equal(t, int64(32), gjson.GetBytes(upstream.bodies[0], "max_output_tokens").Int())
		require.False(t, gjson.GetBytes(upstream.bodies[1], "max_output_tokens").Exists())
		require.Equal(t, "ok", gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.content").String())
	})

	t.Run("does not retry non-rejected-field 400 error", func(t *testing.T) {
		body := []byte(`{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"hi"}],"max_tokens":32,"stream":false}`)
		upstream := &httpUpstreamRecorder{
			responses: []*http.Response{
				newOpenAIRejectedFieldTestResponse(http.StatusBadRequest, `{"error":{"code":"invalid_value","message":"Invalid 'max_output_tokens': integer below minimum value.","param":"max_output_tokens","type":"invalid_request_error"}}`),
			},
		}
		cfg := &config.Config{}
		cfg.Gateway.MinOutputTokens = 16
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")

		res, err := svc.ForwardAsChatCompletions(context.Background(), c, newCodexMaxOutputTokensTestOAuthAccount(), body, "", "")
		require.Error(t, err)
		require.Nil(t, res)
		require.Len(t, upstream.bodies, 1)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})
}

func TestForwardAsAnthropic_CodexOAuthPreservesMaxOutputTokensAndRetriesRejection(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("preserves max_tokens as max_output_tokens and maps incomplete to max_tokens stop_reason", func(t *testing.T) {
		body := []byte(`{"model":"gpt-5.6-sol","max_tokens":32,"stream":false,"messages":[{"role":"user","content":"write a long essay"}]}`)
		upstream := &httpUpstreamRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(newCodexMaxOutputTokensIncompleteSSE("gpt-5.6-sol", 32))),
			},
		}
		cfg := &config.Config{}
		cfg.Gateway.MinOutputTokens = 16
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")

		res, err := svc.ForwardAsAnthropic(context.Background(), c, newCodexMaxOutputTokensTestOAuthAccount(), body, "", "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Len(t, upstream.bodies, 1)
		require.Equal(t, int64(32), gjson.GetBytes(upstream.bodies[0], "max_output_tokens").Int())
		require.Equal(t, "max_tokens", gjson.GetBytes(rec.Body.Bytes(), "stop_reason").String())
		require.Equal(t, int64(32), gjson.GetBytes(rec.Body.Bytes(), "usage.output_tokens").Int())
	})

	t.Run("claude code max_tokens=1 probe is raised to floor and never sent as 1", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			minOutputTokens int
			want            int64
		}{
			{name: "default_floor_128", minOutputTokens: 0, want: 128},
			{name: "min_floor_16", minOutputTokens: 16, want: 16},
		} {
			t.Run(tc.name, func(t *testing.T) {
				body := []byte(`{"model":"gpt-5.6-sol","max_tokens":1,"stream":false,"messages":[{"role":"user","content":"hi"}]}`)
				upstream := &httpUpstreamRecorder{
					resp: &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_probe\",\"object\":\"response\",\"model\":\"gpt-5.6-sol\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"hi\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")),
					},
				}
				cfg := &config.Config{}
				cfg.Gateway.MinOutputTokens = tc.minOutputTokens
				svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}

				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
				c.Request.Header.Set("Content-Type", "application/json")

				res, err := svc.ForwardAsAnthropic(context.Background(), c, newCodexMaxOutputTokensTestOAuthAccount(), body, "", "")
				require.NoError(t, err)
				require.NotNil(t, res)
				require.Len(t, upstream.bodies, 1)
				require.Equal(t, tc.want, gjson.GetBytes(upstream.bodies[0], "max_output_tokens").Int())
			})
		}
	})

	t.Run("strips rejected max_output_tokens and retries with Codex headers intact", func(t *testing.T) {
		body := []byte(`{"model":"gpt-5.6-sol","max_tokens":256,"stream":false,"messages":[{"role":"user","content":"hi"}]}`)
		upstream := &httpUpstreamRecorder{
			responses: []*http.Response{
				newOpenAIRejectedFieldTestResponse(http.StatusBadRequest, `{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: max_output_tokens","param":"max_output_tokens","type":"invalid_request_error"}}`),
				{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"object\":\"response\",\"model\":\"gpt-5.6-sol\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")),
				},
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")

		res, err := svc.ForwardAsAnthropic(context.Background(), c, newCodexMaxOutputTokensTestOAuthAccount(), body, "sess_1", "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Len(t, upstream.bodies, 2)
		require.Equal(t, int64(256), gjson.GetBytes(upstream.bodies[0], "max_output_tokens").Int())
		require.False(t, gjson.GetBytes(upstream.bodies[1], "max_output_tokens").Exists())
		require.NotEmpty(t, upstream.requests[1].Header.Get("originator"))
		require.Equal(t, upstream.requests[0].Header.Get("session_id"), upstream.requests[1].Header.Get("session_id"))
		require.Equal(t, "ok", gjson.GetBytes(rec.Body.Bytes(), "content.0.text").String())
	})
}
