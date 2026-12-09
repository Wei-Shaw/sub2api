package service

import (
	"context"
	"testing"
	"time"

	gocache "github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/require"
)

type userGroupRateResolverRepoStub struct {
	UserGroupRateRepository

	rate  *float64
	err   error
	calls int
}

func (s *userGroupRateResolverRepoStub) GetByUserAndGroup(ctx context.Context, userID, groupID int64) (*float64, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return s.rate, nil
}

func TestNewUserGroupRateResolver_Defaults(t *testing.T) {
	resolver := newUserGroupRateResolver(nil, nil, 0, nil, "")

	require.NotNil(t, resolver)
	require.NotNil(t, resolver.cache)
	require.Equal(t, defaultUserGroupRateCacheTTL, resolver.cacheTTL)
	require.NotNil(t, resolver.sf)
	require.Equal(t, "service.gateway", resolver.logComponent)
}

func TestUserGroupRateResolverResolve_FallbackForNilResolverAndInvalidIDs(t *testing.T) {
	var nilResolver *userGroupRateResolver
	require.Equal(t, 1.4, nilResolver.Resolve(context.Background(), 101, 202, 1.4))

	resolver := newUserGroupRateResolver(nil, nil, time.Second, nil, "service.test")
	require.Equal(t, 1.4, resolver.Resolve(context.Background(), 0, 202, 1.4))
	require.Equal(t, 1.4, resolver.Resolve(context.Background(), 101, 0, 1.4))
}

func TestUserGroupRateResolverResolve_InvalidCacheEntryLoadsRepoAndCaches(t *testing.T) {
	resetGatewayHotpathStatsForTest()

	rate := 1.7
	repo := &userGroupRateResolverRepoStub{rate: &rate}
	cache := gocache.New(time.Minute, time.Minute)
	cache.Set("101:202", "bad-cache", time.Minute)
	resolver := newUserGroupRateResolver(repo, cache, time.Minute, nil, "service.test")

	got := resolver.Resolve(context.Background(), 101, 202, 1.2)
	require.Equal(t, rate, got)
	require.Equal(t, 1, repo.calls)

	// 【2026-11-17】缓存里现在存的是"用户专属倍率"（不是算好的最终值）：
	// 这样"没有专属倍率"的分组，每次都会用调用方给的默认值（含逐模型倍率），不会被上一条请求污染。
	cached, ok := cache.Get("101:202")
	require.True(t, ok)
	entry, ok := cached.(userGroupRateCacheEntry)
	require.True(t, ok)
	require.True(t, entry.hasOverride)
	require.Equal(t, rate, entry.multiplier)

	hit, miss, load, _, fallback := GatewayUserGroupRateCacheStats()
	require.Equal(t, int64(0), hit)
	require.Equal(t, int64(1), miss)
	require.Equal(t, int64(1), load)
	require.Equal(t, int64(0), fallback)
}

func TestGatewayServiceGetUserGroupRateMultiplier_FallbacksAndUsesExistingResolver(t *testing.T) {
	var nilSvc *GatewayService
	require.Equal(t, 1.3, nilSvc.getUserGroupRateMultiplier(context.Background(), 101, 202, 1.3))

	rate := 1.9
	repo := &userGroupRateResolverRepoStub{rate: &rate}
	resolver := newUserGroupRateResolver(repo, nil, time.Minute, nil, "service.gateway")
	svc := &GatewayService{userGroupRateResolver: resolver}

	got := svc.getUserGroupRateMultiplier(context.Background(), 101, 202, 1.2)
	require.Equal(t, rate, got)
	require.Equal(t, 1, repo.calls)
}

// 2026-11-17 修：同一用户、同一分组、不同模型（默认倍率不同）连续解析时，第二条不能被第一条污染。
// 复现场景：先调 claude-fable-5-2（#19 逐模型 0.15）→ 紧接着调 claude-sonnet-5（#19 统一 0.02）。
func TestUserGroupRateResolverResolve_DefaultIsNotCachedAcrossModels(t *testing.T) {
	resetGatewayHotpathStatsForTest()

	// 用户在这个分组上没有专属倍率 → 缓存里只会有"无专属"的标记
	repo := &userGroupRateResolverRepoStub{}
	cache := gocache.New(time.Minute, time.Minute)
	resolver := newUserGroupRateResolver(repo, cache, time.Minute, nil, "service.test")
	ctx := context.Background()

	first := resolver.Resolve(ctx, 101, 202, 0.15) // fable 的默认值（逐模型倍率）
	require.InDelta(t, 0.15, first, 1e-9)

	second := resolver.Resolve(ctx, 101, 202, 0.02) // sonnet 的默认值（分组统一倍率）
	require.InDelta(t, 0.02, second, 1e-9, "第二条不能被第一条的 0.15 污染")

	third := resolver.Resolve(ctx, 101, 202, 0.15)
	require.InDelta(t, 0.15, third, 1e-9, "来回切换也都要各算各的")

	// 库只查了一次（缓存仍然在省数据库查询），只是"默认值"不再被缓存
	require.Equal(t, 1, repo.calls)
}

// 有专属倍率时：缓存仍然生效、且与模型无关（缓存正确，不该被改坏）
func TestUserGroupRateResolverResolve_UserOverrideStillCachedAndModelAgnostic(t *testing.T) {
	resetGatewayHotpathStatsForTest()

	rate := 0.5
	repo := &userGroupRateResolverRepoStub{rate: &rate}
	cache := gocache.New(time.Minute, time.Minute)
	resolver := newUserGroupRateResolver(repo, cache, time.Minute, nil, "service.test")
	ctx := context.Background()

	require.InDelta(t, 0.5, resolver.Resolve(ctx, 7, 9, 0.15), 1e-9)
	require.InDelta(t, 0.5, resolver.Resolve(ctx, 7, 9, 0.02), 1e-9, "专属倍率与模型无关，两个模型都该用 0.5")
	require.Equal(t, 1, repo.calls, "第二次应命中缓存，不再查库")
}

