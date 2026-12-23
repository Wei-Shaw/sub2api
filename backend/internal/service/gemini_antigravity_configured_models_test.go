//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type antigravityConfiguredModelsRepoStub struct {
	AccountRepository
	byGroup map[int64][]Account
}

func (s *antigravityConfiguredModelsRepoStub) ListSchedulableByGroupIDAndPlatforms(_ context.Context, groupID int64, platforms []string) ([]Account, error) {
	allowed := make(map[string]struct{}, len(platforms))
	for _, platform := range platforms {
		allowed[platform] = struct{}{}
	}
	filtered := make([]Account, 0, len(s.byGroup[groupID]))
	for _, account := range s.byGroup[groupID] {
		if _, ok := allowed[account.Platform]; ok {
			filtered = append(filtered, account)
		}
	}
	return filtered, nil
}

func TestAntigravityConfiguredModelListing_ReturnsExplicitMappingKeys(t *testing.T) {
	groupID := int64(71)
	account := Account{
		ID:       1,
		Platform: PlatformAntigravity,
		Credentials: map[string]any{
			"model_mapping": map[string]any{
				"custom-alias":      "gemini-3.8-flash-high",
				"claude-sonnet-4-6": "claude-sonnet-4-6",
				" ":                 "ignored",
				"broken":            123,
			},
		},
	}
	account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{
		Models: map[string]UpstreamModelMetadata{
			"custom-alias": {DisplayName: "Custom Alias"},
		},
	})
	svc := NewGeminiMessagesCompatService(&antigravityConfiguredModelsRepoStub{
		byGroup: map[int64][]Account{groupID: {account}},
	}, nil, nil, nil, nil, nil, nil, nil, nil)

	ids, display, err := svc.AntigravityConfiguredModelListing(context.Background(), &groupID)
	require.NoError(t, err)
	require.Equal(t, []string{"claude-sonnet-4-6", "custom-alias"}, ids)
	require.Equal(t, "Custom Alias", display["custom-alias"])
	require.NotContains(t, ids, "gemini-3.6-flash")
}

func TestAntigravityConfiguredModelListing_EmptyWithoutExplicitMapping(t *testing.T) {
	groupID := int64(72)
	svc := NewGeminiMessagesCompatService(&antigravityConfiguredModelsRepoStub{
		byGroup: map[int64][]Account{groupID: {{
			ID:       2,
			Platform: PlatformAntigravity,
		}}},
	}, nil, nil, nil, nil, nil, nil, nil, nil)

	ids, display, err := svc.AntigravityConfiguredModelListing(context.Background(), &groupID)
	require.NoError(t, err)
	require.Empty(t, ids)
	require.Empty(t, display)
}
