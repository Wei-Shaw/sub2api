//go:build unit

package antigravity

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type finishTestEvent struct {
	name string
	data map[string]any
}

func runFinishTestStream(t *testing.T, chunks ...string) ([]finishTestEvent, *ClaudeUsage) {
	t.Helper()
	processor := NewStreamingProcessor("gemini-4-neon")
	var out strings.Builder
	for _, chunk := range chunks {
		out.Write(processor.ProcessLine("data: " + chunk))
	}
	final, usage := processor.Finish()
	out.Write(final)

	var events []finishTestEvent
	var name string
	for _, line := range strings.Split(out.String(), "\n") {
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			name = v
			continue
		}
		if v, ok := strings.CutPrefix(line, "data: "); ok {
			var data map[string]any
			require.NoError(t, json.Unmarshal([]byte(v), &data))
			events = append(events, finishTestEvent{name: name, data: data})
		}
	}
	return events, usage
}

func finishTestStopReason(events []finishTestEvent) string {
	for _, event := range events {
		if event.name == "message_delta" {
			reason, _ := event.data["delta"].(map[string]any)["stop_reason"].(string)
			return reason
		}
	}
	return ""
}

func TestFinishReasonMapping(t *testing.T) {
	const usage = `"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":3}`
	text := func(reason string) string {
		return `{"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]},"finishReason":"` + reason + `"}],` + usage + `}`
	}
	call := func(reason string) string {
		return `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"Read","args":{}},"thoughtSignature":"SIG"}]},"finishReason":"` + reason + `"}],` + usage + `}`
	}
	empty := func(reason string) string {
		return `{"candidates":[{"content":{"role":"model","parts":[{"thoughtSignature":"SIG"}]},"finishReason":"` + reason + `"}],` + usage + `}`
	}
	thoughtOnly := func(reason string) string {
		return `{"candidates":[{"content":{"role":"model","parts":[{"text":"Plan the call.","thought":true}]},"finishReason":"` + reason + `"}],` + usage + `}`
	}
	const promptBlocked = `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},` + usage + `}`

	tests := []struct {
		name      string
		chunk     string
		wantStop  string
		wantError bool
	}{
		{name: "STOP", chunk: text("STOP"), wantStop: "end_turn"},
		{name: "MAX_TOKENS", chunk: text("MAX_TOKENS"), wantStop: "max_tokens"},
		{name: "OTHER keeps end_turn", chunk: text("OTHER"), wantStop: "end_turn"},
		{name: "tool call with STOP", chunk: call("STOP"), wantStop: "tool_use"},
		{name: "SAFETY", chunk: text("SAFETY"), wantStop: "refusal"},
		{name: "PROHIBITED_CONTENT", chunk: text("PROHIBITED_CONTENT"), wantStop: "refusal"},
		{name: "SPII", chunk: text("SPII"), wantStop: "refusal"},
		{name: "BLOCKLIST", chunk: text("BLOCKLIST"), wantStop: "refusal"},
		{name: "IMAGE_SAFETY", chunk: text("IMAGE_SAFETY"), wantStop: "refusal"},
		{name: "RECITATION", chunk: text("RECITATION"), wantStop: "refusal"},
		{name: "SAFETY after a tool call", chunk: call("SAFETY"), wantStop: "refusal"},
		{name: "prompt blocked without candidates", chunk: promptBlocked, wantStop: "refusal"},
		{name: "UNEXPECTED_TOOL_CALL without content", chunk: empty("UNEXPECTED_TOOL_CALL"), wantError: true},
		{name: "TOO_MANY_TOOL_CALLS without content", chunk: empty("TOO_MANY_TOOL_CALLS"), wantError: true},
		{name: "MALFORMED_RESPONSE without content", chunk: empty("MALFORMED_RESPONSE"), wantError: true},
		{name: "MALFORMED_FUNCTION_CALL after thinking only", chunk: thoughtOnly("MALFORMED_FUNCTION_CALL"), wantError: true},
		{name: "UNEXPECTED_TOOL_CALL after thinking only", chunk: thoughtOnly("UNEXPECTED_TOOL_CALL"), wantError: true},
		{name: "UNEXPECTED_TOOL_CALL after text", chunk: text("UNEXPECTED_TOOL_CALL"), wantStop: "end_turn"},
		{name: "MALFORMED_FUNCTION_CALL after text", chunk: text("MALFORMED_FUNCTION_CALL"), wantStop: "end_turn"},
		{name: "TOO_MANY_TOOL_CALLS after a call", chunk: call("TOO_MANY_TOOL_CALLS"), wantStop: "tool_use"},
	}

	for _, tt := range tests {
		t.Run("stream/"+tt.name, func(t *testing.T) {
			events, gotUsage := runFinishTestStream(t, tt.chunk)
			require.Equal(t, 12, gotUsage.InputTokens, "usage is still collected for billing")
			if tt.wantError {
				last := events[len(events)-1]
				require.Equal(t, "error", last.name)
				require.Equal(t, "api_error", last.data["error"].(map[string]any)["type"])
				require.Empty(t, finishTestStopReason(events))
				for _, event := range events {
					require.NotEqual(t, "message_stop", event.name)
				}
				return
			}
			require.Equal(t, tt.wantStop, finishTestStopReason(events))
		})

		t.Run("non-stream/"+tt.name, func(t *testing.T) {
			body, _, err := TransformGeminiToClaude([]byte(tt.chunk), "gemini-4-neon")
			if tt.wantError {
				require.True(t, errors.Is(err, ErrInvalidOutputWithoutContent) || errors.Is(err, ErrMalformedFunctionCall), "got %v", err)
				require.Nil(t, body)
				return
			}
			require.NoError(t, err)
			var resp map[string]any
			require.NoError(t, json.Unmarshal(body, &resp))
			require.Equal(t, tt.wantStop, resp["stop_reason"])
		})
	}
}

func TestFinishReasonMapping_MalformedFunctionCallWithoutContent(t *testing.T) {
	const chunk = `{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"MALFORMED_FUNCTION_CALL"}]}`
	events, _ := runFinishTestStream(t, chunk)
	require.Equal(t, "message_start", events[0].name)
	require.Equal(t, "error", events[len(events)-1].name)

	_, _, err := TransformGeminiToClaude([]byte(chunk), "gemini-4-neon")
	require.ErrorIs(t, err, ErrMalformedFunctionCall)
}

func TestFinishReasonMapping_NothingFollowsTheErrorEvent(t *testing.T) {
	events, usage := runFinishTestStream(t,
		`{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"MALFORMED_FUNCTION_CALL"}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"late"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":2}}`,
	)
	require.Equal(t, "error", events[len(events)-1].name)
	for _, event := range events {
		require.NotEqual(t, "content_block_start", event.name)
		require.NotEqual(t, "message_delta", event.name)
	}
	require.Equal(t, 40, usage.InputTokens)
}
