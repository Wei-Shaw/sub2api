//go:build unit

package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// geminiHistoryReplayMessages copies the block shapes of a captured Claude Code
// session: signature echoes, parallel same-name calls whose results come back
// in completion order, a PDF read, an error result and a tool_reference result.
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
		{"type":"thinking","thinking":"four","signature":"skip_thought_signature_validator"},
		{"type":"text","text":"Searching."},
		{"type":"thinking","thinking":"","signature":"SIG_TEXT"},
		{"type":"tool_use","id":"toolu_p4","name":"ToolSearch","input":{"query":"select:ask"},"signature":"TOOLSIG_4"},
		{"type":"text","text":"Loaded."},
		{"type":"thinking","thinking":"","signature":"SIG_TAIL"}]},
	{"role":"user","content":[
		{"type":"tool_result","tool_use_id":"toolu_p4","content":[{"type":"tool_reference","tool_name":"ask"}]},
		{"type":"text","text":"Tool loaded."}]}
]`

func convertGeminiHistoryReplay(t *testing.T, model string) []gjson.Result {
	t.Helper()
	body := `{"model":"` + model + `","max_tokens":1024,"messages":` + geminiHistoryReplayMessages + `}`
	out, err := convertClaudeMessagesToGeminiGenerateContent([]byte(body), model)
	require.NoError(t, err)
	return gjson.GetBytes(out, "contents").Array()
}

func TestConvertClaudeMessagesToGeminiContents_ReplaysCapturedHistory(t *testing.T) {
	contents := convertGeminiHistoryReplay(t, "gemini-4-neon")

	tests := []struct {
		name  string
		check func(t *testing.T)
	}{
		{
			name: "results follow the call order of the previous model turn, unknown ids last, other parts stay",
			check: func(t *testing.T) {
				parts := contents[6].Get("parts").Array()
				require.Len(t, parts, 4)
				require.Equal(t, "", parts[0].Get("functionResponse.response.error").String(), "p3a result comes first")
				require.Equal(t, "image/png", parts[0].Get("functionResponse.parts.0.inlineData.mimeType").String())
				require.Equal(t, "Between the results.", parts[1].Get("text").String())
				require.Equal(t, "File does not exist.", parts[2].Get("functionResponse.response.error").String())
				require.Equal(t, "orphan", parts[3].Get("functionResponse.response.content").String())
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
			name: "a PDF result keeps its text and travels as a sibling inlineData part (not inside functionResponse.parts)",
			check: func(t *testing.T) {
				pdfTurn := contents[4].Get("parts").Array()
				require.Len(t, pdfTurn, 3)
				pdf := pdfTurn[1].Get("functionResponse")
				require.Equal(t, "PDF file read: /work/probe.pdf (589 bytes)", pdf.Get("response.content").String())
				require.False(t, pdf.Get("parts").Exists(), "application/pdf must not be placed inside functionResponse.parts on /v1beta")
				require.Equal(t, "application/pdf", pdfTurn[2].Get("inlineData.mimeType").String())
				require.Equal(t, "JVBERi0xLjQK", pdfTurn[2].Get("inlineData.data").String())
			},
		},
		{
			name: "a real thinking signature rides on the next part and the parallel sibling keeps the dummy",
			check: func(t *testing.T) {
				parts := contents[3].Get("parts").Array()
				require.Equal(t, "SIG_2", parts[0].Get("thoughtSignature").String())
				require.Equal(t, "Reading two files.", parts[0].Get("text").String())
				require.Equal(t, geminiDummyThoughtSignature, parts[1].Get("thoughtSignature").String())
				require.Equal(t, geminiDummyThoughtSignature, parts[2].Get("thoughtSignature").String())
			},
		},
		{
			name: "tool_use.signature wins over the thinking signature",
			check: func(t *testing.T) {
				require.Equal(t, "TOOLSIG_1", contents[1].Get("parts.0.thoughtSignature").String())
				require.Len(t, contents[1].Get("parts").Array(), 1)
			},
		},
		{
			name: "dummy and redacted signatures are not attached, text signatures go back to their text",
			check: func(t *testing.T) {
				require.Equal(t, geminiDummyThoughtSignature, contents[5].Get("parts.0.thoughtSignature").String())
				parts := contents[7].Get("parts").Array()
				require.Len(t, parts, 3)
				require.Equal(t, "Searching.", parts[0].Get("text").String())
				require.Equal(t, "SIG_TEXT", parts[0].Get("thoughtSignature").String(), "the dummy is not a real signature; the signature block after a text belongs to it")
				require.Equal(t, "TOOLSIG_4", parts[1].Get("thoughtSignature").String())
				require.Equal(t, "Loaded.", parts[2].Get("text").String())
				require.Equal(t, "SIG_TAIL", parts[2].Get("thoughtSignature").String())
			},
		},
		{
			name: "ids stay stripped for Vertex v1",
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

func TestConvertClaudeMessagesToGeminiContents_ThinkingSignatureGoesOnlyToTheNextPart(t *testing.T) {
	tests := []struct {
		name    string
		blocks  string
		wantSig []string
	}{
		{
			name:    "unsigned first call takes it, the sibling keeps the dummy",
			blocks:  `{"type":"thinking","thinking":"plan","signature":"SIG_T"},{"type":"tool_use","id":"a","name":"Read","input":{}},{"type":"tool_use","id":"b","name":"Read","input":{}}`,
			wantSig: []string{"SIG_T", geminiDummyThoughtSignature},
		},
		{
			name:    "a signed first call drops it, the sibling keeps the dummy",
			blocks:  `{"type":"thinking","thinking":"plan","signature":"SIG_T"},{"type":"tool_use","id":"a","name":"Read","input":{},"signature":"SIG_A"},{"type":"tool_use","id":"b","name":"Read","input":{}}`,
			wantSig: []string{"SIG_A", geminiDummyThoughtSignature},
		},
		{
			name:    "a text's own signature block replaces the carried one",
			blocks:  `{"type":"thinking","thinking":"plan","signature":"SIG_T"},{"type":"text","text":"Answer"},{"type":"thinking","thinking":"","signature":"SIG_TEXT"}`,
			wantSig: []string{"SIG_TEXT"},
		},
		{
			name:    "a text that already has its own signature keeps it",
			blocks:  `{"type":"text","text":"One"},{"type":"thinking","thinking":"","signature":"SIG_ONE"},{"type":"thinking","thinking":"","signature":"SIG_LATE"},{"type":"text","text":"Two"}`,
			wantSig: []string{"SIG_ONE", "SIG_LATE"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"messages":[{"role":"user","content":"go"},{"role":"assistant","content":[` + tt.blocks + `]}]}`
			out, err := convertClaudeMessagesToGeminiGenerateContent([]byte(body), "gemini-4-neon")
			require.NoError(t, err)
			var got []string
			for _, part := range gjson.GetBytes(out, "contents.1.parts").Array() {
				got = append(got, part.Get("thoughtSignature").String())
			}
			require.Equal(t, tt.wantSig, got)
		})
	}
}

func TestConvertClaudeMessagesToGeminiContents_OlderModelsGetToolMediaAsTrailingParts(t *testing.T) {
	contents := convertGeminiHistoryReplay(t, "gemini-2.5-flash")
	pdfTurn := contents[4].Get("parts").Array()
	require.Len(t, pdfTurn, 3)
	require.False(t, pdfTurn[1].Get("functionResponse.parts").Exists())
	require.Equal(t, "PDF file read: /work/probe.pdf (589 bytes)", pdfTurn[1].Get("functionResponse.response.content").String())
	require.Equal(t, "application/pdf", pdfTurn[2].Get("inlineData.mimeType").String())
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
			out, err := convertClaudeMessagesToGeminiGenerateContent([]byte(body), "gemini-4-neon")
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
