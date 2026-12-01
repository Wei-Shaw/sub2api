package service

import (
	"bytes"
	"sync"
)

// Gemini 3 起，部分上游（12-01 实测 1131 geminimodel、1135 deepwl，生产 7 天 2,700+ 次）要求
// 内置工具（googleSearch）和函数调用同时出现时显式开启 toolConfig.includeServerSideToolInvocations，
// 否则回 400 "Please enable tool_config.include_server_side_tool_invocations to use Built-in tools
// with Function calling."。不是所有上游都认这个字段，所以只在上游明确要求时补上同号重试，并按账号
// 记住，之后这个号的混合请求直接带上。

var geminiMixedToolInvocationsAccounts sync.Map // account ID → struct{}

func geminiMixedToolInvocationsRequired(account *Account) bool {
	if account == nil {
		return false
	}
	_, ok := geminiMixedToolInvocationsAccounts.Load(account.ID)
	return ok
}

func markGeminiMixedToolInvocationsRequired(account *Account) {
	if account != nil {
		geminiMixedToolInvocationsAccounts.Store(account.ID, struct{}{})
	}
}

func isGeminiMixedToolInvocationsRequiredError(body []byte) bool {
	lower := bytes.ToLower(body)
	return bytes.Contains(lower, []byte("include_server_side_tool_invocations")) ||
		bytes.Contains(lower, []byte("includeserversidetoolinvocations"))
}

// enableGeminiMixedToolInvocationsIfNeeded 在请求同时有 googleSearch 和函数声明时打开开关；
// 不需要或已经打开时 changed=false。
func enableGeminiMixedToolInvocationsIfNeeded(geminiReq []byte) ([]byte, bool) {
	enabled, err := enableMixedGeminiToolInvocations(geminiReq)
	if err != nil || bytes.Equal(enabled, geminiReq) {
		return geminiReq, false
	}
	return enabled, true
}
