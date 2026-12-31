//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestChannelMonitorListAvailability24h(t *testing.T) {
	ctx := context.Background()
	repo := NewChannelMonitorRepository(integrationEntClient, integrationDB)
	create := func(name string) int64 {
		t.Helper()
		monitor := &service.ChannelMonitor{
			Name: name, Provider: service.MonitorProviderOpenAI,
			Endpoint: "https://example.invalid", APIKey: "unused",
			PrimaryModel: "primary", ExtraModels: []string{"extra"},
			Enabled: true, IntervalSeconds: 60,
		}
		require.NoError(t, repo.Create(ctx, monitor))
		t.Cleanup(func() { _ = repo.Delete(ctx, monitor.ID) })
		return monitor.ID
	}
	mixed, down, stale := create("mixed"), create("down"), create("stale")
	now := time.Now()
	require.NoError(t, repo.InsertHistoryBatch(ctx, []*service.ChannelMonitorHistoryRow{
		{MonitorID: mixed, Model: "primary", Status: service.MonitorStatusDegraded, CheckedAt: now.Add(-time.Hour)},
		{MonitorID: mixed, Model: "primary", Status: service.MonitorStatusFailed, CheckedAt: now.Add(-23 * time.Hour)},
		{MonitorID: mixed, Model: "primary", Status: service.MonitorStatusOperational, CheckedAt: now.Add(-25 * time.Hour)},
		{MonitorID: down, Model: "primary", Status: service.MonitorStatusError, CheckedAt: now.Add(-time.Hour)},
		{MonitorID: stale, Model: "primary", Status: service.MonitorStatusOperational, CheckedAt: now.Add(-25 * time.Hour)},
		{MonitorID: stale, Model: "extra", Status: service.MonitorStatusOperational, CheckedAt: now.Add(-time.Hour)},
	}))

	views, err := service.NewChannelMonitorService(repo, nil).ListUserView(ctx)
	require.NoError(t, err)
	byID := make(map[int64]*service.UserMonitorView)
	for _, v := range views {
		byID[v.ID] = v
	}
	for _, id := range []int64{mixed, down, stale} {
		require.Contains(t, byID, id)
	}
	require.NotNil(t, byID[mixed].Availability24h)
	require.Equal(t, 50.0, *byID[mixed].Availability24h)
	require.InDelta(t, 200.0/3, byID[mixed].Availability7d, 0.001)
	require.NotNil(t, byID[down].Availability24h)
	require.Zero(t, *byID[down].Availability24h)
	require.Nil(t, byID[stale].Availability24h)
	require.Equal(t, 100.0, byID[stale].Availability7d)
}
