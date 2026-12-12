package antigravity

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

var anthropicToolUseIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func TestToolUseIDSignatureRoundTrip(t *testing.T) {
	sig := strings.Repeat("EsQlCsElAWkUfRNU", 200) // ~3.2 KB thoughtSignature
	encoded := EncodeToolUseIDWithSignature("call_12345", sig)
	if !anthropicToolUseIDPattern.MatchString(encoded) {
		t.Fatalf("encoded id %q does not match Anthropic tool_use.id pattern", encoded)
	}
	if len(encoded) != len("call_12345")+len(toolSignatureMarker)+toolSignatureKeyHexLen {
		t.Fatalf("expected short reference id, got len=%d (%q)", len(encoded), encoded)
	}

	// Re-encoding is idempotent and does not nest markers.
	if again := EncodeToolUseIDWithSignature(encoded, sig); again != encoded {
		t.Fatalf("re-encoding changed id: got %q want %q", again, encoded)
	}

	origID, gotSig := DecodeToolUseIDSignature(encoded)
	if origID != "call_12345" {
		t.Fatalf("origID = %q, want %q", origID, "call_12345")
	}
	if gotSig != sig {
		t.Fatalf("decoded signature mismatch: got len=%d want len=%d", len(gotSig), len(sig))
	}

	// Dummy or empty signature leaves the ID untouched.
	if id := EncodeToolUseIDWithSignature("call_plain", ""); id != "call_plain" {
		t.Fatalf("empty sig modified id: %q", id)
	}
	if id := EncodeToolUseIDWithSignature("call_plain", DummyThoughtSignature); id != "call_plain" {
		t.Fatalf("dummy sig modified id: %q", id)
	}

	// Unknown cache key still strips the suffix and returns empty signature.
	base, missing := DecodeToolUseIDSignature("call_old__ts_0000000000000000")
	if base != "call_old" || missing != "" {
		t.Fatalf("unknown key decode = (%q, %q), want (%q, %q)", base, missing, "call_old", "")
	}

	// Plain IDs with arbitrary underscores stay intact.
	if b, s := DecodeToolUseIDSignature("toolu_01ABC_def"); b != "toolu_01ABC_def" || s != "" {
		t.Fatalf("plain id decode = (%q, %q)", b, s)
	}
}

func TestStreamingProcessor_ToolUseHasNoSignatureFieldAndRoundTrips(t *testing.T) {
	sig := "EsQlCsElAWkUfRNUA9VgnNSSzL9hyg0tCR+OwbAO9eLiyHlRrhoo4glAi1Mk"
	line := `data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"checking"},{"functionCall":{"id":"call_999","name":"Bash","args":{"command":"ls"}},"thoughtSignature":"` + sig + `"}]},"finishReason":"STOP"}]}}`

	proc := NewStreamingProcessor("gemini-4-neon")
	out := string(proc.ProcessLine(line))

	var toolUseBlock map[string]any
	for _, rawLine := range strings.Split(out, "\n") {
		if !strings.HasPrefix(rawLine, "data: ") {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(rawLine, "data: ")), &ev); err != nil {
			continue
		}
		if ev["type"] == "content_block_start" {
			cb, _ := ev["content_block"].(map[string]any)
			if cb["type"] == "tool_use" {
				toolUseBlock = cb
			}
		}
	}
	if toolUseBlock == nil {
		t.Fatalf("expected tool_use content_block_start in SSE output:\n%s", out)
	}
	if _, hasSig := toolUseBlock["signature"]; hasSig {
		t.Fatalf("tool_use block must not contain non-standard signature key: %#v", toolUseBlock)
	}

	emittedID, _ := toolUseBlock["id"].(string)
	if !anthropicToolUseIDPattern.MatchString(emittedID) {
		t.Fatalf("emitted tool_use.id %q violates Anthropic regex", emittedID)
	}

	// Replay the emitted tool_use + matching tool_result back into request_transformer.
	req := &ClaudeRequest{
		Model: "gemini-4-neon",
		Messages: []ClaudeMessage{
			{Role: "user", Content: json.RawMessage(`"list files"`)},
			{
				Role: "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"` + emittedID + `","name":"Bash","input":{"command":"ls"}}]`),
			},
			{
				Role: "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"` + emittedID + `","content":"a.txt"}]`),
			},
		},
	}

	raw, err := TransformClaudeToGemini(req, "proj", "gemini-4-neon")
	if err != nil {
		t.Fatalf("TransformClaudeToGemini failed: %v", err)
	}

	var v1 V1InternalRequest
	if err := json.Unmarshal(raw, &v1); err != nil {
		t.Fatalf("unmarshal V1InternalRequest: %v", err)
	}

	var gotCall *GeminiPart
	var gotResp *GeminiFunctionResponse
	for i := range v1.Request.Contents {
		for j := range v1.Request.Contents[i].Parts {
			p := &v1.Request.Contents[i].Parts[j]
			if p.FunctionCall != nil {
				gotCall = p
			}
			if p.FunctionResponse != nil {
				gotResp = p.FunctionResponse
			}
		}
	}
	if gotCall == nil || gotResp == nil {
		t.Fatalf("expected both functionCall and functionResponse in transformed request")
	}
	if gotCall.FunctionCall.ID != "call_999" {
		t.Fatalf("functionCall.id = %q, want %q", gotCall.FunctionCall.ID, "call_999")
	}
	if gotResp.ID != "call_999" {
		t.Fatalf("functionResponse.id = %q, want %q", gotResp.ID, "call_999")
	}
	if gotResp.Name != "Bash" {
		t.Fatalf("functionResponse.name = %q, want %q", gotResp.Name, "Bash")
	}
	if gotCall.ThoughtSignature != sig {
		t.Fatalf("functionCall thoughtSignature = %q, want %q", gotCall.ThoughtSignature, sig)
	}
}

func TestNonStreamingProcessor_ToolUseHasNoSignatureField(t *testing.T) {
	sig := "NonStreamSig_1234567890"
	resp := &GeminiResponse{
		Candidates: []GeminiCandidate{{
			FinishReason: "STOP",
			Content: &GeminiContent{
				Role: "model",
				Parts: []GeminiPart{{
					FunctionCall: &GeminiFunctionCall{
						ID:   "call_ns_1",
						Name: "Read",
						Args: map[string]any{"file_path": "/tmp/x"},
					},
					ThoughtSignature: sig,
				}},
			},
		}},
	}

	rawResp, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal gemini resp: %v", err)
	}
	data, _, err := TransformGeminiToClaude(rawResp, "gemini-4-neon")
	if err != nil {
		t.Fatalf("TransformGeminiToClaude failed: %v", err)
	}

	var decoded struct {
		Content []map[string]any `json:"content"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal claudeResp: %v", err)
	}
	if len(decoded.Content) != 1 {
		t.Fatalf("expected 1 content block, got %d", len(decoded.Content))
	}
	if _, hasSig := decoded.Content[0]["signature"]; hasSig {
		t.Fatalf("non-streaming tool_use must not contain signature field: %#v", decoded.Content[0])
	}
	emittedID, _ := decoded.Content[0]["id"].(string)
	origID, recoveredSig := DecodeToolUseIDSignature(emittedID)
	if origID != "call_ns_1" || recoveredSig != sig {
		t.Fatalf("decoded (%q, %q), want (%q, %q)", origID, recoveredSig, "call_ns_1", sig)
	}
}
