package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGatewayModelsChannelRestriction(t *testing.T) {
	const groupID int64 = 42
	const platform = service.PlatformDeepseek
	repo := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		groupID: {{ID: 1, Platform: platform, Type: service.AccountTypeAPIKey, Credentials: map[string]any{
			"model_mapping": map[string]any{"alias": "internal", "priced": "priced", "provider/unpriced": "unpriced"},
		}}},
	}}
	for _, tc := range []struct {
		name, source string
		unrestricted bool
		allowlist    []string
		want         []string
	}{
		{"按渠道映射命中通配定价并保留别名", service.BillingModelSourceChannelMapped, false, nil, []string{"alias", "priced"}},
		{"按请求名计费不使用映射目标", service.BillingModelSourceRequested, false, nil, []string{"priced"}},
		{"按响应模型计费时沿用调度前检查", service.BillingModelSourceResponse, false, nil, []string{"alias", "priced"}},
		{"取分组白名单与渠道限制的交集", service.BillingModelSourceChannelMapped, false, []string{"provider/*", "alias"}, []string{"alias"}},
		{"空交集不回退到默认目录", service.BillingModelSourceRequested, false, []string{"alias"}, []string{}},
		{"按上游模型计费时不根据公开名误删别名", service.BillingModelSourceUpstream, false, nil, []string{"alias", "priced", "provider/unpriced"}},
		{"关闭渠道限制时保留原目录", service.BillingModelSourceChannelMapped, true, nil, []string{"alias", "priced", "provider/unpriced"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := service.Channel{
				ID: 1, Status: service.StatusActive, GroupIDs: []int64{groupID},
				RestrictModels: !tc.unrestricted, BillingModelSource: tc.source,
				ModelMapping: map[string]map[string]string{platform: {"alias": "public-target"}},
				ModelPricing: []service.ChannelModelPricing{{Platform: platform, Models: []string{"public-*", "priced"}}},
			}
			channels := service.NewChannelService(&poolAttemptFakeChannelRepo{
				channels: []service.Channel{channel}, platforms: map[int64]string{groupID: platform},
			}, nil, nil, nil, nil)
			h := newGatewayModelsHandlerWithChannel(repo, channels)
			group := &service.Group{
				ID: groupID, Platform: platform,
				ModelAllowlist: service.GroupModelAllowlist{Enabled: tc.allowlist != nil, Models: tc.allowlist},
			}
			for _, codex := range []bool{false, true} {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
				if codex {
					h.CodexModels(c)
					require.Equal(t, http.StatusOK, rec.Code)
					var got codexModelsResponseForTest
					require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
					require.ElementsMatch(t, tc.want, codexModelSlugsForTest(got.Models))
				} else {
					h.Models(c)
					require.Equal(t, http.StatusOK, rec.Code)
					var got gatewayModelsResponseForTest
					require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
					require.NotNil(t, got.Data)
					require.ElementsMatch(t, tc.want, modelIDsForTest(got.Data))
				}
			}
		})
	}
}

func TestGatewayModelsChannelDefaultAndRetrieve(t *testing.T) {
	const groupID int64 = 45
	group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI}
	allowed := openai.DefaultModels[0]
	channel := service.Channel{
		ID: 1, Status: service.StatusActive, GroupIDs: []int64{groupID}, RestrictModels: true,
		ModelPricing: []service.ChannelModelPricing{{Platform: group.Platform, Models: []string{allowed.ID}}},
	}
	channels := service.NewChannelService(&poolAttemptFakeChannelRepo{
		channels: []service.Channel{channel}, platforms: map[int64]string{groupID: group.Platform},
	}, nil, nil, nil, nil)
	// Several default IDs may share a billing name. Compare with the channel check.
	original := append([]openai.Model(nil), openai.DefaultModels...)
	var want []openai.Model
	var blocked string
	for _, m := range original {
		if channels.IsModelRestricted(context.Background(), groupID, m.ID) {
			blocked = m.ID
			continue
		}
		want = append(want, m)
	}
	require.NotEmpty(t, blocked)
	h := newGatewayModelsHandlerWithChannel(&gatewayModelsAccountRepoStub{}, channels)
	get := func(id string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		if id != "" {
			c.Params = gin.Params{{Key: "model", Value: id}}
		}
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{Group: group})
		h.Models(c)
		return rec
	}
	rec := get("")
	require.Equal(t, http.StatusOK, rec.Code)
	var list struct{ Data []openai.Model }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Equal(t, want, list.Data)
	require.Equal(t, http.StatusNotFound, get(blocked).Code)
	single := get(allowed.ID)
	require.Equal(t, http.StatusOK, single.Code)
	var got openai.Model
	require.NoError(t, json.Unmarshal(single.Body.Bytes(), &got))
	require.Equal(t, allowed, got)
	require.Equal(t, original, openai.DefaultModels)
}
