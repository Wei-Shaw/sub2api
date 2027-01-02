package apicompat

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChatCompletionsToAnthropic_Refusal(t *testing.T) {
	const (
		role      = `{"role":"assistant","content":"","refusal":null}`
		preface   = `{"content":"Preface. ","refusal":""}`
		reasoning = `{"reasoning_content":"thinking it over"}`
		tool      = `"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"search","arguments":"{\"q\":\"x\"}"}}]`
	)
	text := func(s string) AnthropicContentBlock { return AnthropicContentBlock{Type: "text", Text: s} }
	thinking := AnthropicContentBlock{Type: "thinking", Thinking: "thinking it over"}
	toolUse := AnthropicContentBlock{Type: "tool_use", ID: "call_1", Name: "search", Input: json.RawMessage(`{"q":"x"}`)}

	for _, tc := range []struct {
		name         string
		finishReason string
		message      string
		want         []AnthropicContentBlock
		deltas       []string
		wantStream   string
	}{
		{
			"refusal", "stop",
			`{"content":null,"refusal":"I can't help with that."}`,
			[]AnthropicContentBlock{text(refusalText)},
			[]string{role, `{"refusal":"I can't "}`, `{"refusal":"help with that."}`}, refusalText,
		},
		{
			"refusal after text", "stop",
			`{"content":"Preface. ","refusal":"I can't help with that."}`,
			[]AnthropicContentBlock{text("Preface. "), text(refusalText)},
			[]string{role, preface, `{"refusal":"I can't help with that."}`}, "Preface. " + refusalText,
		},
		{
			"refusal with a tool call", "tool_calls",
			`{"refusal":"I can't help with that.",` + tool + `}`,
			[]AnthropicContentBlock{text(refusalText), toolUse},
			[]string{role, `{"refusal":"I can't help with that.",` + tool + `}`}, refusalText,
		},
		{
			"refusal after reasoning", "stop",
			`{"reasoning_content":"thinking it over","refusal":"I can't help with that."}`,
			[]AnthropicContentBlock{thinking, text(refusalText)},
			[]string{role, reasoning, `{"refusal":"I can't help with that."}`}, refusalText,
		},
		{
			"filtered after text", "content_filter",
			`{"content":"Preface. "}`,
			[]AnthropicContentBlock{text("Preface. ")},
			[]string{role, preface}, "Preface. ",
		},
		{
			"filtered after reasoning", "content_filter",
			`{"reasoning_content":"thinking it over"}`,
			[]AnthropicContentBlock{thinking},
			[]string{role, reasoning}, "",
		},
		{
			"filtered with a tool call", "content_filter",
			`{` + tool + `}`,
			[]AnthropicContentBlock{toolUse},
			[]string{role, `{` + tool + `}`}, "",
		},
		{
			"filtered without content", "content_filter",
			`{"content":null}`,
			[]AnthropicContentBlock{text("")},
			[]string{role}, "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var resp ChatCompletionsResponse
			require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{"choices":[{"message":%s,"finish_reason":%q}]}`, tc.message, tc.finishReason)), &resp))
			msg := ChatCompletionsResponseToAnthropic(&resp, "test-model")
			require.Equal(t, tc.want, msg.Content)
			require.Equal(t, "refusal", AnthropicStopReasonString(msg.StopReason))

			var chunks []string
			for _, delta := range tc.deltas {
				chunks = append(chunks, fmt.Sprintf(`{"choices":[{"delta":%s}]}`, delta))
			}
			chunks = append(chunks, fmt.Sprintf(`{"choices":[{"delta":{},"finish_reason":%q}]}`, tc.finishReason))
			requireMessagesRefusal(t, collectAnthropicStreamEvents(t, chunks), tc.wantStream)
		})
	}
}

func TestChatCompletionsToAnthropic_RefusalDuringToolArguments(t *testing.T) {
	const start = `{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"search","arguments":""}}]}`
	args := func(index int, fragment string) string {
		return fmt.Sprintf(`"tool_calls":[{"index":%d,"function":{"arguments":%q}}]`, index, fragment)
	}
	const refusal = `"refusal":"I can't help with that."`

	for _, tc := range []struct {
		name     string
		deltas   []string
		wantArgs []string
	}{
		{
			"in the same chunk as the arguments",
			[]string{start, "{" + refusal + "," + args(0, `{"q":"x"}`) + "}"},
			[]string{`{"q":"x"}`},
		},
		{
			"between argument fragments",
			[]string{start, "{" + args(0, `{"q":`) + "}", "{" + refusal + "}", "{" + args(0, `"x"}`) + "}"},
			[]string{`{"q":"x"}`},
		},
		{
			"between argument fragments of a second tool call",
			[]string{
				start, "{" + args(0, `{"q":"x"}`) + "}",
				`{"tool_calls":[{"index":1,"id":"call_2","type":"function","function":{"name":"search","arguments":"{\"q\":"}}]}`,
				"{" + refusal + "}", "{" + args(1, `"y"}`) + "}",
			},
			[]string{`{"q":"x"}`, `{"q":"y"}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var chunks []string
			for _, delta := range tc.deltas {
				chunks = append(chunks, fmt.Sprintf(`{"choices":[{"delta":%s}]}`, delta))
			}
			chunks = append(chunks, `{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
			events := collectAnthropicStreamEvents(t, chunks)
			requireMessagesRefusal(t, events, refusalText)

			var types, gotArgs []string
			for _, event := range events {
				switch {
				case event.Type == "content_block_start":
					types = append(types, event.ContentBlock.Type)
					gotArgs = append(gotArgs, "")
				case event.Delta != nil && event.Delta.Type == "input_json_delta":
					gotArgs[*event.Index] += event.Delta.PartialJSON
				}
			}
			last := len(tc.wantArgs)
			require.Len(t, types, last+1)
			require.Equal(t, "text", types[last])
			for i, want := range tc.wantArgs {
				require.Equal(t, "tool_use", types[i])
				require.JSONEq(t, want, gotArgs[i])
			}
		})
	}
}

func TestChatCompletionsToAnthropic_RefusalCutByLength(t *testing.T) {
	resp := &ChatCompletionsResponse{Choices: []ChatChoice{{
		Message:      ChatMessage{Role: "assistant", Refusal: refusalText},
		FinishReason: "length",
	}}}
	msg := ChatCompletionsResponseToAnthropic(resp, "test-model")
	require.Equal(t, []AnthropicContentBlock{{Type: "text", Text: refusalText}}, msg.Content)
	require.Equal(t, "max_tokens", AnthropicStopReasonString(msg.StopReason))

	events := collectAnthropicStreamEvents(t, []string{
		`{"choices":[{"delta":{"refusal":"I can't help with that."}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"length"}]}`,
	})
	require.Equal(t, refusalText, collectAnthropicText(events))
	require.Equal(t, "max_tokens", events[len(events)-2].Delta.StopReason)
}
