//go:build unit

package antigravity

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestThinkingSignaturePrefixMarksOnlyThinkingBlocks(t *testing.T) {
	const chunk = `{"candidates":[{"content":{"role":"model","parts":[` +
		`{"text":"plan","thought":true,"thoughtSignature":"SIG_THOUGHT"},` +
		`{"functionCall":{"name":"Read","args":{}},"thoughtSignature":"SIG_CALL"},` +
		`{"text":"Done.","thoughtSignature":"SIG_TAIL"}]},"finishReason":"STOP"}]}`

	for _, prefix := range []string{"", "p:"} {
		t.Run("stream/prefix="+prefix, func(t *testing.T) {
			processor := NewStreamingProcessor("gemini-4-neon")
			processor.SetThinkingSignaturePrefix(prefix)
			out := string(processor.ProcessLine("data: " + chunk))
			final, _ := processor.Finish()
			out += string(final)

			var thinking, toolUse []string
			for _, line := range strings.Split(out, "\n") {
				data, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				var event map[string]any
				require.NoError(t, json.Unmarshal([]byte(data), &event))
				if delta, _ := event["delta"].(map[string]any); delta["type"] == "signature_delta" {
					thinking = append(thinking, delta["signature"].(string))
				}
				if block, _ := event["content_block"].(map[string]any); block["type"] == "tool_use" {
					toolUse = append(toolUse, block["signature"].(string))
				}
			}
			require.Equal(t, []string{prefix + "SIG_THOUGHT", prefix + "SIG_TAIL"}, thinking)
			require.Equal(t, []string{"SIG_CALL"}, toolUse)
		})

		t.Run("non-stream/prefix="+prefix, func(t *testing.T) {
			body, _, err := TransformGeminiToClaudeWithOptions([]byte(chunk), "gemini-4-neon", ResponseTransformOptions{ThinkingSignaturePrefix: prefix})
			require.NoError(t, err)
			var resp struct {
				Content []map[string]any `json:"content"`
			}
			require.NoError(t, json.Unmarshal(body, &resp))
			var thinking, toolUse []string
			for _, block := range resp.Content {
				switch block["type"] {
				case "thinking":
					thinking = append(thinking, block["signature"].(string))
				case "tool_use":
					toolUse = append(toolUse, block["signature"].(string))
				}
			}
			require.Equal(t, []string{prefix + "SIG_THOUGHT", prefix + "SIG_TAIL"}, thinking)
			require.Equal(t, []string{"SIG_CALL"}, toolUse)
		})
	}
}
