package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func keepHiddenAutoModesGroup(groupID int64, keep bool) *Group {
	return &Group{
		ID:                        groupID,
		Platform:                  PlatformOpenAI,
		CodexModelsManifestConfig: GroupCodexModelsManifestConfig{KeepHiddenAutoModes: keep},
	}
}

// Scenario: with the group switch on, an upstream manifest whose automatic
// mode is hidden by upstream is forwarded byte-for-byte and keeps its ETag.
func TestMergeGroupConfiguredCodexModelsKeepsHiddenAutoModesWhenEnabled(t *testing.T) {
	t.Parallel()

	svc := &OpenAIGatewayService{accountRepo: codexModelsVisibilityAccountRepo{}}
	upstreamBody := []byte(`{"models":[{"slug":"gpt-5.6","visibility":"list"},{"slug":"codex-auto-review","visibility":"hide","model_messages":{"auto_review":{"enabled":true}}}]}`)
	manifest := &OpenAIModelsResponse{
		Body: append([]byte(nil), upstreamBody...),
		ETag: `W/"upstream-catalog"`,
	}

	require.NoError(t, svc.MergeGroupConfiguredCodexModels(context.Background(), keepHiddenAutoModesGroup(81, true), manifest, ""))
	require.Equal(t, upstreamBody, manifest.Body)
	require.Equal(t, `W/"upstream-catalog"`, manifest.ETag)
}

// Scenario: the switch is off by default and hidden automatic modes are still
// removed, matching the existing opt-in behavior.
func TestMergeGroupConfiguredCodexModelsDropsHiddenAutoModesByDefault(t *testing.T) {
	t.Parallel()

	svc := &OpenAIGatewayService{accountRepo: codexModelsVisibilityAccountRepo{}}
	manifest := &OpenAIModelsResponse{
		Body: []byte(`{"models":[{"slug":"gpt-5.6","visibility":"list"},{"slug":"codex-auto-review","visibility":"hide"}]}`),
		ETag: `W/"upstream-catalog"`,
	}

	require.NoError(t, svc.MergeGroupConfiguredCodexModels(context.Background(), keepHiddenAutoModesGroup(82, false), manifest, ""))
	require.Equal(t, []string{"gpt-5.6"}, codexManifestModelSlugs(t, manifest.Body))
	require.Equal(t, codexModelsManifestBodyETag(manifest.Body), manifest.ETag)
}

// Scenario: the switch never exposes automatic modes in the picker; entries
// that upstream marks as visible are still removed unless selected.
func TestMergeGroupConfiguredCodexModelsKeepHiddenAutoModesStillDropsVisibleOnes(t *testing.T) {
	t.Parallel()

	svc := &OpenAIGatewayService{accountRepo: codexModelsVisibilityAccountRepo{}}
	manifest := &OpenAIModelsResponse{
		Body: []byte(`{"models":[{"slug":"codex-auto-review","visibility":"list"},{"slug":"codex-auto-hidden","visibility":"hide"},{"slug":"gpt-5.6","visibility":"list"}]}`),
	}

	require.NoError(t, svc.MergeGroupConfiguredCodexModels(context.Background(), keepHiddenAutoModesGroup(83, true), manifest, ""))
	require.Equal(t, []string{"codex-auto-hidden", "gpt-5.6"}, codexManifestModelSlugs(t, manifest.Body))
}

// Scenario: an explicit model-list selection still lists the automatic mode in
// the picker, with or without the switch.
func TestMergeGroupConfiguredCodexModelsKeepHiddenAutoModesHonorsExplicitSelection(t *testing.T) {
	t.Parallel()

	svc := &OpenAIGatewayService{accountRepo: codexModelsVisibilityAccountRepo{}}
	group := keepHiddenAutoModesGroup(84, true)
	group.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{"codex-auto-review", "gpt-5.6"}}
	manifest := &OpenAIModelsResponse{
		Body: []byte(`{"models":[{"slug":"codex-auto-review","visibility":"hide"},{"slug":"gpt-5.6","visibility":"list"}]}`),
	}

	require.NoError(t, svc.MergeGroupConfiguredCodexModels(context.Background(), group, manifest, ""))
	models := decodeCodexManifestModels(t, manifest.Body)
	require.Equal(t, []string{"codex-auto-review", "gpt-5.6"}, codexManifestModelSlugs(t, manifest.Body))
	require.Equal(t, "list", models[0]["visibility"])
}

func TestNormalizeCodexModelsManifestConfigKeepsHiddenAutoModesSwitch(t *testing.T) {
	t.Parallel()

	got := normalizeCodexModelsManifestConfig(PlatformOpenAI, GroupCodexModelsManifestConfig{KeepHiddenAutoModes: true})
	require.True(t, got.KeepHiddenAutoModes)

	got = normalizeCodexModelsManifestConfig(PlatformAnthropic, GroupCodexModelsManifestConfig{KeepHiddenAutoModes: true})
	require.False(t, got.KeepHiddenAutoModes, "non-OpenAI groups persist a zero config")
}
