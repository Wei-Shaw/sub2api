package antigravity

import (
	"strings"
	"testing"
)

func BenchmarkNeutralizeSystemIdentity(b *testing.B) {
	pad20K := strings.Repeat("Follow workspace conventions and keep responses concise.\n", 360)
	pad100K := strings.Repeat("Follow workspace conventions and keep responses concise.\n", 1800)

	cases := []struct {
		name string
		text string
	}{
		{
			name: "ShortClean_NonYouAre",
			text: "Follow workspace conventions and keep responses concise.",
		},
		{
			name: "ShortClean_YouAre",
			text: "You are a helpful coding assistant. Follow workspace conventions.",
		},
		{
			name: "Large100KB_NonYouAre",
			text: "<app-context>\n" + pad100K,
		},
		{
			name: "Large100KB_YouAre_Miss",
			text: "You are a helpful coding assistant.\n" + pad100K,
		},
		{
			name: "CodexCLI_21KB_Hit",
			text: "You are a coding agent running in the Codex CLI, a terminal-based coding assistant. Codex CLI is an open source project led by OpenAI.\n" + pad20K,
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = NeutralizeSystemIdentity(tc.text)
			}
		})
	}
}
