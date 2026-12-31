package apicompat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const refusalText = "I can't help with that."

func decodeResponsesEvent(t *testing.T, raw string) ResponsesStreamEvent {
	t.Helper()
	var evt ResponsesStreamEvent
	require.NoError(t, json.Unmarshal([]byte(raw), &evt))
	return evt
}

func chatMessageJSON(t *testing.T, resp *ChatCompletionsResponse) map[string]any {
	t.Helper()
	raw, err := json.Marshal(resp)
	require.NoError(t, err)
	var decoded struct {
		Choices []struct {
			Message map[string]any `json:"message"`
		} `json:"choices"`
	}
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Len(t, decoded.Choices, 1)
	return decoded.Choices[0].Message
}

// A refusal arrives as a "refusal" content part, not output_text. Dropping it
// leaves the Chat client with an empty assistant message.
func TestResponsesToChatCompletions_RefusalPreserved(t *testing.T) {
	var resp ResponsesResponse
	require.NoError(t, json.Unmarshal([]byte(`{
		"id":"resp_refusal",
		"status":"completed",
		"output":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"`+refusalText+`"}]}]
	}`), &resp))

	chat := ResponsesToChatCompletions(&resp, "gpt-4o")

	msg := chatMessageJSON(t, chat)
	require.Equal(t, refusalText, msg["refusal"])
	require.NotContains(t, msg, "content")
	require.Equal(t, "stop", chat.Choices[0].FinishReason)
}

func TestResponsesEventToChatChunks_RefusalDelta(t *testing.T) {
	state := NewResponsesEventToChatState()
	events := []string{
		`{"type":"response.created","response":{"id":"resp_refusal","model":"gpt-4o"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","role":"assistant"}}`,
		`{"type":"response.refusal.delta","output_index":0,"content_index":0,"delta":"I can't "}`,
		`{"type":"response.refusal.delta","output_index":0,"content_index":0,"delta":"help with that."}`,
		`{"type":"response.refusal.done","output_index":0,"content_index":0,"refusal":"` + refusalText + `"}`,
		`{"type":"response.completed","response":{"id":"resp_refusal","status":"completed"}}`,
	}

	var refusal strings.Builder
	var finishReason string
	for _, raw := range events {
		evt := decodeResponsesEvent(t, raw)
		for _, chunk := range ResponsesEventToChatChunks(&evt, state) {
			encoded, err := json.Marshal(chunk)
			require.NoError(t, err)
			var decoded struct {
				Choices []struct {
					Delta struct {
						Refusal *string `json:"refusal"`
					} `json:"delta"`
					FinishReason *string `json:"finish_reason"`
				} `json:"choices"`
			}
			require.NoError(t, json.Unmarshal(encoded, &decoded))
			for _, choice := range decoded.Choices {
				if choice.Delta.Refusal != nil {
					_, _ = refusal.WriteString(*choice.Delta.Refusal)
				}
				if choice.FinishReason != nil {
					finishReason = *choice.FinishReason
				}
			}
		}
	}

	require.Equal(t, refusalText, refusal.String())
	require.Equal(t, "stop", finishReason)
}

// Non-streaming Chat requests are served from a forced upstream stream; when
// the terminal event carries an empty output array the message is rebuilt from
// the accumulated deltas, which must include refusal deltas.
func TestBufferedResponseAccumulator_RefusalRebuiltFromDeltas(t *testing.T) {
	acc := NewBufferedResponseAccumulator()
	for _, raw := range []string{
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","role":"assistant"}}`,
		`{"type":"response.refusal.delta","output_index":0,"content_index":0,"delta":"I can't "}`,
		`{"type":"response.refusal.delta","output_index":0,"content_index":0,"delta":"help with that."}`,
	} {
		evt := decodeResponsesEvent(t, raw)
		acc.ProcessEvent(&evt)
	}
	require.True(t, acc.HasContent())

	final := &ResponsesResponse{ID: "resp_refusal", Status: "completed"}
	acc.SupplementResponseOutput(final)
	chat := ResponsesToChatCompletions(final, "gpt-4o")

	require.Equal(t, refusalText, chatMessageJSON(t, chat)["refusal"])
}

// Responses providers may send an entire refusal on a done event or on the
// terminal response. Chat clients must receive it exactly once, before finish.
func TestResponsesEventToChatChunks_RefusalSnapshots(t *testing.T) {
	const (
		delta = `{"type":"response.refusal.delta","output_index":1,"content_index":0,"delta":"I can't "}`
		done  = `{"type":"response.refusal.done","output_index":1,"content_index":0,"refusal":"I can't help with that."}`
		part  = `{"type":"response.content_part.done","output_index":1,"content_index":0,"part":{"type":"refusal","refusal":"I can't help with that."}}`
		msg   = `{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"I can't help with that."}]}`
		item  = `{"type":"response.output_item.done","output_index":1,"item":` + msg + `}`
		empty = `{"type":"response.completed","response":{"status":"completed","output":[]}}`
		// The terminal response may omit an earlier reasoning item.
		end = `{"type":"response.completed","response":{"status":"completed","output":[` + msg + `]}}`
	)
	for _, tc := range []struct {
		name   string
		events []string
		want   string
	}{
		{"refusal done", []string{done, empty}, refusalText},
		{"content part done", []string{part, empty}, refusalText},
		{"output item done", []string{item, empty}, refusalText},
		{"terminal only", []string{end}, refusalText},
		{"partial delta and repeated snapshots", []string{delta, done, part, item, end}, refusalText},
		{"partial delta and terminal", []string{delta, end}, refusalText},
		{"late delta after done", []string{done, delta, empty}, refusalText},
		{"repeated terminal", []string{end, end}, refusalText},
		{"compacted item", []string{
			strings.Replace(done, `"content_index":0`, `"content_index":1`, 1), item, end,
		}, refusalText},
		{"partial delta and item", []string{delta, item, empty}, refusalText},
		{"equal parts", []string{
			done, strings.Replace(done, `"content_index":0`, `"content_index":1`, 1), empty,
		}, refusalText + refusalText},
		{"distinct messages without indices", []string{
			`{"type":"response.output_item.done","item":{"type":"message","id":"a","content":[{"type":"refusal","refusal":"No."}]}}`,
			`{"type":"response.output_item.done","item":{"type":"message","id":"b","content":[{"type":"refusal","refusal":" Later."}]}}`,
			empty,
		}, "No. Later."},
		{"failed response", []string{
			strings.Replace(end, "response.completed", "response.failed", 1),
		}, ""},
		{"done alias", []string{strings.Replace(end, "response.completed", "response.done", 1)}, refusalText},
		{"different refusal parts", []string{done, `{"type":"response.refusal.done","output_index":1,"content_index":1,"refusal":" Sorry."}`, empty}, refusalText + " Sorry."},
		{"conflicting done", []string{delta, `{"type":"response.refusal.done","output_index":1,"content_index":0,"refusal":"different"}`, empty}, "I can't "},
		{"empty refusal", []string{`{"type":"response.refusal.done","refusal":""}`, empty}, ""},
		{"late done", []string{empty, done, part, item}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := NewResponsesEventToChatState()
			var refusal strings.Builder
			var finished bool
			for _, raw := range tc.events {
				evt := decodeResponsesEvent(t, raw)
				for _, chunk := range ResponsesEventToChatChunks(&evt, state) {
					require.False(t, finished)
					require.Len(t, chunk.Choices, 1)
					choice := chunk.Choices[0]
					if choice.Delta.Content != nil {
						require.Empty(t, *choice.Delta.Content)
					}
					if choice.Delta.Refusal != nil {
						_, _ = refusal.WriteString(*choice.Delta.Refusal)
					}
					if choice.FinishReason != nil {
						require.Equal(t, "stop", *choice.FinishReason)
						finished = true
					}
				}
			}
			require.True(t, finished)
			require.Equal(t, tc.want, refusal.String())
		})
	}
}

func TestResponsesEventToChatChunks_TerminalRefusalAfterText(t *testing.T) {
	state := NewResponsesEventToChatState()
	state.IncludeUsage = true
	text := decodeResponsesEvent(t, `{"type":"response.output_text.delta","delta":"Preface."}`)
	preface := ResponsesEventToChatChunks(&text, state)
	require.Equal(t, "Preface.", *preface[0].Choices[0].Delta.Content)

	end := decodeResponsesEvent(t, `{"type":"response.incomplete","response":{
		"status":"incomplete","incomplete_details":{"reason":"content_filter"},
		"output":[{"type":"message","role":"assistant","content":[
			{"type":"output_text","text":"Preface."},{"type":"refusal","refusal":"Declined."}
		]}],"usage":{"input_tokens":3,"output_tokens":2}}}`)
	chunks := ResponsesEventToChatChunks(&end, state)
	require.Len(t, chunks, 3)
	require.Equal(t, "Declined.", *chunks[0].Choices[0].Delta.Refusal)
	require.Nil(t, chunks[0].Choices[0].Delta.Content)
	require.Equal(t, "content_filter", *chunks[1].Choices[0].FinishReason)
	require.Equal(t, 5, chunks[2].Usage.TotalTokens)
	require.Empty(t, FinalizeResponsesChatStream(state))
}
