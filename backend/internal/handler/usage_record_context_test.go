package handler

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// 2026-11-16：记用量前的"上下文白名单拷贝"原来只带 ClientRequestID/RequestID，
// 导致「全部分组」在 OpenAI 链路记账时拿不到成员分组 → 倍率退化成全部分组自己（实测 gpt-5.6-terra 记成 1）。
// 这条用例锁住：计费需要的两样（路由选项 + 分组）必须穿过这次拷贝。
func TestUsageRecordContextKeepsSystemDefaultRouting(t *testing.T) {
	member := service.Group{ID: 10, Name: "codex-官方0.1折", Platform: service.PlatformOpenAI, RateMultiplier: 0.01}
	umbrella := &service.Group{ID: 44, Name: service.SystemDefaultGroupName, Platform: service.PlatformComposite, IsSystemDefault: true, RateMultiplier: 1}
	options := service.SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: service.GroupStrategyLowestRate, Members: []service.Group{member}}

	parent := context.Background()
	parent = context.WithValue(parent, ctxkey.SystemDefaultRouting, options)
	parent = context.WithValue(parent, ctxkey.Group, umbrella)
	parent = context.WithValue(parent, ctxkey.RequestID, "req-1")

	merged := usageRecordContext(parent, context.Background())

	got, ok := merged.Value(ctxkey.SystemDefaultRouting).(service.SystemDefaultRoutingOptions)
	require.True(t, ok, "路由选项必须带过去，否则计费拿不到成员分组")
	require.Len(t, got.Members, 1)
	require.Equal(t, int64(10), got.Members[0].ID)

	group, ok := merged.Value(ctxkey.Group).(*service.Group)
	require.True(t, ok)
	require.Equal(t, int64(44), group.ID)
	require.Equal(t, "req-1", merged.Value(ctxkey.RequestID))
}
