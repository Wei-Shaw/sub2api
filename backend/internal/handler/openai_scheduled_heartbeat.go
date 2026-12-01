package handler

import (
	"strings"
	"time"
)

func codexUserInput(text string) map[string]any {
	return map[string]any{"type": "message", "role": "user", "content": []any{
		map[string]any{"type": "input_text", "text": text},
	}}
}

// A scheduler tick can be replayed between genuine tool calls or before a manual
// follow-up. Convert each tick in place so that both ordering and call IDs survive.
func normalizeScheduledHeartbeats(input []any) bool {
	changed := false
	for i, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok || item["type"] != "function_call_output" || item["namespace"] != "codex_app" || item["name"] != "automation_update" {
			continue
		}
		if _, present := item["call_id"]; present {
			continue
		}
		output, ok := item["output"].(string)
		if ok && isScheduledHeartbeat(output) {
			// Keep the automation ID and check-in time available to the model.
			input[i] = codexUserInput(output)
			changed = true
		}
	}
	return changed
}

// Desktop emits the instructions verbatim, including shell redirects, Markdown
// and angle-bracket placeholders. Parse only the fixed envelope around them.
func isScheduledHeartbeat(output string) bool {
	body, ok := strings.CutPrefix(strings.TrimSpace(output), "<heartbeat>")
	if !ok {
		return false
	}
	body, ok = strings.CutSuffix(body, "</heartbeat>")
	if !ok {
		return false
	}
	id, body, ok := takeHeartbeatField(body, "automation_id")
	if !ok || !validCodexAutomationID(id) {
		return false
	}
	timestamp, body, ok := takeHeartbeatField(body, "current_time_iso")
	if !ok {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, timestamp); err != nil {
		return false
	}
	instructions, rest, ok := takeHeartbeatField(body, "instructions")
	return ok && strings.TrimSpace(instructions) != "" && strings.TrimSpace(rest) == ""
}

func takeHeartbeatField(body, name string) (value, rest string, ok bool) {
	body, ok = strings.CutPrefix(strings.TrimLeft(body, " \t\r\n"), "<"+name+">")
	if !ok {
		return "", "", false
	}
	return strings.Cut(body, "</"+name+">")
}
