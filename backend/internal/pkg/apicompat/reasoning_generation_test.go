package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// GPT-5 and every later generation are reasoning-only: forwarding temperature or
// top_p makes the Responses API reject the request with "Unsupported parameter".
// The check is keyed on the generation number so a new family (gpt-6-luna,
// gpt-6.2-sol and whatever follows) does not silently fall into the sampling
// branch.
//
// Ported from upstream Wei-Shaw/sub2api 82b092ffc, without the
// IsGPT6SolOrLunaModelSpelling dependency that this fork does not have.
func TestIsReasoningModelCoversLaterGenerations(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"gpt-6-astra", true},
		{"gpt-6", true},
		{"gpt-6-luna", true},
		{"gpt-6.1", true},
		{"gpt-6.2-sol", true},
		{"gpt-7-whatever", true},
		{"gpt-6-sol", true},
		{"gpt-5.5", true},
		{"gpt-5.2", true},
		{"gpt-5", true},
		{"GPT-6-Astra", true},
		{"  gpt-6-astra  ", true},
		{"gpt-4o", false},
		{"gpt-4.1", false},
		{"gpt-image-1", false},
		{"gpt-image-2", false},
		{"gpt-oss-120b", false},
		{"gpt-audio", false},
		{"claude-opus-4-6", false},
		{"gemini-3.1-pro", false},
		{"", false},
	} {
		if got := isReasoningModel(tc.model); got != tc.want {
			t.Errorf("isReasoningModel(%q) = %v, want %v", tc.model, got, tc.want)
		}
		if got := IsReasoningModel(tc.model); got != tc.want {
			t.Errorf("IsReasoningModel(%q) = %v, want %v", tc.model, got, tc.want)
		}
	}
}

func TestOpenAIModelGeneration(t *testing.T) {
	for _, tc := range []struct {
		model     string
		wantMajor int
		wantOK    bool
	}{
		{"gpt-6-astra", 6, true},
		{"gpt-6.2-sol", 6, true},
		{"gpt-5.5", 5, true},
		{"gpt-4o", 4, true},
		{"gpt-10-future", 10, true},
		{"gpt-image-1", 0, false},
		{"gpt-oss-120b", 0, false},
		{"claude-opus-4-6", 0, false},
		{"", 0, false},
	} {
		major, ok := openAIModelGeneration(tc.model)
		if major != tc.wantMajor || ok != tc.wantOK {
			t.Errorf("openAIModelGeneration(%q) = (%d, %v), want (%d, %v)",
				tc.model, major, ok, tc.wantMajor, tc.wantOK)
		}
	}
}

func TestAnthropicToResponses_TemperatureStrippedForGPT6Astra(t *testing.T) {
	temp := 0.7
	req := &AnthropicRequest{
		Model:       "gpt-6-astra",
		MaxTokens:   1024,
		Messages:    []AnthropicMessage{{Role: "user", Content: json.RawMessage(`"Hello"`)}},
		Temperature: &temp,
		TopP:        &temp,
	}

	resp, err := AnthropicToResponses(req)
	require.NoError(t, err)
	require.Nil(t, resp.Temperature, "gpt-6-astra is reasoning-only: temperature must be stripped")
	require.Nil(t, resp.TopP, "gpt-6-astra is reasoning-only: top_p must be stripped")
}

// Production: /v1/chat/completions on gpt-6-luna returned
// "Unsupported parameter: 'top_p'" because the chat → responses conversion
// forwarded sampling parameters for every model outside the gpt-5 prefix.
func TestChatCompletionsToResponses_SamplingStrippedForGPT6Families(t *testing.T) {
	for _, model := range []string{"gpt-6-luna", "gpt-6.2-sol", "gpt-6"} {
		temp := 0.3
		topP := 0.9
		req := &ChatCompletionsRequest{
			Model:       model,
			Messages:    []ChatMessage{{Role: "user", Content: json.RawMessage(`"Hello"`)}},
			Temperature: &temp,
			TopP:        &topP,
		}

		resp, err := ChatCompletionsToResponses(req)
		require.NoError(t, err)
		require.Nil(t, resp.Temperature, "%s is reasoning-only: temperature must be stripped", model)
		require.Nil(t, resp.TopP, "%s is reasoning-only: top_p must be stripped", model)
	}
}

func TestChatCompletionsToResponses_SamplingKeptForNonReasoningGPT(t *testing.T) {
	for _, model := range []string{"gpt-4.1", "gpt-oss-120b"} {
		temp := 0.3
		topP := 0.9
		req := &ChatCompletionsRequest{
			Model:       model,
			Messages:    []ChatMessage{{Role: "user", Content: json.RawMessage(`"Hello"`)}},
			Temperature: &temp,
			TopP:        &topP,
		}

		resp, err := ChatCompletionsToResponses(req)
		require.NoError(t, err)
		require.NotNil(t, resp.Temperature, "%s accepts temperature", model)
		require.NotNil(t, resp.TopP, "%s accepts top_p", model)
	}
}
