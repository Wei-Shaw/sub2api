package service

import (
	"bytes"
	"encoding/json"
	"strings"
	"unsafe"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	blockTypeServerToolUse       = "server_tool_use"
	blockTypeWebSearchToolResult = "web_search_tool_result"
	blockTypeWebFetchToolResult  = "web_fetch_tool_result"
)

// DeepSeek's 2026-11-13+ Messages API exposes server-side tools declared by
// the client in request body tools[] (type=deepseek_web_search /
// deepseek_read_url). When those tools are declared, the upstream emits
// server_tool_use / web_search_tool_result / web_fetch_tool_result blocks in
// the response and REQUIRES them to be passed back verbatim in the next turn
// (the encrypted signature payload is context-necessary). Stripping them
// breaks multi-turn conversations. Other passback-required upstreams
// (Kimi/GLM) never declare these DeepSeek tool types, so keying the exemption
// on the declaration alone is safe and requires no extra model-name check:
// the filter is body-scoped, and the tools array is the authoritative signal
// of which API semantics the request was written against.
var deepSeekServerToolTypes = map[string]struct{}{
	"deepseek_web_search": {},
	"deepseek_read_url":   {},
}

// Fast-path byte patterns: both block types only ever appear as quoted JSON
// string values, so a raw substring check is a safe pre-filter regardless of
// key/value spacing.
var (
	patternServerToolUse       = []byte(`"server_tool_use"`)
	patternWebSearchToolResult = []byte(`"web_search_tool_result"`)
	patternWebFetchToolResult  = []byte(`"web_fetch_tool_result"`)
)

// FilterWebSearchHistoryBlocks removes web-search content blocks from
// historical messages when the upstream cannot accept them:
//
//  1. Emulation-synthesized blocks — server_tool_use / web_search_tool_result
//     whose tool-use ID carries webSearchToolUseIDPrefix — are fabricated
//     locally by the web-search emulation (gateway_websearch_emulation.go).
//     No upstream ever issued them, so clients replaying the conversation
//     (e.g. Claude Code) poison every follow-up request. They are stripped
//     for all upstreams.
//  2. For passback-required upstreams (DeepSeek/Kimi/GLM …, see
//     ResolveThinkingProtocol) all server_tool_use / web_search_tool_result
//     blocks are stripped: these upstreams only accept
//     text/thinking/image/tool_use/tool_result and reject anything else with
//     400 "invalid value: `server_tool_use`". anthropic-strict and unknown
//     upstreams keep genuine blocks untouched.
//
// The emulated assistant turn always carries a trailing text summary, so the
// search context survives the strip. A message whose content would become
// empty gets a placeholder text block (mirroring FilterThinkingBlocksForRetry).
// Returns the original body unchanged when nothing needs stripping.
func FilterWebSearchHistoryBlocks(body []byte, mappedModel string) []byte {
	if !bytes.Contains(body, patternServerToolUse) && !bytes.Contains(body, patternWebSearchToolResult) {
		return body
	}

	stripAll := ResolveThinkingProtocol(mappedModel) == ThinkingProtocolPassbackRequired &&
		// New DeepSeek API: when the request declares DeepSeek server-side
		// tools, genuine history blocks must pass through untouched (see
		// deepSeekServerToolTypes). Emulation-synthesized blocks are still
		// stripped below via the srvtoolu_ws_ ID prefix check.
		!requestDeclaresDeepSeekServerTools(body)

	jsonStr := *(*string)(unsafe.Pointer(&body))
	msgsRes := gjson.Get(jsonStr, "messages")
	if !msgsRes.Exists() || !msgsRes.IsArray() {
		return body
	}

	var messages []any
	if err := decodeOpenAIJSONUseNumber(sliceRawFromBody(body, msgsRes), &messages); err != nil {
		return body
	}

	modified := false
	for _, msg := range messages {
		msgMap, ok := msg.(map[string]any)
		if !ok {
			continue
		}
		content, ok := msgMap["content"].([]any)
		if !ok {
			continue
		}

		// 延迟分配：只有命中需剥离的块才构建新 slice。
		var newContent []any
		for i, block := range content {
			blockMap, isMap := block.(map[string]any)
			if isMap && shouldStripWebSearchBlock(blockMap, stripAll) {
				if newContent == nil {
					newContent = make([]any, 0, len(content))
					newContent = append(newContent, content[:i]...)
				}
				continue
			}
			if newContent != nil {
				newContent = append(newContent, block)
			}
		}
		if newContent == nil {
			continue
		}
		modified = true
		if len(newContent) == 0 {
			role, _ := msgMap["role"].(string)
			placeholder := "(content removed)"
			if role == "assistant" {
				placeholder = "(assistant content removed)"
			}
			newContent = []any{map[string]any{"type": "text", "text": placeholder}}
		}
		msgMap["content"] = newContent
	}

	if !modified {
		return body
	}

	msgsBytes, err := json.Marshal(messages)
	if err != nil {
		return body
	}
	out, err := sjson.SetRawBytes(body, "messages", msgsBytes)
	if err != nil {
		return body
	}
	return out
}

// FilterDeepseekServerToolBlocksFromChatCompletions removes DeepSeek-proprietary
// server-side tool blocks from assistant content arrays on the Chat Completions
// passthrough path:
//
//   - Upstreams other than DeepSeek official (for example Ollama Cloud) reject
//     assistant content arrays containing server_tool_use /
//     web_search_tool_result / web_fetch_tool_result blocks with 400
//     "invalid message format".
//   - DeepSeek official requires those blocks back verbatim on the next turn
//     (multi-turn signature passthrough), so callers apply this filter only when
//     the selected account does not target api.deepseek.com
//     (see targetsDeepSeekAPIHost).
//
// Only assistant messages whose content is an array are touched; other roles and
// string content are left as-is. Other blocks (text, ...) are preserved. When
// stripping leaves no blocks, content becomes the empty string. Returns the
// original body (same slice) unchanged when no target block type string is
// present, keeping the byte-for-byte passthrough fast path.
func FilterDeepseekServerToolBlocksFromChatCompletions(body []byte) []byte {
	if !bytes.Contains(body, patternServerToolUse) &&
		!bytes.Contains(body, patternWebSearchToolResult) &&
		!bytes.Contains(body, patternWebFetchToolResult) {
		return body
	}

	jsonStr := *(*string)(unsafe.Pointer(&body))
	msgsRes := gjson.Get(jsonStr, "messages")
	if !msgsRes.Exists() || !msgsRes.IsArray() {
		return body
	}

	var messages []any
	if err := decodeOpenAIJSONUseNumber(sliceRawFromBody(body, msgsRes), &messages); err != nil {
		return body
	}

	modified := false
	for _, msg := range messages {
		msgMap, ok := msg.(map[string]any)
		if !ok {
			continue
		}
		role, _ := msgMap["role"].(string)
		if role != "assistant" {
			continue
		}
		content, ok := msgMap["content"].([]any)
		if !ok {
			continue
		}

		// 延迟分配：只有命中需剥离的块才构建新 slice。
		var newContent []any
		for i, block := range content {
			blockMap, isMap := block.(map[string]any)
			if isMap && isDeepseekServerToolBlock(blockMap) {
				if newContent == nil {
					newContent = make([]any, 0, len(content))
					newContent = append(newContent, content[:i]...)
				}
				continue
			}
			if newContent != nil {
				newContent = append(newContent, block)
			}
		}
		if newContent == nil {
			continue
		}
		modified = true
		if len(newContent) == 0 {
			// Chat Completions 允许 assistant content 为空字符串，比注入占位
			// text 更贴近客户端原始对话（不伪造模型输出）。
			msgMap["content"] = ""
			continue
		}
		msgMap["content"] = newContent
	}

	if !modified {
		return body
	}

	msgsBytes, err := json.Marshal(messages)
	if err != nil {
		return body
	}
	out, err := sjson.SetRawBytes(body, "messages", msgsBytes)
	if err != nil {
		return body
	}
	return out
}

func isDeepseekServerToolBlock(block map[string]any) bool {
	blockType, _ := block["type"].(string)
	switch blockType {
	case blockTypeServerToolUse, blockTypeWebSearchToolResult, blockTypeWebFetchToolResult:
		return true
	default:
		return false
	}
}

func shouldStripWebSearchBlock(block map[string]any, stripAll bool) bool {
	blockType, _ := block["type"].(string)
	switch blockType {
	case blockTypeServerToolUse:
		if stripAll {
			return true
		}
		id, _ := block["id"].(string)
		return strings.HasPrefix(id, webSearchToolUseIDPrefix)
	case blockTypeWebSearchToolResult:
		if stripAll {
			return true
		}
		id, _ := block["tool_use_id"].(string)
		return strings.HasPrefix(id, webSearchToolUseIDPrefix)
	default:
		return false
	}
}

// requestDeclaresDeepSeekServerTools reports whether the request body's tools
// array declares a DeepSeek server-side tool (deepseek_web_search /
// deepseek_read_url). Such a declaration is the signal that the request
// targets the new DeepSeek Messages API, where the upstream issues
// server_tool_use / web_search_tool_result / web_fetch_tool_result blocks and
// requires clients to pass them back verbatim on the next turn — so genuine
// history blocks must not be stripped.
func requestDeclaresDeepSeekServerTools(body []byte) bool {
	jsonStr := *(*string)(unsafe.Pointer(&body))
	tools := gjson.Get(jsonStr, "tools")
	if !tools.Exists() || !tools.IsArray() {
		return false
	}
	for _, tool := range tools.Array() {
		if _, ok := deepSeekServerToolTypes[tool.Get("type").String()]; ok {
			return true
		}
	}
	return false
}
