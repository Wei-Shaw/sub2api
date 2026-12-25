//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannelModelFilterPinnedAndCodexETag(t *testing.T) {
	ctx := context.Background()
	account := newCodexModelsAPIKeyTestAccount("https://models.example/v1")
	account.Status, account.Schedulable = StatusActive, true
	s := newCodexModelsAPIKeyTestService(&codexModelsHTTPUpstreamStub{do: func(*http.Request, string, int64, int) (*http.Response, error) {
		return ordinaryModelsUpstreamResponse(`{"data":[{"id":"public","extra":true},{"id":"other"}]}`), nil
	}})
	group := &Group{ID: 10, Platform: PlatformOpenAI, CodexModelsManifestConfig: GroupCodexModelsManifestConfig{Enabled: true, AccountIDs: []int64{account.ID}}}
	s.accountRepo = splitCodexModelsAccountRepo{all: map[int64][]Account{group.ID: {*account}}}
	initial, _, err := s.FetchPinnedOpenAIModelsList(ctx, group, 1, "")
	require.NoError(t, err)
	require.Contains(t, string(initial.Body), "other")
	channel := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{group.ID}, RestrictModels: true,
		ModelPricing: []ChannelModelPricing{{Platform: group.Platform, Models: []string{"public"}}},
	}
	s.channelService = newTestChannelService(makeStandardRepo(channel, map[int64]string{group.ID: group.Platform}))
	filtered, _, err := s.FetchPinnedOpenAIModelsList(ctx, group, 1, initial.ETag)
	require.NoError(t, err)
	require.False(t, filtered.NotModified)
	require.NotEqual(t, initial.ETag, filtered.ETag)
	require.JSONEq(t, `{"object":"list","data":[{"id":"public","object":"model","created":0,"owned_by":"openai","extra":true}]}`, string(filtered.Body))
	again, _, err := s.FetchPinnedOpenAIModelsList(ctx, group, 1, filtered.ETag)
	require.NoError(t, err)
	require.True(t, again.NotModified)

	body := []byte(`{"models":[{"slug":"public","extra":true},{"slug":"other"}],"metadata":{"version":1}}`)
	manifest := &OpenAIModelsResponse{Body: body, ETag: codexModelsManifestBodyETag(body)}
	require.NoError(t, s.MergeGroupConfiguredCodexModels(ctx, group, manifest, manifest.ETag))
	require.False(t, manifest.NotModified)
	require.JSONEq(t, `{"models":[{"slug":"public","extra":true}],"metadata":{"version":1}}`, string(manifest.Body))
	require.Equal(t, codexModelsManifestBodyETag(manifest.Body), manifest.ETag)
}
