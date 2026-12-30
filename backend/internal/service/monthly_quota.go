package service

import "time"

func (a *Account) GetQuotaMonthlyLimit() float64 {
	return a.getExtraFloat64("quota_monthly_limit")
}

func (a *Account) monthlyWindow(now time.Time) (time.Time, time.Time) {
	loc, err := time.LoadLocation(a.GetQuotaResetTimezone())
	if err != nil {
		loc = time.UTC
	}
	local := now.In(loc)
	start := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, loc)
	return start, time.Date(local.Year(), local.Month()+1, 1, 0, 0, 0, 0, loc)
}
func (a *Account) NextMonthlyQuotaReset(now time.Time) time.Time {
	_, end := a.monthlyWindow(now)
	return end
}

// No reset task: a stale window contributes zero until the first new charge.
func (a *Account) MonthlyQuotaUsedAt(now time.Time) float64 {
	start, _ := a.monthlyWindow(now)
	if a.getExtraTime("quota_monthly_start").Before(start) {
		return 0
	}
	return a.getExtraFloat64("quota_monthly_used")
}
