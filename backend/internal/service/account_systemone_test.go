package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/stretchr/testify/require"
)

func TestTypeSafeEmptyMappingDefaultsToJevLatest(t *testing.T) {
	account := &Account{Platform: PlatformTypeSafe, Type: AccountTypeAPIKey}
	require.True(t, account.IsModelSupported(typesafe.JevLatestModel))
	require.False(t, account.IsModelSupported("jev-1.16.0"))
	require.False(t, account.IsModelSupported("clef-2"))
}

func TestSystemOneAccountModelMappingKeysArePublicModels(t *testing.T) {
	account := &Account{Platform: PlatformTypeSafe, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"model_mapping": map[string]any{
			"jev-1.16.0": "decision-model-preview",
			"clef-2":     "upstream-clef",
		},
	}}
	require.True(t, account.IsModelSupported("jev-1.16.0"))
	require.True(t, account.IsModelSupported("clef-2"))
	require.False(t, account.IsModelSupported("decision-model-preview"), "mapping 目标值不是公开名")
	require.False(t, account.IsModelSupported("jev-latest"))
	require.Equal(t, "decision-model-preview", account.GetMappedModel("jev-1.16.0"))

	wildcard := &Account{Platform: PlatformTypeSafe, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"model_mapping": map[string]any{"jev-*": "decision-model-preview"},
	}}
	require.True(t, wildcard.IsModelSupported("jev-1.16.0"))
	require.False(t, wildcard.IsModelSupported("clef-2"))

	ollama := &Account{Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"model_mapping": map[string]any{"clef-2": "upstream-clef"},
	}}
	require.True(t, ollama.IsModelSupported("clef-2"))
	require.False(t, ollama.IsModelSupported("upstream-clef"))
}

func TestTypeSafeEmptyMappingUsesConfiguredAllowedModels(t *testing.T) {
	account := &Account{
		Platform: PlatformTypeSafe,
		Type:     AccountTypeAPIKey,
		Extra:    map[string]any{OllamaCloudAllowedModelsExtraKey: []any{"jev-1.16.0", "clef-2"}},
	}
	require.Equal(t, []string{"jev-1.16.0", "clef-2"}, account.GetConfiguredAllowedModels())
	require.True(t, account.IsModelSupported("jev-1.16.0"))
	require.True(t, account.IsModelSupported("clef-2"))
	require.False(t, account.IsModelSupported("jev-latest"))

	// 程序化构造的 []string 形态同样生效。
	stringList := &Account{
		Platform: PlatformTypeSafe,
		Type:     AccountTypeAPIKey,
		Extra:    map[string]any{OllamaCloudAllowedModelsExtraKey: []string{"clef-2"}},
	}
	require.Equal(t, []string{"clef-2"}, stringList.GetConfiguredAllowedModels())
	require.True(t, stringList.IsModelSupported("clef-2"))
	require.False(t, stringList.IsModelSupported("jev-1.16.0"))

	// trim 与去重。
	trimmed := &Account{
		Platform: PlatformTypeSafe,
		Type:     AccountTypeAPIKey,
		Extra:    map[string]any{OllamaCloudAllowedModelsExtraKey: []any{" clef-2 ", "clef-2", "jev-1.16.0", " "}},
	}
	require.Equal(t, []string{"clef-2", "jev-1.16.0"}, trimmed.GetConfiguredAllowedModels())
}

func TestConfiguredAllowedModelsInvalidOrEmptyReturnsNil(t *testing.T) {
	cases := []struct {
		name  string
		extra map[string]any
	}{
		{name: "missing key", extra: map[string]any{}},
		{name: "non-array value", extra: map[string]any{OllamaCloudAllowedModelsExtraKey: "clef-2"}},
		{name: "empty array", extra: map[string]any{OllamaCloudAllowedModelsExtraKey: []any{}}},
		{name: "blank entries", extra: map[string]any{OllamaCloudAllowedModelsExtraKey: []any{" ", ""}}},
		{name: "non-string element", extra: map[string]any{OllamaCloudAllowedModelsExtraKey: []any{"clef-2", 42}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{Platform: PlatformTypeSafe, Type: AccountTypeAPIKey, Extra: tc.extra}
			require.Nil(t, account.GetConfiguredAllowedModels())
			require.True(t, account.IsModelSupported(typesafe.JevLatestModel), "无效清单回落 jev-latest 默认")
			require.False(t, account.IsModelSupported("clef-2"))
		})
	}
	var nilAccount *Account
	require.Nil(t, nilAccount.GetConfiguredAllowedModels())
}

func TestTypeSafeNonEmptyMappingIgnoresConfiguredAllowedModels(t *testing.T) {
	account := &Account{
		Platform: PlatformTypeSafe,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"model_mapping": map[string]any{"jev-latest": "decision-model-preview"},
		},
		Extra: map[string]any{OllamaCloudAllowedModelsExtraKey: []any{"clef-2"}},
	}
	require.Equal(t, []string{"clef-2"}, account.GetConfiguredAllowedModels(), "清单本身仍可读，但仅空 mapping 时生效")
	require.True(t, account.IsModelSupported("jev-latest"))
	require.False(t, account.IsModelSupported("clef-2"), "非空 mapping 时 allowed_models 被忽略")
	require.False(t, account.IsModelSupported("decision-model-preview"), "mapping 目标不是公开名")
}

func TestAccountIsSystemOneCapable(t *testing.T) {
	require.True(t, (&Account{Platform: PlatformTypeSafe, Type: AccountTypeAPIKey}).IsSystemOneCapable())
	require.True(t, (&Account{Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey}).IsSystemOneCapable())
	require.False(t, (&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}).IsSystemOneCapable())
	require.False(t, (&Account{Platform: PlatformTypeSafe, Type: AccountTypeOAuth}).IsSystemOneCapable())
	require.False(t, (&Account{Platform: PlatformOllamaCloud, Type: AccountTypeOAuth}).IsSystemOneCapable())
	var nilAccount *Account
	require.False(t, nilAccount.IsSystemOneCapable())
}

func TestAccountGetSystemOneCredentials(t *testing.T) {
	require.Equal(t, "ts-secret", (&Account{
		Platform: PlatformTypeSafe, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": " ts-secret "},
	}).GetSystemOneAPIKey())
	require.Equal(t, "ollama-secret", (&Account{
		Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": " ollama-secret "},
	}).GetSystemOneAPIKey())
	require.Empty(t, (&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk"}}).GetSystemOneAPIKey())

	require.Equal(t, typesafe.DefaultBaseURL, (&Account{
		Platform: PlatformTypeSafe, Type: AccountTypeAPIKey,
	}).GetSystemOneBaseURL())
	require.Equal(t, "https://api.typesafe.ai", (&Account{
		Platform: PlatformTypeSafe, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://api.typesafe.ai/v1/"},
	}).GetSystemOneBaseURL())

	require.Equal(t, DefaultOllamaCloudAnthropicBaseURL, (&Account{
		Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey,
	}).GetSystemOneBaseURL())
	require.Equal(t, "https://custom.example", (&Account{
		Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://custom.example/V1/"},
	}).GetSystemOneBaseURL())
	require.Equal(t, "https://fallback.example", (&Account{
		Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_base_urls": map[string]any{"chat_completions": " https://fallback.example/v1/ "}},
	}).GetSystemOneBaseURL())
	require.Empty(t, (&Account{
		Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://api.openai.com/v1"},
	}).GetSystemOneBaseURL())
}
