//go:build unit

package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/stretchr/testify/require"
)

type concurrentRenewalUserSubRepo struct {
	userSubRepoNoop

	mu          sync.Mutex
	sub         *UserSubscription
	deleted     bool
	updateCalls int
	extendCalls int
}

func newConcurrentRenewalUserSubRepo(seed *UserSubscription) *concurrentRenewalUserSubRepo {
	cp := *seed
	if cp.ID == 0 {
		cp.ID = 1
	}
	return &concurrentRenewalUserSubRepo{sub: &cp}
}

func (r *concurrentRenewalUserSubRepo) cloneLocked() *UserSubscription {
	if r.sub == nil || r.deleted {
		return nil
	}
	cp := *r.sub
	if r.sub.DailyWindowStart != nil {
		t := *r.sub.DailyWindowStart
		cp.DailyWindowStart = &t
	}
	if r.sub.WeeklyWindowStart != nil {
		t := *r.sub.WeeklyWindowStart
		cp.WeeklyWindowStart = &t
	}
	if r.sub.MonthlyWindowStart != nil {
		t := *r.sub.MonthlyWindowStart
		cp.MonthlyWindowStart = &t
	}
	return &cp
}

func (r *concurrentRenewalUserSubRepo) GetByID(_ context.Context, id int64) (*UserSubscription, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted || r.sub == nil || r.sub.ID != id {
		return nil, ErrSubscriptionNotFound
	}
	return r.cloneLocked(), nil
}

func (r *concurrentRenewalUserSubRepo) GetByIDForUpdate(ctx context.Context, id int64) (*UserSubscription, error) {
	return r.GetByID(ctx, id)
}

func (r *concurrentRenewalUserSubRepo) GetByUserIDAndGroupID(_ context.Context, userID, groupID int64) (*UserSubscription, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted || r.sub == nil || r.sub.UserID != userID || r.sub.GroupID != groupID {
		return nil, ErrSubscriptionNotFound
	}
	return r.cloneLocked(), nil
}

func (r *concurrentRenewalUserSubRepo) GetActiveByUserIDAndGroupID(_ context.Context, userID, groupID int64) (*UserSubscription, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted || r.sub == nil || r.sub.UserID != userID || r.sub.GroupID != groupID || r.sub.Status != SubscriptionStatusActive {
		return nil, ErrSubscriptionNotFound
	}
	return r.cloneLocked(), nil
}

func (r *concurrentRenewalUserSubRepo) ExistsByUserIDAndGroupID(_ context.Context, userID, groupID int64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.deleted && r.sub != nil && r.sub.UserID == userID && r.sub.GroupID == groupID, nil
}

func (r *concurrentRenewalUserSubRepo) Update(_ context.Context, sub *UserSubscription) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted || r.sub == nil || sub == nil || r.sub.ID != sub.ID {
		return ErrSubscriptionNotFound
	}
	r.updateCalls++
	cp := *sub
	if sub.DailyWindowStart != nil {
		t := *sub.DailyWindowStart
		cp.DailyWindowStart = &t
	}
	if sub.WeeklyWindowStart != nil {
		t := *sub.WeeklyWindowStart
		cp.WeeklyWindowStart = &t
	}
	if sub.MonthlyWindowStart != nil {
		t := *sub.MonthlyWindowStart
		cp.MonthlyWindowStart = &t
	}
	r.sub = &cp
	return nil
}

func (r *concurrentRenewalUserSubRepo) ExtendExpiry(_ context.Context, id int64, newExpiresAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted || r.sub == nil || r.sub.ID != id {
		return ErrSubscriptionNotFound
	}
	r.extendCalls++
	r.sub.ExpiresAt = newExpiresAt
	return nil
}

func (r *concurrentRenewalUserSubRepo) UpdateStatus(_ context.Context, id int64, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted || r.sub == nil || r.sub.ID != id {
		return ErrSubscriptionNotFound
	}
	r.sub.Status = status
	return nil
}

func (r *concurrentRenewalUserSubRepo) UpdateNotes(_ context.Context, id int64, notes string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted || r.sub == nil || r.sub.ID != id {
		return ErrSubscriptionNotFound
	}
	r.sub.Notes = notes
	return nil
}

func (r *concurrentRenewalUserSubRepo) ResetDailyUsage(_ context.Context, id int64, _ *time.Time, newWindowStart time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted || r.sub == nil || r.sub.ID != id {
		return ErrSubscriptionNotFound
	}
	t := newWindowStart
	r.sub.DailyWindowStart = &t
	r.sub.DailyUsageUSD = 0
	return nil
}

func (r *concurrentRenewalUserSubRepo) IncrementUsage(_ context.Context, id int64, cost float64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted || r.sub == nil || r.sub.ID != id {
		return ErrSubscriptionNotFound
	}
	r.sub.DailyUsageUSD += cost
	r.sub.WeeklyUsageUSD += cost
	r.sub.MonthlyUsageUSD += cost
	return nil
}

func (r *concurrentRenewalUserSubRepo) Delete(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleted || r.sub == nil || r.sub.ID != id {
		return ErrSubscriptionNotFound
	}
	r.deleted = true
	return nil
}

type inMemorySubBillingCache struct {
	mu            sync.Mutex
	subs          map[string]*SubscriptionCacheData
	invalidations int
	publishes     int
	subscribers   []func(string)
}

func newInMemorySubBillingCache() *inMemorySubBillingCache {
	return &inMemorySubBillingCache{
		subs: make(map[string]*SubscriptionCacheData),
	}
}

func (c *inMemorySubBillingCache) subKey(userID, groupID int64) string {
	return subCacheKey(userID, groupID)
}

func (c *inMemorySubBillingCache) GetUserBalance(context.Context, int64) (float64, error) {
	return 0, errBillingCacheUnavailable
}
func (c *inMemorySubBillingCache) SetUserBalance(context.Context, int64, float64) error { return nil }
func (c *inMemorySubBillingCache) DeductUserBalance(context.Context, int64, float64) error {
	return nil
}
func (c *inMemorySubBillingCache) InvalidateUserBalance(context.Context, int64) error { return nil }

func (c *inMemorySubBillingCache) GetSubscriptionCache(_ context.Context, userID, groupID int64) (*SubscriptionCacheData, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.subs[c.subKey(userID, groupID)]
	if !ok || d == nil {
		return nil, errBillingCacheUnavailable
	}
	cp := *d
	return &cp, nil
}

func (c *inMemorySubBillingCache) SetSubscriptionCache(_ context.Context, userID, groupID int64, data *SubscriptionCacheData) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if data == nil {
		delete(c.subs, c.subKey(userID, groupID))
		return nil
	}
	cp := *data
	c.subs[c.subKey(userID, groupID)] = &cp
	return nil
}

func (c *inMemorySubBillingCache) UpdateSubscriptionUsage(_ context.Context, userID, groupID int64, cost float64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d, ok := c.subs[c.subKey(userID, groupID)]; ok && d != nil {
		d.DailyUsage += cost
		d.WeeklyUsage += cost
		d.MonthlyUsage += cost
	}
	return nil
}

func (c *inMemorySubBillingCache) InvalidateSubscriptionCache(_ context.Context, userID, groupID int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.invalidations++
	delete(c.subs, c.subKey(userID, groupID))
	return nil
}

func (c *inMemorySubBillingCache) GetAPIKeyRateLimit(context.Context, int64) (*APIKeyRateLimitCacheData, error) {
	return nil, errBillingCacheUnavailable
}
func (c *inMemorySubBillingCache) SetAPIKeyRateLimit(context.Context, int64, *APIKeyRateLimitCacheData) error {
	return nil
}
func (c *inMemorySubBillingCache) UpdateAPIKeyRateLimitUsage(context.Context, int64, float64) error {
	return nil
}
func (c *inMemorySubBillingCache) InvalidateAPIKeyRateLimit(context.Context, int64) error { return nil }
func (c *inMemorySubBillingCache) GetUserPlatformQuotaCache(context.Context, int64, string) (*UserPlatformQuotaCacheEntry, bool, error) {
	return nil, false, nil
}
func (c *inMemorySubBillingCache) SetUserPlatformQuotaCache(context.Context, int64, string, *UserPlatformQuotaCacheEntry, time.Duration) error {
	return nil
}
func (c *inMemorySubBillingCache) DeleteUserPlatformQuotaCache(context.Context, int64, string) error {
	return nil
}
func (c *inMemorySubBillingCache) IncrUserPlatformQuotaUsageCache(context.Context, int64, string, float64, time.Duration, bool) error {
	return nil
}
func (c *inMemorySubBillingCache) PopDirtyUserPlatformQuotaKeys(context.Context, int) ([]UserPlatformQuotaKey, error) {
	return nil, nil
}
func (c *inMemorySubBillingCache) ReaddDirtyUserPlatformQuotaKeys(context.Context, []UserPlatformQuotaKey) error {
	return nil
}
func (c *inMemorySubBillingCache) BatchGetUserPlatformQuotaCache(context.Context, []UserPlatformQuotaKey) ([]*UserPlatformQuotaCacheEntry, error) {
	return nil, nil
}
func (c *inMemorySubBillingCache) PublishSubscriptionCacheInvalidation(_ context.Context, key string) error {
	c.mu.Lock()
	c.publishes++
	subs := append([]func(string){}, c.subscribers...)
	c.mu.Unlock()
	for _, fn := range subs {
		fn(key)
	}
	return nil
}
func (c *inMemorySubBillingCache) SubscribeSubscriptionCacheInvalidation(_ context.Context, handler func(string)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subscribers = append(c.subscribers, handler)
	return nil
}

// T1 & T2: 1 天日卡（daily=100, monthly=100）跨零点累计刷满 $100.03，在未满 24h（剩 3.5h）时复购第 2 张日卡：
//   - T1: 立即以当前时刻重开 1 天新周期并清零日/周/月已用额度，当场恢复满额可用；
//   - T2: 新开的第 2 张日卡继续保持 HasOneTimeDailyQuota()==true，再次跨过次日 00:00 绝不额外刷新白送第 3 份配额（修 #3362）。
func TestSubscriptionExhaustedRenewal_T1_T2_DailyCardResetsImmediatelyAndKeepsOneTimeQuota(t *testing.T) {
	loc := timezone.Location()
	firstBuy := time.Date(2026, 12, 31, 16, 28, 7, 0, loc)
	firstDailyAnchor := timezone.StartOfDay(firstBuy)
	secondBuy := time.Date(2027, 1, 1, 12, 51, 26, 0, loc) // 距原到期 16:28 还剩 3 小时 37 分

	group := &Group{
		ID:               233,
		Status:           payment.EntityStatusActive,
		SubscriptionType: SubscriptionTypeSubscription,
		DailyLimitUSD:    floatPtr(100),
		MonthlyLimitUSD:  floatPtr(100),
	}
	repo := newConcurrentRenewalUserSubRepo(&UserSubscription{
		ID:                 36,
		UserID:             150,
		GroupID:            233,
		StartsAt:           firstBuy,
		ExpiresAt:          firstBuy.AddDate(0, 0, 1),
		Status:             SubscriptionStatusActive,
		DailyWindowStart:   &firstDailyAnchor,
		WeeklyWindowStart:  &firstBuy,
		MonthlyWindowStart: &firstBuy,
		DailyUsageUSD:      100.0303,
		WeeklyUsageUSD:     100.0303,
		MonthlyUsageUSD:    100.0303,
		Notes:              "payment order 157",
	})
	svc := NewSubscriptionService(&subscriptionGroupRepoStub{group: group}, repo, nil, nil, nil)
	now := secondBuy
	svc.now = func() time.Time { return now }

	// 耗尽状态下允许下单续购
	require.NoError(t, svc.ValidateRenewalEligibility(context.Background(), 150, group, 1))

	renewed, isExtend, err := svc.AssignOrExtendSubscription(context.Background(), &AssignSubscriptionInput{
		UserID:       150,
		GroupID:      233,
		ValidityDays: 1,
		Notes:        "payment order 161",
	})
	require.NoError(t, err)
	require.True(t, isExtend)
	require.Equal(t, 1, repo.updateCalls)
	require.Equal(t, 0, repo.extendCalls, "已耗尽的日卡复购必须重开周期，不能只调 ExtendExpiry")

	require.Equal(t, secondBuy, renewed.StartsAt)
	require.Equal(t, secondBuy.AddDate(0, 0, 1), renewed.ExpiresAt)
	require.True(t, renewed.HasOneTimeDailyQuota(), "重开后必须继续保持一次性日卡属性")
	require.Zero(t, renewed.DailyUsageUSD)
	require.Zero(t, renewed.WeeklyUsageUSD)
	require.Zero(t, renewed.MonthlyUsageUSD)
	require.Equal(t, "payment order 157\npayment order 161", renewed.Notes)

	_, err = svc.ValidateAndCheckLimits(renewed, group)
	require.NoError(t, err, "复购后应立即放行请求")

	// T2: 第 2 张卡当天先用 $40，随后跨过 2027-01-02 00:05 零点，绝不能清零已用 $40
	require.NoError(t, repo.IncrementUsage(context.Background(), 36, 40.0))
	now = time.Date(2027, 1, 2, 0, 5, 0, 0, loc)
	subAfterMidnight, err := repo.GetByID(context.Background(), 36)
	require.NoError(t, err)
	require.NoError(t, svc.CheckAndResetWindows(context.Background(), subAfterMidnight))
	require.Equal(t, 40.0, subAfterMidnight.DailyUsageUSD, "一次性日卡跨零点不得刷新日已用额度")

	// 再用 $60.01 越过 $100 上限后，ValidateAndCheckLimits 应准确返回 ErrDailyLimitExceeded
	require.NoError(t, repo.IncrementUsage(context.Background(), 36, 60.01))
	subExhaustedAgain, err := repo.GetByID(context.Background(), 36)
	require.NoError(t, err)
	_, err = svc.ValidateAndCheckLimits(subExhaustedAgain, group)
	require.ErrorIs(t, err, ErrDailyLimitExceeded)
}

// T3: 总额度月卡（30天, 无日限, monthly=1500）在第 10 天提前刷满 $1500 后复购，立即重开 30 天满血周期（修 #2948）。
func TestSubscriptionExhaustedRenewal_T3_TotalQuotaMonthlyCardEarlyExhaustionResetsTerm(t *testing.T) {
	loc := timezone.Location()
	start := time.Date(2027, 1, 1, 10, 0, 0, 0, loc)
	renewAt := start.AddDate(0, 0, 10) // 第 10 天提前用完

	group := &Group{
		ID:               237,
		Status:           payment.EntityStatusActive,
		SubscriptionType: SubscriptionTypeSubscription,
		MonthlyLimitUSD:  floatPtr(1500),
	}
	repo := newConcurrentRenewalUserSubRepo(&UserSubscription{
		ID:                 50,
		UserID:             300,
		GroupID:            237,
		StartsAt:           start,
		ExpiresAt:          start.AddDate(0, 0, 30),
		Status:             SubscriptionStatusActive,
		MonthlyWindowStart: &start,
		MonthlyUsageUSD:    1500.00,
	})
	svc := NewSubscriptionService(&subscriptionGroupRepoStub{group: group}, repo, nil, nil, nil)
	svc.now = func() time.Time { return renewAt }

	require.NoError(t, svc.ValidateRenewalEligibility(context.Background(), 300, group, 30))

	renewed, _, err := svc.AssignOrExtendSubscription(context.Background(), &AssignSubscriptionInput{
		UserID:       300,
		GroupID:      237,
		ValidityDays: 30,
		Notes:        "order-monthly-2",
	})
	require.NoError(t, err)
	require.Equal(t, renewAt, renewed.StartsAt)
	require.Equal(t, renewAt.AddDate(0, 0, 30), renewed.ExpiresAt)
	require.Zero(t, renewed.MonthlyUsageUSD)
	require.NotNil(t, renewed.MonthlyWindowStart)
	require.Equal(t, renewAt, *renewed.MonthlyWindowStart)
}

// T4 & T5: 按日释放月卡（30天, daily=100, monthly=3000）：
//   - T4: 第 5 天仅刷满当日 $100（月累计 $500，明天 0 点还会自动释放日额度）时提前续费 30 天 → 只顺延 ExpiresAt (+30天)，绝不吞剩余 25 天；
//   - T5: 第 29 天提前刷满整月总限 $3000（或最后一天在过期前再无 0 点重置时刷满当日 $100）→ 立即重开新 30 天满额周期。
func TestSubscriptionExhaustedRenewal_T4_T5_MultiDayDailyCapMonthlyCardPreservesOrResetsAccurately(t *testing.T) {
	loc := timezone.Location()
	start := time.Date(2027, 1, 1, 14, 0, 0, 0, loc)
	day5 := time.Date(2027, 1, 5, 18, 0, 0, 0, loc)
	day5Anchor := timezone.StartOfDay(day5)

	group := &Group{
		ID:               235,
		Status:           payment.EntityStatusActive,
		SubscriptionType: SubscriptionTypeSubscription,
		DailyLimitUSD:    floatPtr(100),
		MonthlyLimitUSD:  floatPtr(3000),
	}
	repo := newConcurrentRenewalUserSubRepo(&UserSubscription{
		ID:                 60,
		UserID:             400,
		GroupID:            235,
		StartsAt:           start,
		ExpiresAt:          start.AddDate(0, 0, 30),
		Status:             SubscriptionStatusActive,
		DailyWindowStart:   &day5Anchor,
		MonthlyWindowStart: &start,
		DailyUsageUSD:      100.0,
		MonthlyUsageUSD:    500.0,
	})
	svc := NewSubscriptionService(&subscriptionGroupRepoStub{group: group}, repo, nil, nil, nil)
	svc.now = func() time.Time { return day5 }

	// T4: 第 5 天当日满、整月未满 → 顺延 30 天，不吞剩余 25 天
	require.NoError(t, svc.ValidateRenewalEligibility(context.Background(), 400, group, 30))
	extended, _, err := svc.AssignOrExtendSubscription(context.Background(), &AssignSubscriptionInput{
		UserID:       400,
		GroupID:      235,
		ValidityDays: 30,
		Notes:        "early-extend",
	})
	require.NoError(t, err)
	require.Equal(t, 0, repo.updateCalls)
	require.Equal(t, 1, repo.extendCalls)
	require.Equal(t, start, extended.StartsAt, "不得重置周期起点吞掉剩余 25 天")
	require.Equal(t, start.AddDate(0, 0, 60), extended.ExpiresAt)
	require.Equal(t, 500.0, extended.MonthlyUsageUSD)

	// T5-a: 在单月周期第 29 天刷满整月 $3000（且原 ExpiresAt=start+30d 前无新月窗口）→ 立即重开新周期
	day29 := start.AddDate(0, 0, 28)
	day29Anchor := timezone.StartOfDay(day29)
	repoMonthlyFull := newConcurrentRenewalUserSubRepo(&UserSubscription{
		ID:                 61,
		UserID:             401,
		GroupID:            235,
		StartsAt:           start,
		ExpiresAt:          start.AddDate(0, 0, 30),
		Status:             SubscriptionStatusActive,
		DailyWindowStart:   &day29Anchor,
		MonthlyWindowStart: &start,
		DailyUsageUSD:      80.0,
		MonthlyUsageUSD:    3000.0,
	})
	svc2 := NewSubscriptionService(&subscriptionGroupRepoStub{group: group}, repoMonthlyFull, nil, nil, nil)
	svc2.now = func() time.Time { return day29 }
	resetSub, _, err := svc2.AssignOrExtendSubscription(context.Background(), &AssignSubscriptionInput{
		UserID:       401,
		GroupID:      235,
		ValidityDays: 30,
	})
	require.NoError(t, err)
	require.Equal(t, day29, resetSub.StartsAt)
	require.Equal(t, day29.AddDate(0, 0, 30), resetSub.ExpiresAt)
	require.Zero(t, resetSub.MonthlyUsageUSD)
	require.Zero(t, resetSub.DailyUsageUSD)

	// T5-b: 最后一天 12:00（距当天 14:00 到期只剩 2 小时，早于次日 0 点）刷满最后一天日限 $100 → 立即重开新周期
	finalDayNoon := start.AddDate(0, 0, 30).Add(-2 * time.Hour)
	finalDayAnchor := timezone.StartOfDay(finalDayNoon)
	repoFinalDay := newConcurrentRenewalUserSubRepo(&UserSubscription{
		ID:                 62,
		UserID:             402,
		GroupID:            235,
		StartsAt:           start,
		ExpiresAt:          start.AddDate(0, 0, 30),
		Status:             SubscriptionStatusActive,
		DailyWindowStart:   &finalDayAnchor,
		MonthlyWindowStart: &start,
		DailyUsageUSD:      100.0,
		MonthlyUsageUSD:    2100.0,
	})
	svc3 := NewSubscriptionService(&subscriptionGroupRepoStub{group: group}, repoFinalDay, nil, nil, nil)
	svc3.now = func() time.Time { return finalDayNoon }
	resetFinal, _, err := svc3.AssignOrExtendSubscription(context.Background(), &AssignSubscriptionInput{
		UserID:       402,
		GroupID:      235,
		ValidityDays: 30,
	})
	require.NoError(t, err)
	require.Equal(t, finalDayNoon, resetFinal.StartsAt)
	require.Zero(t, resetFinal.DailyUsageUSD)
	require.Zero(t, resetFinal.MonthlyUsageUSD)
}

// T6: 跨 00:00 懒刷新临界态：多日日限卡昨天刷满 $100，今天 00:01 尚未发过 API 请求（DB 仍残留昨日 daily_usage=100），
// 但今天晚些时候（如今日 14:00）才到期。此时续费必须先归一化识别出今日实际已用为 0（并未耗尽），正常顺延而不误吞今日剩余额度。
func TestSubscriptionExhaustedRenewal_T6_UnflushedMidnightWindowNormalizesBeforeDecision(t *testing.T) {
	loc := timezone.Location()
	start := time.Date(2027, 1, 1, 14, 0, 0, 0, loc)
	yesterdayAnchor := timezone.StartOfDay(time.Date(2027, 1, 2, 12, 0, 0, 0, loc))
	justAfterMidnight := time.Date(2027, 1, 3, 0, 1, 0, 0, loc) // 距 01-03 14:00 到期还有 14 小时，且已跨过 0 点

	group := &Group{
		ID:               235,
		Status:           payment.EntityStatusActive,
		SubscriptionType: SubscriptionTypeSubscription,
		DailyLimitUSD:    floatPtr(100),
	}
	sub := &UserSubscription{
		ID:               70,
		UserID:           500,
		GroupID:          235,
		StartsAt:         start,
		ExpiresAt:        start.AddDate(0, 0, 2), // 2 天卡，01-03 14:00 到期
		Status:           SubscriptionStatusActive,
		DailyWindowStart: &yesterdayAnchor,
		DailyUsageUSD:    100.0, // 昨日残留值，尚未被懒维护清零
	}
	require.False(t, sub.IsQuotaExhaustedForCurrentTerm(group, justAfterMidnight), "跨 0 点后今日尚有 $100 新日额度，不能误判为已耗尽")
}

// T7: 浮点数与精确边界：$99.999999 视为未耗尽（阻止提前叠加 1 天日卡）；刚好 $100.000000 与 $100.03 均视为已耗尽（与 BillingCacheService >= 严格一致）。
func TestSubscriptionExhaustedRenewal_T7_ExactLimitBoundary(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	start := now.Add(-4 * time.Hour)
	group := &Group{
		ID:               233,
		Status:           payment.EntityStatusActive,
		SubscriptionType: SubscriptionTypeSubscription,
		DailyLimitUSD:    floatPtr(100),
		MonthlyLimitUSD:  floatPtr(100),
	}

	almost := &UserSubscription{
		Status:          SubscriptionStatusActive,
		StartsAt:        start,
		ExpiresAt:       start.AddDate(0, 0, 1),
		DailyUsageUSD:   99.999999,
		MonthlyUsageUSD: 99.999999,
	}
	require.False(t, almost.IsQuotaExhaustedForCurrentTerm(group, now))
	blocked, _ := almost.BlocksEarlyRenewal(group, 1, now)
	require.True(t, blocked)

	exact := &UserSubscription{
		Status:          SubscriptionStatusActive,
		StartsAt:        start,
		ExpiresAt:       start.AddDate(0, 0, 1),
		DailyUsageUSD:   100.000000,
		MonthlyUsageUSD: 100.000000,
	}
	require.True(t, exact.IsQuotaExhaustedForCurrentTerm(group, now))
	blocked, _ = exact.BlocksEarlyRenewal(group, 1, now)
	require.False(t, blocked)
}

// T8: 未用完额度的 1 天日卡（仅用 $30.40，剩 $69.60）：
//   - 创建支付订单前置拦截返回 409 SUBSCRIPTION_QUOTA_NOT_EXHAUSTED 且 metadata.remaining == "69.60"；
//   - 兑换日卡兑换码前置拦截返回 409，且不消耗兑换码、不增加失败爆破计数；
//   - 对照组：30 天总额度月卡（monthly=1500）未用完时提前续费 30 天正常放行（因为第 31 天会自动滚入下一月窗口）。
func TestSubscriptionExhaustedRenewal_T8_EarlyRenewalGuardOnOrderAndRedeem(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2027, 1, 1, 13, 0, 0, 0, time.UTC)
	start := now.Add(-5 * time.Hour)

	dailyGroup := &Group{
		ID:               233,
		Status:           payment.EntityStatusActive,
		SubscriptionType: SubscriptionTypeSubscription,
		DailyLimitUSD:    floatPtr(100),
		MonthlyLimitUSD:  floatPtr(100),
	}
	subRepo := newConcurrentRenewalUserSubRepo(&UserSubscription{
		ID:                 80,
		UserID:             600,
		GroupID:            233,
		StartsAt:           start,
		ExpiresAt:          start.AddDate(0, 0, 1),
		Status:             SubscriptionStatusActive,
		DailyWindowStart:   &start,
		MonthlyWindowStart: &start,
		DailyUsageUSD:      30.40,
		MonthlyUsageUSD:    30.40,
	})
	groupRepo := &subscriptionGroupRepoStub{group: dailyGroup}
	subSvc := NewSubscriptionService(groupRepo, subRepo, nil, nil, nil)
	subSvc.now = func() time.Time { return now }

	// 1) PaymentService 下单校验拦截
	client := newPaymentConfigServiceTestClient(t)
	planEntity, err := client.SubscriptionPlan.Create().
		SetName("GPT 天卡 $100").
		SetGroupID(233).
		SetPrice(15).
		SetValidityDays(1).
		SetValidityUnit("day").
		SetForSale(true).
		Save(ctx)
	require.NoError(t, err)

	cfgSvc := NewPaymentConfigService(client, nil, nil)
	paySvc := &PaymentService{
		entClient:       client,
		configService:   cfgSvc,
		groupRepo:       groupRepo,
		subscriptionSvc: subSvc,
	}
	_, err = paySvc.validateOrderInput(ctx, CreateOrderRequest{
		UserID:    600,
		OrderType: payment.OrderTypeSubscription,
		PlanID:    planEntity.ID,
		Amount:    15,
	}, &PaymentConfig{})
	require.Error(t, err)
	require.True(t, infraerrors.IsConflict(err))
	require.Equal(t, "SUBSCRIPTION_QUOTA_NOT_EXHAUSTED", infraerrors.Reason(err))
	appErr := infraerrors.FromError(err)
	require.NotNil(t, appErr)
	require.Equal(t, "69.60", appErr.Metadata["remaining"])

	// 2) RedeemService 兑换码拦截且绝不消耗兑换码、不累加错误次数
	groupID := int64(233)
	redeemRepo := &redeemRejectRepo{
		code: RedeemCode{
			ID:           901,
			Code:         "DAY100-UNUSED",
			Type:         RedeemTypeSubscription,
			GroupID:      &groupID,
			ValidityDays: 1,
			Status:       StatusUnused,
		},
	}
	redeemCache := &paymentFulfillmentRedeemCacheStub{}
	redeemSvc := NewRedeemService(redeemRepo, nil, subSvc, redeemCache, nil, nil, nil, nil)
	gotCode, err := redeemSvc.Redeem(ctx, 600, "DAY100-UNUSED")
	require.Nil(t, gotCode)
	require.Error(t, err)
	require.Equal(t, "SUBSCRIPTION_QUOTA_NOT_EXHAUSTED", infraerrors.Reason(err))
	require.False(t, redeemRepo.useCalled, "被防呆拦截时绝不能把兑换码标记为已使用")
	require.Equal(t, StatusUnused, redeemRepo.code.Status)
	require.Zero(t, redeemCache.incrementCalls, "有效兑换码因套餐未用完被拦截不得计入爆破失败次数")

	// 3) 对照组：30 天月卡（monthly=1500）只用了 $300 时提前续费 30 天正常放行
	monthlyGroup := &Group{
		ID:               237,
		Status:           payment.EntityStatusActive,
		SubscriptionType: SubscriptionTypeSubscription,
		MonthlyLimitUSD:  floatPtr(1500),
	}
	monthlySubRepo := newConcurrentRenewalUserSubRepo(&UserSubscription{
		ID:                 81,
		UserID:             600,
		GroupID:            237,
		StartsAt:           start,
		ExpiresAt:          start.AddDate(0, 0, 30),
		Status:             SubscriptionStatusActive,
		MonthlyWindowStart: &start,
		MonthlyUsageUSD:    300,
	})
	monthlySubSvc := NewSubscriptionService(&subscriptionGroupRepoStub{group: monthlyGroup}, monthlySubRepo, nil, nil, nil)
	monthlySubSvc.now = func() time.Time { return now }
	require.NoError(t, monthlySubSvc.ValidateRenewalEligibility(ctx, 600, monthlyGroup, 30))
}

// T9 & T10 & T12: 真实 SQLite ent.Client 全链路压测：
//   - T9: 12 个并发 Webhook 回调同时对同一笔“耗尽复购日卡”订单履约，只重置 1 次；用户随后在新周期刷掉 $18.50，迟到重放回调绝不会二次清零新用量；
//   - T10: L1 (Ristretto) + BillingCache (模拟 Redis) 在履约提交后同步失效，0ms 间隔立刻请求 CheckBillingEligibility 立即放行；
//   - T12: 随后对该笔第 2 张日卡订单执行 ExecuteRefund（-1 天）→ 自动触发 ErrAdjustWouldExpire 并优雅 RevokeSubscription，L1/L2 同步失效无残留。
func TestSubscriptionExhaustedRenewal_T9_T10_T12_ConcurrentFulfillmentCacheAndRefundLifecycle(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	ensurePaymentAuditOrderActionUniqueIndex(t, ctx, client)

	now := time.Now().UTC().Truncate(time.Second)
	firstStart := now.Add(-20 * time.Hour) // 还剩 4 小时到期，但额度已满 $100

	// 使用 helper 创建带真实外键的订阅订单，再将天数设为 1 天日卡
	baseOrder := createPaymentFulfillmentSubscriptionOrder(t, ctx, client, OrderStatusPaid, now)
	userID := baseOrder.UserID
	groupID := int64(7)
	if baseOrder.SubscriptionGroupID != nil {
		groupID = *baseOrder.SubscriptionGroupID
	}
	order, err := client.PaymentOrder.UpdateOneID(baseOrder.ID).
		SetSubscriptionGroupID(groupID).
		SetSubscriptionDays(1).
		SetPaymentTradeNo(""). // 无外部网关流水号，方便直接测试本地退款闭环
		Save(ctx)
	require.NoError(t, err)

	group := &Group{
		ID:               groupID,
		Status:           payment.EntityStatusActive,
		SubscriptionType: SubscriptionTypeSubscription,
		DailyLimitUSD:    floatPtr(100),
		MonthlyLimitUSD:  floatPtr(100),
	}
	groupRepo := &subscriptionGroupRepoStub{group: group}
	subRepo := newConcurrentRenewalUserSubRepo(&UserSubscription{
		ID:                 77,
		UserID:             userID,
		GroupID:            groupID,
		StartsAt:           firstStart,
		ExpiresAt:          firstStart.AddDate(0, 0, 1),
		Status:             SubscriptionStatusActive,
		DailyWindowStart:   &firstStart,
		MonthlyWindowStart: &firstStart,
		DailyUsageUSD:      100.00,
		MonthlyUsageUSD:    100.00,
		Notes:              "payment order 100",
	})

	cfg := &config.Config{
		SubscriptionCache: config.SubscriptionCacheConfig{
			L1Size:       32,
			L1TTLSeconds: 60,
		},
	}
	memBillingCache := newInMemorySubBillingCache()
	billingCacheSvc := NewBillingCacheService(memBillingCache, nil, subRepo, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)

	subSvc := NewSubscriptionService(groupRepo, subRepo, billingCacheSvc, nil, cfg)
	subSvc.entClient = client
	subSvc.now = func() time.Time { return now }
	t.Cleanup(subSvc.Stop)
	subSvc.StartSubCacheInvalidationSubscriber(ctx)

	// T10 前置：预热 L1 与 BillingCache，确认当前返回超限错误
	activeBefore, err := subSvc.GetActiveSubscription(ctx, userID, groupID)
	require.NoError(t, err)
	subSvc.subCacheL1.Wait()
	require.Equal(t, 100.0, activeBefore.DailyUsageUSD)
	err = billingCacheSvc.CheckBillingEligibility(ctx, &User{ID: userID}, nil, group, activeBefore, "openai")
	require.ErrorIs(t, err, ErrDailyLimitExceeded)

	paySvc := &PaymentService{
		entClient:       client,
		groupRepo:       groupRepo,
		subscriptionSvc: subSvc,
	}

	// T9: 12 路并发执行 executeFulfillment
	const workers = 12
	var wg sync.WaitGroup
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = paySvc.executeFulfillment(ctx, order.ID)
		}(i)
	}
	wg.Wait()
	var succeeded int
	for i, e := range errs {
		if e == nil {
			succeeded++
			continue
		}
		require.True(t, infraerrors.IsConflict(e), "worker %d unexpected error: %v", i, e)
	}
	require.GreaterOrEqual(t, succeeded, 1, "至少有一个 worker 成功完成履约")

	reloadedOrder, err := client.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCompleted, reloadedOrder.Status)
	require.Equal(t, 1, subRepo.updateCalls, "并发履约只能重置订阅 1 次")

	// T10 验证：0ms 间隔读取 L1 + BillingCacheService，必须立即读到清零后的满额新周期并放行
	activeAfter, err := subSvc.GetActiveSubscription(ctx, userID, groupID)
	require.NoError(t, err)
	require.Zero(t, activeAfter.DailyUsageUSD)
	require.Zero(t, activeAfter.MonthlyUsageUSD)
	require.Equal(t, now, activeAfter.StartsAt)
	require.Equal(t, now.AddDate(0, 0, 1), activeAfter.ExpiresAt)
	require.NoError(t, billingCacheSvc.CheckBillingEligibility(ctx, &User{ID: userID}, nil, group, activeAfter, "openai"))

	// T9 二次重放验证：用户在新周期刷掉 $18.50 后，支付网关迟到的重复回调走到 alreadyProcessed / executeFulfillment，绝不能清空 $18.50
	require.NoError(t, subRepo.IncrementUsage(ctx, 77, 18.50))
	require.NoError(t, paySvc.alreadyProcessed(ctx, reloadedOrder))
	require.NoError(t, paySvc.executeFulfillment(ctx, reloadedOrder.ID))
	afterReplay, err := subRepo.GetByID(ctx, 77)
	require.NoError(t, err)
	require.Equal(t, 18.50, afterReplay.DailyUsageUSD, "重复回调绝不能清空新周期已产生的用量")

	// T12: 对该笔 1 天日卡订单执行退款扣减（-1 天）→ 自动触发过期撤销，不残留免费时长
	refundPlan := &RefundPlan{
		OrderID:         reloadedOrder.ID,
		Order:           reloadedOrder,
		RefundAmount:    reloadedOrder.PayAmount,
		DeductionType:   payment.DeductionTypeSubscription,
		SubscriptionID:  77,
		SubDaysToDeduct: 1,
	}
	res, err := paySvc.ExecuteRefund(ctx, refundPlan)
	require.NoError(t, err)
	require.True(t, res.Success)

	refundedOrder, err := client.PaymentOrder.Query().Where(paymentorder.IDEQ(reloadedOrder.ID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, OrderStatusRefunded, refundedOrder.Status)

	_, err = subSvc.GetActiveSubscription(ctx, userID, groupID)
	require.ErrorIs(t, err, ErrSubscriptionNotFound, "退款扣完剩余天数后订阅应被立即撤销并清出 L1 缓存")
}

// T11: 被管理员暂停（suspended）的订阅保持原有安全语义。
func TestSubscriptionExhaustedRenewal_T11_SuspendedSubscriptionSemantics(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	start := now.Add(-2 * time.Hour)
	group := &Group{
		ID:               233,
		Status:           payment.EntityStatusActive,
		SubscriptionType: SubscriptionTypeSubscription,
		DailyLimitUSD:    floatPtr(100),
	}
	repo := newConcurrentRenewalUserSubRepo(&UserSubscription{
		ID:            90,
		UserID:        700,
		GroupID:       233,
		StartsAt:      start,
		ExpiresAt:     start.AddDate(0, 0, 1),
		Status:        SubscriptionStatusSuspended,
		DailyUsageUSD: 100.0,
	})
	svc := NewSubscriptionService(&subscriptionGroupRepoStub{group: group}, repo, nil, nil, nil)
	svc.now = func() time.Time { return now }

	// AssignSubscription (assignmentSemantics=true) 相同期限按幂等返回，但绝不得重新激活或重置被暂停的订阅
	got, err := svc.AssignSubscription(context.Background(), &AssignSubscriptionInput{
		UserID:       700,
		GroupID:      233,
		ValidityDays: 1,
	})
	require.NoError(t, err)
	require.Equal(t, SubscriptionStatusSuspended, got.Status)
	require.Equal(t, 100.0, got.DailyUsageUSD)

	// 不同期限返回冲突错误，同样保持 suspended
	_, err = svc.AssignSubscription(context.Background(), &AssignSubscriptionInput{
		UserID:       700,
		GroupID:      233,
		ValidityDays: 30,
	})
	require.ErrorIs(t, err, ErrSubscriptionAssignConflict)
	sub, getErr := repo.GetByID(context.Background(), 90)
	require.NoError(t, getErr)
	require.Equal(t, SubscriptionStatusSuspended, sub.Status)
	require.Equal(t, 0, repo.updateCalls)
}
