//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRunner_PeersShareOneCheckPerInterval(t *testing.T) {
	cache := &fakeLeaderLockCache{}
	m := &ChannelMonitor{ID: 7, Name: "m7", Enabled: true, IntervalSeconds: 60}
	svcA := &stubMonitorSvc{enabled: []*ChannelMonitor{m}}
	svcB := &stubMonitorSvc{enabled: []*ChannelMonitor{m}}
	a := newRunnerForTest(svcA)
	a.SetLeaderLock(cache)
	b := newRunnerForTest(svcB)
	b.SetLeaderLock(cache)
	defer a.Stop()
	defer b.Stop()

	a.Start()
	waitFor(t, 2*time.Second, "first instance checks at startup", func() bool { return svcA.runCount.Load() == 1 })
	b.Start()
	time.Sleep(200 * time.Millisecond)
	require.Zero(t, svcB.runCount.Load(), "the check is claimed by the first instance")
	require.Equal(t, a.instanceID, cache.heldBy(channelMonitorCheckLockKeyPrefix+"7"))
}

func TestRunner_ScheduleChecksAtOnceEvenIfClaimed(t *testing.T) {
	cache := &fakeLeaderLockCache{}
	ok, err := cache.TryAcquireLeaderLock(context.Background(), channelMonitorCheckLockKeyPrefix+"9", "peer", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)

	svc := &stubMonitorSvc{}
	r := newRunnerForTest(svc)
	r.SetLeaderLock(cache)
	defer r.Stop()
	r.Start()
	r.Schedule(&ChannelMonitor{ID: 9, Name: "m9", Enabled: true, IntervalSeconds: 60})
	waitFor(t, 2*time.Second, "edited monitor is checked at once", func() bool { return svc.runCount.Load() == 1 })
}

func TestRunner_ClaimErrorChecksAnyway(t *testing.T) {
	cache := &fakeLeaderLockCache{acquireErr: errors.New("redis down")}
	svc := &stubMonitorSvc{enabled: []*ChannelMonitor{{ID: 3, Name: "m3", Enabled: true, IntervalSeconds: 60}}}
	r := newRunnerForTest(svc)
	r.SetLeaderLock(cache)
	defer r.Stop()
	r.Start()
	waitFor(t, 2*time.Second, "check runs when the lock backend fails", func() bool { return svc.runCount.Load() == 1 })
}

func TestScheduledMonitor_ClaimTTLShorterThanShortestDelay(t *testing.T) {
	cases := []struct{ interval, jitter time.Duration }{
		{60 * time.Second, 0},
		{60 * time.Second, 20 * time.Second},
		{15 * time.Second, 0},
		{20 * time.Second, 10 * time.Second},
	}
	for _, tc := range cases {
		task := &scheduledMonitor{interval: tc.interval, jitter: tc.jitter}
		ttl := task.claimTTL()
		require.Positive(t, ttl)
		for i := 0; i < 500; i++ {
			require.Less(t, ttl, task.nextDelay(), "interval=%s jitter=%s", tc.interval, tc.jitter)
		}
	}
}
