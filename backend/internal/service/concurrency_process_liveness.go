package service

import (
	"context"
	"os"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// ProcessLivenessCache is an optional ConcurrencyCache extension that tracks
// live process heartbeats so startup cleanup spares active peer replicas and
// legacy heartbeat-less instances during rolling upgrades.
type ProcessLivenessCache interface {
	RegisterProcessHeartbeat(ctx context.Context, prefix string, host string) error
	CleanupStaleProcessSlotsWithLiveness(ctx context.Context, activeRequestPrefix string, host string, heartbeatTTL time.Duration) error
}

const (
	defaultProcessHeartbeatInterval = 10 * time.Second
	defaultProcessHeartbeatTTL      = 60 * time.Second
	processHeartbeatOperationTO     = 2 * time.Second
)

func processHostname() string {
	host, err := os.Hostname()
	if err != nil {
		return ""
	}
	return host
}

// CleanupStaleProcessSlotsOnStartup registers a process heartbeat (when
// supported by the cache) before running liveness-aware startup cleanup.
// If heartbeat registration fails, cleanup is skipped rather than risking
// active slots held by other processes; residue still expires via slot TTL.
func (s *ConcurrencyService) CleanupStaleProcessSlotsOnStartup(ctx context.Context) error {
	if s == nil || s.cache == nil {
		return nil
	}
	liveness, ok := s.cache.(ProcessLivenessCache)
	if !ok {
		return s.CleanupStaleProcessSlots(ctx)
	}

	prefix := RequestIDPrefix()
	host := processHostname()
	if err := liveness.RegisterProcessHeartbeat(ctx, prefix, host); err != nil {
		logger.LegacyPrintf("service.concurrency", "Warning: register process heartbeat failed, skipping startup slot cleanup: %v", err)
		return err
	}
	return liveness.CleanupStaleProcessSlotsWithLiveness(ctx, prefix, host, defaultProcessHeartbeatTTL)
}

// StartProcessHeartbeat keeps this process's liveness record fresh in Redis so
// future peer startups can distinguish live processes from exited ones.
func (s *ConcurrencyService) StartProcessHeartbeat(interval time.Duration) {
	if s == nil || s.cache == nil || interval <= 0 {
		return
	}
	liveness, ok := s.cache.(ProcessLivenessCache)
	if !ok {
		return
	}

	prefix := RequestIDPrefix()
	host := processHostname()
	refresh := func() {
		ctx, cancel := context.WithTimeout(context.Background(), processHeartbeatOperationTO)
		err := liveness.RegisterProcessHeartbeat(ctx, prefix, host)
		cancel()
		if err != nil {
			logger.LegacyPrintf("service.concurrency", "Warning: refresh process heartbeat failed: %v", err)
		}
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		refresh()
		for range ticker.C {
			refresh()
		}
	}()
}
