//go:build unit

package antigravity

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProcessorsKeepSignatureOnlyPartsAndEmptyToolInput(t *testing.T) {
	tests := []struct {
		name           string
		parts          string
		wantSignatures []string
		wantNoArgsCall bool
	}{
		{
			name:           "signature in a final empty text part after text",
			parts:          `[{"text":"done"},{"text":"","thoughtSignature":"SIG_TAIL"}]`,
			wantSignatures: []string{"SIG_TAIL"},
		},
		{
			name:           "signature-only part without a text key",
			parts:          `[{"text":"done"},{"thoughtSignature":"SIG_BARE"}]`,
			wantSignatures: []string{"SIG_BARE"},
		},
		{
			name:           "call without args keeps an empty input object",
			parts:          `[{"functionCall":{"name":"TodoRead"},"thoughtSignature":"SIG_CALL"}]`,
			wantNoArgsCall: true,
		},
		{
			name:  "signature on an image part stays out of the thinking blocks",
			parts: `[{"inlineData":{"mimeType":"image/png","data":"aGVsbG8="},"thoughtSignature":"SIG_IMAGE"}]`,
		},
	}

	for _, tt := range tests {
		chunk := `{"candidates":[{"content":{"role":"model","parts":` + tt.parts + `},"finishReason":"STOP"}]}`

		t.Run("stream/"+tt.name, func(t *testing.T) {
			processor := NewStreamingProcessor("gemini-4-neon")
			out := string(processor.ProcessLine("data: " + chunk))
			final, _ := processor.Finish()
			out += string(final)

			var got []string
			for _, line := range strings.Split(out, "\n") {
				data, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				var event map[string]any
				require.NoError(t, json.Unmarshal([]byte(data), &event))
				if delta, _ := event["delta"].(map[string]any); delta["type"] == "signature_delta" {
					got = append(got, delta["signature"].(string))
				}
			}
			require.Equal(t, tt.wantSignatures, got)
		})

		t.Run("non-stream/"+tt.name, func(t *testing.T) {
			body, _, err := TransformGeminiToClaude([]byte(chunk), "gemini-4-neon")
			require.NoError(t, err)
			var resp struct {
				Content []map[string]any `json:"content"`
			}
			require.NoError(t, json.Unmarshal(body, &resp))

			var got []string
			for _, block := range resp.Content {
				if block["type"] == "thinking" {
					got = append(got, block["signature"].(string))
				}
				if block["type"] == "tool_use" && tt.wantNoArgsCall {
					require.Contains(t, block, "input")
					require.Equal(t, map[string]any{}, block["input"])
				}
			}
			require.Equal(t, tt.wantSignatures, got)
		})
	}
}
