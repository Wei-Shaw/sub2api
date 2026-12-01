package service

import (
	"bytes"
	"encoding/json"
	"sync"
)

// Gemini 3 起，部分上游（12-01 实测 1131 geminimodel、1135 deepwl，生产 7 天 2,700+ 次）要求
// 内置工具（googleSearch）和函数调用同时出现时显式开启 toolConfig.includeServerSideToolInvocations，
// 否则回 400 "Please enable tool_config.include_server_side_tool_invocations to use Built-in tools
// with Function calling."。不是所有上游都认这个字段，所以只在上游明确要求时处理，同号重试两步：
//  1. 补上 includeServerSideToolInvocations（1131 认）；
//  2. 补了还是同样的 400（1135 这类中转不认这个开关）：去掉内置搜索，只留函数调用。
//     Codex 的 web_search 是被动声明（external_web_access=false），去掉不影响它干活。
// 按账号记住走到哪一步，之后这个号的混合请求直接按那一步发，不再多一次 400。

type geminiMixedToolsMode int

const (
	geminiMixedToolsModeNone geminiMixedToolsMode = iota
	geminiMixedToolsModeEnableFlag
	geminiMixedToolsModeDropSearch
)

var geminiMixedToolInvocationsAccounts sync.Map // account ID → geminiMixedToolsMode

func geminiMixedToolsModeFor(account *Account) geminiMixedToolsMode {
	if account == nil {
		return geminiMixedToolsModeNone
	}
	if v, ok := geminiMixedToolInvocationsAccounts.Load(account.ID); ok {
		if mode, ok := v.(geminiMixedToolsMode); ok {
			return mode
		}
	}
	return geminiMixedToolsModeNone
}

func markGeminiMixedToolsMode(account *Account, mode geminiMixedToolsMode) {
	if account != nil && mode > geminiMixedToolsModeFor(account) {
		geminiMixedToolInvocationsAccounts.Store(account.ID, mode)
	}
}

func isGeminiMixedToolInvocationsRequiredError(body []byte) bool {
	lower := bytes.ToLower(body)
	return bytes.Contains(lower, []byte("include_server_side_tool_invocations")) ||
		bytes.Contains(lower, []byte("includeserversidetoolinvocations"))
}

// applyGeminiMixedToolsMode 按 mode 改写同时带内置搜索和函数声明的请求；没有混合或不需要改时 changed=false。
func applyGeminiMixedToolsMode(geminiReq []byte, mode geminiMixedToolsMode) ([]byte, bool) {
	if mode == geminiMixedToolsModeNone {
		return geminiReq, false
	}
	var req map[string]any
	if err := json.Unmarshal(geminiReq, &req); err != nil {
		return geminiReq, false
	}
	tools, _ := req["tools"].([]any)
	hasSearch, hasFunctions := false, false
	for _, raw := range tools {
		tool, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if geminiToolIsBuiltinSearch(tool) {
			hasSearch = true
		}
		if decls, ok := tool["functionDeclarations"].([]any); ok && len(decls) > 0 {
			hasFunctions = true
		}
	}
	if !hasSearch || !hasFunctions {
		return geminiReq, false
	}
	switch mode {
	case geminiMixedToolsModeEnableFlag:
		toolConfig, _ := req["toolConfig"].(map[string]any)
		if toolConfig == nil {
			toolConfig = map[string]any{}
			req["toolConfig"] = toolConfig
		}
		if v, _ := toolConfig["includeServerSideToolInvocations"].(bool); v {
			return geminiReq, false
		}
		toolConfig["includeServerSideToolInvocations"] = true
	case geminiMixedToolsModeDropSearch:
		kept := make([]any, 0, len(tools))
		for _, raw := range tools {
			if tool, ok := raw.(map[string]any); ok && geminiToolIsBuiltinSearch(tool) {
				continue
			}
			kept = append(kept, raw)
		}
		req["tools"] = kept
		if toolConfig, ok := req["toolConfig"].(map[string]any); ok {
			delete(toolConfig, "includeServerSideToolInvocations")
			if len(toolConfig) == 0 {
				delete(req, "toolConfig")
			}
		}
	}
	out, err := json.Marshal(req)
	if err != nil {
		return geminiReq, false
	}
	return out, true
}

func geminiToolIsBuiltinSearch(tool map[string]any) bool {
	for _, key := range []string{"googleSearch", "google_search", "googleSearchRetrieval", "google_search_retrieval"} {
		if _, ok := tool[key]; ok {
			return true
		}
	}
	return false
}
