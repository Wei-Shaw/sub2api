package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	passthroughReasoningItem = `{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"opaque"}`
	passthroughMessageItem   = `{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hello","annotations":[]}],"vendor":{"kept":true}}`
)

func passthroughItemDone(index, item string) string {
	return `{"type":"response.output_item.done","output_index":` + index + `,"item":` + item + `}`
}

func passthroughTerminal(eventType, output string) string {
	return `{"type":"` + eventType + `","response":{"id":"resp_1","status":"completed",` + output + `"usage":{"input_tokens":10,"output_tokens":1}}}`
}

func runPassthroughTerminalOutput(t *testing.T, upstream, originalModel, mappedModel string, setup func(*gin.Context)) (string, *openaiStreamingResultPassthrough, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	if setup != nil {
		setup(c)
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(upstream)),
	}
	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	result, err := (&OpenAIGatewayService{}).handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), originalModel, mappedModel)
	return recorder.Body.String(), result, err
}

func passthroughStream(events ...string) string {
	return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
}

func TestOpenAIStreamingPassthroughFillsTerminalOutput(t *testing.T) {
	reasoning := passthroughItemDone("0", passthroughReasoningItem)
	message := passthroughItemDone("1", passthroughMessageItem)
	both := `"output":[` + passthroughReasoningItem + "," + passthroughMessageItem + `],`
	empty := passthroughTerminal("response.completed", `"output":[],`)
	filled := passthroughTerminal("response.completed", both)

	for _, tt := range []struct {
		name     string
		upstream string
		want     string
	}{
		{"response.completed", passthroughStream(reasoning, message, empty), passthroughStream(reasoning, message, filled)},
		{
			"response.done",
			passthroughStream(reasoning, message, passthroughTerminal("response.done", `"output":[],`)),
			passthroughStream(reasoning, message, passthroughTerminal("response.done", both)),
		},
		{
			"response.incomplete",
			passthroughStream(message, `{"type":"response.incomplete","response":{"id":"resp_1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}`),
			passthroughStream(message, `{"type":"response.incomplete","response":{"id":"resp_1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[`+passthroughMessageItem+`]}}`),
		},
		{
			"items out of order with a gap",
			passthroughStream(passthroughItemDone("4", passthroughMessageItem), reasoning, empty),
			passthroughStream(passthroughItemDone("4", passthroughMessageItem), reasoning, filled),
		},
		{"item reported twice", passthroughStream(reasoning, message, message, empty), passthroughStream(reasoning, message, message, filled)},
		{
			"two events on one line",
			passthroughStream(reasoning, message+empty),
			passthroughStream(reasoning, message) + "event: response.completed\n" + passthroughStream(filled),
		},
		{
			"response.cancelled",
			passthroughStream(reasoning, message, passthroughTerminal("response.cancelled", `"output":[],`)),
			passthroughStream(reasoning, message, passthroughTerminal("response.cancelled", both)),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body, result, err := runPassthroughTerminalOutput(t, tt.upstream, "gpt-5.4", "gpt-5.4", nil)
			require.NoError(t, err)
			require.Equal(t, tt.want, body)
			require.Equal(t, "resp_1", result.responseID)
		})
	}
}

func TestOpenAIStreamingPassthroughLeavesTerminalAlone(t *testing.T) {
	reasoning := passthroughItemDone("0", passthroughReasoningItem)
	message := passthroughItemDone("1", passthroughMessageItem)
	secondReasoning := passthroughItemDone("1", `{"id":"rs_2","type":"reasoning","summary":[]}`)
	unfinished := `{"type":"response.output_item.added","output_index":2,"item":{"id":"msg_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`
	delta := `{"type":"response.output_text.delta","output_index":2,"content_index":0,"item_id":"msg_1","delta":"hel"}`
	updated := `{"type":"response.in_progress","response":{"id":"resp_1","status":"in_progress","output":[{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"newer","annotations":[]}]}]}}`
	onlyMessage := `"output":[` + passthroughMessageItem + `],`

	for _, tt := range []struct {
		name     string
		upstream string
	}{
		{"already complete", passthroughStream(message, passthroughTerminal("response.completed", `"output": [ {"type":"message", "id":"msg_upstream", "vendor":"<kept>"} ],`))},
		{"fewer items than completed", passthroughStream(reasoning, secondReasoning, unfinished, passthroughTerminal("response.completed", onlyMessage))},
		{"item reported on two indexes", passthroughStream(passthroughItemDone("0", passthroughMessageItem), message, passthroughTerminal("response.completed", onlyMessage))},
		{"null", passthroughStream(message, updated, passthroughTerminal("response.completed", `"output":null,"output_text":"",`))},
		{"missing", passthroughStream(message, updated, passthroughTerminal("response.completed", ""))},
		{"response.incomplete with null", passthroughStream(reasoning, unfinished, delta, passthroughTerminal("response.incomplete", `"output":null,`))},
		{"response.incomplete with missing", passthroughStream(reasoning, unfinished, delta, passthroughTerminal("response.incomplete", ""))},
		{"top-level output", passthroughStream(reasoning, `{"type":"response.completed","response":{"id":"resp_1","status":"completed"},"output":[`+passthroughReasoningItem+","+passthroughMessageItem+`]}`)},
		{"JSON split across data lines", passthroughStream(message, "{\"type\":\"response.completed\",\ndata: \"response\":{\"id\":\"resp_1\",\"output\":[]}}")},
		{"split JSON with an event line", passthroughStream(message) + "event: response.completed\n" + passthroughStream("{\"response\":{\"id\":\"resp_1\",\"output\":[]\ndata: }}")},
		{"split JSON holding an empty output on its own line", passthroughStream(message) + "event: response.completed\n" + passthroughStream("{\"type\":\"response.completed\",\"extra\":[\ndata: {\"response\":{\"output\":[]}}\ndata: ],\"response\":{\"id\":\"resp_1\",\"output\":[]}}")},
		{"split JSON holding an item on its own line", "event: response.output_item.done\n" + passthroughStream("{\"type\":\"response.output_item.done\",\"extra\":[\ndata: {\"output_index\":0,\"item\":{\"id\":\"inner\",\"type\":\"message\"}}\ndata: ],\"output_index\":0,\"item\":"+passthroughMessageItem+"}", passthroughTerminal("response.completed", `"output":[],`))},
		{"type only on the event line", "event: response.output_item.done\n" + passthroughStream(`{"output_index":0,"item":`+passthroughMessageItem+`}`) + "event: response.completed\n" + passthroughStream(`{"response":{"id":"resp_1","output":[]}}`)},
		{"no completed item", passthroughStream(delta, passthroughTerminal("response.completed", `"output":[],`))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body, _, err := runPassthroughTerminalOutput(t, tt.upstream, "gpt-5.4", "gpt-5.4", nil)
			require.NoError(t, err)
			require.Equal(t, tt.upstream, body)
		})
	}

	t.Run("response.failed", func(t *testing.T) {
		upstream := passthroughStream(message, `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"server_error","message":"boom"},"output":[]}}`)
		body, _, err := runPassthroughTerminalOutput(t, upstream, "gpt-5.4", "gpt-5.4", nil)
		require.Error(t, err)
		require.Equal(t, passthroughStream(message, `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"server_error","message":"boom"}}}`), body)
	})
}

func TestOpenAIStreamingPassthroughFillsTerminalOutputAfterRestoring(t *testing.T) {
	empty := passthroughTerminal("response.completed", `"model":"upstream-model","output":[],`)

	for _, tt := range []struct {
		name string
		item string
		want string
		in   func(*gin.Context)
	}{
		{
			"tool name",
			`{"id":"fc_1","type":"function_call","call_id":"call_1","name":"python__sub2api","arguments":"{}"}`,
			`{"id":"fc_1","type":"function_call","call_id":"call_1","name":"python","arguments":"{}"}`,
			func(c *gin.Context) {
				mergeCodexToolNameReverse(c, map[string]string{"python__sub2api": "python"})
			},
		},
		{
			"namespace",
			`{"id":"fc_1","type":"function_call","call_id":"call_1","name":"collaboration__spawn_agent","arguments":"{}"}`,
			`{"id":"fc_1","type":"function_call","call_id":"call_1","name":"spawn_agent","namespace":"collaboration","arguments":"{}"}`,
			func(c *gin.Context) {
				setOpenAIResponsesNamespaceNames(c, map[string]apicompat.ResponsesNamespaceName{
					"collaboration__spawn_agent": {Namespace: "collaboration", Name: "spawn_agent"},
				})
			},
		},
		{
			"repeated arguments",
			`{"id":"fc_1","type":"function_call","call_id":"call_1","name":"run","arguments":"{\"a\":1}{\"a\":1}"}`,
			`{"id":"fc_1","type":"function_call","call_id":"call_1","name":"run","arguments":"{\"a\":1}"}`,
			nil,
		},
		{
			"image status",
			`{"id":"ig_1","type":"image_generation_call","status":"generating","result":"aGVsbG8="}`,
			`{"id":"ig_1","type":"image_generation_call","status":"completed","result":"aGVsbG8="}`,
			nil,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body, result, err := runPassthroughTerminalOutput(t, passthroughStream(passthroughItemDone("0", tt.item), empty), "client-model", "upstream-model", tt.in)
			require.NoError(t, err)
			events := collectSSEDataPayloads(t, body)
			require.Len(t, events, 2)
			require.JSONEq(t, passthroughItemDone("0", tt.want), events[0])
			require.JSONEq(t, passthroughTerminal("response.completed", `"model":"client-model","output":[`+tt.want+`],`), events[1])
			require.Equal(t, 10, result.usage.InputTokens)
			require.Equal(t, strings.Count(tt.want, "image_generation_call"), result.imageCount)
		})
	}
}
