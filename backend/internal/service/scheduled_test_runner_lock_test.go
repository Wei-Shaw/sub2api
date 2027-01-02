//go:build unit

package service

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type countingPlanRepo struct {
	ScheduledTestPlanRepository
	listDue   atomic.Int64
	onListDue func()
}

func (r *countingPlanRepo) ListDue(context.Context, time.Time) ([]*ScheduledTestPlan, error) {
	r.listDue.Add(1)
	if r.onListDue != nil {
		r.onListDue()
	}
	return nil, nil
}

func TestScheduledTestRunner_SkipsWhilePeerRuns(t *testing.T) {
	ctx := context.Background()
	cache := &fakeLeaderLockCache{}
	repo := &countingPlanRepo{}
	runner := NewScheduledTestRunnerService(repo, nil, nil, nil, nil, nil)
	runner.SetLeaderLock(cache, nil)

	ok, err := cache.TryAcquireLeaderLock(ctx, scheduledTestRunnerLeaderLockKey, "peer", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	runner.runDuePlans()
	require.Zero(t, repo.listDue.Load(), "a peer holds the lock: due plans must not be scanned")

	require.NoError(t, cache.ReleaseLeaderLock(ctx, scheduledTestRunnerLeaderLockKey, "peer"))
	repo.onListDue = func() {
		require.Equal(t, runner.instanceID, cache.heldBy(scheduledTestRunnerLeaderLockKey))
	}
	runner.runDuePlans()
	require.EqualValues(t, 1, repo.listDue.Load())
	require.Empty(t, cache.heldBy(scheduledTestRunnerLeaderLockKey))
}

func TestScheduledTestRunner_NoLockRunsUngated(t *testing.T) {
	repo := &countingPlanRepo{}
	runner := NewScheduledTestRunnerService(repo, nil, nil, nil, nil, nil)
	runner.runDuePlans()
	require.EqualValues(t, 1, repo.listDue.Load())
}
