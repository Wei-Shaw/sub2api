package apicompat

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// refusal（上游内容过滤）要变成 incomplete + content_filter，Chat 客户端看到 finish_reason=content_filter。
func TestAnthropicRefusalMapsToContentFilter(t *testing.T) {
	resp := &AnthropicResponse{
		ID: "msg_1", Model: "m", Role: "assistant",
		Content:    []AnthropicContentBlock{{Type: "text", Text: "partial"}},
		StopReason: AnthropicStopReasonPtr("refusal"),
	}
	out := AnthropicToResponsesResponse(resp)
	require.Equal(t, "incomplete", out.Status)
	require.NotNil(t, out.IncompleteDetails)
	require.Equal(t, "content_filter", out.IncompleteDetails.Reason)
	require.Equal(t, "content_filter", ResponsesToChatCompletions(out, "m").Choices[0].FinishReason)

	status, details := anthropicResponsesStreamTerminalState("refusal")
	require.Equal(t, "incomplete", status)
	require.Equal(t, "content_filter", details.Reason)

	resp.StopReason = AnthropicStopReasonPtr("max_tokens")
	out = AnthropicToResponsesResponse(resp)
	require.Equal(t, "max_output_tokens", out.IncompleteDetails.Reason)

	resp.StopReason = AnthropicStopReasonPtr("end_turn")
	out = AnthropicToResponsesResponse(resp)
	require.Equal(t, "completed", out.Status)
	require.Nil(t, out.IncompleteDetails)
}
