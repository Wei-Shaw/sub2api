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

func TestRollingTrendHourlyRetention(t *testing.T) {
	useGroupUsageTestTimezone(t, "America/New_York")
	// Subtracting three local days across fall-back would retain an extra hour.
	base := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	const day = 24 * time.Hour
	for _, tc := range []struct {
		name       string
		hourlyDays int
		endOffset  time.Duration // relative to base
		elapsed    time.Duration // since base at query time
		readDelay  time.Duration
		wantReads  int
		wantHybrid bool
	}{
		{name: "aligned exactly at cutoff", hourlyDays: 1, wantReads: 1, wantHybrid: true},
		{name: "aligned just expired", hourlyDays: 1, elapsed: time.Nanosecond},
		{name: "only raw leading edge expired", hourlyDays: 1, endOffset: time.Minute, elapsed: 30 * time.Minute, wantReads: 1, wantHybrid: true},
		{name: "rounded first hour expired", hourlyDays: 1, endOffset: time.Minute, elapsed: time.Hour + time.Nanosecond},
		{name: "expired during watermark read", hourlyDays: 1, readDelay: time.Nanosecond, wantReads: 1},
		{name: "UTC cutoff across fall-back", hourlyDays: 3, endOffset: -2 * day, elapsed: time.Minute},
		{name: "default retains 180 days", endOffset: -179 * day, wantReads: 1, wantHybrid: true},
		{name: "default expires beyond 180 days", endOffset: -179 * day, elapsed: time.Nanosecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(time.Until(base.Add(tc.elapsed)))
				end := base.Add(tc.endOffset)
				cfg := &config.Config{}
				cfg.DashboardAgg.Enabled = true
				cfg.DashboardAgg.Retention.HourlyDays = tc.hourlyDays
				usage := &rollingTrendUsageRepo{points: []usagestats.TrendDataPoint{{Requests: 1}}}
				agg := &rollingTrendWatermarkRepo{delay: tc.readDelay}
				agg.watermark = time.Now()
				svc := NewDashboardService(usage, agg, nil, cfg)
				filters := usagestats.UsageLogFilters{Rolling24h: true, RollingHourlyFresh: true}
				points, err := svc.GetUsageTrendWithUsageFilters(t.Context(), end.Add(-day), end, "hour", filters)
				require.NoError(t, err)
				require.Equal(t, tc.wantReads, agg.reads)
				filters.RollingHourlyFresh = tc.wantHybrid
				require.Equal(t, []usagestats.UsageLogFilters{filters}, usage.filters)
				require.Equal(t, usage.points, points)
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
