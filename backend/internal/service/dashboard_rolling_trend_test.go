//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

type rollingTrendUsageRepo struct {
	UsageLogRepository
	filters []usagestats.UsageLogFilters
}

func (r *rollingTrendUsageRepo) GetUsageTrendWithUsageFilters(_ context.Context, _, _ time.Time, _ string, f usagestats.UsageLogFilters) ([]usagestats.TrendDataPoint, error) {
	r.filters = append(r.filters, f)
	return nil, nil
}

type rollingTrendWatermarkRepo struct {
	dashboardAggregationRepoStub
	reads int
	delay time.Duration
}

func (r *rollingTrendWatermarkRepo) GetAggregationWatermark(ctx context.Context) (time.Time, error) {
	r.reads++
	time.Sleep(r.delay)
	return r.dashboardAggregationRepoStub.GetAggregationWatermark(ctx)
}

func TestRollingTrendWatermark(t *testing.T) {
	useGroupUsageTestTimezone(t, "Asia/Shanghai")
	for _, tc := range []struct {
		name                   string
		at, offset, lag, delay time.Duration
		disabled, fresh        bool
		err                    error
		reads                  int
	}{
		{name: "current minute", reads: 1, fresh: true},
		{name: "minute changes during read", at: 59 * time.Second, delay: time.Second, reads: 1},
		{name: "covers last full hour", at: time.Minute, lag: time.Minute, reads: 1, fresh: true},
		{name: "misses last full hour", at: time.Minute, lag: time.Minute + time.Second, reads: 1},
		{name: "at configured staleness limit", at: 30 * time.Minute, lag: 5 * time.Minute, reads: 1, fresh: true},
		{name: "stale", at: 30 * time.Minute, lag: 5*time.Minute + time.Second, reads: 1},
		{name: "future watermark", lag: -time.Second, reads: 1},
		{name: "disabled", disabled: true},
		{name: "pinned previous minute", offset: -time.Minute},
		{name: "before backfill", offset: -36 * time.Hour},
		{name: "extended log retention", offset: -48 * time.Hour},
		{name: "extended hourly retention", offset: -60 * time.Hour},
		{name: "future cutoff", offset: time.Minute},
		{name: "unavailable", err: errors.New("no watermark"), reads: 1},
		{name: "timeout", err: context.DeadlineExceeded, reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(tc.at) // fake clock starts exactly on the hour
				end := time.Now().UTC().Truncate(time.Minute).Add(tc.offset)
				usage, agg := &rollingTrendUsageRepo{}, &rollingTrendWatermarkRepo{delay: tc.delay}
				agg.watermark, agg.err = time.Now().Add(-tc.lag), tc.err
				svc := NewDashboardService(usage, agg, nil, nil)
				svc.aggEnabled, svc.aggLookback = !tc.disabled, 4*time.Minute
				f := usagestats.UsageLogFilters{RollingRange: true, RollingHourlyFresh: true}
				_, err := svc.GetUsageTrendWithUsageFilters(t.Context(), end.Add(-24*time.Hour), end, "hour", f)
				require.Equal(t, tc.reads, agg.reads)
				if tc.err == context.DeadlineExceeded {
					require.ErrorIs(t, err, tc.err)
					require.Empty(t, usage.filters)
					return
				}
				require.NoError(t, err)
				f.RollingHourlyFresh = tc.fresh
				require.Equal(t, []usagestats.UsageLogFilters{f}, usage.filters)
			})
		})
	}
}

func TestRollingTrendSkipsWatermark(t *testing.T) {
	useGroupUsageTestTimezone(t, "UTC")
	synctest.Test(t, func(t *testing.T) {
		// A historical cutoff would skip the watermark even if filters were ignored.
		end := time.Now().UTC().Truncate(time.Minute)
		agg := &rollingTrendWatermarkRepo{}
		svc := NewDashboardService(&rollingTrendUsageRepo{}, agg, nil, nil)
		query := func(period time.Duration, granularity string, f usagestats.UsageLogFilters) {
			t.Helper()
			_, err := svc.GetUsageTrendWithUsageFilters(t.Context(), end.Add(-period), end, granularity, f)
			require.NoError(t, err)
		}
		var flag bool
		var billing int8
		var request int16
		for _, f := range []usagestats.UsageLogFilters{
			{UserID: 1}, {APIKeyID: 1}, {AccountID: 1}, {GroupID: 1}, {RequestID: "req"}, {Model: "m"},
			{Stream: &flag}, {RequestType: &request}, {BillingType: &billing}, {BillingMode: "image"},
			{NativeCompactionV2: &flag}, {UpstreamModelMismatch: &flag},
		} {
			f.RollingRange = true
			query(24*time.Hour, "day", f)
		}
		rolling := usagestats.UsageLogFilters{RollingRange: true}
		query(24*time.Hour, "hour", usagestats.UsageLogFilters{})
		query(24*time.Hour, "week", rolling)
		query(24*time.Hour-time.Minute, "hour", rolling)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := svc.GetUsageTrendWithUsageFilters(ctx, end.Add(-24*time.Hour), end, "hour", rolling)
		require.ErrorIs(t, err, context.Canceled)
		require.Zero(t, agg.reads)
		query(24*time.Hour, "day", rolling)
		require.Equal(t, 1, agg.reads)
	})
}
