package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Validate the actual wire request, then have the upstream call the selected
// function again. A canned 200 would mask an unmodified input[i].name (#7599).
type historyToolNameUpstream struct {
	HTTPUpstream
	requests []gjson.Result
}

func (u *historyToolNameUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	closeErr := req.Body.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("invalid upstream JSON")
	}
	root := gjson.ParseBytes(body)
	u.requests = append(u.requests, root)
	valid := regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	for i, item := range root.Get("input").Array() {
		if item.Get("type").Str == "function_call" && !valid.MatchString(item.Get("name").Str) {
			return newOpenAIRejectedFieldTestResponse(http.StatusBadRequest, fmt.Sprintf(
				`{"error":{"type":"invalid_request_error","message":"Invalid 'input[%d].name': string does not match pattern. Expected a string that matches the pattern '^[a-zA-Z0-9_-]+$'."}}`, i)), nil
		}
	}
	name := root.Get("tool_choice.name").Str
	if name == "" {
		return newOpenAIRejectedFieldTestResponse(http.StatusOK, namespaceForwardOKResponse), nil
	}
	call := fmt.Sprintf(`{"type":"function_call","id":"fc_2","call_id":"fc_2","name":%q,"arguments":"{}","status":"completed"}`, name)
	result := fmt.Sprintf(`{"id":"resp_1","status":"completed","output":[%s],"tools":%s,"tool_choice":%s,"usage":{"input_tokens":1,"output_tokens":1}}`,
		call, root.Get("tools").Raw, root.Get("tool_choice").Raw)
	if !root.Get("stream").Bool() {
		return newOpenAIRejectedFieldTestResponse(http.StatusOK, result), nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(result)); err != nil {
		return nil, err
	}
	sse := fmt.Sprintf(`data: {"type":"response.output_item.added","item":%s}

data: {"type":"response.function_call_arguments.done","name":%q,"item_id":"fc_2","arguments":"{}"}

data: {"type":"response.output_item.done","item":%s}

data: {"type":"response.completed","response":%s}

`, call, name, call, compact.String())
	resp := newOpenAIRejectedFieldTestResponse(http.StatusOK, sse)
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp, nil
}

func TestOpenAIResponsesHistoryToolNamesForward(t *testing.T) {
	for _, tc := range []struct {
		name                string
		account             *Account
		passthrough, stream bool
	}{
		{"API key", newOpenAIRejectedFieldTestAccount(), false, false},
		{"API key passthrough", newOpenAIRejectedFieldTestAccount(), true, true},
		{"OAuth", newOpenAIOAuthNamespaceTestAccount(), false, true},
		{"OAuth passthrough", newOpenAIOAuthNamespaceTestAccount(), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.passthrough {
				if tc.account.Extra == nil {
					tc.account.Extra = map[string]any{}
				}
				tc.account.Extra["openai_passthrough"] = true
			}
			body := []byte(fmt.Sprintf(`{
				"model":"gpt-5.6-terra","stream":%t,"instructions":"test",
				"tools":[
					{"type":"function","name":"image_gen.imagegen","parameters":{"type":"object"}},
					{"type":"function","name":"image_gen__imagegen","parameters":{"type":"object"}},
					{"type":"namespace","name":"image_gen","tools":[{"type":"function","name":"imagegen","parameters":{"type":"object"}}]}
				],
				"tool_choice":{"type":"function","name":"image_gen.imagegen"},
				"input":[
					{"role":"user","content":"draw"},
					{"type":"function_call","call_id":"fc_1","name":"image_gen.imagegen","arguments":"{}"},
					{"type":"function_call_output","call_id":"fc_1","output":"image_gen.imagegen"},
					{"type":"function_call","call_id":"fc_flat","name":"image_gen__imagegen","arguments":"{}"},
					{"type":"function_call_output","call_id":"fc_flat","output":"ok"},
					{"type":"function_call","call_id":"fc_ns","name":"imagegen","namespace":"image_gen","arguments":"{}"},
					{"type":"function_call_output","call_id":"fc_ns","output":"ok"},
					{"role":"user","content":"continue"}
				]}`, tc.stream))
			upstream := &historyToolNameUpstream{}
			svc := newOpenAIRejectedFieldTestService(nil)
			svc.httpUpstream = upstream
			c, rec := newOpenAIAstraProRetryContext(body)
			_, err := svc.Forward(context.Background(), c, tc.account, body)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Len(t, upstream.requests, 1)
			wire := upstream.requests[0]
			alias := wire.Get("input.1.name").Str
			require.NotEqual(t, "image_gen__imagegen", alias)
			require.Equal(t, alias, wire.Get("tools.0.name").Str)
			require.Equal(t, alias, wire.Get("tool_choice.name").Str)
			require.Equal(t, "fc_1", wire.Get("input.1.call_id").Str)
			require.Equal(t, "fc_1", wire.Get("input.2.call_id").Str)
			require.Equal(t, "image_gen.imagegen", wire.Get("input.2.output").Str)
			require.Equal(t, "image_gen__imagegen", wire.Get("tools.1.name").Str)
			require.Equal(t, "image_gen__imagegen", wire.Get("input.3.name").Str)
			require.Equal(t, "image_gen", wire.Get("tools.2.name").Str)
			require.Equal(t, "imagegen", wire.Get("tools.2.tools.0.name").Str)
			require.Equal(t, "image_gen", wire.Get("input.5.namespace").Str)
			require.Equal(t, "imagegen", wire.Get("input.5.name").Str)

			reply := rec.Body.String()
			require.NotContains(t, reply, alias)
			if tc.stream {
				events := collectSSEDataPayloads(t, reply)
				event := func(typ string) gjson.Result {
					return gjson.Parse(findSSEEvent(t, events, typ, ""))
				}
				require.Equal(t, "image_gen.imagegen", event("response.output_item.added").Get("item.name").Str)
				require.Equal(t, "image_gen.imagegen", event("response.function_call_arguments.done").Get("name").Str)
				require.Equal(t, "image_gen.imagegen", event("response.output_item.done").Get("item.name").Str)
				reply = event("response.completed").Get("response").Raw
			}
			require.Equal(t, "image_gen.imagegen", gjson.Get(reply, "output.0.name").Str)
			require.Equal(t, "fc_2", gjson.Get(reply, "output.0.call_id").Str)
			require.Equal(t, "image_gen.imagegen", gjson.Get(reply, "tools.0.name").Str)
			require.Equal(t, "image_gen.imagegen", gjson.Get(reply, "tool_choice.name").Str)
			require.Equal(t, "image_gen__imagegen", gjson.Get(reply, "tools.1.name").Str)

			// Replay the actual reply and its result without resending tools.
			next := []byte(fmt.Sprintf(`{"model":"gpt-5.6-terra","instructions":"test","stream":false,"input":[
				%s,{"type":"function_call_output","call_id":"fc_2","output":"ok"},{"role":"user","content":"continue"}]}`,
				gjson.Get(reply, "output.0").Raw))
			c, rec = newOpenAIAstraProRetryContext(next)
			_, err = svc.Forward(context.Background(), c, tc.account, next)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Len(t, upstream.requests, 2)
			require.Equal(t, alias, upstream.requests[1].Get("input.0.name").Str)
			require.Equal(t, "fc_2", upstream.requests[1].Get("input.0.call_id").Str)
			require.Equal(t, "fc_2", upstream.requests[1].Get("input.1.call_id").Str)
		})
	}
}

func TestOpenAIResponsesHistoryToolNamesCollision(t *testing.T) {
	account := newOpenAIRejectedFieldTestAccount()
	body := []byte(`{"input":[{"type":"function_call","name":"a.b","call_id":"fc_1","arguments":"{}"}]}`)
	c := newOpenAIRejectedFieldTestContext(body)
	first, changed, err := aliasOpenAIResponsesHistoryToolNames(c, account, body)
	require.NoError(t, err)
	require.True(t, changed)
	literal := gjson.GetBytes(first, "input.0.name").Str

	// A real client tool may already own the generated alias. A second
	// invalid name also has the same readable prefix.
	body = []byte(fmt.Sprintf(`{
		"input":[
			{"type":"function_call","name":"a\u002eb","arguments":"{\"name\":\"a.b\"}","call_id":"fc_1"},
			{"type":"function_call","name":"a/b","arguments":"{}","call_id":"fc_2"},
			{"type":"additional_tools","tools":[{"type":"function","function":{"name":"a.b"}}]},
			{"type":"tool_search_output","tools":[{"type":"function","name":"a/b"}]},
			{"type":"function_call","name":%q,"call_id":"fc_3","arguments":"{}"},
			{"type":"function_call","name":"a.b","call_id":"fc_4","arguments":"{}"}
		],
		"tools":[{"type":"function","name":%q},{"type":"custom","name":"a.b"}],
		"tool_choice":{"type":"allowed_tools","tools":[{"type":"function","name":"a.b"},{"type":"function","name":"a/b"}]},
		"metadata":{"name":"a.b","sequence":900719925474099312345}
	}`, literal, literal))
	c = newOpenAIRejectedFieldTestContext(body)
	setCodexToolNameReverse(c, map[string]string{codexPythonToolAlias: "python"})
	aliased, changed, err := aliasOpenAIResponsesHistoryToolNames(c, account, body)
	require.NoError(t, err)
	require.True(t, changed)
	wire := gjson.ParseBytes(aliased)
	dot, slash := wire.Get("input.0.name").Str, wire.Get("input.1.name").Str
	require.NotEqual(t, dot, slash)
	for _, name := range []string{dot, slash} {
		require.Regexp(t, `^[a-zA-Z0-9_-]{1,64}$`, name)
		require.NotEqual(t, literal, name)
	}
	require.Equal(t, dot, wire.Get("input.2.tools.0.function.name").Str)
	require.Equal(t, slash, wire.Get("input.3.tools.0.name").Str)
	require.Equal(t, literal, wire.Get("input.4.name").Str)
	require.Equal(t, dot, wire.Get("input.5.name").Str)
	require.Equal(t, literal, wire.Get("tools.0.name").Str)
	require.Equal(t, "a.b", wire.Get("tools.1.name").Str)
	require.Equal(t, dot, wire.Get("tool_choice.tools.0.name").Str)
	require.Equal(t, slash, wire.Get("tool_choice.tools.1.name").Str)
	require.Equal(t, `{"name":"a.b"}`, wire.Get("input.0.arguments").Str)
	require.Equal(t, gjson.GetBytes(body, "metadata").Raw, wire.Get("metadata").Raw)
	reply := []byte(fmt.Sprintf(`{"output":[
		{"type":"function_call","name":%q},{"type":"function_call","name":%q},
		{"type":"function_call","name":%q},{"type":"function_call","name":"python__sub2api"},
		{"type":"function_call","name":%q,"namespace":"native"}
	],"tool_choice":%s}`, dot, slash, literal, dot, wire.Get("tool_choice").Raw))
	restored := gjson.ParseBytes(restoreCodexToolNamesFromContext(c, reply))
	require.Equal(t, "a.b", restored.Get("output.0.name").Str)
	require.Equal(t, "a/b", restored.Get("output.1.name").Str)
	require.Equal(t, literal, restored.Get("output.2.name").Str)
	require.Equal(t, "python", restored.Get("output.3.name").Str)
	require.Equal(t, dot, restored.Get("output.4.name").Str)
	require.JSONEq(t, gjson.GetBytes(body, "tool_choice").Raw, restored.Get("tool_choice").Raw)
}

func TestOpenAIResponsesHistoryToolNamesNoOp(t *testing.T) {
	for _, input := range []string{
		`"image_gen.imagegen"`,
		`[{"type":"function_call","name":"image_gen__imagegen"}]`,
		`[{"type":"function_call","name":"imagegen","namespace":"image_gen"}]`,
		`[{"type":"function_call","name":"image_gen.imagegen","namespace":"native"}]`,
		`[{"type":"custom_tool_call","name":"image_gen.imagegen"},{"type":"function_call_output","name":"image_gen.imagegen"}]`,
		`[{"type":"function_call","name":null},{"type":"function_call","name":""}]`,
	} {
		body := []byte(`{"tools":[{"type":"function","name":"image_gen.imagegen"}],"input":` + input + `}`)
		c := newOpenAIRejectedFieldTestContext(body)
		got, changed, err := aliasOpenAIResponsesHistoryToolNames(c, newOpenAIRejectedFieldTestAccount(), body)
		require.NoError(t, err)
		require.False(t, changed, input)
		require.Equal(t, body, got)
		require.Empty(t, codexToolNameReverseFromContext(c))
	}
}
