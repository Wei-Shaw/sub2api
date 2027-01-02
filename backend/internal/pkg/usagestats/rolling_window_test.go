package usagestats

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRollingWindow(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
	for _, tc := range []struct{ cutoff, wantStart, wantEnd string }{
		{"2026-03-08T18:30:59.999-04:00", "2026-03-07T17:30:00-05:00", "2026-03-08T18:30:00-04:00"},
		{"2026-11-01T23:30:00Z", "2026-10-31T19:30:00-04:00", "2026-11-01T18:30:00-05:00"},
		{"2026-01-01T05:00:00Z", "2025-12-31T00:00:00-05:00", "2026-01-01T00:00:00-05:00"},
	} {
		start, end, rolling, err := RollingWindow("24h", tc.cutoff, now)
		require.NoError(t, err)
		require.True(t, rolling)
		require.Equal(t, tc.wantStart, start.Format(time.RFC3339))
		require.Equal(t, tc.wantEnd, end.Format(time.RFC3339))
		require.Equal(t, 24*time.Hour, end.Sub(start))
	}
	for _, period := range []string{"", "today", "week", "month"} {
		_, _, rolling, err := RollingWindow(period, "", now)
		require.NoError(t, err)
		require.False(t, rolling)
	}
	for _, tc := range []struct{ period, cutoff string }{
		{"24h", ""}, {"24h", "2026-01-01"}, {"24h", "2026-01-01T18:30:00"}, {"week", "2026-01-01T05:00:00Z"},
		{"24h", "0001-01-01T00:00:30Z"}, {"24h", "0001-01-02T08:00:59+08:00"},
	} {
		_, _, _, err := RollingWindow(tc.period, tc.cutoff, now)
		require.Error(t, err)
	}
}

func TestRollingWindowPresets(t *testing.T) {
	for period, hours := range map[string]time.Duration{"1h": 1, "6h": 6, "12h": 12, "24h": 24} {
		start, end, rolling, err := RollingWindow(period, "2026-12-28T14:11:59+08:00", time.Now().UTC())
		require.NoError(t, err)
		require.True(t, rolling)
		require.Equal(t, hours*time.Hour, end.Sub(start))
		require.Equal(t, "2026-12-28T06:11:00Z", end.Format(time.RFC3339))
		_, _, _, err = RollingWindow(period, "", time.Now())
		require.Error(t, err)
	}
	_, _, _, err := RollingWindow("48h", "2026-12-28T14:11:59+08:00", time.Now())
	require.Error(t, err)
}
