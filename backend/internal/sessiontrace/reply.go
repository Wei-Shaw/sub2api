package sessiontrace

import (
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

type toolParts struct {
	id, name string
	value    strings.Builder
}

type replyBuilder struct {
	Reply
	text, thinking strings.Builder
	tools          map[string]*toolParts
	order          []string
	completed      bool
	failed         bool
}

func (b *replyBuilder) call(index, id, name, value string, delta bool) {
	if b.tools == nil {
		b.tools = make(map[string]*toolParts)
	}
	key := first(index, id, name)
	part := b.tools[key]
	if part == nil {
		if len(b.order) >= 128 {
			return
		}
		part = &toolParts{}
		b.order = append(b.order, key)
		b.tools[key] = part
	}
	if id != "" {
		part.id = id
	}
	if name != "" {
		part.name = name
	}
	if !delta {
		part.value.Reset()
	}
	if part.value.Len() < 1<<20 {
		_, _ = part.value.WriteString(value)
	}
}

func toolPreview(raw string) string {
	args := gjson.Parse(raw)
	v := get(args, "cmd", "command", "file_path", "path", "filename", "file", "pattern", "query", "url", "description", "prompt", "code", "input")
	if v == "" && raw != "{}" && raw != "null" {
		v = raw
	}
	return clip(strings.Join(strings.Fields(clip(v, 500)), " "), 180)
}

func (b *replyBuilder) usage(u gjson.Result) {
	if !u.Exists() {
		return
	}
	if v := u.Get("input_tokens"); v.Exists() {
		b.Input = v.Int() + u.Get("cache_creation_input_tokens").Int()
		b.Cached = u.Get("cache_read_input_tokens").Int()
		if cache := u.Get("input_tokens_details.cached_tokens"); cache.Exists() {
			b.Cached = cache.Int()
			b.Input = max(0, b.Input-b.Cached)
		}
	}
	if v := u.Get("prompt_tokens"); v.Exists() {
		b.Cached = max(u.Get("prompt_tokens_details.cached_tokens").Int(), u.Get("prompt_cache_hit_tokens").Int())
		b.Input = max(0, v.Int()-b.Cached)
	}
	if v := u.Get("promptTokenCount"); v.Exists() {
		b.Cached = u.Get("cachedContentTokenCount").Int()
		b.Input = max(0, v.Int()-b.Cached)
	}
	for _, key := range []string{"output_tokens", "completion_tokens", "candidatesTokenCount"} {
		if v := u.Get(key); v.Exists() {
			b.Output = v.Int()
		}
	}
}

func (b *replyBuilder) block(index string, v gjson.Result) {
	switch get(v, "type") {
	case "text", "output_text":
		_, _ = b.text.WriteString(get(v, "text"))
	case "thinking", "summary_text":
		_, _ = b.thinking.WriteString(get(v, "thinking", "text"))
	case "reasoning":
		v.Get("summary").ForEach(func(_, a gjson.Result) bool { _, _ = b.thinking.WriteString(get(a, "text")); return true })
		b.Encrypted = b.Encrypted || v.Get("encrypted_content").Exists()
	case "redacted_thinking":
		b.Encrypted = true
	case "function_call", "custom_tool_call", "tool_use", "server_tool_use":
		b.call(index, get(v, "call_id", "id"), get(v, "name"), get(v, "arguments", "input"), false)
	case "message":
		v.Get("content").ForEach(func(_, part gjson.Result) bool {
			if get(part, "type") == "output_text" {
				_, _ = b.text.WriteString(get(part, "text"))
			}
			return true
		})
	default:
		if call := v.Get("functionCall"); call.Exists() {
			b.call(index, get(call, "id", "name"), get(call, "name"), get(call, "args"), false)
		} else if v.Get("thought").Bool() {
			_, _ = b.thinking.WriteString(get(v, "text"))
		} else {
			_, _ = b.text.WriteString(get(v, "text"))
		}
	}
}

func (b *replyBuilder) snapshot(r gjson.Result) {
	b.Model = first(get(r, "model", "modelVersion"), b.Model)
	b.Stop = first(get(r, "stop_reason", "status", "incomplete_details.reason"), b.Stop)
	b.usage(r.Get("usage"))
	b.usage(r.Get("usageMetadata"))
	// The final Responses event usually repeats all previously delivered deltas.
	if output := r.Get("output"); output.IsArray() && output.Get("#").Int() > 0 {
		b.text.Reset()
		b.thinking.Reset()
		b.order = nil
		b.tools = nil
		output.ForEach(func(k, v gjson.Result) bool { b.block(k.String(), v); return true })
	}
	r.Get("content").ForEach(func(k, v gjson.Result) bool { b.block(k.String(), v); return true })
	if c := r.Get("choices.0"); c.Exists() {
		b.Stop = first(get(c, "finish_reason"), b.Stop)
		v := c.Get("delta")
		if !v.Exists() {
			v = c.Get("message")
		}
		_, _ = b.text.WriteString(get(v, "content"))
		_, _ = b.thinking.WriteString(get(v, "reasoning_content", "reasoning_summary"))
		v.Get("tool_calls").ForEach(func(k, tool gjson.Result) bool {
			b.call(first(get(tool, "index"), k.String()), get(tool, "id"), get(tool, "function.name"), get(tool, "function.arguments"), true)
			return true
		})
	}
	if candidate := r.Get("candidates.0"); candidate.Exists() {
		b.Stop = first(get(candidate, "finishReason"), b.Stop)
		candidate.Get("content.parts").ForEach(func(k, p gjson.Result) bool { b.block(k.String(), p); return true })
	}
	if err := get(r, "error.message"); err != "" {
		if b.text.Len() == 0 {
			_, _ = b.text.WriteString(err)
		}
		b.failed = true
		b.Stop = "error"
	}
}

func (b *replyBuilder) event(v gjson.Result) {
	t := get(v, "type")
	idx := get(v, "output_index", "index")
	switch t {
	case "message_start":
		b.snapshot(v.Get("message"))
	case "message_delta":
		b.usage(v.Get("usage"))
		b.Stop = first(get(v, "delta.stop_reason"), b.Stop)
	case "content_block_start":
		block := v.Get("content_block")
		b.block(idx, block)
		if p := b.tools[idx]; p != nil && p.value.String() == "{}" {
			p.value.Reset()
		}
	case "content_block_delta":
		switch get(v, "delta.type") {
		case "text_delta":
			_, _ = b.text.WriteString(get(v, "delta.text"))
		case "thinking_delta":
			_, _ = b.thinking.WriteString(get(v, "delta.thinking"))
		case "input_json_delta":
			b.call(idx, "", "", get(v, "delta.partial_json"), true)
		case "signature_delta":
			b.Encrypted = true
		}
	case "response.output_text.delta":
		_, _ = b.text.WriteString(get(v, "delta"))
	case "response.reasoning_summary_text.delta":
		_, _ = b.thinking.WriteString(get(v, "delta"))
	case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		b.call(idx, "", "", get(v, "delta"), true)
	case "response.output_item.added", "response.output_item.done":
		item := v.Get("item")
		switch get(item, "type") {
		case "function_call", "custom_tool_call":
			b.block(idx, item)
		case "reasoning":
			if item.Get("encrypted_content").Exists() {
				b.Encrypted = true
			}
		}
	case "response.completed", "response.done":
		b.snapshot(v.Get("response"))
		b.completed = gjson.Valid(v.Raw)
	case "message_stop":
		b.completed = gjson.Valid(v.Raw)
	case "response.failed", "response.cancelled", "response.canceled":
		b.failed = true
		b.snapshot(v.Get("response"))
	case "error":
		b.failed = true
		b.snapshot(v)
	case "response.incomplete", "response.created":
		b.snapshot(v.Get("response"))
	default:
		b.snapshot(v)
		if get(v, "choices.0.finish_reason") != "" {
			b.completed = gjson.Valid(v.Raw)
		}
	}
}

// finalizeReply applies the same outcome rules to new and stored attempts.
func (x *Exchange) finalizeReply() Reply {
	raw := x.Returned.Body
	var b replyBuilder
	if root := gjson.Parse(strings.TrimSpace(raw)); root.IsObject() {
		b.event(root)
	} else if root.IsArray() {
		root.ForEach(func(_, v gjson.Result) bool { b.event(v); b.Events++; return true })
	} else {
		for line := range strings.SplitSeq(raw, "\n") {
			if data, ok := strings.CutPrefix(line, "data:"); ok {
				data = strings.TrimSpace(data)
				if data == "" || data == "[DONE]" {
					continue
				}
				b.Events++
				b.event(gjson.Parse(data))
			}
		}
	}
	b.Text = b.text.String()
	b.Thinking = b.thinking.String()
	b.Tools = make([]Tool, 0, len(b.order))
	for _, key := range b.order {
		part := b.tools[key]
		raw := part.value.String()
		if raw == "" {
			raw = "{}"
		}
		b.Tools = append(b.Tools, Tool{ID: clip(part.id, 256), Name: clip(first(part.name, "tool "+strconv.Itoa(len(b.Tools)+1)), 128), Arguments: raw, Preview: toolPreview(raw)})
	}
	b.Model = clip(b.Model, 256)
	b.Stop = clip(b.Stop, 128)
	// An SSE scanner may already be reading again when the gateway closes
	// the body after a terminal event. Only a complete success can override
	// that late read error. Keep explicit errors and interrupted streams.
	status := x.Returned.Status
	switch {
	case status >= 400 || b.failed || b.Stop == "failed" || b.Stop == "error" || b.Stop == "cancelled" || b.Stop == "canceled":
		x.Failed = true
	case b.completed && b.Events > 0 && status >= 200 && status < 300 && !x.Returned.Truncated:
		x.Failed = false
	}
	return b.Reply
}
