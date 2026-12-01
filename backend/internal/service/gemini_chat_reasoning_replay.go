package service

// Chat Completions 客户端会把上一轮的 reasoning_content 回传。通用的 Chat→Responses 转换为了
// 给 DeepSeek 保留思考，会把它拼成 "<thinking>…</thinking>" 放进助手正文；走到 Gemini 时这段
// 就成了普通的 model text part。模型看到自己"以前每轮都在正文里写 <thinking>"，就照着把思考写进
// 正文，客户端再存进 content 回传，越滚越多（2026-12-01 gemini-4-neon 实例）。
//
// Gemini 靠 functionCall 上的 thoughtSignature 延续思考，不需要回放思考文字，所以 Gemini 链路
// 在转换前把助手消息里的思考回放去掉：reasoning_content / reasoning 字段、thinking/reasoning
// 类型的内容块，以及正文开头完整闭合的 <thinking>…</thinking>（多半是此前被诱导出来的）。

import (
	"encoding/json"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	geminiThinkingOpenTag  = "<thinking>"
	geminiThinkingCloseTag = "</thinking>"
)

// stripChatReasoningReplayForGemini 去掉助手历史里的思考回放，原地修改 req。
func stripChatReasoningReplayForGemini(req *apicompat.ChatCompletionsRequest) {
	if req == nil {
		return
	}
	for i := range req.Messages {
		m := &req.Messages[i]
		if m.Role != "assistant" {
			continue
		}
		m.ReasoningContent = ""
		m.Reasoning = ""
		m.Content = stripGeminiAssistantThinkingContent(m.Content)
	}
}

// stripGeminiAssistantThinkingContent 处理助手 content：字符串形式剥开头的 <thinking> 块；
// 数组形式丢掉 thinking/reasoning 块，并剥第一个 text 块开头的 <thinking> 块。没有改动时原样返回。
func stripGeminiAssistantThinkingContent(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return raw
	}

	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return raw
		}
		stripped, changed := stripLeadingThinkingBlocks(s)
		if !changed {
			return raw
		}
		out, err := json.Marshal(stripped)
		if err != nil {
			return raw
		}
		return out
	}

	if trimmed[0] != '[' {
		return raw
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(raw, &parts); err != nil {
		return raw
	}
	changed := false
	kept := make([]json.RawMessage, 0, len(parts))
	firstTextSeen := false
	for _, p := range parts {
		typ := gjson.GetBytes(p, "type").String()
		if typ == "thinking" || typ == "reasoning" {
			changed = true
			continue
		}
		if typ == "text" && !firstTextSeen {
			firstTextSeen = true
			if stripped, ok := stripLeadingThinkingBlocks(gjson.GetBytes(p, "text").String()); ok {
				changed = true
				if stripped == "" && !partHasCacheBreakpoint(p) {
					continue
				}
				if np, err := sjson.SetBytes(p, "text", stripped); err == nil {
					p = np
				}
			}
		}
		kept = append(kept, p)
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return raw
	}
	return out
}

func partHasCacheBreakpoint(p json.RawMessage) bool {
	return gjson.GetBytes(p, "prompt_cache_breakpoint").Exists() || gjson.GetBytes(p, "cache_control").Exists()
}

// stripLeadingThinkingBlocks 剥掉开头连续的、完整闭合的 <thinking>…</thinking>。
// 没闭合的不动：判断不了后面哪部分是正文。
func stripLeadingThinkingBlocks(s string) (string, bool) {
	rest := strings.TrimLeft(s, " \t\r\n")
	changed := false
	for strings.HasPrefix(rest, geminiThinkingOpenTag) {
		end := strings.Index(rest, geminiThinkingCloseTag)
		if end < 0 {
			break
		}
		rest = strings.TrimLeft(rest[end+len(geminiThinkingCloseTag):], " \t\r\n")
		changed = true
	}
	if !changed {
		return s, false
	}
	return rest, true
}
