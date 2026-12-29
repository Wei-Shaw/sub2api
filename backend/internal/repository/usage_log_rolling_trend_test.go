//go:build unit || integration

package repository

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Count attempts too: a failed hourly query can be hidden by the raw fallback.
type rollingTrendSQLCounter struct {
	sqlExecutor
	queries int
	hourly  bool
}

func (c *rollingTrendSQLCounter) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	c.queries++
	c.hourly = strings.Contains(query, "FROM usage_dashboard_hourly")
	return c.sqlExecutor.QueryContext(ctx, query, args...)
}

func TestRollingTrendWholeHours(t *testing.T) {
	useGroupUsageRepositoryTestTimezone(t, "Asia/Shanghai")
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	f := UsageLogFilters{RollingRange: true}
	for minutes, firstHour := range map[int]int{0: 0, 1: 1, 59: 1} {
		start := base.Add(time.Duration(minutes) * time.Minute)
		first, last, ok := f.RollingTrendHours(start, start.Add(24*time.Hour), "hour")
		require.True(t, ok)
		require.Equal(t, base.Add(time.Duration(firstHour)*time.Hour), first)
		require.Equal(t, base.Add(24*time.Hour), last)
	}
	// The PostgreSQL test also verifies the SQL path across DST folds.
	for _, tc := range []struct{ zone, start string }{
		{"Asia/Kolkata", "2026-01-01T00:00:00Z"},
		{"America/New_York", "2026-03-08T00:00:00Z"},
		{"America/New_York", "2026-11-01T00:00:00Z"},
		{"America/New_York", "2026-11-01T06:00:00Z"},
		{"Antarctica/Troll", "2026-10-24T00:30:00Z"},
		{"Antarctica/Troll", "2026-10-25T01:30:00Z"},
		{"Antarctica/Troll", "2026-10-25T02:00:00Z"},
		{"UTC", "2026-01-01T00:00:00+05:45"},
	} {
		t.Run(tc.zone+"/"+tc.start, func(t *testing.T) {
			useGroupUsageRepositoryTestTimezone(t, tc.zone)
			start, err := time.Parse(time.RFC3339, tc.start)
			require.NoError(t, err)
			_, _, ok := f.RollingTrendHours(start, start.Add(24*time.Hour), "hour")
			require.False(t, ok)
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
		{name: "network timeout", queryErr: os.ErrDeadlineExceeded, interrupt: true},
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
			points, err := repo.GetUsageTrendWithUsageFilters(t.Context(), start, end, "day", UsageLogFilters{RollingRange: true, RollingHourlyFresh: true})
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
	useGroupUsageRepositoryTestTimezone(t, "UTC")
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	flag := false
	for _, f := range []UsageLogFilters{
		{RollingRange: true},
		{RollingRange: true, RollingHourlyFresh: true, NativeCompactionV2: &flag},
	} {
		db, mock := newSQLMock(t)
		counter := &rollingTrendSQLCounter{sqlExecutor: db}
		repo := &usageLogRepository{sql: counter}
		rows := sqlmock.NewRows([]string{"date"})
		if f.NativeCompactionV2 != nil {
			mock.ExpectQuery(`FROM usage_logs.*native_compaction_v2 = \$4`).WithArgs(start, end, 0, false).WillReturnRows(rows)
		} else {
			mock.ExpectQuery("FROM usage_logs").WithArgs(start, end, 0).WillReturnRows(rows)
		}
		_, err := repo.GetUsageTrendWithUsageFilters(t.Context(), start, end, "hour", f)
		require.NoError(t, err)
		require.Equal(t, 1, counter.queries)
		require.NoError(t, mock.ExpectationsWereMet())
	}
}
