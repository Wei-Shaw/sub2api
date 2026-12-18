//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

type rollingTrendUsageRepo struct {
	UsageLogRepository
	filters []usagestats.UsageLogFilters
	points  []usagestats.TrendDataPoint
}

func (r *rollingTrendUsageRepo) GetUsageTrendWithUsageFilters(_ context.Context, _, _ time.Time, _ string, f usagestats.UsageLogFilters) ([]usagestats.TrendDataPoint, error) {
	r.filters = append(r.filters, f)
	return r.points, nil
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
	useGroupUsageTestTimezone(t, "UTC")
	for _, tc := range []struct {
		name     string
		lag      time.Duration
		disabled bool
		err      error
		fresh    bool
	}{
		{name: "covers open-hour boundary", lag: time.Minute, fresh: true},
		{name: "fresh but misses last complete hour", lag: time.Minute + time.Second},
		{name: "future", lag: -time.Second},
		{name: "disabled", disabled: true},
		{name: "unavailable", err: errors.New("no watermark")},
		{name: "timeout", err: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(time.Minute) // fake clock starts exactly on the hour
				end := time.Now().UTC()
				usage := &rollingTrendUsageRepo{}
				agg := &rollingTrendWatermarkRepo{}
				agg.watermark, agg.err = end.Add(-tc.lag), tc.err
				svc := NewDashboardService(usage, agg, nil, nil)
				svc.aggEnabled = !tc.disabled
				filters := usagestats.UsageLogFilters{Rolling24h: true, RollingHourlyFresh: true}
				_, err := svc.GetUsageTrendWithUsageFilters(t.Context(), end.Add(-24*time.Hour), end, "day", filters)
				if tc.err == context.DeadlineExceeded {
					require.ErrorIs(t, err, tc.err)
					require.Empty(t, usage.filters)
					return
				}
				require.NoError(t, err)
				if tc.disabled {
					require.Zero(t, agg.reads)
				} else {
					require.Equal(t, 1, agg.reads)
				}
				filters.RollingHourlyFresh = tc.fresh
				require.Equal(t, []usagestats.UsageLogFilters{filters}, usage.filters)
			})
		})
	}
}

func TestRollingTrendCurrentWindow(t *testing.T) {
	useGroupUsageTestTimezone(t, "Asia/Shanghai")
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		end    time.Time
		delay  time.Duration
		reads  int
		hybrid bool
	}{
		{name: "current minute", end: base, reads: 1, hybrid: true},
		{name: "minute changes during watermark read", end: base, delay: time.Second, reads: 1},
		{name: "pinned previous minute", end: base.Add(-time.Minute)},
		{name: "extended log retention cannot restore deleted rows", end: base.Add(-48 * time.Hour)},
		{name: "extended hourly retention cannot restore old buckets", end: base.Add(-60 * time.Hour)},
		{name: "before startup backfill", end: base.Add(-36 * time.Hour)},
		{name: "future", end: base.Add(time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(time.Until(base.Add(59 * time.Second)))
				cfg := &config.Config{}
				cfg.DashboardAgg.Enabled = true
				cfg.DashboardAgg.Retention.UsageLogsDays = 7
				cfg.DashboardAgg.Retention.HourlyDays = 30
				usage := &rollingTrendUsageRepo{}
				agg := &rollingTrendWatermarkRepo{delay: tc.delay}
				agg.watermark = time.Now()
				svc := NewDashboardService(usage, agg, nil, cfg)
				filters := usagestats.UsageLogFilters{Rolling24h: true, RollingHourlyFresh: true}
				_, err := svc.GetUsageTrendWithUsageFilters(t.Context(), tc.end.Add(-24*time.Hour), tc.end, "hour", filters)
				require.NoError(t, err)
				require.Equal(t, tc.reads, agg.reads)
				filters.RollingHourlyFresh = tc.hybrid
				require.Equal(t, []usagestats.UsageLogFilters{filters}, usage.filters)
			})
		})
	}
}

func TestRollingTrendConfiguredStaleness(t *testing.T) {
	useGroupUsageTestTimezone(t, "UTC")
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(30 * time.Minute)
		end := time.Now().UTC()
		usage := &rollingTrendUsageRepo{}
		agg := &rollingTrendWatermarkRepo{}
		svc := NewDashboardService(usage, agg, nil, nil)
		svc.aggInterval, svc.aggLookback = time.Minute, 4*time.Minute
		for _, lag := range []time.Duration{5 * time.Minute, 5*time.Minute + time.Second} {
			agg.watermark = end.Add(-lag)
			_, err := svc.GetUsageTrendWithUsageFilters(t.Context(), end.Add(-24*time.Hour), end, "hour", usagestats.UsageLogFilters{Rolling24h: true})
			require.NoError(t, err)
		}
		require.Len(t, usage.filters, 2)
		require.True(t, usage.filters[0].RollingHourlyFresh)
		require.False(t, usage.filters[1].RollingHourlyFresh)
	})
}

func TestRollingTrendSkipsWatermark(t *testing.T) {
	usage := &rollingTrendUsageRepo{}
	agg := &rollingTrendWatermarkRepo{}
	svc := NewDashboardService(usage, agg, nil, nil)
	end := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	start := end.Add(-24 * time.Hour)
	var flag bool
	var billing int8
	var request int16
	for _, f := range []usagestats.UsageLogFilters{
		{UserID: 1}, {APIKeyID: 1}, {AccountID: 1}, {GroupID: 1}, {RequestID: "req"}, {Model: "m"},
		{Stream: &flag}, {RequestType: &request}, {BillingType: &billing}, {BillingMode: "image"},
		{NativeCompactionV2: &flag}, {UpstreamModelMismatch: &flag},
	} {
		f.Rolling24h = true
		_, err := svc.GetUsageTrendWithUsageFilters(t.Context(), start, end, "day", f)
		require.NoError(t, err)
	}
	rolling := usagestats.UsageLogFilters{Rolling24h: true}
	_, err := svc.GetUsageTrendWithUsageFilters(t.Context(), start, end, "hour", usagestats.UsageLogFilters{})
	require.NoError(t, err)
	_, err = svc.GetUsageTrendWithUsageFilters(t.Context(), start, end, "week", rolling)
	require.NoError(t, err)
	_, err = svc.GetUsageTrendWithUsageFilters(t.Context(), start.Add(time.Minute), end, "hour", rolling)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = svc.GetUsageTrendWithUsageFilters(ctx, start, end, "hour", rolling)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, agg.reads)
}
