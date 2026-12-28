package service

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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
//  1. 取 messages 中第一条 role=user 的纯文本（首块 text）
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

// extractFirstUserText 提取 messages 中第一条 user 消息的首段 text 内容。
// 兼容 string 和 []block 两种 content 格式。
func extractFirstUserText(body []byte) string {
	messages := gjson.GetBytes(body, "messages")
	if !messages.IsArray() {
		return ""
	}
	first := ""
	messages.ForEach(func(_, msg gjson.Result) bool {
		if msg.Get("role").String() != "user" {
			return true
		}
		content := msg.Get("content")
		if content.Type == gjson.String {
			first = content.String()
			return false
		}
		if content.IsArray() {
			content.ForEach(func(_, block gjson.Result) bool {
				if block.Get("type").String() == "text" {
					first = block.Get("text").String()
					return false
				}
				return true
			})
			return false
		}
		return false
	})
	return first
}

// buildBillingAttributionText 构造 system 数组的 billing attribution 文本。
//
// 形态对齐真实 Claude Code CLI：
//
//	x-anthropic-billing-header: cc_version=2.1.161.{fp}; cc_entrypoint=cli;
//
// 注意：新版 Claude Code CLI 已不再发送 cch=... 签名字段（见 issue #3358）。我们
// 随之去掉了 cch 段——继续注入它反而会让伪装请求偏离真实 CLI 流量。cc_version +
// cc_entrypoint=cli 仍保留：它们是客户端识别（claude_code_validator）与 Anthropic
// 第一方判定都依赖的稳定信号。
//
// 此 block 不带 cache_control（与真实 CLI 一致；cache breakpoint 由后续的
// Claude Code prompt block 承担）。
func buildBillingAttributionText(body []byte, cliVersion string) (string, error) {
	if cliVersion == "" {
		return "", fmt.Errorf("cliVersion required")
	}
	fp := computeClaudeCodeFingerprint(body, cliVersion)
	return fmt.Sprintf(
		"x-anthropic-billing-header: cc_version=%s.%s; cc_entrypoint=cli;",
		cliVersion, fp,
	), nil
}

// 后台状态分类请求没有身份 prose，归因块是请求体里唯一的 Claude Code 标记。客户端设了
// CLAUDE_CODE_ATTRIBUTION_HEADER=0 时归因块被省掉，订阅账号会以 429 拒绝。
func ensureBackgroundStateBillingBlock(body []byte, clientUserAgent string) []byte {
	system := gjson.GetBytes(body, "system")
	entries, _ := system.Value().([]any)
	if !isClaudeCodeBackgroundStatePrompt(entries) || systemHasBillingAttributionBlock(body) {
		return body
	}
	text, err := buildBillingAttributionText(body, ExtractCLIVersion(clientUserAgent))
	if err != nil {
		return body
	}
	block, err := marshalAnthropicSystemTextBlockWithCacheControl(text, nil)
	if err != nil {
		return body
	}
	items := [][]byte{block}
	for _, item := range system.Array() {
		items = append(items, []byte(item.Raw))
	}
	out, _ := setJSONRawBytes(body, "system", buildJSONArrayRaw(items))
	return out
}
