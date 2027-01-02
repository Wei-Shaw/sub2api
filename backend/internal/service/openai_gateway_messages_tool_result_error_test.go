//go:build unit

package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const toolResultErrorChatSSE = "data: {\"id\":\"chatcmpl_1\",\"model\":\"gpt-6-astra\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: [DONE]\n\n"

func TestForwardAsAnthropic_ToolResultErrorReachesUpstream(t *testing.T) {
	upstreams := []struct {
		name, sse, output string
		account           func() *Account
	}{
		{"responses api key", toolSearchNoopSSE, `input.#(type=="function_call_output")#.output`, rawChatCompletionsTestAccount},
		{"responses codex oauth", toolSearchNoopSSE, `input.#(type=="function_call_output")#.output`, codexOAuthToolSearchAccount},
		{"chat completions", toolResultErrorChatSSE, `messages.#(role=="tool")#.content`, forceChatMessagesFallbackAccount},
	}
	contents := []struct{ name, content, want string }{
		{"string", `,"content":"exit 1"`, "exit 1"},
		{"text blocks", `,"content":[{"type":"text","text":"first"},{"type":"text","text":"second"}]`, "first\n\nsecond"},
		{"text and image", `,"content":[{"type":"text","text":"shot"},{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]`, "shot"},
		{"image", `,"content":[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]`, "(empty)"},
		{"empty string", `,"content":""`, "(empty)"},
		{"empty array", `,"content":[]`, "(empty)"},
		{"null", `,"content":null`, "(empty)"},
		{"missing", "", "(empty)"},
	}
	for _, up := range upstreams {
		for _, tc := range contents {
			t.Run(up.name+"/"+tc.name, func(t *testing.T) {
				forward := func(flag string) string {
					body := `{"model":"gpt-6-astra","max_tokens":64,"stream":true,
 "metadata":{"user_id":"user_0000000000000000000000000000000000000000000000000000000000000000_account__session_00000000-0000-4000-8000-000000000000"},
 "tools":[{"name":"Bash","description":"run","input_schema":{"type":"object"}}],
 "messages":[
  {"role":"user","content":"build it"},
  {"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{}},{"type":"tool_use","id":"toolu_2","name":"Bash","input":{}}]},
  {"role":"user","content":[
   {"type":"tool_result","tool_use_id":"toolu_1"` + flag + tc.content + `},
   {"type":"tool_result","tool_use_id":"toolu_2","content":"done"},
   {"type":"text","text":"go on"}]}]}`
					upstream, _ := forwardMessagesToolSearch(t, up.account(), body, up.sse, "gpt-6-astra")
					return string(upstream.lastBody)
				}
				outputs := func(body string) []string {
					var out []string
					for _, output := range gjson.Get(body, up.output).Array() {
						out = append(out, output.String())
					}
					return out
				}

				plain := forward("")
				require.Equal(t, []string{tc.want, "done"}, outputs(plain))
				require.Equal(t, plain, forward(`,"is_error":false`))
				require.Equal(t, plain, forward(`,"is_error":null`))

				failed := forward(`,"is_error":true`)
				require.Equal(t, []string{"is_error=true\n" + tc.want, "done"}, outputs(failed))
				require.Equal(t, plain, strings.Replace(failed, `is_error=true\n`, "", 1), "nothing else changes")
			})
		}
	}
}

// A tool_search_output has no text, so the text of a ToolSearch result rides in
// the next user message.
func TestForwardAsAnthropic_CodexOAuthToolSearchErrorReachesUpstream(t *testing.T) {
	reference := `"content":[{"type":"tool_reference","tool_name":"WebFetch"}]`
	forced := strings.Replace(messagesToolSearchBody, `"stream":true,`, `"stream":true,"tool_choice":{"type":"tool","name":"ToolSearch"},`, 1)
	reusedID := strings.TrimSuffix(messagesToolSearchBody, "]}") + `,
  {"role":"assistant","content":[{"type":"tool_use","id":"toolu_search","name":"ToolSearch","input":{"query":"again","max_results":5}}]},
  {"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_search","content":"is_error=true\nfound in a log"}]}]}`
	for _, tc := range []struct {
		name, body, result string
		want               []string
		wantOutput         string
	}{
		{"failed", messagesToolSearchBody, `"is_error":true,"content":"bad query"`, []string{"fetch the page", "is_error=true\nbad query"}, ""},
		{"failed without text", messagesToolSearchBody, `"is_error":true,"content":""`, []string{"fetch the page", "is_error=true\n(empty)"}, ""},
		{"successful", messagesToolSearchBody, `"is_error":false,"content":"no match"`, []string{"fetch the page", "no match"}, ""},
		{"successful text that looks marked", messagesToolSearchBody, `"content":"is_error=true\nbad query"`, []string{"fetch the page", "is_error=true\nbad query"}, ""},
		{"id reused by a later successful search", reusedID, `"is_error":true,"content":"bad query"`, []string{"fetch the page", "is_error=true\nbad query", "is_error=true\nfound in a log"}, ""},
		{"kept as a function call", forced, `"is_error":true,"content":"bad query"`, []string{"fetch the page"}, "is_error=true\nbad query"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(tc.body, reference, tc.result, 1)
			upstream, _ := forwardMessagesToolSearch(t, codexOAuthToolSearchAccount(), body, toolSearchNoopSSE, "gpt-6-astra")

			var texts []string
			for _, text := range gjson.GetBytes(upstream.lastBody, `input.#(role=="user")#.content|@flatten|#.text`).Array() {
				texts = append(texts, text.String())
			}
			require.Equal(t, tc.want, texts)
			require.Equal(t, tc.wantOutput, gjson.GetBytes(upstream.lastBody, `input.#(type=="function_call_output").output`).String())
			require.Equal(t, tc.wantOutput == "", gjson.GetBytes(upstream.lastBody, `input.#(type=="tool_search_output")`).Exists())
		})
	}
}
