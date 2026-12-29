package service

import (
	"bytes"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// stripEmptyChatToolCallIdentityFromSSELine 从 CC 流式 SSE 行中剔除
// choices[*].delta.tool_calls[*] 上的空 id / 空 function.name 字段。
//
// DashScope/DeepSeek 等 OpenAI 兼容上游会把同一个 tool_calls[index]
// 拆成多个 delta：首个 delta 带合法 id + function.name（arguments 可能
// 为空），后续参数 delta 带 id:"" 与 function.name:"" 只追加 arguments
// 碎片。dsh 等客户端按 `!== undefined` 合并字段，空串会被当成有效值
// 覆盖首包合法 id/name，最终得到 {"id":"","name":"",...} 导致
// ToolNotFoundError: unknown tool ""。这里无状态剔除空串字段（缺失
// 即不覆盖），不补写、不记忆首包 id/name，适用于所有走 raw CC 直转
// 路径的账号（不限定 DeepSeek）。
//
// 只处理流式 chunk 的 delta.tool_calls；非流式 message.tool_calls 不属于
// 本 helper 范围。
func stripEmptyChatToolCallIdentityFromSSELine(line string) string {
	payload, ok := extractOpenAISSEDataLine(line)
	if !ok {
		return line
	}
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || trimmed == "[DONE]" {
		return line
	}
	rewritten, changed := stripEmptyChatToolCallIdentity([]byte(payload))
	if !changed {
		return line
	}
	prefixLen := len(line) - len(payload)
	if prefixLen < 0 {
		return line
	}
	return line[:prefixLen] + string(rewritten)
}

// stripEmptyChatToolCallIdentity 从单个 CC 流式 chunk payload 中删除
// choices[*].delta.tool_calls[*] 上存在但为空字符串的 id 与
// function.name 字段；arguments（即使是空串）、index、type 与其它字段
// 一律保留，非空 id/name 不动。多 choice、多 index 都会处理。
//
// 返回 (原始 payload, false) 当：payload 为空、不含 "tool_calls"、
// 非法 JSON、无 choices / delta / tool_calls 数组、或没有需要删除的
// 字段。sjson 删除失败时 fail-closed 返回原始 payload。
func stripEmptyChatToolCallIdentity(payload []byte) ([]byte, bool) {
	if len(payload) == 0 {
		return payload, false
	}
	// 热路径快速失败：绝大多数 chunk 没有 tool_calls。
	if !bytes.Contains(payload, []byte("tool_calls")) {
		return payload, false
	}
	if !gjson.ValidBytes(payload) {
		return payload, false
	}
	choices := parseRawJSONView(payload).Get("choices")
	if !choices.Exists() || !choices.IsArray() {
		return payload, false
	}
	var edits []jsonSpanEdit
	failed := false
	choices.ForEach(func(_, choice gjson.Result) bool {
		delta := choice.Get("delta")
		if !delta.Exists() || !delta.IsObject() {
			return true
		}
		toolCalls := delta.Get("tool_calls")
		if !toolCalls.Exists() || !toolCalls.IsArray() {
			return true
		}
		toolCalls.ForEach(func(_, tc gjson.Result) bool {
			if !tc.IsObject() {
				return true
			}
			dropID := false
			if id := tc.Get("id"); id.Exists() && id.Type == gjson.String && id.Str == "" {
				dropID = true
			}
			dropName := false
			if name := tc.Get("function.name"); name.Exists() && name.Type == gjson.String && name.Str == "" {
				dropName = true
			}
			if !dropID && !dropName {
				return true
			}
			rewritten := tc.Raw
			if dropID {
				next, err := sjson.Delete(rewritten, "id")
				if err != nil {
					failed = true
					return false
				}
				rewritten = next
			}
			if dropName {
				next, err := sjson.Delete(rewritten, "function.name")
				if err != nil {
					failed = true
					return false
				}
				rewritten = next
			}
			if rewritten != tc.Raw {
				edit, ok := newJSONSpanEdit(tc, rewritten)
				if !ok {
					failed = true
					return false
				}
				edits = append(edits, edit)
			}
			return true
		})
		return !failed
	})
	if failed || len(edits) == 0 {
		return payload, false
	}
	if out, ok := applyJSONSpanEdits(payload, edits); ok {
		return out, true
	}
	return payload, false
}
