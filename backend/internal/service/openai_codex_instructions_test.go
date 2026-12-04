package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func requireCodexDeveloperInstructions(t *testing.T, body []byte, index int, want string) {
	t.Helper()
	require.False(t, gjson.GetBytes(body, "instructions").Exists())
	items := gjson.GetBytes(body, "input").Array()
	require.Greater(t, len(items), index)
	item := items[index]
	require.Equal(t, "message", item.Get("type").String())
	require.Equal(t, "developer", item.Get("role").String())
	require.True(t, item.Get("content").IsArray())
	require.Len(t, item.Get("content").Array(), 1)
	require.Equal(t, "input_text", item.Get("content.0.type").String())
	require.Equal(t, want, item.Get("content.0.text").String())
}

func TestCodexInputHasOfficialBasePrompt(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		want bool
	}{
		{name: "string content", body: `{"input":[{"role":"developer","content":"You are Codex, a coding agent."}]}`, want: true},
		{name: "array content with leading whitespace", body: `{"input":[{"role":"developer","content":[{"type":"input_text","text":" \n\tYou are Codex, a coding agent."}]}]}`, want: true},
		{name: "after leading additional_tools", body: `{"input":[{"type":"additional_tools","id":"at_1","tools":[]},{"role":"developer","content":"You are Codex, a coding agent."}]}`, want: true},
		{name: "developer after user message is ignored", body: `{"input":[{"role":"user","content":"Hi"},{"role":"developer","content":"You are Codex, a coding agent."}]}`},
		{name: "prefix after other text", body: `{"input":[{"role":"developer","content":"Quoted example: You are Codex"}]}`},
		{name: "prefix only in second part", body: `{"input":[{"role":"developer","content":[{"type":"input_text","text":"Other guidance"},{"type":"input_text","text":"You are Codex"}]}]}`},
		{name: "user role", body: `{"input":[{"role":"user","content":"You are Codex"}]}`},
		{name: "system role", body: `{"input":[{"role":"system","content":"You are Codex"}]}`},
		{name: "after another developer message", body: `{"input":[{"role":"developer","content":"Project rules."},{"role":"developer","content":"You are Codex."}]}`, want: true},
		{name: "gpt-5.1 official base prompt", body: `{"input":[{"role":"developer","content":"You are GPT-5.1 running in the Codex CLI, a terminal-based coding assistant."}]}`, want: true},
		{name: "gpt-5.2 official base prompt", body: `{"input":[{"role":"developer","content":[{"type":"input_text","text":"You are GPT-5.2 running in the Codex CLI, a terminal-based coding assistant."}]}]}`, want: true},
		{name: "missing input", body: `{}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, codexInputHasOfficialBasePrompt([]byte(tt.body)))
		})
	}
}

func TestIsCodexOfficialBasePrompt_CoversAllOfficialTemplates(t *testing.T) {
	models := []string{
		"gpt-5.1",
		"gpt-5.2",
		"gpt-5.5",
		"gpt-5.6",
		"gpt-5.1-codex",
		"codex-auto-review",
		"gpt-6-sol",
		"gpt-6-luna",
		"gpt-6-astra",
		"gpt-6.1-sol",
		"gpt-6.1-terra",
		"gpt-6.2-sol",
		"gpt-6.2-astra",
	}
	for _, model := range models {
		t.Run(model, func(t *testing.T) {
			prompt := defaultCodexSynthInstructions(model)
			require.NotEmpty(t, prompt)
			require.True(t, isCodexOfficialBasePrompt(prompt))
		})
	}
}

func TestMoveCodexInstructionsToInput_StringInput(t *testing.T) {
	reqBody := map[string]any{
		"instructions": "You are Codex, base prompt.",
		"input":        "hello",
	}
	require.True(t, moveCodexInstructionsToInput(reqBody, "You are Codex, synthesized prompt."))
	require.NotContains(t, reqBody, "instructions")
	input, ok := reqBody["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 2)
	first, _ := input[0].(map[string]any)
	second, _ := input[1].(map[string]any)
	require.Equal(t, "developer", first["role"])
	require.Equal(t, "You are Codex, base prompt.", extractTextFromContent(first["content"]))
	require.NotContains(t, first, "id")
	require.Equal(t, "user", second["role"])
	require.Equal(t, "hello", second["content"])
}

func TestMoveCodexInstructionsToInput_Prefix(t *testing.T) {
	const (
		basePrompt       = "You are Codex, synthesized prompt."
		base             = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"` + basePrompt + `"}]}`
		custom           = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"  Follow project rules.  "}]}`
		replacement      = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"�A"}]}`
		clientBase       = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"You are Codex, client prompt."}]}`
		tools            = `{"type":"additional_tools","tools":[{"type":"function","name":"lookup"}]}`
		user             = `{"type":"message","role":"user","content":"hi"}`
		continuation     = `{"previous_response_id":"resp_1","input":[` + user + `]}`
		withInstructions = `{"previous_response_id":"resp_1","instructions":"  Follow project rules.  ","input":[` + user + `]}`
	)
	for _, tc := range []struct {
		name         string
		body         string
		base         string
		want         string
		wantModified bool
	}{
		{"no instructions", `{"input":[` + user + `]}`, basePrompt, `{"input":[` + base + `,` + user + `]}`, true},
		{"custom instructions", `{"instructions":"  Follow project rules.  ","input":[` + user + `]}`, basePrompt, `{"input":[` + base + `,` + custom + `,` + user + `]}`, true},
		{"lone surrogate before literal A", `{"instructions":"\uD800A","input":[` + user + `]}`, basePrompt, `{"input":[` + base + `,` + replacement + `,` + user + `]}`, true},
		{"lone surrogate before escaped A", `{"instructions":"\uD800\u0041","input":[` + user + `]}`, basePrompt, `{"input":[` + base + `,` + replacement + `,` + user + `]}`, true},
		{"Lite tools precede both instructions", `{"instructions":"  Follow project rules.  ","input":[` + tools + `,` + user + `]}`, basePrompt, `{"input":[` + tools + `,` + base + `,` + custom + `,` + user + `]}`, true},
		{"client base in top-level instructions", `{"instructions":"You are Codex, client prompt.","input":[` + user + `]}`, basePrompt, `{"input":[` + clientBase + `,` + user + `]}`, true},
		{"client base in input", `{"instructions":"  Follow project rules.  ","input":[` + tools + `,` + clientBase + `,` + user + `]}`, basePrompt, `{"input":[` + tools + `,` + custom + `,` + clientBase + `,` + user + `]}`, true},
		{"continuation keeps custom instructions", withInstructions, basePrompt, withInstructions, false},
		{"continuation removes blank instructions", `{"previous_response_id":"resp_1","instructions":" \t\n ","input":[` + user + `]}`, basePrompt, continuation, true},
		{"continuation removes non-string instructions", `{"previous_response_id":"resp_1","instructions":{"text":"ignore"},"input":[` + user + `]}`, basePrompt, continuation, true},
		{"continuation without instructions is unchanged", continuation, basePrompt, continuation, false},
		{"empty instructions", `{"instructions":"","input":[` + user + `]}`, basePrompt, `{"input":[` + base + `,` + user + `]}`, true},
		{"blank instructions", `{"instructions":" \t\n ","input":[` + user + `]}`, basePrompt, `{"input":[` + base + `,` + user + `]}`, true},
		{"non-string instructions", `{"instructions":{"text":"ignore"},"input":[` + user + `]}`, basePrompt, `{"input":[` + base + `,` + user + `]}`, true},
		{"string input", `{"input":"hi"}`, basePrompt, `{"input":[` + base + `,` + user + `]}`, true},
		{"null input", `{"input":null}`, basePrompt, `{"input":[` + base + `]}`, true},
		{"missing input", `{}`, basePrompt, `{"input":[` + base + `]}`, true},
		{"unsupported input keeps custom instructions", `{"instructions":"Follow project rules.","input":42}`, basePrompt, `{"instructions":"Follow project rules.","input":42}`, false},
		{"unsupported input removes blank instructions", `{"instructions":" ","input":42}`, basePrompt, `{"input":42}`, true},
		{"empty base keeps only custom instructions in prefix", `{"instructions":"  Follow project rules.  ","input":[` + user + `]}`, "", `{"input":[` + custom + `,` + user + `]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reqBody map[string]any
			require.NoError(t, json.Unmarshal([]byte(tc.body), &reqBody))
			require.Equal(t, tc.wantModified, moveCodexInstructionsToInput(reqBody, tc.base))
			mapBody, err := json.Marshal(reqBody)
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(mapBody))
		})
	}
}

func TestCodexOutboundBasePrompt_NativeCNResponses(t *testing.T) {
	account := &Account{
		Platform:    PlatformKimi,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_protocol": APIProtocolResponses},
	}
	require.True(t, account.UsesNativeCNResponses())
	reqBody := map[string]any{"input": "hello"}
	base := codexOutboundBasePrompt(account, "kimi-k2.6")
	require.Empty(t, base)
	require.False(t, moveCodexInstructionsToInput(reqBody, base))
	require.Equal(t, "hello", reqBody["input"])
}

func TestAppendCodexDeveloperMessageToInput_PreservesLeadingPrefix(t *testing.T) {
	reqBody := map[string]any{
		"input": []any{
			map[string]any{"type": "additional_tools", "id": "at_1", "tools": []any{}},
			map[string]any{"type": "message", "role": "developer", "content": []any{map[string]any{"type": "input_text", "text": "You are Codex, base prompt."}}},
			map[string]any{"type": "message", "role": "user", "content": "hi"},
		},
	}
	require.True(t, appendCodexDeveloperMessageToInput(reqBody, codexSparkImageUnsupportedText, codexSparkImageUnsupportedMarker))
	require.False(t, appendCodexDeveloperMessageToInput(reqBody, codexSparkImageUnsupportedText, codexSparkImageUnsupportedMarker))

	input, ok := reqBody["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 4)
	item0, ok := input[0].(map[string]any)
	require.True(t, ok)
	item1, ok := input[1].(map[string]any)
	require.True(t, ok)
	item2, ok := input[2].(map[string]any)
	require.True(t, ok)
	item3, ok := input[3].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "additional_tools", item0["type"])
	require.Equal(t, "You are Codex, base prompt.", extractTextFromContent(item1["content"]))
	require.Contains(t, extractTextFromContent(item2["content"]), codexSparkImageUnsupportedMarker)
	require.Equal(t, "user", item3["role"])
}
