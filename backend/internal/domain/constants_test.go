package domain

import "testing"

func TestDefaultAntigravityModelMapping_ImageCompatibilityAliases(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"gemini-2.5-flash-image":         "gemini-2.5-flash-image",
		"gemini-2.5-flash-image-preview": "gemini-2.5-flash-image",
		"gemini-3.1-flash-image":         "gemini-3.1-flash-image",
		"gemini-3.1-flash-image-preview": "gemini-3.1-flash-image",
		"gemini-3-pro-image":             "gemini-3.1-flash-image",
		"gemini-3-pro-image-preview":     "gemini-3.1-flash-image",
	}

	for from, want := range cases {
		got, ok := DefaultAntigravityModelMapping[from]
		if !ok {
			t.Fatalf("expected mapping for %q to exist", from)
		}
		if got != want {
			t.Fatalf("unexpected mapping for %q: got %q want %q", from, got, want)
		}
	}
}

func TestDefaultAntigravityModelMapping_ContainsNewClaudeModels(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"claude-fable-5-1": "claude-fable-5-1",
		"claude-fable-5":   "claude-fable-5",
		"claude-opus-4-8":  "claude-opus-4-8",
	}
	for from, want := range cases {
		got, ok := DefaultAntigravityModelMapping[from]
		if !ok {
			t.Fatalf("expected mapping for %q to exist", from)
		}
		if got != want {
			t.Fatalf("unexpected mapping for %q: got %q want %q", from, got, want)
		}
	}
}

func TestDefaultAntigravityModelMapping_PreservesExplicitSonnet45AndMigratesLegacyAliases(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"claude-sonnet-4-5":          "claude-sonnet-4-5",
		"claude-sonnet-4-5-thinking": "claude-sonnet-4-6",
		"claude-sonnet-4-5-20250929": "claude-sonnet-4-6",
	}
	for model, want := range cases {
		if got := DefaultAntigravityModelMapping[model]; got != want {
			t.Fatalf("expected model %q to map to %q, got %q", model, want, got)
		}
	}
}

func TestDefaultAntigravityModelMapping_Gemini31ProAliases(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		AntigravityGemini31ProAgentModel: AntigravityGemini31ProAgentModel,
		"gemini-3.1-pro":                 AntigravityGemini31ProAgentModel,
		"gemini-3.1-pro-high":            AntigravityGemini31ProAgentModel,
		"gemini-3.1-pro-preview":         AntigravityGemini31ProAgentModel,
		"gemini-3.1-pro-low":             "gemini-3.1-pro-low",
	}

	for from, want := range cases {
		got, ok := DefaultAntigravityModelMapping[from]
		if !ok {
			t.Fatalf("expected mapping for %q to exist", from)
		}
		if got != want {
			t.Fatalf("unexpected mapping for %q: got %q want %q", from, got, want)
		}
	}
}

func TestDefaultAntigravityModelMapping_Gemini36FlashModels(t *testing.T) {
	for _, model := range []string{"gemini-3.6-flash", "gemini-3.6-flash-high", "gemini-3.6-flash-low", "gemini-3.6-flash-medium", "gemini-3.6-flash-tiered"} {
		if got := DefaultAntigravityModelMapping[model]; got != model {
			t.Fatalf("expected %s to map to itself, got %q", model, got)
		}
	}
}

func TestDefaultAntigravityModelMapping_Gemini37FlashModels(t *testing.T) {
	for _, model := range []string{"gemini-3.7-flash", "gemini-3.7-flash-high", "gemini-3.7-flash-low", "gemini-3.7-flash-medium", "gemini-3.7-flash-tiered"} {
		if got := DefaultAntigravityModelMapping[model]; got != model {
			t.Fatalf("expected %s to map to itself, got %q", model, got)
		}
	}
}

func TestDefaultAntigravityModelMapping_Gemini38FlashModels(t *testing.T) {
	for _, model := range []string{"gemini-3.8-flash", "gemini-3.8-flash-high", "gemini-3.8-flash-low", "gemini-3.8-flash-medium", "gemini-3.8-flash-tiered"} {
		if got := DefaultAntigravityModelMapping[model]; got != model {
			t.Fatalf("expected %s to map to itself, got %q", model, got)
		}
	}
}

func TestDefaultAntigravityModelMapping_Gemini4ArgonAndClaude55Models(t *testing.T) {
	cases := map[string]string{
		"gemini-4-carbon":          "gemini-4-carbon-high",
		"gemini-4-carbon-high":     "gemini-4-carbon-high",
		"gemini-4-carbon-low":      "gemini-4-carbon-low",
		"gemini-4-carbon-medium":   "gemini-4-carbon-medium",
		"gemini-4-neon":            "gemini-4-neon-high",
		"gemini-4-neon-xhigh":      "gemini-4-neon-xhigh",
		"gemini-4-neon-high":       "gemini-4-neon-high",
		"gemini-4-neon-low":        "gemini-4-neon-low",
		"gemini-4-neon-medium":     "gemini-4-neon-medium",
		"gemini-4-hydrogen":        "gemini-4-hydrogen-high",
		"gemini-4-hydrogen-xhigh":  "gemini-4-hydrogen-xhigh",
		"gemini-4-hydrogen-high":   "gemini-4-hydrogen-high",
		"gemini-4-hydrogen-low":    "gemini-4-hydrogen-low",
		"gemini-4-hydrogen-medium": "gemini-4-hydrogen-medium",
		"gemini-4-argon":           "gemini-4-argon-high",
		"gemini-4-argon-high":      "gemini-4-argon-high",
		"gemini-4-argon-low":       "gemini-4-argon-low",
		"gemini-4-argon-medium":    "gemini-4-argon-medium",
		"claude-opus-5-5":          "claude-opus-5-5-high",
		"claude-opus-5-5-high":     "claude-opus-5-5-high",
		"claude-opus-5-5-low":      "claude-opus-5-5-low",
		"claude-opus-5-5-medium":   "claude-opus-5-5-medium",
		"claude-sonnet-5-5":        "claude-sonnet-5-5-high",
		"claude-sonnet-5-5-high":   "claude-sonnet-5-5-high",
		"claude-sonnet-5-5-low":    "claude-sonnet-5-5-low",
		"claude-sonnet-5-5-medium": "claude-sonnet-5-5-medium",
	}
	for from, want := range cases {
		if got := DefaultAntigravityModelMapping[from]; got != want {
			t.Fatalf("expected %s to map to %q, got %q", from, want, got)
		}
	}
}

func TestDefaultBedrockModelMapping_ContainsNewClaudeModels(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"claude-fable-5-2":  "anthropic.claude-fable-5-2",
		"claude-mythos-5-2": "anthropic.claude-mythos-5-2",
		"claude-fable-5-1":  "anthropic.claude-fable-5-1",
		"claude-fable-5":    "anthropic.claude-fable-5",
		"claude-opus-5-6":   "global.anthropic.claude-opus-5-6",
		"claude-opus-4-8":   "us.anthropic.claude-opus-4-8-v1",
		"claude-sonnet-5-6": "global.anthropic.claude-sonnet-5-6",
		"claude-sonnet-5-5": "global.anthropic.claude-sonnet-5-5",
	}
	for from, want := range cases {
		got, ok := DefaultBedrockModelMapping[from]
		if !ok {
			t.Fatalf("expected Bedrock mapping for %q to exist", from)
		}
		if got != want {
			t.Fatalf("unexpected Bedrock mapping for %q: got %q want %q", from, got, want)
		}
	}
}
