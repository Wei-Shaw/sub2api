package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 「全部分组」路由预览（2026-11-13）：只读接口，按策略排出"这个模型会依次落到哪些分组"。
// 这里刻意用 map 解码而不是结构体标签，避免测试代码里出现反引号（写起来容易踩坑）。
func TestGroupHandler_MemberRoutingPreview(t *testing.T) {
	gin.SetMode(gin.TestMode)

	umbrella := service.Group{
		ID:               100,
		Name:             service.SystemDefaultGroupName,
		Status:           "inactive", // 第一期刻意先停用（service 层只导出了 StatusActive）
		SubscriptionType: service.SubscriptionTypeStandard,
		IsSystemDefault:  true,
	}
	cheap := service.Group{
		ID:               12,
		Name:             "Claude-便宜线",
		Platform:         service.PlatformAnthropic,
		Status:           service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard,
		RateMultiplier:   1.5,
		ModelRateMultipliers: map[string]float64{
			"claude-fable-5-2": 0.15,
		},
		ModelAllowlist: service.GroupModelAllowlist{Enabled: true, Models: []string{"claude-fable-5-2"}},
	}
	expensive := service.Group{
		ID:               13,
		Name:             "Claude-贵线",
		Platform:         service.PlatformAnthropic,
		Status:           service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard,
		RateMultiplier:   0.9,
		ModelAllowlist:   service.GroupModelAllowlist{Enabled: true, Models: []string{"claude-fable-5-2"}},
	}
	// 订阅分组不进候选（订阅是另一套额度口径）
	subscription := service.Group{
		ID:               14,
		Name:             "月卡分组",
		Status:           service.StatusActive,
		SubscriptionType: service.SubscriptionTypeSubscription,
	}
	// 白名单里没有 fable 的分组：出现在 candidates 里，但不在 order 里
	opusOnly := service.Group{
		ID:               15,
		Name:             "只卖 opus",
		Status:           service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard,
		ModelAllowlist:   service.GroupModelAllowlist{Enabled: true, Models: []string{"claude-opus-*"}},
	}

	stub := &stubAdminService{groups: []service.Group{umbrella, cheap, expensive, subscription, opusOnly}}
	router := gin.New()
	h := NewGroupHandler(stub, nil, nil)
	router.GET("/groups/:id/member-routing-preview", h.GetMemberRoutingPreview)

	decode := func(rec *httptest.ResponseRecorder) map[string]any {
		var body map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		data, ok := body["data"].(map[string]any)
		require.True(t, ok, "response should carry a data object")
		return data
	}
	orderOf := func(data map[string]any) []map[string]any {
		raw, ok := data["order"].([]any)
		require.True(t, ok)
		out := make([]map[string]any, 0, len(raw))
		for _, item := range raw {
			entry, ok := item.(map[string]any)
			require.True(t, ok, "每个成员都是对象")
			out = append(out, entry)
		}
		return out
	}

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/groups/100/member-routing-preview?model=claude-fable-5-2", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	data := decode(rec)
	require.Equal(t, "claude-fable-5-2", data["model"])
	require.Equal(t, service.GroupStrategyLowestRate, data["strategy"])
	// 成员（先按"余额计费+公开+启用"筛，再按模型平台收窄）= 便宜线 + 贵线。
	// 「只卖 opus」那个是 openai 平台、白名单也没点名 fable → 被平台收窄掉了。
	require.Equal(t, float64(2), data["member_count"])
	candidates, ok := data["candidates"].([]any)
	require.True(t, ok, "candidates 必须是数组")
	for _, candidate := range candidates {
		item, ok := candidate.(map[string]any)
		require.True(t, ok, "每个候选都是对象")
		require.NotEqual(t, float64(15), item["GroupID"], "只卖 opus 的分组不该出现在 claude-fable-5-2 的候选里")
	}

	order := orderOf(data)
	require.Len(t, order, 2)
	// 默认低倍率优先：0.15 的便宜线排第一
	require.Equal(t, float64(12), order[0]["GroupID"])
	require.Equal(t, 0.15, order[0]["RateMultiplier"])
	require.Equal(t, float64(13), order[1]["GroupID"])

	// 高倍率优先则反过来
	recHigh := httptest.NewRecorder()
	router.ServeHTTP(recHigh, httptest.NewRequest(http.MethodGet, "/groups/100/member-routing-preview?model=claude-fable-5-2&strategy=highest_rate", nil))
	highOrder := orderOf(decode(recHigh))
	require.Len(t, highOrder, 2)
	require.Equal(t, float64(13), highOrder[0]["GroupID"])
}

func TestGroupHandler_MemberRoutingPreview_RejectsBadInput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &stubAdminService{groups: []service.Group{{ID: 5, Name: "普通分组", Status: service.StatusActive}}}
	router := gin.New()
	h := NewGroupHandler(stub, nil, nil)
	router.GET("/groups/:id/member-routing-preview", h.GetMemberRoutingPreview)

	// 不是「全部分组」→ 400（避免有人拿普通分组当聚合分组用）
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/groups/5/member-routing-preview?model=claude-fable-5-2", nil))
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// 缺 model 参数 → 400（不能拿一个空模型去猜路由）
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/groups/5/member-routing-preview", nil))
	require.Equal(t, http.StatusBadRequest, rec2.Code)
}
