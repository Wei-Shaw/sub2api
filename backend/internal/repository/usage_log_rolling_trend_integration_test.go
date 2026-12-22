//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRollingTrendPostgres(t *testing.T) {
	useGroupUsageRepositoryTestTimezone(t, "Asia/Shanghai")
	ctx := t.Context()
	tx := testTx(t)
	exec := func(t *testing.T, statement string) {
		t.Helper()
		_, err := tx.ExecContext(ctx, statement)
		require.NoError(t, err)
	}
	exec(t, `SET LOCAL search_path TO pg_temp;
		SET LOCAL TIME ZONE 'Asia/Shanghai';
		CREATE TEMP TABLE usage_logs (
			created_at timestamptz PRIMARY KEY, input_tokens integer, output_tokens integer,
			cache_creation_tokens integer, cache_read_tokens integer,
			total_cost numeric(20,10), actual_cost numeric(20,10),
			account_stats_cost numeric, account_rate_multiplier numeric, duration_ms integer
		);
		CREATE TEMP TABLE usage_dashboard_hourly (LIKE public.usage_dashboard_hourly INCLUDING INDEXES);
		CREATE TEMP TABLE usage_dashboard_hourly_users (LIKE public.usage_dashboard_hourly_users);
		INSERT INTO usage_logs
		SELECT ts, 1000000000, 2, 3, 4, 0.0000000003, 0.0000000001
		FROM generate_series('2026-01-01 12:00+08'::timestamptz, '2026-01-02 12:30+08'::timestamptz, interval '30 minutes') AS ts;`)

	writer := newDashboardAggregationRepositoryWithSQL(tx)

	counter := &rollingTrendSQLCounter{sqlExecutor: tx}
	repo := &usageLogRepository{sql: counter}
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	require.NoError(t, writer.upsertHourlyAggregates(ctx, start, start.Add(25*time.Hour)))
	query := func(t *testing.T, start time.Time, granularity string, hybrid bool, attempts int) []TrendDataPoint {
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
			raw := query(t, from, granularity, false, 1)
			got := query(t, from, granularity, true, 1)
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
	// A partial backfill must not mask usage in a missing full hour.
	exec(t, `DELETE FROM usage_dashboard_hourly WHERE bucket_start = '2026-01-01 13:00+08'`)
	for _, from := range []time.Time{start, partial} {
		for _, granularity := range []string{"hour", "day"} {
			require.Equal(t, query(t, from, granularity, false, 1), query(t, from, granularity, true, 2))
		}
	}
	// With no logs in that hour, a sparse aggregate is complete.
	exec(t, `DELETE FROM usage_logs WHERE created_at >= '2026-01-01 13:00+08' AND created_at < '2026-01-01 14:00+08'`)
	sparse := query(t, partial, "hour", true, 1)
	require.Equal(t, query(t, partial, "hour", false, 1), sparse)
	require.Len(t, sparse, 24)
	require.Equal(t, "2026-01-01 14:00", sparse[1].Date)

	// An incompatible SQL session must not serve that sparse middle.
	exec(t, `SET LOCAL TIME ZONE 'Asia/Kathmandu'`)
	require.Equal(t, query(t, partial, "day", false, 1), query(t, partial, "day", true, 2))
	exec(t, `SET LOCAL TIME ZONE 'Asia/Shanghai';
		DELETE FROM usage_dashboard_hourly WHERE bucket_start > '2026-01-01 12:00+08' AND bucket_start < '2026-01-02 12:00+08'`)
	// Both edge hours exist in both tables, but neither is a full hour.
	require.Equal(t, query(t, partial, "hour", false, 1), query(t, partial, "hour", true, 2))

	exec(t, `CREATE TEMP TABLE users (id bigint, email text, username text);
		CREATE TEMP TABLE api_keys (id bigint, name text);
		ALTER TABLE usage_logs ADD COLUMN user_id bigint DEFAULT 7, ADD COLUMN api_key_id bigint DEFAULT 8`)

	// Include the preceding two hours so the production writer sees both
	// occurrences of a repeated hour, even when the window starts mid-fold.
	seedMinutes := func(t *testing.T, from time.Time) {
		t.Helper()
		exec(t, `TRUNCATE usage_logs, usage_dashboard_hourly`)
		_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs
			SELECT $1::timestamptz + n * interval '1 minute',
			       CASE WHEN n = 0 THEN 1 WHEN n < 0 OR n = 1440 THEN 100 ELSE 0 END,
			       0, 0, 0, 0, 0, 0 FROM generate_series(-120,1440) AS n`, from)
		require.NoError(t, err)
		require.NoError(t, writer.upsertHourlyAggregates(ctx, from.Add(-2*time.Hour), from.Add(25*time.Hour)))
	}

	for _, tc := range []struct {
		writerZone, start string
		hourly            bool
	}{
		{"America/New_York", "2026-11-01T06:00:00Z", false},
		{"America/New_York", "2026-11-01T06:30:00Z", true},
		{"Antarctica/Troll", "2026-10-23T23:30:00Z", true}, // only raw tail overlaps
		{"Antarctica/Troll", "2026-10-24T00:00:00Z", false},
		{"Antarctica/Troll", "2026-10-24T00:30:00Z", false},
		{"Antarctica/Troll", "2026-10-25T01:30:00Z", false},
		{"Antarctica/Troll", "2026-10-25T02:00:00Z", false},
		{"Antarctica/Troll", "2026-10-25T02:30:00Z", true},
		{"Australia/Lord_Howe", "2026-04-04T15:00:00Z", false},
	} {
		t.Run("writer/"+tc.writerZone+"/"+tc.start, func(t *testing.T) {
			useGroupUsageRepositoryTestTimezone(t, tc.writerZone)
			from, err := time.Parse(time.RFC3339, tc.start)
			require.NoError(t, err)
			seedMinutes(t, from)
			for _, granularity := range []string{"hour", "day"} {
				raw := query(t, from, granularity, false, 1)
				got := query(t, from, granularity, true, 1)
				require.Equal(t, tc.hourly, counter.hourly)
				require.Equal(t, raw, got)
				var requests, tokens int64
				for _, point := range got {
					requests += point.Requests
					tokens += point.TotalTokens
				}
				require.EqualValues(t, 1440, requests)
				require.EqualValues(t, 1, tokens)
			}
		})
	}

	// Compute labels independently of both SQL paths, including the repeated fall-back hour.
	for _, tc := range []struct {
		zone, cutoff string
		hourly       bool
	}{
		{"CET", "2026-07-01T22:00:00Z", true},
		{"EET", "2026-07-01T21:00:00Z", true},
		{"MET", "2026-07-01T22:00:00Z", true},
		{"WET", "2026-07-01T23:00:00Z", true},
		{"CET", "2026-03-29T22:00:00Z", false},
		{"Asia/Kathmandu", "2026-12-16T18:15:00Z", false},
		{"Asia/Shanghai", "2026-12-16T16:00:00Z", true},
		{"Asia/Shanghai", "2026-12-16T18:15:00Z", true},
		{"Asia/Tokyo", "2026-12-16T15:00:00Z", true},
		{"Asia/Tokyo", "2026-12-16T15:30:00Z", true},
		{"Asia/Kolkata", "2026-12-16T18:30:00Z", false},
		{"America/New_York", "2026-03-08T18:30:00Z", false},
		{"America/New_York", "2026-11-01T18:30:00Z", false},
		{"America/New_York", "2026-11-01T06:00:00Z", false},
		{"America/New_York", "2026-11-02T06:00:00Z", true},
		{"Australia/Lord_Howe", "2026-04-05T04:00:00Z", false},
		{"UTC+8", "2026-12-16T16:00:00Z", true},
	} {
		t.Run(tc.zone+"/"+tc.cutoff, func(t *testing.T) {
			loc := time.FixedZone("UTC+8", 8*3600)
			if tc.zone != "UTC+8" {
				var err error
				loc, err = time.LoadLocation(tc.zone)
				require.NoError(t, err)
			}
			until, err := time.Parse(time.RFC3339, tc.cutoff)
			require.NoError(t, err)
			from := until.In(loc).Add(-24 * time.Hour)
			seedMinutes(t, from)
			for granularity, layout := range map[string]string{"day": time.DateOnly, "hour": "2006-01-02 15:00"} {
				want := map[string]int64{}
				for at := from; at.Before(until); at = at.Add(time.Minute) {
					want[at.Format(layout)]++
				}
				if granularity == "day" {
					switch tc.cutoff {
					case "2026-12-16T18:15:00Z":
						if tc.zone == "Asia/Kathmandu" {
							require.Equal(t, map[string]int64{"2026-12-16": 1440}, want)
						} else {
							require.Equal(t, map[string]int64{"2026-12-16": 1305, "2026-12-17": 135}, want)
						}
					case "2026-07-01T22:00:00Z":
						require.Equal(t, map[string]int64{"2026-07-01": 1440}, want)
					}
				}
				for _, hybrid := range []bool{false, true} {
					points := query(t, from, granularity, hybrid, 1)
					require.Equal(t, hybrid && tc.hourly, counter.hourly)
					got := map[string]int64{}
					var tokens int64
					for _, p := range points {
						got[p.Date] = p.Requests
						tokens += p.TotalTokens
					}
					require.Len(t, points, len(want))
					require.Equal(t, want, got)
					require.EqualValues(t, 1, tokens)
				}

				users, err := repo.GetUserUsageTrend(ctx, from, until, granularity, 10, "tokens", true)
				require.NoError(t, err)
				keys, err := repo.GetAPIKeyUsageTrend(ctx, from, until, granularity, 10, true)
				require.NoError(t, err)
				require.Len(t, users, len(want))
				require.Len(t, keys, len(want))
				for i, user := range users {
					require.EqualValues(t, 7, user.UserID)
					require.EqualValues(t, 8, keys[i].APIKeyID)
					require.Equal(t, user.Date, keys[i].Date)
					require.EqualValues(t, want[user.Date], user.Requests)
					require.EqualValues(t, want[user.Date], keys[i].Requests)
				}
			}
		})
	}
}
