package service

import (
	"bytes"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// adaptThinkingToClaude55 replaces a thinking mode that a Claude 5.5 model
// rejects with the nearest mode it accepts: enabled becomes adaptive without
// budget_tokens, on Sonnet 5.5 disabled becomes between_tools, and on Opus
// 5.5 disabled is omitted. Keep other models’ disabled semantics intact.
func adaptThinkingToClaude55(body []byte, model string) []byte {
	if !isClaude55SignedThinkingModel(model) {
		return body
	}
	switch gjson.GetBytes(body, "thinking.type").String() {
	case "enabled":
		body, _ = sjson.SetBytes(body, "thinking.type", "adaptive")
		body, _ = sjson.DeleteBytes(body, "thinking.budget_tokens")
	case "disabled":
		if claude.IsSonnet55(model) {
			body, _ = sjson.SetBytes(body, "thinking.type", "between_tools")
		} else if claude.IsOpus55(model) {
			body, _ = sjson.DeleteBytes(body, "thinking")
		}
	}
	return body
}

// Limit direct request compatibility to Opus and Sonnet 5.5. Other models
// sharing signed history support have different thinking and effort rules.
func normalizeLegacyThinking(body []byte, model string) []byte {
	if !claude.IsOpus55(model) && !claude.IsSonnet55(model) {
		return body
	}
	return adaptThinkingToClaude55(body, model)
}

func normalizeAndValidateClaude55(parsed *ParsedRequest, model string) error {
	original := parsed.Body.Bytes()
	body := normalizeLegacyThinking(original, model)
	if err := validateClaude55Request(body, model); err != nil {
		return err
	}
	if !bytes.Equal(original, body) {
		return parsed.ReplaceBody(body)
	}
	return nil
}
