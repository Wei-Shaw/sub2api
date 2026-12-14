package service

import (
	"context"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	gocache "github.com/patrickmn/go-cache"
	"golang.org/x/sync/singleflight"
)

type userGroupRateResolver struct {
	repo         UserGroupRateRepository
	cache        *gocache.Cache
	cacheTTL     time.Duration
	sf           *singleflight.Group
	logComponent string
}

func newUserGroupRateResolver(repo UserGroupRateRepository, cache *gocache.Cache, cacheTTL time.Duration, sf *singleflight.Group, logComponent string) *userGroupRateResolver {
	if cacheTTL <= 0 {
		cacheTTL = defaultUserGroupRateCacheTTL
	}
	if cache == nil {
		cache = gocache.New(cacheTTL, time.Minute)
	}
	if logComponent == "" {
		logComponent = "service.gateway"
	}
	if sf == nil {
		sf = &singleflight.Group{}
	}

	return &userGroupRateResolver{
		repo:         repo,
		cache:        cache,
		cacheTTL:     cacheTTL,
		sf:           sf,
		logComponent: logComponent,
	}
}

// userGroupRateCacheEntry 缓存里存的东西：**只存"用户在这个分组上的专属倍率"**，不存最终结果。
//
// 【2026-11-17 修】原来缓存的是"算好的倍率"，可那个值里含**逐模型倍率**（同一分组、不同模型不一样）。
// 于是同一用户几秒内先调 A 模型、再调 B 模型，第二条会命中缓存沿用 A 的倍率（实测：先 fable 0.15，
// 后 sonnet 也被记成 0.15，应为 0.02）。现在缓存只表达"用户有没有专属倍率"：
//   · 有专属 → 用它（与模型无关，缓存正确）
//   · 没有   → 每次都用调用方给的默认值（含逐模型倍率），不再被上一次的模型污染
type userGroupRateCacheEntry struct {
	hasOverride bool
	multiplier  float64
}

// apply 把"用户专属倍率"应用到本次的默认值上。
func (e userGroupRateCacheEntry) apply(groupDefaultMultiplier float64) float64 {
	if e.hasOverride {
		return e.multiplier
	}
	return groupDefaultMultiplier
}

// lookupCache 读缓存；类型不对（老格式/脏数据）一律当作未命中，与旧行为一致。
func (r *userGroupRateResolver) lookupCache(key string) (userGroupRateCacheEntry, bool) {
	if r == nil || r.cache == nil {
		return userGroupRateCacheEntry{}, false
	}
	cached, ok := r.cache.Get(key)
	if !ok {
		return userGroupRateCacheEntry{}, false
	}
	entry, ok := cached.(userGroupRateCacheEntry)
	return entry, ok
}

func (r *userGroupRateResolver) Resolve(ctx context.Context, userID, groupID int64, groupDefaultMultiplier float64) float64 {
	if r == nil || userID <= 0 || groupID <= 0 {
		return groupDefaultMultiplier
	}

	key := fmt.Sprintf("%d:%d", userID, groupID)
	if entry, ok := r.lookupCache(key); ok {
		userGroupRateCacheHitTotal.Add(1)
		return entry.apply(groupDefaultMultiplier)
	}
	if r.repo == nil {
		return groupDefaultMultiplier
	}
	userGroupRateCacheMissTotal.Add(1)

	value, err, shared := r.sf.Do(key, func() (any, error) {
		if entry, ok := r.lookupCache(key); ok {
			userGroupRateCacheHitTotal.Add(1)
			return entry, nil
		}

		userGroupRateCacheLoadTotal.Add(1)
		userRate, repoErr := r.repo.GetByUserAndGroup(ctx, userID, groupID)
		if repoErr != nil {
			return nil, repoErr
		}

		entry := userGroupRateCacheEntry{}
		if userRate != nil {
			entry.hasOverride = true
			entry.multiplier = *userRate
		}
		if r.cache != nil {
			r.cache.Set(key, entry, r.cacheTTL)
		}
		return entry, nil
	})
	if shared {
		userGroupRateCacheSFSharedTotal.Add(1)
	}
	if err != nil {
		userGroupRateCacheFallbackTotal.Add(1)
		logger.LegacyPrintf(r.logComponent, "get user group rate failed, fallback to group default: user=%d group=%d err=%v", userID, groupID, err)
		return groupDefaultMultiplier
	}

	entry, ok := value.(userGroupRateCacheEntry)
	if !ok {
		userGroupRateCacheFallbackTotal.Add(1)
		return groupDefaultMultiplier
	}
	return entry.apply(groupDefaultMultiplier)
}
