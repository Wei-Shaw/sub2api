//go:build unit

package antigravity

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// testBlock 是客户端看到的一个内容块：类型、文本（text 或 thinking）与签名。
type testBlock struct {
	Type      string
	Text      string
	Signature string
}

// streamTestBlocks 按 SSE 事件重建客户端的内容块。
func streamTestBlocks(t *testing.T, sse string) []testBlock {
	t.Helper()
	var blocks []testBlock
	for _, line := range strings.Split(sse, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var event struct {
			Type         string         `json:"type"`
			ContentBlock map[string]any `json:"content_block"`
			Delta        map[string]any `json:"delta"`
		}
		require.NoError(t, json.Unmarshal([]byte(data), &event))
		switch event.Type {
		case "content_block_start":
			block := testBlock{Type: event.ContentBlock["type"].(string)}
			block.Signature, _ = event.ContentBlock["signature"].(string)
			blocks = append(blocks, block)
		case "content_block_delta":
			last := &blocks[len(blocks)-1]
			switch event.Delta["type"] {
			case "text_delta":
				last.Text += event.Delta["text"].(string)
			case "thinking_delta":
				last.Text += event.Delta["thinking"].(string)
			case "signature_delta":
				last.Signature = event.Delta["signature"].(string)
			}
		}
	}
	return blocks
}

func nonStreamTestBlocks(t *testing.T, body []byte) []testBlock {
	t.Helper()
	var resp struct {
		Content []struct {
			Type      string `json:"type"`
			Text      string `json:"text"`
			Thinking  string `json:"thinking"`
			Signature string `json:"signature"`
		} `json:"content"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	blocks := make([]testBlock, 0, len(resp.Content))
	for _, item := range resp.Content {
		blocks = append(blocks, testBlock{Type: item.Type, Text: item.Text + item.Thinking, Signature: item.Signature})
	}
	return blocks
}

func TestDropTextSignatures(t *testing.T) {
	tests := []struct {
		name  string
		parts string
		drop  []testBlock
		keep  []testBlock
	}{
		{
			name:  "a signature on the final text part",
			parts: `{"text":"Answer.","thoughtSignature":"SIG_TEXT"}`,
			drop:  []testBlock{{Type: "text", Text: "Answer."}},
			keep:  []testBlock{{Type: "text", Text: "Answer."}, {Type: "thinking", Signature: "SIG_TEXT"}},
		},
		{
			name:  "a signature in a trailing empty text part",
			parts: `{"text":"Answer."},{"text":"","thoughtSignature":"SIG_TAIL"}`,
			drop:  []testBlock{{Type: "text", Text: "Answer."}},
			keep:  []testBlock{{Type: "text", Text: "Answer."}, {Type: "thinking", Signature: "SIG_TAIL"}},
		},
		{
			name:  "a real thinking block keeps its signature",
			parts: `{"text":"plan","thought":true,"thoughtSignature":"SIG_THOUGHT"},{"text":"Answer.","thoughtSignature":"SIG_TEXT"}`,
			drop:  []testBlock{{Type: "thinking", Text: "plan", Signature: "SIG_THOUGHT"}, {Type: "text", Text: "Answer."}},
			keep: []testBlock{{Type: "thinking", Text: "plan", Signature: "SIG_THOUGHT"}, {Type: "text", Text: "Answer."},
				{Type: "thinking", Signature: "SIG_TEXT"}},
		},
		{
			name:  "a function call keeps tool_use.signature",
			parts: `{"text":"Reading.","thoughtSignature":"SIG_TEXT"},{"functionCall":{"name":"Read","args":{}},"thoughtSignature":"SIG_CALL"}`,
			drop:  []testBlock{{Type: "text", Text: "Reading."}, {Type: "tool_use", Signature: "SIG_CALL"}},
			keep: []testBlock{{Type: "text", Text: "Reading."}, {Type: "thinking", Signature: "SIG_TEXT"},
				{Type: "tool_use", Signature: "SIG_CALL"}},
		},
		{
			name:  "text split around a signed part stays in order",
			parts: `{"text":"One "},{"text":"two ","thoughtSignature":"SIG_TEXT"},{"text":"three."}`,
			drop:  []testBlock{{Type: "text", Text: "One two three."}},
		},
	}
	for _, tt := range tests {
		chunk := `{"candidates":[{"content":{"role":"model","parts":[` + tt.parts + `]},"finishReason":"STOP"}]}`
		for _, drop := range []bool{true, false} {
			want := tt.keep
			mode := "keep"
			if drop {
				want, mode = tt.drop, "drop"
			}
			if want == nil {
				continue
			}
			t.Run("stream/"+mode+"/"+tt.name, func(t *testing.T) {
				processor := NewStreamingProcessor("gemini-4-neon")
				processor.SetDropTextSignatures(drop)
				out := string(processor.ProcessLine("data: " + chunk))
				final, _ := processor.Finish()
				require.Equal(t, want, streamTestBlocks(t, out+string(final)))
			})
			t.Run("non-stream/"+mode+"/"+tt.name, func(t *testing.T) {
				body, _, err := TransformGeminiToClaudeWithOptions([]byte(chunk), "gemini-4-neon", ResponseTransformOptions{DropTextSignatures: drop})
				require.NoError(t, err)
				require.Equal(t, want, nonStreamTestBlocks(t, body))
			})
		}
	}
}
