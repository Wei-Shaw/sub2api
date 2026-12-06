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

const geminiPicksTestSchema = `{"type":"object","properties":{"score":{"type":"integer","minimum":1,"maximum":10},"note":{"anyOf":[{"type":"string"},{"type":"null"}]}},"required":["score","note"],"additionalProperties":false}`

func TestApplyGeminiCompatResponseFormat(t *testing.T) {
	base := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":32000}}`)
	withTools := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"lookup"}]}]}`)

	tests := []struct {
		name       string
		req        []byte
		body       string
		responses  bool
		model      string
		wantMime   bool
		wantSchema string
	}{
		{name: "chat json_schema", req: base, body: `{"response_format":{"type":"json_schema","json_schema":{"name":"g","schema":` + geminiPicksTestSchema + `}}}`, wantMime: true, wantSchema: geminiPicksTestSchema},
		{name: "chat json_object", req: base, body: `{"response_format":{"type":"json_object"}}`, wantMime: true},
		{name: "responses json_schema", req: base, responses: true, body: `{"text":{"format":{"type":"json_schema","name":"g","schema":` + geminiPicksTestSchema + `}}}`, wantMime: true, wantSchema: geminiPicksTestSchema},
		{name: "responses chat-shaped field ignored", req: base, responses: true, body: `{"response_format":{"type":"json_object"}}`},
		{name: "chat text unchanged", req: base, body: `{"response_format":{"type":"text"}}`},
		{name: "no format unchanged", req: base, body: `{"messages":[]}`},
		{name: "tools present unchanged", req: withTools, body: `{"response_format":{"type":"json_object"}}`},
		{name: "image model unchanged", req: base, body: `{"response_format":{"type":"json_object"}}`, model: "gemini-3-pro-image-preview"},
		{name: "invalid body unchanged", req: base, body: `{"response_format":`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := tt.model
			if model == "" {
				model = "gemini-4-argon"
			}
			got := applyGeminiCompatResponseFormat(tt.req, []byte(tt.body), tt.responses, model)
			if !tt.wantMime {
				require.Equal(t, string(tt.req), string(got))
				return
			}
			require.Equal(t, "application/json", gjson.GetBytes(got, "generationConfig.responseMimeType").String())
			require.Equal(t, int64(32000), gjson.GetBytes(got, "generationConfig.maxOutputTokens").Int())
			schema := gjson.GetBytes(got, "generationConfig.responseJsonSchema")
			if tt.wantSchema == "" {
				require.False(t, schema.Exists(), string(got))
			} else {
				require.JSONEq(t, tt.wantSchema, schema.Raw)
			}
		})
	}
}

func TestMapGeminiFinishReasonToClaudeStopReason(t *testing.T) {
	cases := map[string]string{
		"STOP": "end_turn", "": "end_turn", "OTHER": "end_turn",
		"MAX_TOKENS": "max_tokens",
		"SAFETY":     "refusal", "RECITATION": "refusal", "PROHIBITED_CONTENT": "refusal",
		"BLOCKLIST": "refusal", "SPII": "refusal", "IMAGE_SAFETY": "refusal", "safety": "refusal",
	}
	for in, want := range cases {
		require.Equal(t, want, mapGeminiFinishReasonToClaudeStopReason(in), in)
	}
}

func newGeminiPicksTestService(upstreamBody, contentType string) (*GeminiMessagesCompatService, *geminiCompatHTTPUpstreamStub, *Account) {
	stub := &geminiCompatHTTPUpstreamStub{response: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := &GeminiMessagesCompatService{httpUpstream: stub, cfg: &config.Config{}}
	account := &Account{ID: 301, Platform: PlatformGemini, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "gemini-api-key"}, Concurrency: 1}
	return svc, stub, account
}

func runGeminiPicksChat(t *testing.T, svc *GeminiMessagesCompatService, account *Account, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(body)))
	_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(body))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return rec
}

func TestGeminiForwardAsChatCompletions_SendsResponseFormat(t *testing.T) {
	svc, stub, account := newGeminiPicksTestService(
		`{"candidates":[{"content":{"parts":[{"text":"{\"score\":7,\"note\":null}"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":5}}`,
		"application/json")
	body := `{"model":"gemini-4-argon","max_tokens":2000,"response_format":{"type":"json_schema","json_schema":{"name":"g","strict":true,"schema":` + geminiPicksTestSchema + `}},"messages":[{"role":"user","content":"grade this"}]}`
	rec := runGeminiPicksChat(t, svc, account, body)

	sent, err := io.ReadAll(stub.lastReq.Body)
	require.NoError(t, err)
	require.Equal(t, "application/json", gjson.GetBytes(sent, "generationConfig.responseMimeType").String(), string(sent))
	require.JSONEq(t, geminiPicksTestSchema, gjson.GetBytes(sent, "generationConfig.responseJsonSchema").Raw)
	require.Equal(t, `{"score":7,"note":null}`, gjson.Get(rec.Body.String(), "choices.0.message.content").String())
}

func TestGeminiForwardAsChatCompletions_SafetyFinishIsContentFilter(t *testing.T) {
	t.Run("non-stream", func(t *testing.T) {
		svc, _, account := newGeminiPicksTestService(
			`{"candidates":[{"content":{"parts":[{"text":"partial"}]},"finishReason":"SAFETY"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`,
			"application/json")
		rec := runGeminiPicksChat(t, svc, account, `{"model":"gemini-4-argon","messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, "content_filter", gjson.Get(rec.Body.String(), "choices.0.finish_reason").String(), rec.Body.String())
	})
	t.Run("stream", func(t *testing.T) {
		svc, _, account := newGeminiPicksTestService(
			`data: {"candidates":[{"content":{"parts":[{"text":"partial"}]}}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`+"\n\n"+
				`data: {"candidates":[{"content":{"parts":[{"text":" text"}]},"finishReason":"RECITATION"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2}}`+"\n\n",
			"text/event-stream")
		rec := runGeminiPicksChat(t, svc, account, `{"model":"gemini-4-argon","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		require.Contains(t, rec.Body.String(), `"finish_reason":"content_filter"`, rec.Body.String())
		require.NotContains(t, rec.Body.String(), `"finish_reason":"stop"`, rec.Body.String())
	})
	t.Run("normal stop unchanged", func(t *testing.T) {
		svc, _, account := newGeminiPicksTestService(
			`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`,
			"application/json")
		rec := runGeminiPicksChat(t, svc, account, `{"model":"gemini-4-argon","messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, "stop", gjson.Get(rec.Body.String(), "choices.0.finish_reason").String())
	})
}
