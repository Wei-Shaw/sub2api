//go:build unit

package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestRollingTrendWholeHours(t *testing.T) {
	useGroupUsageRepositoryTestTimezone(t, "Asia/Shanghai")
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		start time.Time
		first time.Time
	}{
		{"aligned", base, base},
		{"one minute past", base.Add(time.Minute), base.Add(time.Hour)},
		{"one minute before", base.Add(59 * time.Minute), base.Add(time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newSQLMock(t)
			repo := &usageLogRepository{sql: db}
			mock.ExpectQuery("FROM usage_dashboard_hourly").
				WithArgs(tc.start, tc.first, base.Add(24*time.Hour), tc.start.Add(24*time.Hour), 0).
				WillReturnRows(sqlmock.NewRows([]string{"date", "requests", "input", "output", "creation", "read", "total", "cost", "actual"}).
					AddRow("2026-01-02 00:00", 1, 100, 20, 3, 4, 127, "0.0000000002", "0.0000000001"))
			points, err := repo.GetUsageTrendWithUsageFilters(t.Context(), tc.start, tc.start.Add(24*time.Hour), "hour", UsageLogFilters{Rolling24h: true, RollingHourlyFresh: true})
			require.NoError(t, err)
			require.Len(t, points, 1)
			require.Equal(t, 1e-10, points[0].ActualCost)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestRollingTrendFallback(t *testing.T) {
	useGroupUsageRepositoryTestTimezone(t, "UTC")
	start := time.Date(2026, 1, 1, 12, 30, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	for _, tc := range []struct {
		name      string
		queryErr  error
		interrupt bool
	}{
		{name: "no full hours returned"},
		{name: "missing hourly table", queryErr: errors.New("missing aggregate")},
		{name: "cancelled", queryErr: context.Canceled, interrupt: true},
		{name: "deadline", queryErr: context.DeadlineExceeded, interrupt: true},
		{name: "statement timeout", queryErr: &pq.Error{Code: "57014"}, interrupt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newSQLMock(t)
			counter := &rollingTrendSQLCounter{sqlExecutor: db}
			repo := &usageLogRepository{sql: counter}
			columns := []string{"date", "requests", "input", "output", "creation", "read", "total", "cost", "actual"}
			q := mock.ExpectQuery("FROM usage_dashboard_hourly").WithArgs(start, start.Add(30*time.Minute), end.Add(-30*time.Minute), end, 0)
			if tc.queryErr != nil {
				q.WillReturnError(tc.queryErr)
			} else {
				q.WillReturnRows(sqlmock.NewRows(columns))
			}
			if !tc.interrupt {
				mock.ExpectQuery("FROM usage_logs").WithArgs(start, end, 0).WillReturnRows(
					sqlmock.NewRows(columns).AddRow("2026-01-01", 17, 1, 2, 3, 4, 10, 0.01, 0.005))
			}
			points, err := repo.GetUsageTrendWithUsageFilters(t.Context(), start, end, "day", UsageLogFilters{Rolling24h: true, RollingHourlyFresh: true})
			if tc.interrupt {
				require.ErrorIs(t, err, tc.queryErr)
				require.Equal(t, 1, counter.queries)
			} else {
				require.NoError(t, err)
				require.Len(t, points, 1)
				require.EqualValues(t, 17, points[0].Requests)
				require.Equal(t, 2, counter.queries)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestRollingTrendRawOnly(t *testing.T) {
	var flag bool
	for _, tc := range []struct {
		name     string
		zone     string
		start    time.Time
		stale    bool
		filtered bool
	}{
		{name: "no gate", zone: "UTC", stale: true},
		{name: "filtered", zone: "UTC", filtered: true},
		{name: "half hour writer", zone: "Asia/Kolkata"},
		{name: "spring forward", zone: "America/New_York", start: time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC)},
		{name: "fall back", zone: "America/New_York", start: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{name: "starts at repeated hour", zone: "America/New_York", start: time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC)},
		{name: "last whole hour will repeat", zone: "Antarctica/Troll", start: time.Date(2026, 10, 24, 0, 30, 0, 0, time.UTC)},
		{name: "next whole hour still repeated", zone: "Antarctica/Troll", start: time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC)},
		{name: "starts at second repeated hour", zone: "Antarctica/Troll", start: time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)},
		{name: "fractional request offset", zone: "UTC", start: time.Date(2026, 1, 1, 0, 0, 0, 0, time.FixedZone("NPT", 20700))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useGroupUsageRepositoryTestTimezone(t, tc.zone)
			start := tc.start
			if start.IsZero() {
				start = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			}
			end := start.Add(24 * time.Hour)
			db, mock := newSQLMock(t)
			counter := &rollingTrendSQLCounter{sqlExecutor: db}
			repo := &usageLogRepository{sql: counter}
			filters := UsageLogFilters{Rolling24h: true, RollingHourlyFresh: !tc.stale}
			rows := sqlmock.NewRows([]string{"date"})
			if tc.filtered {
				filters.NativeCompactionV2 = &flag
				mock.ExpectQuery(`FROM usage_logs.*native_compaction_v2 = \$4`).WithArgs(start, end, 0, false).WillReturnRows(rows)
			} else {
				_, offset := start.Zone()
				mock.ExpectQuery("FROM usage_logs").WithArgs(start, end, offset).WillReturnRows(rows)
			}
			_, err := repo.GetUsageTrendWithUsageFilters(t.Context(), start, end, "hour", filters)
			require.NoError(t, err)
			require.Equal(t, 1, counter.queries)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
