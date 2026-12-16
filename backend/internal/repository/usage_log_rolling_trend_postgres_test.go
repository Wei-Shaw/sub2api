//go:build unit

package repository

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRollingTrendPostgres(t *testing.T) {
	dsn := os.Getenv("ROLLING_TREND_TEST_DSN")
	if dsn == "" {
		t.Skip("set ROLLING_TREND_TEST_DSN to an isolated PostgreSQL database")
	}
	useGroupUsageRepositoryTestTimezone(t, "Asia/Shanghai")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	exec := func(statement string) {
		t.Helper()
		_, err := tx.ExecContext(ctx, statement)
		require.NoError(t, err)
	}
	exec(`SET LOCAL search_path TO pg_temp;
		SET LOCAL TIME ZONE 'Asia/Shanghai';
		CREATE TEMP TABLE usage_logs (
			created_at timestamptz PRIMARY KEY, input_tokens integer, output_tokens integer,
			cache_creation_tokens integer, cache_read_tokens integer,
			total_cost numeric(20,10), actual_cost numeric(20,10)
		);
		INSERT INTO usage_logs
		SELECT ts, 1000000000, 2, 3, 4, 0.0000000003, 0.0000000001
		FROM generate_series('2026-01-01 12:00+08'::timestamptz, '2026-01-02 12:30+08'::timestamptz, interval '30 minutes') AS ts;
		CREATE TEMP TABLE usage_dashboard_hourly AS
		SELECT date_trunc('hour', created_at) AS bucket_start, COUNT(*) AS total_requests,
		       SUM(input_tokens) AS input_tokens, SUM(output_tokens) AS output_tokens,
		       SUM(cache_creation_tokens) AS cache_creation_tokens, SUM(cache_read_tokens) AS cache_read_tokens,
		       SUM(total_cost)::numeric(20,10) AS total_cost, SUM(actual_cost)::numeric(20,10) AS actual_cost
		FROM usage_logs GROUP BY 1;`)

	counter := &rollingTrendSQLCounter{sqlExecutor: tx}
	repo := &usageLogRepository{sql: counter}
	start := time.Date(2026, 1, 1, 4, 0, 0, 0, time.UTC)
	query := func(start time.Time, granularity string, hybrid bool, attempts int) []TrendDataPoint {
		t.Helper()
		counter.queries = 0
		points, err := repo.GetUsageTrendWithUsageFilters(ctx, start, start.Add(24*time.Hour), granularity,
			UsageLogFilters{Rolling24h: true, RollingHourlyFresh: hybrid})
		require.NoError(t, err)
		require.Equal(t, attempts, counter.queries)
		return points
	}
	partial := start.Add(30 * time.Minute)
	for _, from := range []time.Time{start, partial} {
		for _, granularity := range []string{"hour", "day"} {
			raw := query(from, granularity, false, 1)
			got := query(from, granularity, true, 1)
			require.Equal(t, raw, got)
			switch {
			case granularity == "day":
				require.Len(t, got, 2)
				require.Equal(t, "2026-01-01", got[0].Date)
				require.EqualValues(t, 48, got[0].Requests+got[1].Requests)
			case from == start:
				require.Len(t, got, 24)
			default:
				require.Len(t, got, 25)
				require.EqualValues(t, 1, got[0].Requests)
				require.EqualValues(t, 1, got[24].Requests)
			}
		}
	}
	// Missing individual hours remain sparse, not silently backfilled from logs.
	exec(`DELETE FROM usage_dashboard_hourly WHERE bucket_start = '2026-01-01 13:00+08'`)
	sparse := query(partial, "hour", true, 1)
	require.Len(t, sparse, 24)
	require.Equal(t, "2026-01-01 14:00", sparse[1].Date)

	// An incompatible SQL session must not serve that sparse middle.
	exec(`SET LOCAL TIME ZONE 'Asia/Kathmandu'`)
	require.Equal(t, query(partial, "day", false, 1), query(partial, "day", true, 2))
	exec(`SET LOCAL TIME ZONE 'Asia/Shanghai';
		DELETE FROM usage_dashboard_hourly WHERE bucket_start > '2026-01-01 12:00+08' AND bucket_start < '2026-01-02 12:00+08'`)
	// Both edge hours exist in both tables, but neither is a full hour.
	require.Equal(t, query(partial, "hour", false, 1), query(partial, "hour", true, 2))
}
