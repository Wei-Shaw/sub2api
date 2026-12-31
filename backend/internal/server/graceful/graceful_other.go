//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd

package graceful

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// ShouldSupervise returns false on non-Unix platforms (e.g. Windows), where the
// server runs directly in single-process mode.
func ShouldSupervise() bool {
	return false
}

// RunSupervisor is unused on non-Unix platforms because ShouldSupervise is false.
func RunSupervisor(_ SupervisorConfig) int {
	return 1
}

// InitRuntime creates a standalone signal-driven runtime on non-Unix platforms.
func InitRuntime() (*Runtime, error) {
	var (
		closeOnce  sync.Once
		triggerMu  sync.Mutex
		triggered  bool
		forced     bool
		shutdownCh = make(chan ShutdownSignal, 1)
		preemptCh  = make(chan struct{})
		forceCh    = make(chan struct{})
	)
	close(preemptCh)

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	doneCh := make(chan struct{})

	go func() {
		for {
			select {
			case <-doneCh:
				return
			case <-sigCh:
				triggerMu.Lock()
				if !triggered {
					triggered = true
					shutdownCh <- ShutdownSignal{
						Mode:         ModeServiceStop,
						PreemptCh:    preemptCh,
						ForceAbortCh: forceCh,
					}
				} else if !forced {
					forced = true
					close(forceCh)
				}
				triggerMu.Unlock()
			}
		}
	}()

	return &Runtime{
		supervised:  false,
		notifyReady: func() error { return nil },
		waitShutdown: func() ShutdownSignal {
			return <-shutdownCh
		},
		closeFn: func() {
			closeOnce.Do(func() {
				signal.Stop(sigCh)
				close(doneCh)
			})
		},
	}, nil
}
