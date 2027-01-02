//go:build unit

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

func TestGeminiNonStreamingFinalFrame(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		model         = "gemini-2.5-flash"
		messagesBody  = `{"model":"` + model + `","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
		chatBody      = `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`
		responsesBody = `{"model":"` + model + `","input":"hi"}`
		nativeBody    = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	)
	type entry struct {
		body    string
		forward func(HTTPUpstream, *gin.Context, []byte) (*ForwardResult, error)
	}
	antigravityService := func(upstream HTTPUpstream) *AntigravityGatewayService {
		return newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
	}
	antigravityAccount := testAntigravityOAuthAccount(1, map[string]any{model: model})
	geminiService := func(upstream HTTPUpstream) *GeminiMessagesCompatService {
		return &GeminiMessagesCompatService{tokenProvider: &GeminiTokenProvider{}, httpUpstream: upstream, cfg: &config.Config{}}
	}
	codeAssistAccount := &Account{
		ID: 2, Platform: PlatformGemini, Type: AccountTypeOAuth, Concurrency: 1,
		Credentials: map[string]any{"access_token": "token", "project_id": "project-1"},
	}
	entries := map[string]entry{
		"antigravity messages": {messagesBody, func(u HTTPUpstream, c *gin.Context, body []byte) (*ForwardResult, error) {
			return antigravityService(u).Forward(context.Background(), c, antigravityAccount, body, false)
		}},
		"antigravity native": {nativeBody, func(u HTTPUpstream, c *gin.Context, body []byte) (*ForwardResult, error) {
			return antigravityService(u).ForwardGemini(context.Background(), c, antigravityAccount, model, "generateContent", false, body, false)
		}},
		"antigravity chat": {chatBody, func(u HTTPUpstream, c *gin.Context, body []byte) (*ForwardResult, error) {
			return antigravityService(u).ForwardAsChatCompletions(context.Background(), c, antigravityAccount, body, nil)
		}},
		"antigravity responses": {responsesBody, func(u HTTPUpstream, c *gin.Context, body []byte) (*ForwardResult, error) {
			return antigravityService(u).ForwardAsResponses(context.Background(), c, antigravityAccount, body, nil)
		}},
		"code assist messages": {messagesBody, func(u HTTPUpstream, c *gin.Context, body []byte) (*ForwardResult, error) {
			return geminiService(u).Forward(context.Background(), c, codeAssistAccount, body)
		}},
		"code assist native": {nativeBody, func(u HTTPUpstream, c *gin.Context, body []byte) (*ForwardResult, error) {
			return geminiService(u).ForwardNative(context.Background(), c, codeAssistAccount, model, "generateContent", false, body)
		}},
		"code assist chat": {chatBody, func(u HTTPUpstream, c *gin.Context, body []byte) (*ForwardResult, error) {
			return geminiService(u).ForwardAsChatCompletions(context.Background(), c, codeAssistAccount, body)
		}},
		"code assist responses": {responsesBody, func(u HTTPUpstream, c *gin.Context, body []byte) (*ForwardResult, error) {
			return geminiService(u).ForwardAsResponses(context.Background(), c, codeAssistAccount, body)
		}},
	}

	const (
		text      = `{"candidates":[{"content":{"role":"model","parts":[{"text":"partial "}]}}]}`
		moreText  = `{"candidates":[{"content":{"role":"model","parts":[{"text":"answer"}]}}]}`
		maxTokens = `{"candidates":[{"content":{"role":"model"},"finishReason":"MAX_TOKENS"}]}`
		safety    = `{"candidates":[{"content":{},"finishReason":"SAFETY","finishMessage":"blocked","safetyRatings":[{"blocked":true}]}]}`
		stop      = `{"candidates":[{"content":{"role":"model","parts":[{"text":"answer"}]},"finishReason":"STOP"}]}`
	)
	messages := func(stopReason string) map[string]string {
		return map[string]string{"content.#.text": `["partial answer"]`, "stop_reason": `"` + stopReason + `"`}
	}
	native := func(rest string) map[string]string {
		return map[string]string{"@this": `{"candidates":[{"content":{"parts":[{"text":"partial answer"}],"role":"model"}` + rest + `}]}`}
	}
	const blocked = `,"finishMessage":"blocked","finishReason":"SAFETY","safetyRatings":[{"blocked":true}]`

	for _, tt := range []struct {
		name, entry string
		frames      []string
		want        map[string]string
	}{
		{"max tokens", "antigravity messages", []string{text, moreText, maxTokens}, messages("max_tokens")},
		{"safety", "antigravity messages", []string{text, moreText, safety}, messages("refusal")},
		{"max tokens", "antigravity native", []string{text, moreText, maxTokens}, native(`,"finishReason":"MAX_TOKENS"`)},
		{"safety", "antigravity native", []string{text, moreText, safety}, native(blocked)},
		{"max tokens", "antigravity chat", []string{text, moreText, maxTokens}, map[string]string{"choices.0.message.content": `"partial answer"`, "choices.0.finish_reason": `"length"`}},
		{"max tokens", "antigravity responses", []string{text, moreText, maxTokens}, map[string]string{"output.0.content.0.text": `"partial answer"`, "status": `"incomplete"`}},
		{"max tokens", "code assist messages", []string{text, moreText, maxTokens}, messages("max_tokens")},
		{"max tokens", "code assist native", []string{text, moreText, maxTokens}, native(`,"finishReason":"MAX_TOKENS"`)},
		{"safety", "code assist native", []string{text, moreText, safety}, native(blocked)},
		{"max tokens", "code assist chat", []string{text, moreText, maxTokens}, map[string]string{"choices.0.message.content": `"partial answer"`, "choices.0.finish_reason": `"length"`}},
		{"max tokens", "code assist responses", []string{text, moreText, maxTokens}, map[string]string{"output.0.content.0.text": `"partial answer"`, "status": `"incomplete"`}},

		{"frame after the finish", "code assist native", []string{text, moreText,
			`{"candidates":[{"content":{"parts":[]},"finishReason":"MAX_TOKENS"}]}`, `{"candidates":[{"content":{}}]}`,
		}, native(`,"finishReason":"MAX_TOKENS"`)},
		{"several candidates", "code assist native", []string{
			`{"candidates":[{"content":{"parts":[{"text":"a"}]}},{"index":1,"content":{"parts":[{"text":"b"}]}}]}`,
			`{"candidates":[{"index":1,"content":{"parts":[{"text":"c"}]}}]}`,
			`{"candidates":[{"finishReason":"SAFETY"},{"index":1,"finishReason":"STOP"}]}`,
		}, map[string]string{"candidates": `[{"content":{"parts":[{"text":"ac"}]},"index":1}]`}},

		{"final frame with parts", "antigravity native", []string{text, safety, stop}, native(`,"finishReason":"STOP"`)},
		{"final frame with parts", "code assist native", []string{text, safety, stop}, native(`,"finishReason":"STOP"`)},
		{"final frame with empty text", "antigravity native", []string{text, moreText,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"","thoughtSignature":"sig"}]},"finishReason":"STOP"}]}`,
		}, map[string]string{"candidates": `[{"content":{"parts":[{"text":"partial answer","thoughtSignature":"sig"}],"role":"model"},"finishReason":"STOP"}]`}},
	} {
		t.Run(tt.entry+"/"+tt.name, func(t *testing.T) {
			var sse strings.Builder
			for _, frame := range tt.frames {
				_, _ = sse.WriteString(`data: {"response":` + frame + "}\n\n")
			}
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sse.String())),
			}}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			e := entries[tt.entry]
			c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(e.body))

			_, err := e.forward(upstream, c, []byte(e.body))

			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			for path, want := range tt.want {
				require.Equal(t, want, gjson.Get(rec.Body.String(), path).Raw, "%s in %s", path, rec.Body.String())
			}
		})
	}
}
