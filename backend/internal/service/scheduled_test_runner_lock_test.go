//go:build unit

package service

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// countingPlanRepo counts ListDue calls; the runner calls nothing else when no
// plan is due.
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

// Two instances share the plans (replicas, or both colours during a blue-green
// switch): while one runs the due plans, the other skips its tick.
func TestScheduledTestRunner_SkipsWhilePeerRuns(t *testing.T) {
	ctx := context.Background()
	cache := &fakeLeaderLockCache{}
	repo := &countingPlanRepo{}
	runner := NewScheduledTestRunnerService(repo, nil, nil, nil, nil)
	runner.SetLeaderLock(cache, nil)

	ok, err := cache.TryAcquireLeaderLock(ctx, scheduledTestRunnerLeaderLockKey, "peer", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	runner.runDuePlans()
	require.Zero(t, repo.listDue.Load(), "a peer holds the lock: no plans may be listed")

	require.NoError(t, cache.ReleaseLeaderLock(ctx, scheduledTestRunnerLeaderLockKey, "peer"))
	repo.onListDue = func() {
		require.Equal(t, runner.instanceID, cache.heldBy(scheduledTestRunnerLeaderLockKey), "the lock is held during the run")
	}
	runner.runDuePlans()
	require.EqualValues(t, 1, repo.listDue.Load())
	require.Empty(t, cache.heldBy(scheduledTestRunnerLeaderLockKey), "the lock is released after the run")
}

func TestScheduledTestRunner_NoLockRunsUngated(t *testing.T) {
	repo := &countingPlanRepo{}
	runner := NewScheduledTestRunnerService(repo, nil, nil, nil, nil)
	runner.runDuePlans()
	require.EqualValues(t, 1, repo.listDue.Load())
}
