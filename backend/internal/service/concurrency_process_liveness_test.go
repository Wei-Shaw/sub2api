//go:build unit

package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type livenessConcurrencyCacheStub struct {
	stubConcurrencyCacheForTest
	mu            sync.Mutex
	events        []string
	registerErr   error
	registeredPfx string
	cleanupPfx    string
	cleanupHost   string
	cleanupTTL    time.Duration
}

func (c *livenessConcurrencyCacheStub) RegisterProcessHeartbeat(_ context.Context, prefix string, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "register")
	c.registeredPfx = prefix
	return c.registerErr
}

func (c *livenessConcurrencyCacheStub) CleanupStaleProcessSlotsWithLiveness(_ context.Context, prefix string, host string, heartbeatTTL time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "cleanup_liveness")
	c.cleanupPfx = prefix
	c.cleanupHost = host
	c.cleanupTTL = heartbeatTTL
	return c.cleanupErr
}

func (c *livenessConcurrencyCacheStub) snapshotEvents() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, len(c.events))
	copy(out, c.events)
	return out
}

func (c *livenessConcurrencyCacheStub) getCleanupPfx() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cleanupPfx
}

func TestCleanupStaleProcessSlotsOnStartup_RegistersBeforeCleanup(t *testing.T) {
	cache := &livenessConcurrencyCacheStub{}
	svc := NewConcurrencyService(cache)

	require.NoError(t, svc.CleanupStaleProcessSlotsOnStartup(context.Background()))
	require.Equal(t, []string{"register", "cleanup_liveness"}, cache.events)
	require.Equal(t, RequestIDPrefix(), cache.registeredPfx)
	require.Equal(t, RequestIDPrefix(), cache.cleanupPfx)
	require.Equal(t, defaultProcessHeartbeatTTL, cache.cleanupTTL)
}

func TestCleanupStaleProcessSlotsOnStartup_SkipsCleanupWhenHeartbeatFails(t *testing.T) {
	wantErr := errors.New("redis unavailable")
	cache := &livenessConcurrencyCacheStub{registerErr: wantErr}
	svc := NewConcurrencyService(cache)

	err := svc.CleanupStaleProcessSlotsOnStartup(context.Background())
	require.ErrorIs(t, err, wantErr)
	require.Equal(t, []string{"register"}, cache.events, "cleanup must be skipped when heartbeat fails")
	require.Empty(t, cache.cleanupPfx)
}

func TestCleanupStaleProcessSlotsOnStartup_FallsBackWithoutLivenessSupport(t *testing.T) {
	cache := &trackingConcurrencyCache{}
	svc := NewConcurrencyService(cache)

	require.NoError(t, svc.CleanupStaleProcessSlotsOnStartup(context.Background()))
	require.Equal(t, RequestIDPrefix(), cache.cleanupPrefix)
}

func TestProvideConcurrencyService_RespectsSkipSwitchWithLiveness(t *testing.T) {
	t.Setenv(SkipStartupSlotCleanupEnv, "")
	cfg := &config.Config{}
	cache := &livenessConcurrencyCacheStub{}

	ProvideConcurrencyService(cache, nil, cfg)
	require.Equal(t, []string{"register", "cleanup_liveness"}, cache.snapshotEvents()[:2])

	cfg.Gateway.Scheduling.SkipStartupSlotCleanup = true
	cache = &livenessConcurrencyCacheStub{}
	ProvideConcurrencyService(cache, nil, cfg)
	require.Empty(t, cache.getCleanupPfx(), "startup cleanup must be skipped when configured")
	require.Eventually(t, func() bool {
		events := cache.snapshotEvents()
		return len(events) >= 1 && events[0] == "register"
	}, time.Second, 10*time.Millisecond, "heartbeat should still start when startup cleanup is skipped")
}
