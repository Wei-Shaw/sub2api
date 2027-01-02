//go:build unit

package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// serveChatOnlyUpstream sends one request through the handler and the Ops logger
// to an account whose upstream only supports Chat Completions.
func serveChatOnlyUpstream(t *testing.T, path, body, upstreamStream string) (string, []*service.OpsInsertErrorLogInput) {
	t.Helper()
	setupOpsErrorLogTestQueue(t, 4)
	h, _ := newSolToolsFailoverHandler(t, solToolsTestAccounts(false), newAstraProCapturedUpstream(&http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(upstreamStream)),
	}))
	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)))
	router.POST(path, func(c *gin.Context) {
		auth, _ := newAstraProFailoverContext(t, body)
		for key, value := range auth.Keys {
			c.Set(key, value)
		}
		if path == "/v1/responses" {
			h.Responses(c)
		} else {
			h.ChatCompletions(c)
		}
	})
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	var logged []*service.OpsInsertErrorLogInput
	for len(opsErrorLogQueue) > 0 {
		logged = append(logged, (<-opsErrorLogQueue).entry)
	}
	return rec.Body.String(), logged
}

// Behind another sub2api, a truncated upstream arrives as the error event the
// inner gateway appended to its chat stream.
func TestResponsesOverChatReportsInnerGatewayStreamError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	partial := `data: {"id":"chatcmpl_1","object":"chat.completion.chunk","model":"gpt-6.1-sol","choices":[{"index":0,"delta":{"role":"assistant","content":"half"},"finish_reason":null}]}` + "\n\n"
	inner, _ := serveChatOnlyUpstream(t, "/v1/chat/completions", `{"model":"public-alias","messages":[{"role":"user","content":"hello"}],"stream":true}`, partial)
	require.Contains(t, inner, "event: error\ndata: {\"error\":{")

	outer, logged := serveChatOnlyUpstream(t, "/v1/responses", `{"model":"public-alias","input":"hello","stream":true}`, inner)

	require.Contains(t, outer, "half")
	require.NotContains(t, outer, "event: response.completed")
	requireResponseFailedFollows(t, outer)
	require.Len(t, logged, 1)
	require.Equal(t, "upstream_error", logged[0].ErrorType)
	require.Equal(t, http.StatusBadGateway, logged[0].StatusCode)
}

func TestResponsesOverChatRejectedInStreamIsRequestError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// The first chunk has no id, so response.created is sent with a generated one.
	partial := `data: {"choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}` + "\n\n" +
		`data: {"id":"chatcmpl_1","choices":[{"index":0,"delta":{"content":"half"},"finish_reason":null}]}` + "\n\n"
	rejected := `data: {"error":{"message":"too many tokens","type":"invalid_request_error","code":"context_length_exceeded"}}` + "\n\ndata: [DONE]\n\n"

	out, logged := serveChatOnlyUpstream(t, "/v1/responses", `{"model":"public-alias","input":"hello","stream":true}`, partial+rejected)

	failed := requireResponseFailedFollows(t, out)
	require.Equal(t, "context_length_exceeded", failed.Get("response.error.code").String())
	require.Equal(t, "too many tokens", failed.Get("response.error.message").String())
	require.Len(t, logged, 1)
	require.Equal(t, "invalid_request_error", logged[0].ErrorType)
	require.Equal(t, http.StatusBadRequest, logged[0].StatusCode)
}

func TestResponsesOverChatInvalidToolArgumentsEndsItsResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stream := `data: {"id":"chatcmpl_1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":"}}]},"finish_reason":"length"}]}` + "\n\ndata: [DONE]\n\n"

	out, logged := serveChatOnlyUpstream(t, "/v1/responses", `{"model":"public-alias","input":"hello","stream":true}`, stream)

	requireResponseFailedFollows(t, out)
	require.Len(t, logged, 1)
}

// requireResponseFailedFollows checks that the stream ends with one
// response.failed that belongs to the response it started.
func requireResponseFailedFollows(t *testing.T, stream string) gjson.Result {
	t.Helper()
	require.Equal(t, 1, strings.Count(stream, "event: response.failed\n"), stream)
	var events []gjson.Result
	for _, line := range strings.Split(stream, "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			events = append(events, gjson.Parse(data))
		}
	}
	created, previous, failed := events[0], events[len(events)-2], events[len(events)-1]
	require.Equal(t, "response.failed", failed.Get("type").String(), stream)
	require.Equal(t, created.Get("response.id").String(), failed.Get("response.id").String())
	require.Equal(t, created.Get("response.created_at").Int(), failed.Get("response.created_at").Int())
	require.Equal(t, created.Get("response.model").String(), failed.Get("response.model").String())
	require.Equal(t, previous.Get("sequence_number").Int()+1, failed.Get("sequence_number").Int())
	return failed
}
