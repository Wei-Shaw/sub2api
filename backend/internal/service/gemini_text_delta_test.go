//go:build unit

package service

import (
	"bufio"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestComputeGeminiTextDelta(t *testing.T) {
	tests := []struct {
		name   string
		chunks []string
		want   string
	}{
		{name: "delta chunk equal to a prefix of the text so far is kept", chunks: []string{"**", "Plan", "**", " done"}, want: "**Plan** done"},
		{name: "delta chunk equal to the whole text so far is kept", chunks: []string{"ha", "ha"}, want: "haha"},
		{name: "plain delta stream", chunks: []string{"Hello", ", ", "world"}, want: "Hello, world"},
		{name: "cumulative stream", chunks: []string{"Hel", "Hello", "Hello, world"}, want: "Hello, world"},
		{name: "cumulative stream resending the final snapshot", chunks: []string{"Hello", "Hello, world", "Hello, world"}, want: "Hello, world"},
		{name: "delta stream followed by a full-text resend", chunks: []string{"The answer", " is 42.", "The answer is 42."}, want: "The answer is 42."},
		{name: "long chunk repeating an earlier prefix is a rewind", chunks: []string{"Hello, world", "Hello, w"}, want: "Hello, world"},
		{name: "trailing NUL and empty chunks are ignored", chunks: []string{"a", "", "b\u0000"}, want: "ab"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var seen string
			var out strings.Builder
			for _, chunk := range tt.chunks {
				var delta string
				delta, seen = computeGeminiTextDelta(seen, chunk)
				out.WriteString(delta)
			}
			require.Equal(t, tt.want, out.String())
			require.Equal(t, tt.want, seen)
		})
	}
}

func TestComputeGeminiSnapshotDelta_IgnoresRepeatedToolArgSnapshots(t *testing.T) {
	var seen string
	var out strings.Builder
	for _, chunk := range []string{`{"path":"a"}`, `{"path":"a"}`} {
		var delta string
		delta, seen = computeGeminiSnapshotDelta(seen, chunk)
		out.WriteString(delta)
	}
	require.Equal(t, `{"path":"a"}`, out.String())
}

func geminiTextFrames(chunks ...string) string {
	var b strings.Builder
	for i, chunk := range chunks {
		frame := map[string]any{"candidates": []any{map[string]any{
			"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": chunk}}},
		}}}
		if i == len(chunks)-1 {
			frame["candidates"].([]any)[0].(map[string]any)["finishReason"] = "STOP"
			frame["usageMetadata"] = map[string]any{"promptTokenCount": 5, "candidatesTokenCount": 4}
		}
		raw, _ := json.Marshal(frame)
		b.WriteString("data: " + string(raw) + "\n\n")
	}
	return b.String()
}

func TestGeminiMessagesStream_KeepsDeltaChunkThatRepeatsTheTextStart(t *testing.T) {
	c, w := newGeminiStreamTestContext("/v1/messages")
	svc := &GeminiMessagesCompatService{}
	_, err := svc.handleStreamingResponse(c, geminiSSEResponse(geminiTextFrames("**", "Plan", "**", "\n\nDone.")), time.Now(), "gemini-4-neon")
	require.NoError(t, err)

	var text strings.Builder
	sc := bufio.NewScanner(strings.NewReader(w.Body.String()))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev struct {
			Type  string `json:"type"`
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		}
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil && ev.Type == "content_block_delta" && ev.Delta.Type == "text_delta" {
			text.WriteString(ev.Delta.Text)
		}
	}
	require.Equal(t, "**Plan**\n\nDone.", text.String())
}

func TestGeminiChatCompletionsStream_KeepsDeltaChunkThatRepeatsTheTextStart(t *testing.T) {
	c, w := newGeminiStreamTestContext("/v1/chat/completions")
	svc := &GeminiMessagesCompatService{}
	_, err := svc.handleChatCompletionsStreamingResponseFromGemini(c, geminiSSEResponse(geminiTextFrames("**", "Plan", "**", "\n\nDone.")), time.Now(), "gemini-4-neon", false, false)
	require.NoError(t, err)

	var text strings.Builder
	sc := bufio.NewScanner(strings.NewReader(w.Body.String()))
	for sc.Scan() {
		line := sc.Text()
		payload := strings.TrimPrefix(line, "data: ")
		if !strings.HasPrefix(line, "data: ") || payload == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(payload), &chunk) == nil {
			for _, choice := range chunk.Choices {
				text.WriteString(choice.Delta.Content)
			}
		}
	}
	require.Equal(t, "**Plan**\n\nDone.", text.String())
}
