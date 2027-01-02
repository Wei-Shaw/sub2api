package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAccountUnavailableAt(t *testing.T) {
	weekdays := []int{1, 2, 3, 4, 5}
	account := &Account{UnavailableWindows: []AccountUnavailableWindow{
		{Days: weekdays, Start: "08:00", End: "12:00"},
		{Days: weekdays, Start: "13:00", End: "19:00"},
		{Days: []int{7}, Start: "22:00", End: "02:00"},
	}}
	check := func(now string, wantBlocked bool) {
		t.Helper()
		at, err := time.Parse(time.RFC3339, now)
		require.NoError(t, err)
		require.Equal(t, wantBlocked, account.UnavailableAt(at.UTC()), now)
	}
	check("2026-11-16T01:59:59+08:00", true)
	check("2026-11-16T02:00:00+08:00", false)
	check("2026-11-16T07:59:59+08:00", false)
	check("2026-11-16T08:00:00+08:00", true)
	check("2026-11-16T12:00:00+08:00", false)
	check("2026-11-16T13:00:00+08:00", true)
	check("2026-11-16T19:00:00+08:00", false)
	check("2026-11-21T13:00:00+08:00", false)
	check("2026-11-22T22:00:00+08:00", true)
	account.UnavailableWindows = []AccountUnavailableWindow{
		{Days: []int{6, 7}, Start: "00:00", End: "00:00"},
	}
	check("2026-11-21T00:00:00+08:00", true)
	check("2026-11-23T00:00:00+08:00", false)
}

func TestAccountScheduleExcludesOnlyClosedUpstream(t *testing.T) {
	closed := &Account{Status: StatusActive, Schedulable: true, UnavailableWindows: []AccountUnavailableWindow{
		{Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "00:00", End: "00:00"},
	}}
	open := &Account{Status: StatusActive, Schedulable: true}
	require.False(t, closed.IsSchedulable())
	require.False(t, closed.IsCredentialUsableForShadow())
	require.True(t, open.IsSchedulable())
	closed.UnavailableWindows = nil
	require.True(t, closed.IsSchedulable())
}

func TestNormalizeAccountUnavailableWindows(t *testing.T) {
	valid, err := normalizeAccountUnavailableWindows([]AccountUnavailableWindow{
		{Days: []int{7, 1, 7}, Start: "22:00", End: "01:00"},
	})
	require.NoError(t, err)
	require.Equal(t, []int{1, 7}, valid[0].Days)
	for _, window := range []AccountUnavailableWindow{
		{Start: "08:00", End: "12:00"},
		{Days: []int{0}, Start: "08:00", End: "12:00"},
		{Days: []int{8}, Start: "08:00", End: "12:00"},
		{Days: []int{1}, Start: "8:00", End: "12:00"},
		{Days: []int{1}, Start: "08:00", End: "24:30"},
		{Days: []int{1}, Start: "08:00", End: "08:00"},
	} {
		_, err := normalizeAccountUnavailableWindows([]AccountUnavailableWindow{window})
		require.Error(t, err, "%+v", window)
	}
}

func TestOpenAIWSScheduleAllowsTurnRechecksEditedSchedule(t *testing.T) {
	selected := &Account{ID: 1, Status: StatusActive, Schedulable: true, UpdatedAt: time.Now()}
	latest := *selected
	cache := &openAISnapshotCacheStub{accountsByID: map[int64]*Account{selected.ID: &latest}}
	svc := &OpenAIGatewayService{schedulerSnapshot: &SchedulerSnapshotService{cache: cache}}
	ctx := context.Background()
	require.True(t, svc.OpenAIWSScheduleAllowsTurn(ctx, selected))
	latest.UnavailableWindows = []AccountUnavailableWindow{{Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "00:00", End: "00:00"}}
	latest.UpdatedAt = selected.UpdatedAt.Add(time.Minute)
	require.False(t, svc.OpenAIWSScheduleAllowsTurn(ctx, selected))
	require.False(t, isPinnedCodexModelsAccountUsable(&latest))
	latest.UpdatedAt = selected.UpdatedAt.Add(-time.Minute)
	require.True(t, svc.OpenAIWSScheduleAllowsTurn(ctx, selected))
}
