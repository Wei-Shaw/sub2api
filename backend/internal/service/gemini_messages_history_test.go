//go:build unit

package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// geminiHistoryReplayMessages 照搬一段真实 Claude Code 会话的块形状（移植自上游 069e75c47）：
// 同名并行调用的结果按完成顺序回来、读 PDF、报错的结果、未知 id 的结果、tool_reference 结果。
// 历史 thinking 块我们整块丢掉（不回传签名），这里保留它们只为确认不影响其余转换。
const geminiHistoryReplayMessages = `[
	{"role":"user","content":[{"type":"text","text":"Read the files I name, then report."}]},
	{"role":"assistant","content":[
		{"type":"thinking","thinking":"one","signature":"SIG_1"},
		{"type":"tool_use","id":"toolu_p1","name":"Read","input":{"file_path":"/work/a.txt"},"signature":"TOOLSIG_1"}]},
	{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_p1","content":"1\tA contents"}]},
	{"role":"assistant","content":[
		{"type":"thinking","thinking":"two","signature":"SIG_2"},
		{"type":"text","text":"Reading two files."},
		{"type":"tool_use","id":"toolu_p2a","name":"Read","input":{"file_path":"/work/b.txt"}},
		{"type":"tool_use","id":"toolu_p2b","name":"Read","input":{"file_path":"/work/probe.pdf"}}]},
	{"role":"user","content":[
		{"type":"tool_result","tool_use_id":"toolu_p2a","content":"1\tB contents"},
		{"type":"tool_result","tool_use_id":"toolu_p2b","content":[
			{"type":"text","text":"PDF file read: /work/probe.pdf (589 bytes)"},
			{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}]}]},
	{"role":"assistant","content":[
		{"type":"redacted_thinking","data":"REDACTED_3"},
		{"type":"tool_use","id":"toolu_p3a","name":"Read","input":{"file_path":"/work/probe.png"}},
		{"type":"tool_use","id":"toolu_p3b","name":"Read","input":{"file_path":"/work/missing.txt"}}]},
	{"role":"user","content":[
		{"type":"tool_result","tool_use_id":"toolu_p3b","is_error":true,"content":"File does not exist."},
		{"type":"text","text":"Between the results."},
		{"type":"tool_result","tool_use_id":"toolu_unknown","content":"orphan"},
		{"type":"tool_result","tool_use_id":"toolu_p3a","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]}]},
	{"role":"assistant","content":[
		{"type":"text","text":"Searching."},
		{"type":"tool_use","id":"toolu_p4","name":"ToolSearch","input":{"query":"select:ask"},"signature":"TOOLSIG_4"}]},
	{"role":"user","content":[
		{"type":"tool_result","tool_use_id":"toolu_p4","content":[{"type":"tool_reference","tool_name":"ask"}]},
		{"type":"text","text":"Tool loaded."}]}
]`

func convertGeminiHistoryReplay(t *testing.T) []gjson.Result {
	t.Helper()
	body := `{"model":"gemini-4-neon","max_tokens":1024,"messages":` + geminiHistoryReplayMessages + `}`
	out, err := convertClaudeMessagesToGeminiGenerateContent([]byte(body))
	require.NoError(t, err)
	return gjson.GetBytes(out, "contents").Array()
}

func TestConvertClaudeMessagesToGeminiContents_ReplaysCapturedHistory(t *testing.T) {
	contents := convertGeminiHistoryReplay(t)

	tests := []struct {
		name  string
		check func(t *testing.T)
	}{
		{
			name: "results follow the call order of the previous model turn, unknown ids last, other parts stay",
			check: func(t *testing.T) {
				parts := contents[6].Get("parts").Array()
				require.Len(t, parts, 5)
				require.Equal(t, "[image attached below]", parts[0].Get("functionResponse.response.content").String(), "p3a result comes first")
				require.False(t, parts[0].Get("functionResponse.response.error").Exists())
				require.Equal(t, "Between the results.", parts[1].Get("text").String())
				require.Equal(t, "File does not exist.", parts[2].Get("functionResponse.response.error").String())
				require.Equal(t, "orphan", parts[3].Get("functionResponse.response.content").String())
				require.Equal(t, "image/png", parts[4].Get("inlineData.mimeType").String(), "tool images stay trailing parts")
			},
		},
		{
			name: "is_error is sent as response.error, success as response.content",
			check: func(t *testing.T) {
				errResult := contents[6].Get("parts.2.functionResponse.response")
				require.False(t, errResult.Get("content").Exists())
				require.Equal(t, "File does not exist.", errResult.Get("error").String())
				require.Equal(t, "1\tA contents", contents[2].Get("parts.0.functionResponse.response.content").String())
			},
		},
		{
			name: "results already in call order are left alone",
			check: func(t *testing.T) {
				parts := contents[4].Get("parts").Array()
				require.Equal(t, "1\tB contents", parts[0].Get("functionResponse.response.content").String())
				require.Equal(t, "PDF file read: /work/probe.pdf (589 bytes)", parts[1].Get("functionResponse.response.content").String())
			},
		},
		{
			name: "a PDF result keeps its text and the document travels as a trailing inlineData part",
			check: func(t *testing.T) {
				parts := contents[4].Get("parts").Array()
				require.Len(t, parts, 3)
				require.False(t, parts[1].Get("functionResponse.parts").Exists())
				require.Equal(t, "application/pdf", parts[2].Get("inlineData.mimeType").String())
				require.Equal(t, "JVBERi0xLjQK", parts[2].Get("inlineData.data").String())
			},
		},
		{
			name: "history thinking blocks are still dropped",
			check: func(t *testing.T) {
				require.Len(t, contents[1].Get("parts").Array(), 1)
				require.Equal(t, "TOOLSIG_1", contents[1].Get("parts.0.thoughtSignature").String())
				require.Equal(t, "Reading two files.", contents[3].Get("parts.0.text").String())
				require.False(t, contents[3].Get("parts.0.thoughtSignature").Exists())
			},
		},
		{
			name: "ids stay stripped",
			check: func(t *testing.T) {
				for _, content := range contents {
					for _, part := range content.Get("parts").Array() {
						require.False(t, part.Get("functionCall.id").Exists())
						require.False(t, part.Get("functionResponse.id").Exists())
					}
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.check)
	}
}

func TestConvertClaudeMessagesToGeminiContents_ParallelSameNameResultsMatchCallOrder(t *testing.T) {
	body := `{"messages":[
		{"role":"user","content":"go"},
		{"role":"assistant","content":[
			{"type":"tool_use","id":"a","name":"Bash","input":{"command":"sleep 5; echo A"}},
			{"type":"tool_use","id":"b","name":"Bash","input":{"command":"echo B"}},
			{"type":"tool_use","id":"c","name":"Bash","input":{"command":"echo C"}}]},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"c","content":"C"},
			{"type":"tool_result","tool_use_id":"b","content":"B"},
			{"type":"tool_result","tool_use_id":"a","content":"A"}]}
	]}`
	out, err := convertClaudeMessagesToGeminiGenerateContent([]byte(body))
	require.NoError(t, err)
	var got []string
	for _, part := range gjson.GetBytes(out, "contents.2.parts").Array() {
		got = append(got, part.Get("functionResponse.response.content").String())
	}
	require.Equal(t, []string{"A", "B", "C"}, got)
}

func TestConvertClaudeMessagesToGeminiContents_TopLevelDocuments(t *testing.T) {
	tests := []struct {
		name     string
		document string
		want     string
	}{
		{
			name:     "base64 PDF becomes inlineData",
			document: `{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}`,
			want:     `{"inlineData":{"mimeType":"application/pdf","data":"JVBERi0xLjQK"}}`,
		},
		{
			name:     "text source becomes a text part",
			document: `{"type":"document","source":{"type":"text","media_type":"text/plain","data":"Line one."}}`,
			want:     `{"text":"Line one."}`,
		},
		{
			name:     "other sources keep the JSON text fallback",
			document: `{"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"}}`,
			want:     `{"text":"{\"source\":{\"type\":\"url\",\"url\":\"https://example.com/a.pdf\"},\"type\":\"document\"}"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"messages":[{"role":"user","content":[{"type":"text","text":"Summarize."},` + tt.document + `]}]}`
			out, err := convertClaudeMessagesToGeminiGenerateContent([]byte(body))
			require.NoError(t, err)
			parts := gjson.GetBytes(out, "contents.0.parts").Array()
			require.Len(t, parts, 2)
			var got map[string]any
			require.NoError(t, json.Unmarshal([]byte(parts[1].Raw), &got))
			gotJSON, err := json.Marshal(got)
			require.NoError(t, err)
			require.JSONEq(t, tt.want, string(gotJSON))
		})
	}
}
