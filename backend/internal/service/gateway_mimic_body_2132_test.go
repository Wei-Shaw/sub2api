//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// 官方 Claude Code CLI 2.1.332 body 形态对齐（基线 linux-2.1.332-sdkcli-http.json
// /v1/messages body_shape + 二进制模板反编译）：
//
//   - system[0] billing block 回归 cch=00000; 字段（2.1.332 模板：
//     cc_version=${ver}.${fp}; cc_entrypoint=${entrypoint}; cch=00000; ...）
//   - system 注入块的 cache_control 与官方 scope:"global" 形态对齐
//   - 顶层恒带 output_config.effort（effort 档位模型缺失时补 medium）
//   - 顶层恒带 diagnostics.previous_message_id（第一方凭据；新会话为 null）

// ★ billing block：cch=00000 回归（官方 2.1.332 模板逐字）。
func TestBuildBillingAttributionText_MatchesOfficial2132(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hello world"}]}`)
	text, err := buildBillingAttributionText(body, "2.1.332")
	require.NoError(t, err)
	require.Contains(t, text, "x-anthropic-billing-header: cc_version=2.1.332."+
		computeClaudeCodeFingerprint(body, "2.1.332")+";")
	require.Contains(t, text, "cc_entrypoint=cli;")
	require.Contains(t, text, "cch=00000;",
		"官方 2.1.332 billing 模板回归 cch=00000; 字段，缺失会被判第三方")
	require.Regexp(t, `^x-anthropic-billing-header: cc_version=2\.1\.332\.[0-9a-f]{3}; cc_entrypoint=cli; cch=00000;$`, text)
}

// ★ 默认 system 块形态：官方 2.1.332 的系统第三块 cache_control 为
// {"type":"ephemeral","scope":"global"}（org 级共享缓存），注入块必须对齐。
func TestDefaultClaudeOAuthSystemPromptBlockConfig_GlobalScope2132(t *testing.T) {
	blocks := defaultClaudeOAuthSystemPromptBlockConfig()
	require.Len(t, blocks, 3)
	// 前两块（billing / 身份前缀）不带 cache_control（官方一致）
	require.Nil(t, blocks[0].CacheControl)
	require.Nil(t, blocks[1].CacheControl)
	// 第三块（expansion）= 官方 scope:"global" 形态
	require.JSONEq(t, `{"type":"ephemeral","scope":"global"}`, string(blocks[2].CacheControl))
}

// ★ 展开后的 system JSON 第三块逐字节校验（scope 字段必须真的上线缆）。
func TestRewriteSystemForNonClaudeCode_GlobalScopeOnWire(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","system":"Project instructions","messages":[{"role":"user","content":"hi"}]}`)
	out := rewriteSystemForNonClaudeCodeWithPromptBlocks(body, "Project instructions", "", "")
	sys := gjson.GetBytes(out, "system").Array()
	require.Len(t, sys, 3)
	require.Equal(t, "ephemeral", sys[2].Get("cache_control.type").String())
	require.Equal(t, "global", sys[2].Get("cache_control.scope").String(),
		"expansion 块 cache_control 必须带 scope:\"global\"（官方 2.1.332）")
}

// ★ 顶层 output_config.effort：官方恒带；客户端未传且模型支持 effort 档位时补
// medium。不支持 effort 的老模型不注入（上游按模型族校验 output_config）。
func TestNormalizeClaudeOAuthRequestBody_DefaultEffort2132(t *testing.T) {
	// effort 档位模型：缺失 → 注入 medium
	out, _ := normalizeClaudeOAuthRequestBody(
		[]byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hi"}]}`),
		"claude-opus-5-5", claudeOAuthNormalizeOptions{})
	require.Equal(t, "medium", gjson.GetBytes(out, "output_config.effort").String(),
		"官方 2.1.332 恒带 output_config.effort；缺失时必须补 medium")
	require.Equal(t, "medium", gjson.GetBytes(out, "output_config.effort").String())

	// 客户端显式传了 → 原样保留
	out, _ = normalizeClaudeOAuthRequestBody(
		[]byte(`{"model":"claude-opus-5-5","output_config":{"effort":"high"},"messages":[]}`),
		"claude-opus-5-5", claudeOAuthNormalizeOptions{})
	require.Equal(t, "high", gjson.GetBytes(out, "output_config.effort").String())

	// 不支持 effort 的老模型 → 不注入
	out, _ = normalizeClaudeOAuthRequestBody(
		[]byte(`{"model":"claude-sonnet-4-5-20250929","messages":[]}`),
		"claude-sonnet-4-5-20250929", claudeOAuthNormalizeOptions{})
	require.False(t, gjson.GetBytes(out, "output_config").Exists(),
		"老模型不支持 output_config，不得注入")
}

// ★ 顶层 thinking：官方 2.1.332 恒带 {"type":"adaptive","display":"omitted"}；
// 客户端未传且模型支持 effort 档位时补齐，并连带补 context_management
// （官方 body 同时含 clear_thinking_20251015）。老模型不注入。
func TestNormalizeClaudeOAuthRequestBody_DefaultThinking2132(t *testing.T) {
	// effort 档位模型：缺失 → 注入 adaptive/omitted + context_management
	out, _ := normalizeClaudeOAuthRequestBody(
		[]byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hi"}]}`),
		"claude-opus-5-5", claudeOAuthNormalizeOptions{})
	require.JSONEq(t, `{"type":"adaptive","display":"omitted"}`,
		gjson.GetBytes(out, "thinking").Raw, "官方 2.1.332 恒带 thinking adaptive/omitted")
	require.JSONEq(t, `{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}`,
		gjson.GetBytes(out, "context_management").Raw,
		"thinking adaptive 在场时官方连带 clear_thinking context_management")

	// 客户端显式传了 → 原样保留（不补 display）
	out, _ = normalizeClaudeOAuthRequestBody(
		[]byte(`{"model":"claude-opus-5-5","thinking":{"type":"adaptive","display":"summarized"},"messages":[]}`),
		"claude-opus-5-5", claudeOAuthNormalizeOptions{})
	require.Equal(t, "summarized", gjson.GetBytes(out, "thinking.display").String())

	// 不支持 effort 的老模型 → 不注入
	out, _ = normalizeClaudeOAuthRequestBody(
		[]byte(`{"model":"claude-sonnet-4-5-20250929","messages":[]}`),
		"claude-sonnet-4-5-20250929", claudeOAuthNormalizeOptions{})
	require.False(t, gjson.GetBytes(out, "thinking").Exists(), "老模型不注入 thinking")
}

// ★ messages role:"system" 条目(官方 2.1.332 形态):客户端 system 文本注入
// messages 首条为 role:"system" 消息(官方中段系统提示形态;不再用 user+ack 对),
// 文本原样(不加 "[System Instructions]" 前缀),保留客户端 cache_control,
// 消息带 output_config.effort=medium(官方 system 消息形态)。
func TestRewriteSystemForNonClaudeCode_SystemMessageEntry2132(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","system":"Project instructions","messages":[{"role":"user","content":"hi"}]}`)
	out := rewriteSystemForNonClaudeCodeWithPromptBlocks(body, "Project instructions", "", "")
	msgs := gjson.GetBytes(out, "messages").Array()
	require.Len(t, msgs, 2, "system 文本注入单条 role:system 消息(官方形态,无 ack 对)")
	require.Equal(t, "system", msgs[0].Get("role").String())
	require.Equal(t, "Project instructions", msgs[0].Get("content.0.text").String(),
		"官方形态:系统文本原样进 system 消息,无前缀")
	require.True(t, msgs[0].Get("output_config.effort").Exists(),
		"官方 system 消息带消息级 output_config")
	require.Equal(t, "user", msgs[1].Get("role").String())

	// 客户端 system 块上的 cache_control 保留到注入消息的文本块
	body2 := []byte(`{"model":"claude-opus-5-5","system":[{"type":"text","text":"Stable instructions","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[]}`)
	out2 := rewriteSystemForNonClaudeCodeWithPromptBlocks(body2, normalizeSystemParam([]any{map[string]any{
		"type": "text", "text": "Stable instructions",
		"cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"},
	}}), "", "")
	require.Equal(t, "Stable instructions", gjson.GetBytes(out2, "messages.0.content.0.text").String())
	require.Equal(t, "1h", gjson.GetBytes(out2, "messages.0.content.0.cache_control.ttl").String(),
		"客户端缓存断点保留到 system 消息文本块")
}

// ★ 顶层 diagnostics：官方第一方恒带 {previous_message_id:null}（新会话形态）。
func TestNormalizeClaudeOAuthRequestBody_DefaultDiagnostics2132(t *testing.T) {
	out, _ := normalizeClaudeOAuthRequestBody(
		[]byte(`{"model":"claude-opus-5-5","messages":[]}`),
		"claude-opus-5-5", claudeOAuthNormalizeOptions{})
	require.Equal(t, "null", gjson.GetBytes(out, "diagnostics.previous_message_id").Raw,
		"官方 2.1.332 恒带 diagnostics.previous_message_id；缺失时必须补 null")

	// 客户端显式传了 → 原样保留
	out, _ = normalizeClaudeOAuthRequestBody(
		[]byte(`{"model":"claude-opus-5-5","diagnostics":{"previous_message_id":"msg_abc"},"messages":[]}`),
		"claude-opus-5-5", claudeOAuthNormalizeOptions{})
	require.Equal(t, "msg_abc", gjson.GetBytes(out, "diagnostics.previous_message_id").String())
}
