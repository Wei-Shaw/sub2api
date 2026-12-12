package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
)

func TestFilterThinkingBlocks_StripsToolUseSignatureWithoutDroppingValidThinking(t *testing.T) {
	body := []byte(`{
		"model": "claude-opus-5-5",
		"thinking": {"type": "adaptive"},
		"messages": [
			{"role": "user", "content": "hi"},
			{"role": "assistant", "content": [
				{"type": "thinking", "thinking": "valid", "signature": "valid_claude_sig"},
				{"type": "tool_use", "id": "call_1", "name": "Bash", "input": {"command": "ls"}, "signature": "gemini_thought_sig"}
			]},
			{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "call_1", "content": "ok"}]}
		]
	}`)

	out := FilterThinkingBlocks(body, "claude-opus-5-5")
	if strings.Contains(string(out), `"gemini_thought_sig"`) {
		t.Fatalf("expected tool_use.signature to be stripped, got: %s", string(out))
	}

	var parsed struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal filtered body: %v", err)
	}
	var blocks []map[string]any
	if err := json.Unmarshal(parsed.Messages[1].Content, &blocks); err != nil {
		t.Fatalf("unmarshal assistant content: %v", err)
	}
	if len(blocks) != 2 {
		t.Fatalf("expected valid thinking block to remain alongside tool_use, got %d blocks", len(blocks))
	}
	if _, hasSig := blocks[1]["signature"]; hasSig {
		t.Fatalf("tool_use still has signature key: %#v", blocks[1])
	}
}

func TestFilterThinkingBlocks_StripsToolUseSignatureWhenNoThinkingPresent(t *testing.T) {
	body := []byte(`{
		"model": "claude-sonnet-4-5",
		"messages": [
			{"role": "user", "content": "hi"},
			{"role": "assistant", "content": [
				{"type": "tool_use", "id": "call_1", "name": "Bash", "input": {"command": "ls"}, "signature": "gemini_thought_sig"}
			]},
			{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "call_1", "content": "ok"}]}
		]
	}`)

	out := FilterThinkingBlocks(body, "claude-sonnet-4-5")
	if strings.Contains(string(out), `"signature"`) {
		t.Fatalf("expected tool_use.signature to be stripped even without thinking blocks, got: %s", string(out))
	}
}

func TestConvertClaudeMessagesToGeminiGenerateContent_DecodesToolUseIDSignature(t *testing.T) {
	sig := "CompatToolSig_abcdef123456"
	encodedID := antigravity.EncodeToolUseIDWithSignature("call_compat_1", sig)
	req := map[string]any{
		"model": "gemini-3-pro-preview",
		"messages": []any{
			map[string]any{"role": "user", "content": "run"},
			map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{
						"type":  "tool_use",
						"id":    encodedID,
						"name":  "Bash",
						"input": map[string]any{"command": "pwd"},
					},
				},
			},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": encodedID,
						"content":     "/tmp",
					},
				},
			},
		},
	}

	reqBody, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal req: %v", err)
	}
	raw, err := convertClaudeMessagesToGeminiGenerateContent(reqBody, "gemini-3-pro-preview")
	if err != nil {
		t.Fatalf("convertClaudeMessagesToGeminiGenerateContent failed: %v", err)
	}
	if !strings.Contains(string(raw), sig) {
		t.Fatalf("expected decoded thoughtSignature %q in gemini request: %s", sig, string(raw))
	}
}
