//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiGroundingAcrossStreamFrames(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		urlA = "https://a.test/"
		urlB = "https://b.test/"
		a    = `{"web":{"uri":"https://a.test/","title":"A"}}`
		b    = `{"web":{"uri":"https://b.test/","title":"B"}}`
		// A Maps source takes an index of its own.
		place    = `{"maps":{"uri":"https://maps.test/","title":"M"}}`
		first    = `{"segment":{"startIndex":0,"endIndex":6,"text":"First."},"groundingChunkIndices":[0]}`
		second   = `{"segment":{"startIndex":7,"endIndex":14,"text":"Second."},"groundingChunkIndices":[1]}`
		secondAt = `{"segment":{"startIndex":7,"endIndex":14,"text":"Second."},"groundingChunkIndices":[2]}`
	)
	frame := func(text, finish, chunks, supports string) string {
		return `{"candidates":[{"content":{"role":"model","parts":[{"text":"` + text + `"}]},` + finish +
			`"groundingMetadata":{"webSearchQueries":["q"],"groundingChunks":[` + chunks + `],"groundingSupports":[` + supports + `]}}]}`
	}
	const stop = `"finishReason":"STOP",`
	cases := []struct {
		name      string
		frames    []string
		sources   []string
		citations []string
		native    int
	}{
		{"new sources in each frame", []string{frame("First.", "", a, first), frame(" Second.", stop, b, second)}, []string{urlA, urlB}, []string{urlA, urlB}, 2},
		{"new sources without supports", []string{frame("First.", "", a, first), frame(" Second.", stop, b, "")}, []string{urlA, urlB}, []string{urlA}, 2},
		{"fewer sources later", []string{frame("First.", "", a+","+place, first), frame(" Second.", stop, b, secondAt)}, []string{urlA, urlB}, []string{urlA, urlB}, 3},
		{"supports in a frame of their own", []string{frame("First.", "", a, ""), frame(" Second.", "", b, ""), frame("", stop, "", first+","+second)}, []string{urlA, urlB}, []string{urlA, urlB}, 2},
		{"every frame repeats the earlier ones", []string{frame("First.", "", a, first), frame(" Second.", stop, a+","+b, first+","+second)}, []string{urlA, urlB}, []string{urlA, urlB}, 2},
		{"last frame repeats the start", []string{frame("First. Second.", "", a+","+b, first+","+second), frame("", stop, a, first)}, []string{urlA, urlB}, []string{urlA, urlB}, 2},
	}

	type forwarder func(svc *GeminiMessagesCompatService, c *gin.Context, account *Account, body []byte) error
	messages := func(svc *GeminiMessagesCompatService, c *gin.Context, account *Account, body []byte) error {
		_, err := svc.Forward(context.Background(), c, account, body)
		return err
	}
	responses := func(svc *GeminiMessagesCompatService, c *gin.Context, account *Account, body []byte) error {
		_, err := svc.ForwardAsResponses(context.Background(), c, account, body)
		return err
	}
	chat := func(svc *GeminiMessagesCompatService, c *gin.Context, account *Account, body []byte) error {
		_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
		return err
	}
	native := func(svc *GeminiMessagesCompatService, c *gin.Context, account *Account, body []byte) error {
		_, err := svc.ForwardNative(context.Background(), c, account, "gemini-4-hydrogen", "generateContent", false, body)
		return err
	}
	const (
		messagesBody  = `{"model":"gemini-4-hydrogen","max_tokens":64,"stream":STREAM,"tools":[{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"q"}]}`
		responsesBody = `{"model":"gemini-4-hydrogen","stream":STREAM,"tools":[{"type":"web_search"}],"input":"q"}`
		chatBody      = `{"model":"gemini-4-hydrogen","stream":STREAM,"web_search_options":{},"messages":[{"role":"user","content":"q"}]}`
		nativeBody    = `{"contents":[{"role":"user","parts":[{"text":"q"}]}],"tools":[{"googleSearch":{}}]}`
	)
	// Each path selects the URLs in the events of a stream, or in the whole reply.
	// Non-streaming Code Assist requests are streamed upstream and collected.
	endpoints := []struct {
		name      string
		path      string
		body      string
		forward   forwarder
		stream    bool
		sources   string
		citations string
	}{
		{"messages stream", "/v1/messages", messagesBody, messages, true, "content_block.content.#.url", "delta.citation.url"},
		{"messages", "/v1/messages", messagesBody, messages, false, "content.#.content.#.url", "content.#.citations.#.url"},
		{"responses stream", "/v1/responses", responsesBody, responses, true, "response.output.#.action.sources.#.url", "annotation.url"},
		{"responses", "/v1/responses", responsesBody, responses, false, "output.#.action.sources.#.url", "output.#.content.#.annotations.#.url"},
		{"chat stream", "/v1/chat/completions", chatBody, chat, true, "", "choices.0.delta.annotations.#.url_citation.url"},
		{"chat", "/v1/chat/completions", chatBody, chat, false, "", "choices.0.message.annotations.#.url_citation.url"},
		{"native", "/v1beta/models/gemini-4-hydrogen:generateContent", nativeBody, native, false, "candidates.0.groundingMetadata.groundingChunks.#.web.uri", ""},
	}
	var flatten func(value gjson.Result) []string
	flatten = func(value gjson.Result) []string {
		if !value.IsArray() {
			if value.String() == "" {
				return nil
			}
			return []string{value.String()}
		}
		var out []string
		for _, item := range value.Array() {
			out = append(out, flatten(item)...)
		}
		return out
	}

	for _, tt := range cases {
		for _, endpoint := range endpoints {
			t.Run(tt.name+"/"+endpoint.name, func(t *testing.T) {
				var sse strings.Builder
				for _, raw := range tt.frames {
					_, _ = sse.WriteString("data: {\"response\":" + raw + "}\n\n")
				}
				upstream := &gemini5MDFixUpstreamStub{respond: func(int, *http.Request, []byte) *http.Response {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(sse.String())),
					}
				}}
				svc := newGemini5MDTestService(upstream, nil)
				svc.tokenProvider = NewGeminiTokenProvider(nil, &fakeGeminiTokenCache{token: "ya29.test-token"}, nil)
				account := newGemini5MDTestAccount()
				account.Type = AccountTypeOAuth
				account.Credentials = map[string]any{"access_token": "ya29.test-token", "project_id": "project"}

				stream := "false"
				if endpoint.stream {
					stream = "true"
				}
				body := []byte(strings.ReplaceAll(endpoint.body, "STREAM", stream))
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodPost, endpoint.path, nil)
				require.NoError(t, endpoint.forward(svc, c, account, body))
				require.Equal(t, http.StatusOK, recorder.Code)

				replies := []string{recorder.Body.String()}
				if endpoint.stream {
					replies = sseDataPayloads(recorder.Body.String())
				}
				var sources, citations []string
				for _, reply := range replies {
					if endpoint.sources != "" {
						sources = append(sources, flatten(gjson.Get(reply, endpoint.sources))...)
					}
					if endpoint.citations != "" {
						citations = append(citations, flatten(gjson.Get(reply, endpoint.citations))...)
					}
				}
				if endpoint.sources != "" {
					require.Equal(t, tt.sources, sources)
				}
				if endpoint.citations != "" {
					require.Equal(t, tt.citations, citations)
				} else {
					require.Len(t, gjson.Get(replies[0], "candidates.0.groundingMetadata.groundingChunks").Array(), tt.native)
				}
			})
		}
	}
}
