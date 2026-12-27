package apicompat

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResponsesToAnthropic_Refusal(t *testing.T) {
	resp := &ResponsesResponse{
		Status: "completed",
		Output: []ResponsesOutput{{Type: "message", Role: "assistant", Content: []ResponsesContentPart{
			{Type: "output_text", Text: "Preface. "},
			{Type: "refusal", Refusal: refusalText},
		}}},
	}

	msg := ResponsesToAnthropic(resp, "test-model")
	require.Equal(t, []AnthropicContentBlock{
		{Type: "text", Text: "Preface. "},
		{Type: "text", Text: refusalText},
	}, msg.Content)
	require.Equal(t, "refusal", AnthropicStopReasonString(msg.StopReason))
}

func TestResponsesToAnthropic_ContentFilter(t *testing.T) {
	resp := &ResponsesResponse{
		Status:            "incomplete",
		IncompleteDetails: &ResponsesIncompleteDetails{Reason: "content_filter"},
		Output:            responsesMessageOutput("partial"),
	}

	msg := ResponsesToAnthropic(resp, "test-model")
	require.Len(t, msg.Content, 1)
	require.Equal(t, "partial", msg.Content[0].Text)
	require.Equal(t, "refusal", AnthropicStopReasonString(msg.StopReason))

	events := feedResponsesEvents(responsesCreated(), &ResponsesStreamEvent{Type: "response.incomplete", Response: resp})
	requireMessagesRefusal(t, events, "partial")
}

func TestResponsesToAnthropic_RefusalWithoutExplanation(t *testing.T) {
	resp := &ResponsesResponse{
		Status: "completed",
		Output: []ResponsesOutput{{Type: "message", Role: "assistant", Content: []ResponsesContentPart{{Type: "refusal"}}}},
	}

	msg := ResponsesToAnthropic(resp, "test-model")
	require.Equal(t, "refusal", AnthropicStopReasonString(msg.StopReason))
	events := feedResponsesEvents(responsesCreated(), &ResponsesStreamEvent{Type: "response.completed", Response: resp})
	requireMessagesRefusal(t, events, "")
}

func TestResponsesEventToAnthropicEvents_Refusal(t *testing.T) {
	terminal := &ResponsesStreamEvent{Type: "response.completed", Response: &ResponsesResponse{
		Status: "completed",
		Output: []ResponsesOutput{{Type: "message", Role: "assistant", Content: []ResponsesContentPart{
			{Type: "refusal", Refusal: refusalText},
		}}},
	}}
	delta := &ResponsesStreamEvent{Type: "response.refusal.delta", Delta: "I can't "}
	done := &ResponsesStreamEvent{Type: "response.refusal.done", Refusal: refusalText}
	emptyTerminal := &ResponsesStreamEvent{Type: "response.completed", Response: &ResponsesResponse{Status: "completed"}}
	for _, tc := range []struct {
		name  string
		input []*ResponsesStreamEvent
		want  string
	}{
		{"deltas and repeated final payloads", []*ResponsesStreamEvent{
			delta, {Type: "response.refusal.delta", Delta: "help with that."}, done, terminal,
		}, refusalText},
		{"missing suffix", []*ResponsesStreamEvent{delta, done, emptyTerminal}, refusalText},
		{"done only", []*ResponsesStreamEvent{done, emptyTerminal}, refusalText},
		{"empty done", []*ResponsesStreamEvent{{Type: "response.refusal.done"}, emptyTerminal}, ""},
		{"empty done before terminal", []*ResponsesStreamEvent{{Type: "response.refusal.done"}, terminal}, refusalText},
		{"terminal only", []*ResponsesStreamEvent{terminal}, refusalText},
		{"refusal after text", []*ResponsesStreamEvent{
			{Type: "response.output_text.delta", Delta: "Preface. "},
			{Type: "response.refusal.done", ContentIndex: 1, Refusal: refusalText}, emptyTerminal,
		}, "Preface. " + refusalText},
		{"terminal refusal after text", []*ResponsesStreamEvent{
			{Type: "response.output_text.delta", Delta: "Preface. "}, terminal,
		}, "Preface. " + refusalText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := append([]*ResponsesStreamEvent{responsesCreated()}, tc.input...)
			requireMessagesRefusal(t, feedResponsesEvents(input...), tc.want)
		})
	}
}

func TestFinalizeResponsesAnthropicStream_Refusal(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	ResponsesEventToAnthropicEvents(responsesCreated(), state)
	events := ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.refusal.delta", Delta: refusalText}, state)
	require.Equal(t, refusalText, collectAnthropicText(events))
	events = append(events, FinalizeResponsesAnthropicStream(state)...)
	requireMessagesRefusal(t, events, refusalText)
	require.Empty(t, ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.refusal.done", Refusal: refusalText}, state))
}

func requireMessagesRefusal(t *testing.T, events []AnthropicStreamEvent, wantText string) {
	t.Helper()
	requireAnthropicBlockLifecycle(t, events)
	require.Equal(t, wantText, collectAnthropicText(events))
	require.GreaterOrEqual(t, len(events), 2)
	require.Equal(t, "message_stop", events[len(events)-1].Type)
	delta := events[len(events)-2]
	require.Equal(t, "message_delta", delta.Type)
	require.NotNil(t, delta.Delta)
	require.Equal(t, "refusal", delta.Delta.StopReason)
}
