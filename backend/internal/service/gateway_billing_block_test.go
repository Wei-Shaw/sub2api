package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClaudeCodeFingerprint_JavaScriptUTF16(t *testing.T) {
	const version = "2.1.283"
	// Fixed outputs from Node.js crypto, independent of the Go implementation:
	// createHash('sha256').update('59cf53e54c78' +
	//   [4, 7, 20].map(i => text[i] || '0').join('') + '2.1.283')
	//   .digest('hex').slice(0, 3)
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "empty", text: "", want: "49b"},
		{name: "short_ascii", text: "hi", want: "49b"},
		{name: "ascii", text: "abcdefghijklmnopqrstuvwxyz", want: "2e9"},
		{name: "chinese", text: "这是一个用于验证中文指纹计算的测试消息，请保持一致。", want: "c7e"},
		{name: "short_chinese", text: "你好世界呀", want: "4ed"},
		{name: "mixed", text: "abcd中fg文ijklmnopqrst界", want: "183"},
		{name: "emoji_before_indices", text: "😀abcdefghijklmnopqrstuvwxyz", want: "c16"},
		{name: "isolated_high_surrogate", text: "abcd😀fghijklmnopqrstuvwxyz", want: "d96"},
		{name: "isolated_low_surrogate", text: "abc😀efghijklmnopqrstuvwxyz", want: "d96"},
		{name: "sampled_surrogates_form_pair", text: "abcd😀😀efghijklmnopqrstuvwxyz", want: "0e9"},
		{name: "nul_is_not_missing", text: "abcd\x00fg\x00hijklmnopqrs\x00", want: "03e"},
	}
	for _, tt := range tests {
		for _, format := range []string{"string", "text_block"} {
			t.Run(tt.name+"/"+format, func(t *testing.T) {
				var content any = tt.text
				if format == "text_block" {
					content = []map[string]any{{"type": "text", "text": tt.text}}
				}
				body, err := json.Marshal(map[string]any{
					"messages": []map[string]any{{"role": "user", "content": content}},
				})
				require.NoError(t, err)
				require.Equal(t, tt.want, computeClaudeCodeFingerprint(body, version))

				billing, err := buildBillingAttributionText(body, version)
				require.NoError(t, err)
				// 2.1.332 对齐：官方模板回归 cch=00000; 常量字段（firstParty/vertex 门控）。
				require.Equal(t, "x-anthropic-billing-header: cc_version="+version+"."+tt.want+"; cc_entrypoint=cli; cch=00000;", billing)
			})
		}
	}
}

// 2.1.346 抓包实测向量（requests_p_baseline / requests_tui /
// requests_1p_live_tools）：首条 user 消息常以 <system-reminder> 内部块开头，
// CLI 取首个非内部 text 块（用户输入文本）哈希，而非 content[0]。
func TestClaudeCodeFingerprint_21346CaptureVectors(t *testing.T) {
	const version = "2.1.346"
	tests := []struct {
		name  string
		texts []string
		want  string
	}{
		{name: "say_ok", texts: []string{
			"<system-reminder>\nAttribution for git commits and pull requests you create from here on.\n</system-reminder>",
			"say ok",
		}, want: "5fd"},
		{name: "pong", texts: []string{
			"<system-reminder>\nAttribution for git commits and pull requests you create from here on.\n</system-reminder>",
			"Reply with pong. Do not use tools.",
		}, want: "7a4"},
		{name: "bash_echo", texts: []string{
			"<system-reminder>\nAttribution for git commits and pull requests you create from here on.\n</system-reminder>",
			"run the Bash tool with the command `echo capture-test`",
		}, want: "e2b"},
		{name: "slash_login", texts: []string{
			"<system-reminder>\nAs you answer the user's questions, you can use the following context.\n</system-reminder>",
			"<system-reminder>\nAttribution for git commits and pull requests you create from here on.\n</system-reminder>",
			"<local-command-caveat>The command below was run directly in Claude Code.</local-command-caveat>",
			"<command-name>/login</command-name>\n            <command-message>login</command-message>",
			"<local-command-stdout>Login successful</local-command-stdout>",
			"Run the Bash tool with the command: echo capture-test",
		}, want: "ead"},
		{name: "title_aux", texts: []string{
			"<tools-used-before-summary>unreadable-tools-used</tools-used-before-summary>",
			"Generate a title",
		}, want: "7ea"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			blocks := make([]map[string]any, 0, len(tt.texts))
			for _, text := range tt.texts {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			}
			body, err := json.Marshal(map[string]any{
				"messages": []map[string]any{{"role": "user", "content": blocks}},
			})
			require.NoError(t, err)
			require.Equal(t, tt.want, computeClaudeCodeFingerprint(body, version))
		})
	}
}

// 2.1.341 基线回归：同一算法跨版本成立（say ok + 2.1.341 = 8a5）。
func TestClaudeCodeFingerprint_21341Vector(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"<system-reminder>\nAttribution for git commits and pull requests you create from here on.\n</system-reminder>"},{"type":"text","text":"say ok"}]}]}`)
	require.Equal(t, "8a5", computeClaudeCodeFingerprint(body, "2.1.341"))
}
