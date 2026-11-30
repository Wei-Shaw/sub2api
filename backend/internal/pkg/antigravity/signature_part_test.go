//go:build unit

package antigravity

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProcessorsKeepEmptyToolInputAndImageSignature(t *testing.T) {
	tests := []struct {
		name           string
		parts          string
		wantSignatures []string
		wantNoArgsCall bool
	}{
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

// 只带签名的 text part（空 text 或没有 text 字段）不产生内容块：回合以文本结束，与不设选项时一致。
func TestSignatureOnlyTextPartAddsNoBlock(t *testing.T) {
	tails := map[string]string{
		"empty text part":   `{"text":"","thoughtSignature":"SIG_TAIL"}`,
		"part without text": `{"thoughtSignature":"SIG_TAIL"}`,
	}
	options := map[string]ResponseTransformOptions{
		"zero options":   {},
		"vertex options": {ThinkingSignaturePrefix: "vertex-thought-v1:", DropTextSignatures: true},
	}
	want := []testBlock{{Type: "text", Text: "Hello world"}}

	for tailName, tail := range tails {
		for optionsName, opts := range options {
			t.Run("stream/"+optionsName+"/"+tailName, func(t *testing.T) {
				processor := NewStreamingProcessor("gemini-4-neon")
				processor.SetThinkingSignaturePrefix(opts.ThinkingSignaturePrefix)
				processor.SetDropTextSignatures(opts.DropTextSignatures)
				out := string(processor.ProcessLine(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Hello world"}]}}]}`))
				out += string(processor.ProcessLine(`data: {"candidates":[{"content":{"role":"model","parts":[` + tail + `]},"finishReason":"STOP"}]}`))
				final, _ := processor.Finish()
				require.Equal(t, want, streamTestBlocks(t, out+string(final)))
			})

			t.Run("non-stream/"+optionsName+"/"+tailName, func(t *testing.T) {
				body := `{"candidates":[{"content":{"role":"model","parts":[{"text":"Hello world"},` + tail + `]},"finishReason":"STOP"}]}`
				claudeResp, _, err := TransformGeminiToClaudeWithOptions([]byte(body), "gemini-4-neon", opts)
				require.NoError(t, err)
				require.Equal(t, want, nonStreamTestBlocks(t, claudeResp))
			})
		}
	}
}
