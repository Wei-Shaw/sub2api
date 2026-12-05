//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGeminiCompatForward_VertexFinishReasonsReachClaudeCode(t *testing.T) {
	const streamBody = `{"model":"gemini-4-neon","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	const nonStreamBody = `{"model":"gemini-4-neon","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"hi"}]}`

	t.Run("stream SAFETY becomes refusal", func(t *testing.T) {
		upstream := geminiTestSSE(`{"candidates":[{"content":{"role":"model","parts":[{"text":"I can"}]},"finishReason":"SAFETY"}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":2}}`)
		svc, _, c, rec := newGeminiVertexMessagesTestForward(t, upstream)
		_, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), []byte(streamBody))
		require.NoError(t, err)
		deltas := claudeTestEventsOfType(claudeTestSSEEvents(t, rec.Body.String()), "message_delta")
		require.Len(t, deltas, 1)
		require.Equal(t, "refusal", deltas[0].Get("delta.stop_reason").String())
	})

	t.Run("stream MALFORMED_FUNCTION_CALL without content becomes a retryable error event", func(t *testing.T) {
		upstream := geminiTestSSE(`{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"MALFORMED_FUNCTION_CALL"}],"usageMetadata":{"promptTokenCount":9}}`)
		svc, _, c, rec := newGeminiVertexMessagesTestForward(t, upstream)
		result, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), []byte(streamBody))
		require.NoError(t, err)
		require.Equal(t, 9, result.Usage.InputTokens)
		events := claudeTestSSEEvents(t, rec.Body.String())
		require.Equal(t, "message_start", events[0].Get("type").String())
		last := events[len(events)-1]
		require.Equal(t, "error", last.Get("type").String())
		require.Equal(t, "api_error", last.Get("error.type").String())
		require.Empty(t, claudeTestEventsOfType(events, "message_stop"))
	})

	t.Run("non-stream UNEXPECTED_TOOL_CALL without content becomes a 5xx", func(t *testing.T) {
		upstream := `{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"UNEXPECTED_TOOL_CALL"}],"usageMetadata":{"promptTokenCount":9}}`
		svc, _, c, rec := newGeminiVertexMessagesTestForward(t, upstream)
		_, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), []byte(nonStreamBody))
		require.Error(t, err)
		require.Equal(t, http.StatusBadGateway, rec.Code)
	})

	t.Run("non-stream prompt block becomes refusal", func(t *testing.T) {
		upstream := `{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":9}}`
		svc, _, c, rec := newGeminiVertexMessagesTestForward(t, upstream)
		_, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), []byte(nonStreamBody))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `"stop_reason":"refusal"`)
	})
}
