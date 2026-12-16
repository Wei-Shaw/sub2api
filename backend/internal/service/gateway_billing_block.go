package service

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/tidwall/gjson"
)

// fingerprintSalt 是计算 cc_version 后缀指纹的盐值。
//
// 来源：与 Parrot src/transform/cc_mimicry.py 的 FINGERPRINT_SALT 完全一致；
// 这是真实 Claude Code CLI 抓包推导出的常量，改动会导致 fp 与 CLI 不一致，
// 进一步触发 Anthropic 的第三方检测。
const fingerprintSalt = "59cf53e54c78"

// computeClaudeCodeFingerprint 复刻真实 Claude Code CLI 的 cc_version 指纹算法：
//
//  1. 取 messages 中第一条 role=user 的用户输入文本（跳过 CLI 注入的
//     <system-reminder>/<local-command-*> 内部块，见 extractFirstUserText）
//  2. 按 JavaScript UTF-16 码元取零基下标 4、7、20（不足以 '0' 补齐）
//  3. 拼接采样码元后按 JavaScript UTF-8 语义编码，再对 SALT + chars + cc_version
//     计算 SHA256，取 hex 前 3 字符
//
// 算法来自 Parrot src/transform/cc_mimicry.py:compute_fingerprint，与官方 CLI 字节对齐。
// 任何偏差都会导致 cc_version=X.Y.Z.{fp} 在上游侧与真实 CLI 不一致。
func computeClaudeCodeFingerprint(body []byte, version string) string {
	firstText := extractFirstUserText(body)
	indices := [...]int{4, 7, 20}
	// Only the prefix through index 20 is needed, even for very long prompts.
	textUnits := make([]uint16, 0, 22)
	for _, r := range firstText {
		textUnits = utf16.AppendRune(textUnits, r)
		if len(textUnits) > indices[len(indices)-1] {
			break
		}
	}
	chars := make([]uint16, 0, len(indices))
	for _, i := range indices {
		if i < len(textUnits) {
			chars = append(chars, textUnits[i])
		} else {
			chars = append(chars, '0')
		}
	}
	// Decode after joining: sampled halves can form a new surrogate pair.
	// Unpaired halves become U+FFFD, matching JS UTF-8 encoding for the hash.
	sample := string(utf16.Decode(chars))
	sum := sha256.Sum256([]byte(fingerprintSalt + sample + version))
	return hex.EncodeToString(sum[:])[:3]
}

// claudeCLIInternalTextPrefixes 是 Claude Code CLI 在发送前注入到首条 user
// 消息里的内部上下文块前缀。
//
// 2.1.341/2.1.346 抓包实证：真实 CLI 的首条 user 消息几乎都以
// <system-reminder> 文本块开头（"Attribution for git commits..."），用户输入
// 在第二个/更后的 text 块。CLI 计算 cc_version 指纹时取的是"用户输入文本"
// （首个非内部 text 块），而不是 content[0]：
//   - "say ok" → 5fd（跨 6 个不同 session/device 稳定复现）
//   - "/login" 命令块 → ead
//   - "Reply with pong. Do not use tools." → 7a4
//   - "run the Bash tool with the command `echo capture-test`" → e2b
//
// 按 content[0] 哈希会得到错误后缀（例如 "say ok" 的 <system-reminder> 首块
// 算出 946），会被上游按"指纹与提示词不自洽"判定非正版客户端。
var claudeCLIInternalTextPrefixes = []string{
	"<system-reminder>",
	"<local-command-caveat>",
	"<local-command-stdout>",
	"<local-command-stderr>",
}

func isClaudeCLIInternalText(text string) bool {
	for _, prefix := range claudeCLIInternalTextPrefixes {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// extractFirstUserText 提取 messages 中第一条 user 消息的"用户输入文本"。
//
// 兼容 string 和 []block 两种 content 格式。数组形态下跳过 CLI 注入的内部
// 上下文块（见 claudeCLIInternalTextPrefixes），取首个非内部 text 块；若整条
// 消息只有内部块，回退到首个 text 块（保持旧行为，避免空输入导致指纹漂移）。
// 同一规则同时用于 cc_version 指纹与 metadata/session 种子派生，保证两处同源。
func extractFirstUserText(body []byte) string {
	messages := gjson.GetBytes(body, "messages")
	if !messages.IsArray() {
		return ""
	}
	first := ""
	firstUserInput := ""
	messages.ForEach(func(_, msg gjson.Result) bool {
		if msg.Get("role").String() != "user" {
			return true
		}
		content := msg.Get("content")
		if content.Type == gjson.String {
			first = content.String()
			firstUserInput = first
			return false
		}
		if content.IsArray() {
			content.ForEach(func(_, block gjson.Result) bool {
				if block.Get("type").String() != "text" {
					return true
				}
				text := block.Get("text").String()
				if first == "" {
					first = text
				}
				if firstUserInput == "" && !isClaudeCLIInternalText(text) {
					firstUserInput = text
				}
				return firstUserInput == ""
			})
			return false
		}
		return false
	})
	if firstUserInput != "" {
		return firstUserInput
	}
	return first
}

// buildBillingAttributionText 构造 system 数组的 billing attribution 文本。
//
// 形态对齐官方 Claude Code CLI 2.1.332（二进制模板逐字反编译，2026-11-26 基线）：
//
//	x-anthropic-billing-header: cc_version=2.1.332.{fp}; cc_entrypoint=cli; cch=00000;
//
// cch 字段在旧版 CLI（issue #3358 时代）被移除过，2.1.332 又以常量 cch=00000 回归
// （firstParty/vertex 门控；OAuth 伪装属第一方 → 必带）。缺失会被判第三方。
// 模板中其余可选字段（cc_prompt_id / cc_turn_origin / cc_prompt_index /
// cc_turn_index / cc_workload / cc_prev_* / cc_gateway / cc_project_* /
// cc_dispatch_entrypoint）均为会话态条件字段，网关无对应会话轨迹，按模板语义
// （值为 undefined → 段落省略）保持省略，避免发送与轨迹自相矛盾的值。
//
// 此 block 不带 cache_control（与真实 CLI 一致；cache breakpoint 由后续的
// Claude Code prompt block 承担）。
func buildBillingAttributionText(body []byte, cliVersion string) (string, error) {
	if cliVersion == "" {
		return "", fmt.Errorf("cliVersion required")
	}
	fp := computeClaudeCodeFingerprint(body, cliVersion)
	return fmt.Sprintf(
		"x-anthropic-billing-header: cc_version=%s.%s; cc_entrypoint=cli; cch=00000;",
		cliVersion, fp,
	), nil
}
