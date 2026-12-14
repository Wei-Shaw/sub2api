//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// 「全部分组」的聚合口径（2026-11-13 主人要求）：
//   - 收：余额计费(standard) + 公开(非专属) + active
//   - 不收：订阅型、专属(不公开)、停用、它自己、另一个系统默认分组
func TestSystemDefaultGroupMembers_FiltersByBillingAndVisibility(t *testing.T) {
	umbrellaID := int64(100)
	candidates := []Group{
		{ID: 1, Name: "余额公开A", SubscriptionType: SubscriptionTypeStandard, Status: StatusActive},
		{ID: 2, Name: "余额公开B（空订阅类型按余额算）", SubscriptionType: "", Status: StatusActive},
		{ID: 3, Name: "订阅分组", SubscriptionType: SubscriptionTypeSubscription, Status: StatusActive},
		{ID: 4, Name: "专属分组", SubscriptionType: SubscriptionTypeStandard, Status: StatusActive, IsExclusive: true},
		{ID: 5, Name: "停用分组", SubscriptionType: SubscriptionTypeStandard, Status: "inactive"},
		{ID: umbrellaID, Name: SystemDefaultGroupName, SubscriptionType: SubscriptionTypeStandard, Status: StatusActive, IsSystemDefault: true},
		{ID: 6, Name: "另一个系统默认分组", SubscriptionType: SubscriptionTypeStandard, Status: StatusActive, IsSystemDefault: true},
		{ID: 0, Name: "没有 ID 的脏数据", SubscriptionType: SubscriptionTypeStandard, Status: StatusActive},
	}

	members := SystemDefaultGroupMembers(candidates, umbrellaID)
	require.Equal(t, []int64{1, 2}, []int64{members[0].ID, members[1].ID})

	// 保持传入顺序，且返回的是副本语义（调用方改成员不会影响入参）
	require.Len(t, members, 2)
	require.Nil(t, SystemDefaultGroupMembers(nil, umbrellaID))
	require.Empty(t, SystemDefaultGroupMembers([]Group{}, umbrellaID))
}

// 拿不到全部分组自己的 ID 时（冷启动扫描/单测），只按 is_system_default 排除自己。
func TestSystemDefaultGroupMembers_WithoutUmbrellaID(t *testing.T) {
	candidates := []Group{
		{ID: 11, Name: "余额公开", SubscriptionType: SubscriptionTypeStandard, Status: StatusActive},
		{ID: 12, Name: SystemDefaultGroupName, SubscriptionType: SubscriptionTypeStandard, Status: StatusActive, IsSystemDefault: true},
	}
	members := SystemDefaultGroupMembers(candidates, 0)
	require.Len(t, members, 1)
	require.Equal(t, int64(11), members[0].ID)
}

// 认证缓存快照必须带上「系统默认分组」标记：网关靠它决定"这把钥匙要自己挑成员分组"，
// 漏了就会把全部分组当成普通 composite 分组去调度。
func TestSystemDefaultGroup_SnapshotRoundTrip(t *testing.T) {
	apiKey := &APIKey{
		User: &User{ID: 1, Status: StatusActive, Role: RoleUser},
		Group: &Group{
			ID:              100,
			Name:            SystemDefaultGroupName,
			IsSystemDefault: true,
			RateMultiplier:  1.0,
		},
	}
	svc := &APIKeyService{}

	snapshot := svc.snapshotFromAPIKey(context.Background(), apiKey)
	require.NotNil(t, snapshot)
	require.NotNil(t, snapshot.Group)
	require.True(t, snapshot.Group.IsSystemDefault)

	restored := svc.snapshotToAPIKey("k", snapshot)
	require.NotNil(t, restored.Group)
	require.True(t, restored.Group.IsSystemDefault)

	// 普通分组不能被误标成系统默认分组
	ordinary := &APIKey{User: &User{ID: 1, Status: StatusActive}, Group: &Group{ID: 5, RateMultiplier: 1}}
	ordinarySnapshot := svc.snapshotFromAPIKey(context.Background(), ordinary)
	require.False(t, ordinarySnapshot.Group.IsSystemDefault)
}
