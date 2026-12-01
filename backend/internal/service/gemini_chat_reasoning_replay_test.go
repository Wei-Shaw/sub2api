package service

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// 走和 ForwardAsChatCompletions 相同的转换链，看最终发给 Gemini 的 contents。
func geminiContentsFromChatBody(t *testing.T, body string) string {
	t.Helper()
	req := geminiRequestForEstimateFromChat([]byte(body))
	require.NotNil(t, req)
	return gjson.GetBytes(req, "contents").Raw
}

func TestGeminiChatCompat_ReasoningContentNotReplayedAsThinkingText(t *testing.T) {
	body := `{"model":"gemini-4-neon","stream":true,"messages":[
		{"role":"system","content":"sys"},
		{"role":"user","content":"hi"},
		{"role":"assistant","reasoning_content":"I should check the dir","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"ls","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"[]"},
		{"role":"assistant","reasoning":"alias reasoning","content":"目录是空的。"},
		{"role":"user","content":"go"}],
		"tools":[{"type":"function","function":{"name":"ls","parameters":{"type":"object"}}}]}`
	contents := geminiContentsFromChatBody(t, body)
	require.NotContains(t, contents, "thinking")
	require.NotContains(t, contents, "I should check the dir")
	require.NotContains(t, contents, "alias reasoning")
	require.Contains(t, contents, `"functionCall"`)
	require.Contains(t, contents, "目录是空的。")
}

func TestGeminiChatCompat_LeadingThinkingTagStrippedFromAssistantContent(t *testing.T) {
	body := `{"model":"gemini-4-neon","messages":[
		{"role":"user","content":"hi"},
		{"role":"assistant","content":"<thinking>Draft is 10272 bytes</thinking>","tool_calls":[{"id":"c1","type":"function","function":{"name":"ls","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"[]"},
		{"role":"assistant","content":"  <thinking>a</thinking>\n<thinking>b</thinking>\n正文 <thinking>保留</thinking>"},
		{"role":"user","content":[{"type":"text","text":"<thinking>用户写的不动</thinking>"}]}],
		"tools":[{"type":"function","function":{"name":"ls","parameters":{"type":"object"}}}]}`
	contents := geminiContentsFromChatBody(t, body)
	var texts []string
	for _, c := range gjson.Parse(contents).Array() {
		for _, p := range c.Get("parts").Array() {
			if p.Get("text").Exists() {
				texts = append(texts, c.Get("role").String()+":"+p.Get("text").String())
			}
		}
	}
	require.Equal(t, []string{
		"user:hi",
		"model:正文 <thinking>保留</thinking>",
		"user:<thinking>用户写的不动</thinking>",
	}, texts)
	require.Contains(t, contents, `"functionCall"`)
}

func TestStripGeminiAssistantThinkingContent(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"no tag keeps bytes", `"hello"`, `"hello"`},
		{"null", `null`, `null`},
		{"unclosed tag untouched", `"<thinking>no close"`, `"<thinking>no close"`},
		{"string stripped", `"<thinking>x</thinking>\nanswer"`, `"answer"`},
		{"parts drop thinking and strip first text",
			`[{"type":"thinking","thinking":"t"},{"type":"text","text":"<thinking>x</thinking>ok"},{"type":"text","text":"<thinking>keep</thinking>"}]`,
			`[{"type":"text","text":"ok"},{"type":"text","text":"<thinking>keep</thinking>"}]`},
		{"parts only-thinking text dropped",
			`[{"type":"text","text":"<thinking>x</thinking>"}]`, `[]`},
		{"parts with cache breakpoint kept empty",
			`[{"type":"text","text":"<thinking>x</thinking>","cache_control":{"type":"ephemeral"}}]`,
			`[{"type":"text","text":"","cache_control":{"type":"ephemeral"}}]`},
		{"parts unchanged keeps bytes", `[ {"type":"text","text":"hi"} ]`, `[ {"type":"text","text":"hi"} ]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := stripGeminiAssistantThinkingContent(json.RawMessage(tc.in))
			if tc.in == tc.want {
				require.Equal(t, tc.want, string(got)) // 没改动时原样返回，字节不变
				return
			}
			require.JSONEq(t, tc.want, string(got))
		})
	}
}

func TestStripChatReasoningReplayForGemini_OnlyAssistant(t *testing.T) {
	req := &apicompat.ChatCompletionsRequest{Messages: []apicompat.ChatMessage{
		{Role: "user", Content: json.RawMessage(`"<thinking>u</thinking>"`)},
		{Role: "assistant", ReasoningContent: "r", Reasoning: "r2", Content: json.RawMessage(`"<thinking>a</thinking>b"`)},
	}}
	stripChatReasoningReplayForGemini(req)
	require.Equal(t, `"<thinking>u</thinking>"`, string(req.Messages[0].Content))
	require.Empty(t, req.Messages[1].ReasoningContent)
	require.Empty(t, req.Messages[1].Reasoning)
	require.Equal(t, `"b"`, string(req.Messages[1].Content))
}
