package sessiontrace

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/tidwall/gjson"
)

var (
	keyLabel = regexp.MustCompile(`(?i)\bS-\d+\b`)
	reminder = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	slash    = regexp.MustCompile(`(?s)<command-name>(.*?)</command-name>`)
	args     = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
)

func clientName(in Message, root gjson.Result) string {
	ua := strings.ToLower(in.Headers.Get("User-Agent"))
	switch {
	case strings.Contains(ua, "claude-cli"), strings.Contains(ua, "claude-code"), in.Headers.Get("X-Claude-Code-Session-Id") != "", strings.Contains(root.Get("system").Raw, "x-anthropic-billing-header"):
		return "Claude Code"
	case strings.Contains(ua, "codex"), strings.HasPrefix(strings.ToLower(in.Headers.Get("Originator")), "codex"), in.Headers.Get("X-Codex-Window-Id") != "":
		return "Codex"
	case strings.Contains(ua, "deepseek-harness"), strings.Contains(ua, "dsh-profile/"):
		return "DSH"
	case strings.Contains(ua, "antigravity"), strings.Contains(in.URL, "v1internal:"):
		return "Antigravity"
	default:
		return "API"
	}
}

func sessionLabel(id Identity, root gjson.Result, day string) string {
	meta := root.Get("metadata.user_id").String()
	native := gjson.Get(meta, "session_id").String()
	if _, value, ok := strings.Cut(meta, "_session_"); ok && native == "" {
		native = value
	}
	return clip(first(id.Session, get(root, "metadata.session_id", "session_id"), native, get(root, "prompt_cache_key", "conversation.id", "conversation_id"), day), 255)
}

func fromPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if _, suffix, ok := strings.Cut(u.Path, "/models/"); ok {
		name, _, found := strings.Cut(suffix, ":")
		if found {
			return name
		}
	}
	return ""
}

func conversation(root gjson.Result) gjson.Result {
	for _, key := range []string{"messages", "input", "contents", "request.contents", "response.input"} {
		if v := root.Get(key); v.Exists() {
			return v
		}
	}
	return gjson.Result{}
}

func humanText(s string) string {
	s = strings.TrimSpace(reminder.ReplaceAllString(s, ""))
	if m := slash.FindStringSubmatch(s); len(m) > 1 {
		if a := args.FindStringSubmatch(s); len(a) > 1 {
			return strings.TrimSpace(m[1] + " " + a[1])
		}
		return m[1]
	}
	if v, ok := strings.CutPrefix(s, "<bash-input>"); ok {
		return "!" + strings.TrimSuffix(v, "</bash-input>")
	}
	for _, marker := range []string{"<task-notification>", "<local-command-", "<environment_context>", "<turn_aborted>", "<ide_opened_file>", "<ide_selection>", "<permissions instructions>", "<subagent_notification>", "[Request interrupted by user", "<command-message>", "# AGENTS.md instructions"} {
		if strings.HasPrefix(s, marker) {
			return ""
		}
	}
	return s
}

func prompt(input gjson.Result) (int, string) {
	if input.Type == gjson.String {
		return 1, humanText(input.String())
	}
	if !input.IsArray() {
		return 0, ""
	}
	n := 0
	var last gjson.Result
	input.ForEach(func(_, item gjson.Result) bool {
		n++
		last = item
		return true
	})
	role := get(last, "role")
	if role != "" && role != "user" {
		return n, ""
	}
	content := last.Get("content")
	if !content.Exists() {
		content = last.Get("parts")
	}
	if content.Type == gjson.String {
		return n, humanText(content.String())
	}
	var parts []string
	hasImage := false
	content.ForEach(func(_, block gjson.Result) bool {
		switch get(block, "type") {
		case "image", "input_image":
			hasImage = true
		case "text", "input_text", "":
			if t := humanText(get(block, "text")); t != "" {
				parts = append(parts, t)
			}
		}
		return true
	})
	if hasImage && len(parts) == 0 {
		return n, "[image]"
	}
	return n, strings.Join(parts, "\n")
}

func classify(s *Summary, id Identity, in Message) {
	root := gjson.Parse(in.Body)
	s.Model = clip(first(get(root, "model", "response.model", "request.model"), fromPath(in.URL)), 256)
	s.Client = clientName(in, root)
	label := sessionLabel(id, root, s.Started.In(timezone.Location()).Format("2006-01-02"))
	s.Session = scopedID(id, s.Client, label)
	s.Label = first(keyLabel.FindString(id.KeyName), label)
	s.ClientSession = label
	s.Agent = clip(first(in.Headers.Get("X-Claude-Code-Agent-Id"), in.Headers.Get("X-Subagent-Id"), get(root, "metadata.agent_id", "metadata.subagent_id")), 128)
	system := strings.ToLower(clip(first(get(root, "system", "instructions", "systemInstruction")), 8192))
	if s.Agent == "" && strings.Contains(system, "cc_is_subagent=true") {
		s.Agent = "subagent"
	}
	// Codex can share a single session ID across several concurrent agents.
	// Keep per-thread tool results separate without affecting gateway affinity.
	kind := ""
	if s.Client == "Codex" {
		meta := gjson.Parse(first(in.Headers.Get("X-Codex-Turn-Metadata"), get(root, "client_metadata.x-codex-turn-metadata")))
		thread := first(in.Headers.Get("Thread-Id"), get(meta, "thread_id"), get(root, "client_metadata.thread_id"))
		sub := first(in.Headers.Get("X-Openai-Subagent"), get(root, "client_metadata.x-openai-subagent"))
		kind = strings.ToLower(get(meta, "request_kind"))
		source := strings.ToLower(get(meta, "thread_source"))
		if sub != "" || strings.Contains(source, "subagent") || (thread != "" && thread != label && get(meta, "session_id") == label) {
			s.Agent = clip(first(thread, sub, "subagent"), 128)
		}
	}
	s.Incremental = root.Get("previous_response_id").String() != "" || root.Get("response.previous_response_id").String() != ""
	s.MessageCount, s.Prompt = prompt(conversation(root))
	if s.Prompt == "" && s.MessageCount == 0 {
		if text := root.Get("prompt"); text.Type == gjson.String {
			s.MessageCount, s.Prompt = 1, humanText(text.String())
		}
	}
	s.Prompt = clip(s.Prompt, 4096)
	maxTokens := root.Get("max_tokens").Int()
	s.Auxiliary = (kind != "" && kind != "turn") || strings.Contains(in.URL, "/compact") || strings.Contains(in.URL, "/count_tokens") ||
		(s.Client == "Claude Code" && maxTokens > 0 && maxTokens <= 256) ||
		strings.Contains(system, "generate a short title") || strings.Contains(system, "suggest a prompt") ||
		strings.Contains(system, "summarize this coding conversation") ||
		strings.HasPrefix(s.Prompt, "[SUGGESTION MODE:") ||
		(s.Client != "API" && root.Get("output_config.format.type").String() == "json_schema")
	if s.Auxiliary || s.Agent != "" {
		s.Prompt = ""
	}
}

func resultText(v gjson.Result) string {
	if !v.IsArray() {
		return clip(v.String(), 64<<10)
	}
	var out strings.Builder
	v.ForEach(func(_, item gjson.Result) bool {
		if out.Len() > 0 {
			_ = out.WriteByte('\n')
		}
		_, _ = out.WriteString(first(get(item, "text"), item.String()))
		return out.Len() < 64<<10
	})
	return clip(out.String(), 64<<10)
}

func matchResults(tools []Tool, body, nextID string) {
	byID := map[string]*Tool{}
	for i := range tools {
		if tools[i].ID != "" {
			byID[tools[i].ID] = &tools[i]
		}
	}
	check := func(block gjson.Result) {
		var key string
		var content gjson.Result
		switch {
		case get(block, "type") == "tool_result":
			key = get(block, "tool_use_id")
			content = block.Get("content")
		case get(block, "type") == "function_call_output", get(block, "type") == "custom_tool_call_output":
			key = get(block, "call_id")
			content = block.Get("output")
		case get(block, "role") == "tool":
			key = get(block, "tool_call_id")
			content = block.Get("content")
		case block.Get("functionResponse").Exists():
			key = get(block, "functionResponse.id", "functionResponse.name")
			content = block.Get("functionResponse.response")
		default:
			return
		}
		if tool := byID[key]; tool != nil {
			tool.ResultID = nextID
			tool.Result = resultText(content)
			tool.IsError = block.Get("is_error").Bool() || content.Get("error").Exists()
		}
	}
	input := conversation(gjson.Parse(body))
	input.ForEach(func(_, item gjson.Result) bool {
		check(item)
		for _, path := range []string{"content", "parts"} {
			if blocks := item.Get(path); blocks.IsArray() {
				blocks.ForEach(func(_, b gjson.Result) bool { check(b); return true })
			}
		}
		return true
	})
}
