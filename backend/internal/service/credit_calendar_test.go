//go:build unit

package service

import (
	"encoding/json"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestCreditCalendarStreamFailure(t *testing.T) {
	svc, repo := newStreamFailedTempUnschedService()
	a := streamFailedTempUnschedAccount(PlatformOpenAI, streamFailedTempUnschedRule(502, "no credits remaining", TempUnschedScopeAccount))
	a.Extra = map[string]any{"quota_monthly_limit": 40.0, "quota_reset_timezone": "Asia/Shanghai"}
	payload := []byte(`{"type":"response.failed","response":{"error":{"type":"server_error","message":"You have no credits remaining."}}}`)
	status, handled := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, a, payload, "", nil, "gpt-6.3-astra")
	require.Equal(t, 502, status)
	require.True(t, handled)
	require.Equal(t, 1, repo.tempCalls)
	var state TempUnschedState
	require.NoError(t, json.Unmarshal([]byte(repo.tempReason), &state))
	tz, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	now := time.Unix(state.TriggeredAtUnix, 0).In(tz)
	require.Equal(t, time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, tz).Unix(), state.UntilUnix)
	require.False(t, monthlyCreditPause(a, "connection reset", false))
	require.False(t, monthlyCreditPause(a, "insufficient_quota", true))
	a.Extra = nil
	require.False(t, monthlyCreditPause(a, "insufficient_quota", false))
}

func TestMonthlyQuotaCalendar(t *testing.T) {
	a := &Account{Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Extra: map[string]any{"quota_monthly_limit": 40.0, "quota_monthly_used": 40.0, "quota_reset_timezone": "Asia/Shanghai", "quota_monthly_start": "2026-11-30T16:00:00Z"}}
	before := time.Date(2026, 12, 31, 15, 59, 59, 0, time.UTC)
	require.Equal(t, 40.0, a.MonthlyQuotaUsedAt(before))
	require.Equal(t, 0.0, a.MonthlyQuotaUsedAt(before.Add(time.Second)))
	require.True(t, a.NextMonthlyQuotaReset(before).Equal(before.Add(time.Second)))
	a.Extra["quota_monthly_start"] = time.Now().UTC().Format(time.RFC3339)
	require.False(t, a.IsSchedulable())
	a.Extra["quota_monthly_start"] = "2022-01-01T00:00:00Z"
	require.True(t, a.IsSchedulable())
	a.Schedulable = false
	require.False(t, a.IsSchedulable())
}
