//go:build unit

package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func deepseekServerToolChatBody(stream bool) []byte {
	return []byte(fmt.Sprintf(`{"model":"deepseek-v4","stream":%t,"messages":[`+
		`{"role":"user","content":"search the weather"},`+
		`{"role":"assistant","content":[`+
		`{"type":"server_tool_use","id":"srvtoolu_01ABCDEF","name":"web_search","input":{"query":"weather"}},`+
		`{"type":"web_search_tool_result","tool_use_id":"srvtoolu_01ABCDEF","content":[{"type":"web_search_result","url":"https://example.com","title":"Weather"}]},`+
		`{"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_01ABCDEF","content":[{"type":"web_fetch_result","url":"https://example.com"}]},`+
		`{"type":"text","text":"Here are the results:"}]},`+
		`{"role":"user","content":"thanks"}`+
		`]}`, stream))
}

func deepseekServerToolChatResponse(stream bool) *http.Response {
	if stream {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(
				`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","model":"deepseek-v4","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}` +
					"\n\ndata: [DONE]\n\n")),
		}
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(
			`{"id":"chatcmpl_1","object":"chat.completion","model":"deepseek-v4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)),
	}
}

func deepseekServerToolNonOfficialAccount() *Account {
	return &Account{
		ID:          201,
		Name:        "ollama-cloud",
		Platform:    PlatformOllamaCloud,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-ollama",
			"base_url": "https://ollama.example",
		},
	}
}

func deepseekServerToolOfficialAccount() *Account {
	return &Account{
		ID:          202,
		Name:        "deepseek-official",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-deepseek",
			"base_url": "https://api.deepseek.com",
		},
	}
}

func newDeepseekBlocksGinContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(nil))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, recorder
}

func TestForwardAsRawChatCompletions_StripsDeepseekServerToolBlocksForNonDeepSeekUpstream(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			body := deepseekServerToolChatBody(stream)
			original := append([]byte(nil), body...)
			upstream := &httpUpstreamRecorder{resp: deepseekServerToolChatResponse(stream)}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			c, _ := newDeepseekBlocksGinContext()

			result, err := svc.forwardAsRawChatCompletions(context.Background(), c, deepseekServerToolNonOfficialAccount(), body, "")
			require.NoError(t, err)
			require.NotNil(t, result)

			forwarded := string(upstream.lastBody)
			require.NotContains(t, forwarded, "server_tool_use")
			require.NotContains(t, forwarded, "web_search_tool_result")
			require.NotContains(t, forwarded, "web_fetch_tool_result")
			require.Contains(t, forwarded, "Here are the results:")
			// The handler-cached request body must stay untouched for a later
			// failover attempt against a different account.
			require.Equal(t, string(original), string(body))
		})
	}
}

func TestForwardAsRawChatCompletions_KeepsDeepseekServerToolBlocksForDeepSeekOfficial(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			body := deepseekServerToolChatBody(stream)
			original := append([]byte(nil), body...)
			upstream := &httpUpstreamRecorder{resp: deepseekServerToolChatResponse(stream)}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			c, _ := newDeepseekBlocksGinContext()

			result, err := svc.forwardAsRawChatCompletions(context.Background(), c, deepseekServerToolOfficialAccount(), body, "")
			require.NoError(t, err)
			require.NotNil(t, result)

			forwarded := upstream.lastBody
			require.Contains(t, string(forwarded), `"type":"server_tool_use"`)
			require.Contains(t, string(forwarded), `"type":"web_search_tool_result"`)
			require.Contains(t, string(forwarded), `"type":"web_fetch_tool_result"`)
			require.Equal(t, string(original), string(body))
		})
	}
}

func TestForwardAsRawChatCompletions_FailoverReevaluatesDeepseekBlockFilterPerAttempt(t *testing.T) {
	// The handler passes the same forwardBody slice to every attempt. First
	// attempt targets a non-DeepSeek account (filtered); the failover attempt
	// targets DeepSeek official with the same slice (blocks must survive).
	body := deepseekServerToolChatBody(false)
	original := append([]byte(nil), body...)

	nonOfficial := &httpUpstreamRecorder{resp: deepseekServerToolChatResponse(false)}
	nonOfficialSvc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: nonOfficial}
	c, _ := newDeepseekBlocksGinContext()
	_, err := nonOfficialSvc.forwardAsRawChatCompletions(context.Background(), c, deepseekServerToolNonOfficialAccount(), body, "")
	require.NoError(t, err)
	require.NotContains(t, string(nonOfficial.lastBody), "web_fetch_tool_result")
	require.Equal(t, string(original), string(body))

	official := &httpUpstreamRecorder{resp: deepseekServerToolChatResponse(false)}
	officialSvc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: official}
	c, _ = newDeepseekBlocksGinContext()
	_, err = officialSvc.forwardAsRawChatCompletions(context.Background(), c, deepseekServerToolOfficialAccount(), body, "")
	require.NoError(t, err)
	require.Contains(t, string(official.lastBody), `"type":"web_fetch_tool_result"`)
	require.Contains(t, string(official.lastBody), `"type":"web_search_tool_result"`)
	require.Equal(t, string(original), string(body))

	// Sanity: the final forwarded body is still valid JSON with the assistant
	// content array intact.
	msgs := gjson.GetBytes(official.lastBody, "messages").Array()
	require.Len(t, msgs, 3)
	require.Equal(t, int64(4), msgs[1].Get("content.#").Int())
}
