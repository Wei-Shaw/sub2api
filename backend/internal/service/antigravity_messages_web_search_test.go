package service

import (
	"context"
	"fmt"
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

func forwardAntigravityMessagesWebSearch(t *testing.T, stream bool, frames []string) string {
	t.Helper()
	body := []byte(fmt.Sprintf(`{"model":"claude-sonnet-4-6","max_tokens":1024,"stream":%t,"tools":[{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"search"}]}`, stream))
	c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)
	resp := antigravityCompatSuccessResponse()
	var sse strings.Builder
	for _, frame := range frames {
		_, _ = sse.WriteString("data: {\"response\":" + frame + "}\n\n")
	}
	resp.Body = io.NopCloser(strings.NewReader(sse.String()))
	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{resp}}
	svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)

	_, err := svc.Forward(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), body, false)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, recorder.Code)
	return recorder.Body.String()
}

// antigravityReplyContent returns the content blocks the client ends up with.
func antigravityReplyContent(t *testing.T, reply string, stream bool) []gjson.Result {
	t.Helper()
	if !stream {
		require.Equal(t, "end_turn", gjson.Get(reply, "stop_reason").String())
		return gjson.Get(reply, "content").Array()
	}
	var blocks []gjson.Result
	var text string
	open := false
	events := sseDataPayloads(reply)
	for _, raw := range events {
		event := gjson.Parse(raw)
		switch event.Get("type").String() {
		case "content_block_start":
			require.False(t, open)
			require.Equal(t, int64(len(blocks)), event.Get("index").Int())
			blocks = append(blocks, event.Get("content_block"))
			open, text = true, ""
		case "content_block_delta":
			text += event.Get("delta.text").String()
		case "content_block_stop":
			require.True(t, open)
			require.Equal(t, int64(len(blocks)-1), event.Get("index").Int())
			if last := &blocks[len(blocks)-1]; last.Get("type").String() == "text" {
				*last = gjson.Parse(fmt.Sprintf(`{"type":"text","text":%q}`, text))
			}
			open = false
		}
	}
	require.Equal(t, "end_turn", gjson.Get(events[len(events)-2], "delta.stop_reason").String())
	require.Equal(t, "message_stop", gjson.Get(events[len(events)-1], "type").String())
	return blocks
}

func TestAntigravityMessagesReturnWebSearchBlocks(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		sourceA = `{"web":{"uri":"https://a.test/","title":"A"}}`
		sourceB = `{"web":{"uri":"https://b.test/","title":"B"}}`
		resultA = `{"type":"web_search_result","url":"https://a.test/","title":"A"}`
		resultB = `{"type":"web_search_result","url":"https://b.test/","title":"B"}`
	)
	text := func(metadata string) string {
		return `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"groundingMetadata":` + metadata + `}]}`
	}
	stop := func(metadata string) string {
		return `{"candidates":[{"finishReason":"STOP","groundingMetadata":` + metadata + `}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3}}`
	}
	cases := []struct {
		name    string
		frames  []string
		queries []string
		results string
	}{
		{"text and finish in one frame", []string{`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["one"],"groundingChunks":[` + sourceA + `]}}]}`}, []string{"one"}, resultA},
		{"finish frame without parts", []string{text(`null`), stop(`{"webSearchQueries":["one"],"groundingChunks":[` + sourceA + `]}`)}, []string{"one"}, resultA},
		{"new sources in each frame", []string{text(`{"webSearchQueries":["one"],"groundingChunks":[` + sourceA + `]}`), stop(`{"webSearchQueries":["two"],"groundingChunks":[` + sourceB + `]}`)}, []string{"one", "two"}, resultA + "," + resultB},
		{"text in both frames", []string{
			`{"candidates":[{"content":{"parts":[{"text":"o"}]},"groundingMetadata":{"webSearchQueries":["one"],"groundingChunks":[` + sourceA + `]}}]}`,
			`{"candidates":[{"content":{"parts":[{"text":"k"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["two"],"groundingChunks":[` + sourceB + `]}}]}`,
		}, []string{"one", "two"}, resultA + "," + resultB},
		{"repeated sources", []string{text(`{"webSearchQueries":["one"],"groundingChunks":[` + sourceA + `]}`), stop(`{"webSearchQueries":["one"],"groundingChunks":[` + sourceA + "," + sourceB + `]}`)}, []string{"one"}, resultA + "," + resultB},
		{"queries only", []string{text(`{"webSearchQueries":["one"],"groundingChunks":[]}`), stop(`{}`)}, []string{"one"}, ""},
		{"sources only", []string{text(`{}`), stop(`{"webSearchQueries":null,"groundingChunks":[` + sourceA + `]}`)}, []string{""}, resultA},
		{"no search", []string{text(`{}`), stop(`{"webSearchQueries":[],"groundingChunks":[{}]}`)}, nil, ""},
	}
	for _, tt := range cases {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/stream=%t", tt.name, stream), func(t *testing.T) {
				blocks := antigravityReplyContent(t, forwardAntigravityMessagesWebSearch(t, stream, tt.frames), stream)
				require.Len(t, blocks, 1+2*len(tt.queries))
				text, searches := blocks[0], blocks[1:]
				if !stream {
					text, searches = blocks[len(blocks)-1], blocks[:len(blocks)-1]
				}
				require.JSONEq(t, `{"type":"text","text":"ok"}`, text.Raw)
				ids := map[string]bool{}
				results := tt.results
				for i, query := range tt.queries {
					call, result := searches[2*i], searches[2*i+1]
					id := call.Get("id").String()
					require.False(t, ids[id])
					ids[id] = true
					require.JSONEq(t, fmt.Sprintf(`{"type":"server_tool_use","id":%q,"name":"web_search","input":{"query":%q}}`, id, query), call.Raw)
					require.JSONEq(t, fmt.Sprintf(`{"type":"web_search_tool_result","tool_use_id":%q,"content":[%s]}`, id, results), result.Raw)
					results = ""
				}
			})
		}
	}
}

func TestAntigravityWebSearchBlocksAreReplayedAsText(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reply := forwardAntigravityMessagesWebSearch(t, false, []string{
		`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["one"],"groundingChunks":[{"web":{"uri":"https://a.test/","title":"A"}}]}}]}`,
	})
	const issuedByAnthropic = `[{"type":"server_tool_use","id":"srvtoolu_01A","name":"web_search","input":{"query":"other"}},{"type":"web_search_tool_result","tool_use_id":"srvtoolu_01A","content":[{"type":"web_search_result","url":"https://b.test/","title":"B","encrypted_content":"opaque"}]},{"type":"text","text":"done"}]`
	body := []byte(`{"model":"claude-sonnet-4-6","max_tokens":1024,"messages":[{"role":"user","content":"search"},{"role":"assistant","content":` + gjson.Get(reply, "content").Raw +
		`},{"role":"user","content":"again"},{"role":"assistant","content":` + issuedByAnthropic + `},{"role":"user","content":"thanks"}]}`)
	c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)
	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}}
	svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
	_, err := svc.Forward(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), body, false)
	require.NoError(t, err)
	require.Len(t, upstream.requestBodies, 1)

	contents := gjson.GetBytes(upstream.requestBodies[0], "request.contents")
	texts := contents.Get("1.parts.#.text").Array()
	require.Len(t, texts, 3)
	require.Equal(t, "one", gjson.Get(texts[0].String(), "input.query").String())
	require.Equal(t, "https://a.test/", gjson.Get(texts[1].String(), "content.0.url").String())
	require.Equal(t, "ok", texts[2].String())
	require.JSONEq(t, `["done"]`, contents.Get("3.parts.#.text").Raw)
}

func TestAntigravityOpenAICompatKeepsWebSearchFooter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const frame = `data: {"response":{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["one"],"groundingChunks":[{"web":{"uri":"https://a.test/","title":"A"}}]}}]}}` + "\n\n"
	for _, stream := range []bool{true, false} {
		for path, body := range map[string]string{
			"/v1/chat/completions": `{"model":"gemini-3.1-pro-high","stream":%t,"messages":[{"role":"user","content":"search"}]}`,
			"/v1/responses":        `{"model":"gemini-3.1-pro-high","stream":%t,"input":"search"}`,
		} {
			t.Run(fmt.Sprintf("%s/stream=%t", path, stream), func(t *testing.T) {
				payload := []byte(fmt.Sprintf(body, stream))
				c, recorder := newAntigravityCompatContext(http.MethodPost, path, payload)
				resp := antigravityCompatSuccessResponse()
				resp.Body = io.NopCloser(strings.NewReader(frame))
				svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, &queuedHTTPUpstreamStub{responses: []*http.Response{resp}})
				forward := svc.ForwardAsChatCompletions
				if path == "/v1/responses" {
					forward = svc.ForwardAsResponses
				}
				_, err := forward(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), payload, nil)
				require.NoError(t, err)
				require.Contains(t, recorder.Body.String(), "Web search queries: one")
				require.Contains(t, recorder.Body.String(), "[A](https://a.test/)")
				require.NotContains(t, recorder.Body.String(), "web_search_tool_result")
			})
		}
	}
}

// Anthropic requires encrypted_content in replayed search results, and these have none.
func TestAntigravityWebSearchBlocksAreNotReplayedToAnthropic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reply := forwardAntigravityMessagesWebSearch(t, false, []string{
		`{"candidates":[{"content":{"parts":[{"text":"hm","thought":true},{"text":"ok"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["one"],"groundingChunks":[{"web":{"uri":"https://a.test/","title":"A"}}]}}]}`,
	})
	require.JSONEq(t, `["thinking","server_tool_use","web_search_tool_result","text"]`, gjson.Get(reply, "content.#.type").Raw)
	content := gjson.Get(reply, "content").Raw

	body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":1024,"messages":[{"role":"user","content":"search"},{"role":"assistant","content":` + content + `},{"role":"user","content":"thanks"}]}`)
	parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
	require.NoError(t, err)
	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)),
	}}}
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
	svc := &GatewayService{
		cfg:                  cfg,
		responseHeaderFilter: compileResponseHeaderFilter(cfg),
		httpUpstream:         upstream,
		rateLimitService:     &RateLimitService{},
		deferredService:      &DeferredService{},
		settingService:       NewSettingService(&gatewayTTLSettingRepo{}, cfg),
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	_, err = svc.Forward(context.Background(), c, newAnthropicOAuthAccountForPartialUsageTest(), parsed)
	require.NoError(t, err)
	require.Len(t, upstream.requestBodies, 1)
	sent := string(upstream.requestBodies[0])
	require.NotContains(t, sent, "server_tool_use")
	require.NotContains(t, sent, "web_search_tool_result")
	require.Contains(t, sent, `"text":"ok"`)
}
