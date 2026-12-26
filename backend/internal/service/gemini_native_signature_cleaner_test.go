package service

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

func TestCleanGeminiNativeThoughtSignatures_ReplacesNestedThoughtSignatures(t *testing.T) {
	input := []byte(`{
		"contents": [
			{
				"role": "user",
				"parts": [{"text": "hello"}]
			},
			{
				"role": "model",
				"parts": [
					{"text": "thinking", "thought": true, "thoughtSignature": "sig_1"},
					{"functionCall": {"name": "toolA", "args": {"k": "v"}}, "thoughtSignature": "sig_2"}
				]
			}
		],
		"cachedContent": {
			"parts": [{"text": "cached", "thoughtSignature": "sig_3"}]
		},
		"signature": "keep_me"
	}`)

	cleaned := CleanGeminiNativeThoughtSignatures(input)

	var got map[string]any
	require.NoError(t, json.Unmarshal(cleaned, &got))

	require.NotContains(t, string(cleaned), `"thoughtSignature":"sig_1"`)
	require.NotContains(t, string(cleaned), `"thoughtSignature":"sig_2"`)
	require.NotContains(t, string(cleaned), `"thoughtSignature":"sig_3"`)
	require.Contains(t, string(cleaned), `"thoughtSignature":"`+antigravity.DummyThoughtSignature+`"`)
	require.Contains(t, string(cleaned), `"signature":"keep_me"`)
}

func TestCleanGeminiNativeThoughtSignatures_InvalidJSONReturnsOriginal(t *testing.T) {
	input := []byte(`{"contents":[invalid-json]}`)

	cleaned := CleanGeminiNativeThoughtSignatures(input)

	require.Equal(t, input, cleaned)
}

func TestReplaceThoughtSignaturesRecursive_OnlyReplacesTargetField(t *testing.T) {
	input := map[string]any{
		"thoughtSignature": "sig_root",
		"signature":        "keep_signature",
		"nested": []any{
			map[string]any{
				"thoughtSignature": "sig_nested",
				"signature":        "keep_nested_signature",
			},
		},
	}

	got, ok := replaceThoughtSignaturesRecursive(input).(map[string]any)
	require.True(t, ok)
	require.Equal(t, antigravity.DummyThoughtSignature, got["thoughtSignature"])
	require.Equal(t, "keep_signature", got["signature"])

	nested, ok := got["nested"].([]any)
	require.True(t, ok)
	nestedMap, ok := nested[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, antigravity.DummyThoughtSignature, nestedMap["thoughtSignature"])
	require.Equal(t, "keep_nested_signature", nestedMap["signature"])
}

func TestGeminiNativeAllowsDummyThoughtSignature(t *testing.T) {
	accountWith := func(platform, accType, from, to string) *Account {
		acc := &Account{Platform: platform, Type: accType}
		if from != "" {
			acc.Credentials = map[string]any{"model_mapping": map[string]any{from: to}}
		}
		return acc
	}

	tests := []struct {
		name    string
		account *Account
		model   string
		want    bool
	}{
		{"antigravity direct claude", accountWith(PlatformAntigravity, AccountTypeOAuth, "", ""), "claude-opus-4-6-thinking", false},
		{"antigravity alias to claude", accountWith(PlatformAntigravity, AccountTypeOAuth, "my-opus", "claude-opus-4-6-thinking"), "my-opus", false},
		{"antigravity bare gemini alias to claude", accountWith(PlatformAntigravity, AccountTypeOAuth, "gemini-3.8-flash", "claude-opus-5-5-high"), "gemini-3.8-flash", false},
		{"antigravity claude-named alias to gemini", accountWith(PlatformAntigravity, AccountTypeOAuth, "claude-alias", "gemini-3.1-pro-high"), "claude-alias", true},
		{"antigravity native gemini", accountWith(PlatformAntigravity, AccountTypeOAuth, "", ""), "gemini-3.1-pro-preview", true},
		{"antigravity apikey alias to claude", accountWith(PlatformAntigravity, AccountTypeAPIKey, "work-alias", "claude-sonnet-4-6"), "work-alias", false},
		{"native gemini oauth", accountWith(PlatformGemini, AccountTypeOAuth, "", ""), "gemini-2.5-pro", true},
		{"nil account claude fallback", nil, "claude-opus-4-6", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, GeminiNativeAllowsDummyThoughtSignature(tt.account, tt.model, nil))
		})
	}
}
