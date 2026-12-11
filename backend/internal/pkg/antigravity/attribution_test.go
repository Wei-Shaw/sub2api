package antigravity

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTransformClaudeToGemini_AttributionSystemText(t *testing.T) {
	const attribution = "x-anthropic-billing-header: cc_version=2.1.271.4bf; cc_entrypoint=claude-desktop-3p;"
	tests := []struct {
		name string
		text string
		want string
	}{
		{"metadata only", attribution, ""},
		{"metadata with newline", attribution + "\n", ""},
		{"leading whitespace", " \t\n" + attribution, ""},
		{"following instructions", attribution + "\nKeep these instructions.", "Keep these instructions."},
		{"CRLF", attribution + "\r\n  Keep indentation.\n", "  Keep indentation.\n"},
		{"CR", attribution + "\rKeep these instructions.", "Keep these instructions."},
		{"blank lines preserved", attribution + "\n\nKeep these instructions.", "\nKeep these instructions."},
		{"ordinary text", "  Keep these instructions.\n", "  Keep these instructions.\n"},
		{"no colon", "x-anthropic-billing-header keep", "x-anthropic-billing-header keep"},
		{"different field", "x-anthropic-billing-header-extra: keep", "x-anthropic-billing-header-extra: keep"},
		{"quoted within instructions", "Explain this metadata: " + attribution, "Explain this metadata: " + attribution},
		{"later line", "Example:\n" + attribution, "Example:\n" + attribution},
		{"Codex GPT 5", "You are Codex, based on GPT-5. Keep GPT-5 model ids.", "You are an AI agent. Keep GPT-5 model ids."},
		{"Codex GPT 5.6", "You are Codex, a coding agent based on GPT-5.6.\nKeep indentation.", "You are an AI agent.\nKeep indentation."},
		{"Codex GPT 6", "You are Codex, based on GPT-6.", "You are an AI agent."},
		{"Codex GPT 6 agent", "You are Codex, an agent based on GPT-6. Rest.", "You are an AI agent. Rest."},
		{"Codex versionless", "You are Codex, a coding agent.", "You are an AI agent."},
		{"Codex versionless instructions", "You are Codex, a coding agent. Keep all instructions.\n  Preserve indentation.\n", "You are an AI agent. Keep all instructions.\n  Preserve indentation.\n"},
		{"Codex versionless whitespace", " \t\r\nYou are Codex, a coding agent.\r\n\tKeep indentation.", "You are an AI agent.\r\n\tKeep indentation."},
		{"Codex versionless case", "you are codex, a coding agent. Rest.", "You are an AI agent. Rest."},
		{"attribution before versionless", attribution + "\r\nYou are Codex, a coding agent. Rest.", "You are an AI agent. Rest."},
		{"quoted versionless", `"You are Codex, a coding agent."`, `"You are Codex, a coding agent."`},
		{"later versionless", "Example:\nYou are Codex, a coding agent.", "Example:\nYou are Codex, a coding agent."},
		{"versionless mention", "Explain You are Codex, a coding agent.", "Explain You are Codex, a coding agent."},
		{"versionless missing period", "You are Codex, a coding agent", "You are Codex, a coding agent"},
		{"versionless longer sentence", "You are Codex, a coding agent helping with tests.", "You are Codex, a coding agent helping with tests."},
		{"versionless longer word", "You are Codex, a coding agentic assistant.", "You are Codex, a coding agentic assistant."},
		{"versionless period boundary", "You are Codex, a coding agent.example", "You are Codex, a coding agent.example"},
		{"CLI comma", "You are GPT-5.6 running in the Codex CLI, a terminal-based coding assistant.", "You are an AI agent, a terminal-based coding assistant."},
		{"Codex model suffix", "You are Codex, based on GPT-5.6-Codex. Rest.", "You are an AI agent. Rest."},
		{"CLI GPT 5.6", "You are GPT-5.6 running in the Codex CLI. Rest.", "You are an AI agent. Rest."},
		{"CLI GPT 6", " \nYou are GPT-6 running in the Codex CLI\nRest.", "You are an AI agent.\nRest."},
		{"Claude CLI", "You are Claude Code, Anthropic's official CLI for Claude. Rest.", "You are an AI agent. Rest."},
		{"Claude SDK", "You are a Claude agent, built on Anthropic's Claude Agent SDK. Rest.", "You are an AI agent. Rest."},
		{"attribution before GPT", attribution + "\r\nYou are Codex, based on GPT-6. Rest.", "You are an AI agent. Rest."},
		{"quoted GPT", `"You are Codex, based on GPT-6."`, `"You are Codex, based on GPT-6."`},
		{"later GPT", "Example:\nYou are GPT-6 running in the Codex CLI.", "Example:\nYou are GPT-6 running in the Codex CLI."},
		{"vendor mentions", "Use OpenAI GPT-5.6 and Anthropic Claude; preserve gpt-6.", "Use OpenAI GPT-5.6 and Anthropic Claude; preserve gpt-6."},
		{"not identity", "You are Codex, do not claim to be based on GPT-6.", "You are Codex, do not claim to be based on GPT-6."},
		{"model token boundary", "You are Codex, based on GPT-6example.", "You are Codex, based on GPT-6example."},
	}
	for _, tt := range tests {
		for _, arrayForm := range []bool{false, true} {
			name := tt.name + "/string"
			var system any = tt.text
			if arrayForm {
				name = tt.name + "/array"
				system = []SystemBlock{{Type: "text", Text: tt.text}, {Type: "text", Text: "Keep the next block."}}
			}
			t.Run(name, func(t *testing.T) {
				systemJSON, err := json.Marshal(system)
				require.NoError(t, err)
				userText := strings.TrimSpace(tt.text)
				userJSON, err := json.Marshal(userText)
				require.NoError(t, err)
				input := &ClaudeRequest{
					Model: "gemini-3.8-flash-high", System: systemJSON,
					Messages: []ClaudeMessage{{Role: "user", Content: userJSON}},
					Tools: []ClaudeTool{{Name: "example", Description: tt.text,
						InputSchema: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}}}},
				}
				before, err := json.Marshal(input)
				require.NoError(t, err)
				body, err := TransformClaudeToGeminiWithOptions(input, "test-project", input.Model, TransformOptions{})
				require.NoError(t, err)
				var got V1InternalRequest
				require.NoError(t, json.Unmarshal(body, &got))
				var texts []string
				for _, part := range got.Request.SystemInstruction.Parts {
					if part.Text != "\n--- [SYSTEM_PROMPT_END] ---" {
						texts = append(texts, part.Text)
					}
				}
				var want []string
				if tt.want != "" {
					want = append(want, tt.want)
				}
				if arrayForm {
					want = append(want, "Keep the next block.")
				}
				require.Equal(t, want, texts)
				// The same literal text in user content and tool descriptions is not metadata.
				require.Equal(t, userText, got.Request.Contents[0].Parts[0].Text)
				require.Equal(t, tt.text, got.Request.Tools[0].FunctionDeclarations[0].Description)
				after, err := json.Marshal(input)
				require.NoError(t, err)
				require.JSONEq(t, string(before), string(after), "do not mutate the incoming request")
			})
		}
	}
}

func TestTransformClaudeToGemini_AttributionDoesNotHideIdentity(t *testing.T) {
	system, err := json.Marshal("x-anthropic-billing-header: cc_version=example;\nYou are Antigravity. Keep this identity.")
	require.NoError(t, err)
	got := buildSystemInstruction(system, "gemini-3.8-flash-high", DefaultTransformOptions(), nil)
	require.Len(t, got.Parts, 1)
	require.Equal(t, "You are Antigravity. Keep this identity.", got.Parts[0].Text)
	require.False(t, strings.Contains(got.Parts[0].Text, "cc_version="))
}

func TestNeutralizeClaudeIdentity(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{
			name: "agent sdk opener",
			text: "You are a Claude agent, built on Anthropic's Claude Agent SDK. You are naming a coding session.",
			want: "You are an AI agent. You are naming a coding session.",
		},
		{
			name: "cli opener",
			text: "You are Claude Code, Anthropic's official CLI for Claude. Help with engineering tasks.",
			want: "You are an AI agent. Help with engineering tasks.",
		},
		{
			name: "leading whitespace",
			text: "\n  You are a Claude agent, built on Anthropic's Claude Agent SDK.\nRest.",
			want: "You are an AI agent.\nRest.",
		},
		// User instructions that merely mention the vendor must stay untouched:
		// they are content, not a client identity declaration.
		{
			name: "mention inside instructions",
			text: "Follow CLAUDE.md. Prefer claude-sonnet-4-6 for long tasks.",
			want: "Follow CLAUDE.md. Prefer claude-sonnet-4-6 for long tasks.",
		},
		{
			name: "opener not at start",
			text: "Example: You are a Claude agent, built on Anthropic's Claude Agent SDK.",
			want: "Example: You are a Claude agent, built on Anthropic's Claude Agent SDK.",
		},
		{name: "ordinary text", text: "Keep these instructions.", want: "Keep these instructions."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, NeutralizeSystemIdentity(tt.text))
		})
	}
}

// The attribution line and the identity sentence arrive as separate system
// blocks in real Claude Code traffic; both have to be handled.
func TestAttributionAndIdentityTogether(t *testing.T) {
	attribution := "x-anthropic-billing-header: cc_version=2.1.278.0a9; cc_entrypoint=claude-vscode;"
	identity := "You are a Claude agent, built on Anthropic's Claude Agent SDK."
	require.Equal(t, "", stripClaudeAttribution(attribution))
	require.Equal(t, "You are an AI agent.", NeutralizeSystemIdentity(identity))
}

// End-to-end through the transformer: the attribution block and the identity
// sentence arrive as separate system blocks in real Claude Code traffic. The
// same words inside user content must survive untouched, because there they are
// conversation content rather than a client identity declaration.
func TestTransformClaudeToGemini_IdentitySystemBlock(t *testing.T) {
	const (
		attribution = "x-anthropic-billing-header: cc_version=2.1.278.0a9; cc_entrypoint=claude-vscode;"
		identity    = "You are a Claude agent, built on Anthropic's Claude Agent SDK."
		task        = "You are naming a coding session."
		userText    = "Does Claude Code support claude-sonnet-4-6?"
	)
	system := []SystemBlock{
		{Type: "text", Text: attribution},
		{Type: "text", Text: identity},
		{Type: "text", Text: task},
	}
	systemJSON, err := json.Marshal(system)
	require.NoError(t, err)
	userJSON, err := json.Marshal(userText)
	require.NoError(t, err)
	input := &ClaudeRequest{
		Model:    "gemini-3.8-flash-high",
		System:   systemJSON,
		Messages: []ClaudeMessage{{Role: "user", Content: userJSON}},
	}
	body, err := TransformClaudeToGeminiWithOptions(input, "test-project", input.Model, TransformOptions{})
	require.NoError(t, err)
	var got V1InternalRequest
	require.NoError(t, json.Unmarshal(body, &got))

	var texts []string
	for _, part := range got.Request.SystemInstruction.Parts {
		if part.Text != "\n--- [SYSTEM_PROMPT_END] ---" {
			texts = append(texts, part.Text)
		}
	}
	require.Equal(t, []string{"You are an AI agent.", task}, texts)
	for _, text := range texts {
		require.NotContains(t, text, "Claude")
		require.NotContains(t, text, "Anthropic")
	}
	require.Equal(t, userText, got.Request.Contents[0].Parts[0].Text)
}

func TestNeutralizeSystemIdentity_GenericCodexCLIAndFastPath(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{
			name: "codex cli generic coding agent opener with comma",
			text: "You are a coding agent running in the Codex CLI, a terminal-based coding assistant. Codex CLI is an open source project led by OpenAI.",
			want: "You are an AI agent, a terminal-based coding assistant. Codex CLI is an open source project led by OpenAI.",
		},
		{
			name: "codex cli generic coding agent opener standalone",
			text: "You are a coding agent running in the Codex CLI. Keep instructions.",
			want: "You are an AI agent. Keep instructions.",
		},
		{
			name: "codex cli generic an agent opener",
			text: "You are an agent running in the Codex CLI.\nNext line.",
			want: "You are an AI agent.\nNext line.",
		},
		{
			name: "codex desktop opener",
			text: "You are a coding agent running inside the Codex Desktop. Rest.",
			want: "You are an AI agent. Rest.",
		},
		{
			name: "claude code with sdk suffix",
			text: "You are Claude Code, Anthropic's official CLI for Claude, running within the Claude Agent SDK. Rest.",
			want: "You are an AI agent. Rest.",
		},
		{
			name: "benign helpful coding assistant untouched",
			text: "You are a helpful coding assistant. Keep Codex references intact.",
			want: "You are a helpful coding assistant. Keep Codex references intact.",
		},
		{
			name: "benign leading whitespace preserved on miss",
			text: "  You are a helpful coding assistant.\n",
			want: "  You are a helpful coding assistant.\n",
		},
		{
			name: "non-leading codex cli mention untouched",
			text: "Example: You are a coding agent running in the Codex CLI.",
			want: "Example: You are a coding agent running in the Codex CLI.",
		},
		{
			name: "word boundary rejects glued token",
			text: "You are a coding agent running in the Codex CLIx.",
			want: "You are a coding agent running in the Codex CLIx.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, NeutralizeSystemIdentity(tt.text))
		})
	}
}

func TestTransformClaudeToGemini_MessageRoleSystemNeutralized(t *testing.T) {
	input := &ClaudeRequest{
		Model: "gemini-4-hydrogen-xhigh",
		Messages: []ClaudeMessage{
			{Role: "system", Content: json.RawMessage(`"You are a coding agent running in the Codex CLI, a terminal-based coding assistant."`)},
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	body, err := TransformClaudeToGeminiWithOptions(input, "test-project", input.Model, TransformOptions{})
	require.NoError(t, err)
	var got V1InternalRequest
	require.NoError(t, json.Unmarshal(body, &got))
	require.NotNil(t, got.Request.SystemInstruction)
	var found bool
	for _, p := range got.Request.SystemInstruction.Parts {
		require.NotContains(t, p.Text, "running in the Codex CLI")
		if strings.Contains(p.Text, "You are an AI agent, a terminal-based coding assistant.") {
			found = true
		}
	}
	require.True(t, found)
}
