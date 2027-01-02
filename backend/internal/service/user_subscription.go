package service

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
)

const subscriptionDayDuration = 24 * time.Hour

type UserSubscription struct {
	ID      int64
	UserID  int64
	GroupID int64

	StartsAt  time.Time
	ExpiresAt time.Time
	Status    string

	DailyWindowStart   *time.Time
	WeeklyWindowStart  *time.Time
	MonthlyWindowStart *time.Time

	DailyUsageUSD   float64
	WeeklyUsageUSD  float64
	MonthlyUsageUSD float64

	AssignedBy *int64
	AssignedAt time.Time
	Notes      string

	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt *time.Time

	User           *User
	Group          *Group
	AssignedByUser *User
}

func (s *UserSubscription) IsActive() bool {
	return s.Status == SubscriptionStatusActive && time.Now().Before(s.ExpiresAt)
}

func (s *UserSubscription) IsExpired() bool {
	return time.Now().After(s.ExpiresAt)
}

func (s *UserSubscription) DaysRemaining() int {
	return s.daysRemainingAt(time.Now())
}

func (s *UserSubscription) daysRemainingAt(now time.Time) int {
	remaining := s.ExpiresAt.Sub(now)
	if remaining <= 0 {
		return 0
	}

	days := int(remaining / subscriptionDayDuration)
	if remaining%subscriptionDayDuration != 0 {
		days++
	}
	return days
}

func (s *UserSubscription) IsWindowActivated() bool {
	return s.DailyWindowStart != nil || s.WeeklyWindowStart != nil || s.MonthlyWindowStart != nil
}

func (s *UserSubscription) HasOneTimeDailyQuota() bool {
	if s == nil || s.StartsAt.IsZero() || s.ExpiresAt.IsZero() {
		return false
	}
	return !s.ExpiresAt.After(s.StartsAt.AddDate(0, 0, 1))
}

func (s *UserSubscription) NeedsDailyReset() bool {
	return s.NeedsDailyResetAt(time.Now())
}

func (s *UserSubscription) NeedsDailyResetAt(now time.Time) bool {
	_, ok := s.automaticDailyWindowStartAt(now)
	return ok
}

func (s *UserSubscription) NeedsWeeklyReset() bool {
	return s.NeedsWeeklyResetAt(time.Now())
}

func (s *UserSubscription) NeedsWeeklyResetAt(now time.Time) bool {
	if s.WeeklyWindowStart == nil {
		return false
	}
	return !now.Before(s.WeeklyWindowStart.Add(7 * 24 * time.Hour))
}

func (s *UserSubscription) NeedsMonthlyReset() bool {
	return s.NeedsMonthlyResetAt(time.Now())
}

func (s *UserSubscription) NeedsMonthlyResetAt(now time.Time) bool {
	if s.MonthlyWindowStart == nil {
		return false
	}
	return !now.Before(s.MonthlyWindowStart.Add(30 * 24 * time.Hour))
}

func (s *UserSubscription) canAutomaticallyResetDailyAt(now time.Time) bool {
	_, ok := s.automaticDailyWindowStartAt(now)
	return ok
}

// automaticDailyWindowStartAt 计算日窗口按“配置时区日历日”对齐后的当前窗口起点。
// 日额度固定在每天 0 点刷新（与周/月的期限对齐滚动窗口语义不同），因此只要持久化
// 的窗口起点落在更早的日历日，就允许推进到今天 0 点。手动重置、激活等写入的任何
// 非 0 点锚点都会在下一个 0 点被拉回日历日边界，不会永久漂移刷新时刻。
func (s *UserSubscription) automaticDailyWindowStartAt(now time.Time) (time.Time, bool) {
	if s.DailyWindowStart == nil {
		return time.Time{}, false
	}
	if s.HasOneTimeDailyQuota() {
		return time.Time{}, false
	}
	today := timezone.StartOfDay(now)
	if !today.After(timezone.StartOfDay(*s.DailyWindowStart)) {
		return time.Time{}, false
	}
	return today, true
}

func (s *UserSubscription) canAutomaticallyResetWeeklyAt(now time.Time) bool {
	_, ok := s.automaticWindowStartAt(s.WeeklyWindowStart, 7*24*time.Hour, now)
	return ok
}

func (s *UserSubscription) canAutomaticallyResetMonthlyAt(now time.Time) bool {
	_, ok := s.automaticWindowStartAt(s.MonthlyWindowStart, 30*24*time.Hour, now)
	return ok
}

// windowResetAnchor 返回周/月窗口实际推进所依据的锚点。
// 早期订阅把首个窗口初始化在开通日零点；只有这个初始值是无歧义的，之后出现的
// 零点锚点可能来自手动重置，必须保持权威。
// 自动推进（automaticWindowStartAt）与对外展示的重置时间（WeeklyResetTime/
// MonthlyResetTime）必须共用这一修正，否则仪表盘显示的重置时间会早于窗口实际
// 滚动的时间。
// 日窗口按日历日对齐（automaticDailyWindowStartAt），不走这里。
func (s *UserSubscription) windowResetAnchor(previous time.Time) time.Time {
	legacyAnchor := startOfDay(s.StartsAt)
	if legacyAnchor.Before(s.StartsAt) && previous.Equal(legacyAnchor) {
		return s.StartsAt
	}
	return previous
}

// automaticWindowStartAt 计算周/月窗口（期限对齐滚动窗口）的当前窗口起点。
// 窗口从锚点按整数个 period 步进，且不越过订阅到期时间，避免最后一个不完整
// 周期重复发放额度（issue #5051）。日窗口不走此函数，见 automaticDailyWindowStartAt。
func (s *UserSubscription) automaticWindowStartAt(previous *time.Time, period time.Duration, now time.Time) (time.Time, bool) {
	if previous == nil {
		return time.Time{}, false
	}

	anchor := s.windowResetAnchor(*previous)
	next := anchor.Add(period)
	if now.Before(next) || !next.Before(s.ExpiresAt) {
		return time.Time{}, false
	}

	periods := now.Sub(anchor) / period
	lastPeriodBeforeExpiry := (s.ExpiresAt.Sub(anchor) - 1) / period
	if periods > lastPeriodBeforeExpiry {
		periods = lastPeriodBeforeExpiry
	}
	return anchor.Add(periods * period), true
}

func (s *UserSubscription) DailyResetTime() *time.Time {
	if s.DailyWindowStart == nil {
		return nil
	}
	if s.HasOneTimeDailyQuota() {
		t := s.ExpiresAt
		return &t
	}
	// 日窗口按日历日对齐：下次刷新固定在窗口起点所在日的次日 0 点。
	t := timezone.StartOfDay(*s.DailyWindowStart).AddDate(0, 0, 1)
	return &t
}

func (s *UserSubscription) WeeklyResetTime() *time.Time {
	if s.WeeklyWindowStart == nil {
		return nil
	}
	t := s.windowResetAnchor(*s.WeeklyWindowStart).Add(7 * 24 * time.Hour)
	return &t
}

func (s *UserSubscription) MonthlyResetTime() *time.Time {
	if s.MonthlyWindowStart == nil {
		return nil
	}
	t := s.windowResetAnchor(*s.MonthlyWindowStart).Add(30 * 24 * time.Hour)
	return &t
}

func (s *UserSubscription) CheckDailyLimit(group *Group, additionalCost float64) bool {
	if !group.HasDailyLimit() {
		return true
	}
	return s.DailyUsageUSD+additionalCost <= *group.DailyLimitUSD
}

func (s *UserSubscription) CheckWeeklyLimit(group *Group, additionalCost float64) bool {
	if !group.HasWeeklyLimit() {
		return true
	}
	return s.WeeklyUsageUSD+additionalCost <= *group.WeeklyLimitUSD
}

func (s *UserSubscription) CheckMonthlyLimit(group *Group, additionalCost float64) bool {
	if !group.HasMonthlyLimit() {
		return true
	}
	return s.MonthlyUsageUSD+additionalCost <= *group.MonthlyLimitUSD
}

func (s *UserSubscription) CheckAllLimits(group *Group, additionalCost float64) (daily, weekly, monthly bool) {
	daily = s.CheckDailyLimit(group, additionalCost)
	weekly = s.CheckWeeklyLimit(group, additionalCost)
	monthly = s.CheckMonthlyLimit(group, additionalCost)
	return
}

// effectiveUsageAt 返回按 now 归一化过期自然窗口后的有效已用额度（只读，不修改原对象）。
func (s *UserSubscription) effectiveUsageAt(now time.Time) (daily, weekly, monthly float64) {
	if s == nil {
		return 0, 0, 0
	}
	daily = s.DailyUsageUSD
	if s.canAutomaticallyResetDailyAt(now) {
		daily = 0
	}
	weekly = s.WeeklyUsageUSD
	if s.canAutomaticallyResetWeeklyAt(now) {
		weekly = 0
	}
	monthly = s.MonthlyUsageUSD
	if s.canAutomaticallyResetMonthlyAt(now) {
		monthly = 0
	}
	return daily, weekly, monthly
}

// nextPeriodicWindowResetAt 返回周/月窗口在 now 之后的下一次自动重置时刻，以及该时刻是否严格早于当前 ExpiresAt。
func (s *UserSubscription) nextPeriodicWindowResetAt(previous *time.Time, period time.Duration, now time.Time) (time.Time, bool) {
	if s == nil {
		return time.Time{}, false
	}
	var anchor time.Time
	switch {
	case previous != nil:
		if advanced, ok := s.automaticWindowStartAt(previous, period, now); ok {
			anchor = advanced
		} else {
			anchor = s.windowResetAnchor(*previous)
		}
	case !s.StartsAt.IsZero():
		anchor = s.StartsAt
	default:
		anchor = now
	}
	next := anchor.Add(period)
	return next, next.Before(s.ExpiresAt)
}

// IsQuotaExhaustedForCurrentTerm 判断未过期订阅在当前 ExpiresAt 到期前是否已永久耗尽可用额度：
// 即归一化过期窗口后任一档限额已触顶（>= Limit），且在当前 ExpiresAt 之前不会再有下一次自动窗口重置。
func (s *UserSubscription) IsQuotaExhaustedForCurrentTerm(group *Group, now time.Time) bool {
	if s == nil || group == nil || !s.ExpiresAt.After(now) {
		return false
	}
	daily, weekly, monthly := s.effectiveUsageAt(now)

	if group.HasDailyLimit() && daily >= *group.DailyLimitUSD {
		if s.HasOneTimeDailyQuota() {
			return true
		}
		nextMidnight := timezone.StartOfDay(now).AddDate(0, 0, 1)
		if !nextMidnight.Before(s.ExpiresAt) {
			return true
		}
	}
	if group.HasWeeklyLimit() && weekly >= *group.WeeklyLimitUSD {
		if _, hasFutureReset := s.nextPeriodicWindowResetAt(s.WeeklyWindowStart, 7*24*time.Hour, now); !hasFutureReset {
			return true
		}
	}
	if group.HasMonthlyLimit() && monthly >= *group.MonthlyLimitUSD {
		if _, hasFutureReset := s.nextPeriodicWindowResetAt(s.MonthlyWindowStart, 30*24*time.Hour, now); !hasFutureReset {
			return true
		}
	}
	return false
}

// RemainingBottleneckQuotaUSD 计算当前周期各已配置限额中剩余可用的最小额度（美元，>= 0）。
func (s *UserSubscription) RemainingBottleneckQuotaUSD(group *Group, now time.Time) float64 {
	if s == nil || group == nil {
		return 0
	}
	daily, weekly, monthly := s.effectiveUsageAt(now)
	hasAny := false
	minRemaining := 0.0
	consider := func(limit float64, used float64) {
		rem := limit - used
		if rem < 0 {
			rem = 0
		}
		if !hasAny || rem < minRemaining {
			minRemaining = rem
			hasAny = true
		}
	}
	if group.HasDailyLimit() {
		consider(*group.DailyLimitUSD, daily)
	}
	if group.HasWeeklyLimit() {
		consider(*group.WeeklyLimitUSD, weekly)
	}
	if group.HasMonthlyLimit() {
		consider(*group.MonthlyLimitUSD, monthly)
	}
	return minRemaining
}

// BlocksEarlyRenewal 判断未过期且额度尚未耗尽的激活订阅是否禁止提前叠加 validityDays 天：
//  1. 一次性日卡（HasOneTimeDailyQuota 或 1 天带日限套餐）：提前顺延会把 1 天卡拉长成多日卡，
//     既破坏 HasOneTimeDailyQuota() 的跨零点不刷新语义（#3362），也无法将当日上限翻倍；
//  2. 短于周/月滚动窗口且用周/月限额做单卡总封顶的短期卡（如 1 天卡同时配置 monthly_limit_usd = daily_limit_usd）：
//     顺延后仍跨不过当前周/月窗口的下一次重置点，两份订单会被迫挤在同一份周/月限额内锁死。
func (s *UserSubscription) BlocksEarlyRenewal(group *Group, validityDays int, now time.Time) (bool, float64) {
	if s == nil || group == nil || s.Status != SubscriptionStatusActive || !s.ExpiresAt.After(now) {
		return false, 0
	}
	if validityDays <= 0 {
		validityDays = 30
	}
	if s.IsQuotaExhaustedForCurrentTerm(group, now) {
		return false, 0
	}

	isOneTimeDaily := (s.HasOneTimeDailyQuota() && (group.HasDailyLimit() || group.HasWeeklyLimit() || group.HasMonthlyLimit())) ||
		(validityDays == 1 && group.HasDailyLimit())

	newExpiresAt := s.ExpiresAt.AddDate(0, 0, validityDays)
	locksWeekly := false
	if group.HasWeeklyLimit() && validityDays < 7 {
		if !group.HasDailyLimit() || *group.WeeklyLimitUSD <= *group.DailyLimitUSD*float64(validityDays) {
			nextReset, _ := s.nextPeriodicWindowResetAt(s.WeeklyWindowStart, 7*24*time.Hour, now)
			if !nextReset.Before(newExpiresAt) {
				locksWeekly = true
			}
		}
	}
	locksMonthly := false
	if group.HasMonthlyLimit() && validityDays < 30 {
		if !group.HasDailyLimit() || *group.MonthlyLimitUSD <= *group.DailyLimitUSD*float64(validityDays) {
			nextReset, _ := s.nextPeriodicWindowResetAt(s.MonthlyWindowStart, 30*24*time.Hour, now)
			if !nextReset.Before(newExpiresAt) {
				locksMonthly = true
			}
		}
	}

	if !isOneTimeDaily && !locksWeekly && !locksMonthly {
		return false, 0
	}
	return true, s.RemainingBottleneckQuotaUSD(group, now)
}
