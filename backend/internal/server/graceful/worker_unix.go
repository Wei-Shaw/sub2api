//go:build linux || darwin || freebsd || netbsd || openbsd

package graceful

import (
	"bufio"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/sysutil"
)

// InitRuntime initializes the current process's graceful runtime:
//   - when spawned as a supervised worker (SUB2API_WORKER=1), it reconstructs
//     the inherited TCP listener (FD 3) and hooks control/event pipes (FD 4/5);
//   - when running standalone (SUB2API_NO_SUPERVISOR=1), it listens for OS stop
//     signals and ignores SIGUSR2/SIGHUP so stray reload signals never kill it.
func InitRuntime() (*Runtime, error) {
	if os.Getenv(WorkerEnv) != "1" {
		return newStandaloneUnixRuntime(), nil
	}
	return newSupervisedWorkerRuntime()
}

func newSupervisedWorkerRuntime() (*Runtime, error) {
	// Mark inherited FDs close-on-exec immediately so subprocesses spawned by
	// this worker (plugins, update preflight probes) never inherit listener/pipes.
	syscall.CloseOnExec(inheritedListenerFD)
	syscall.CloseOnExec(inheritedCtrlReadFD)
	syscall.CloseOnExec(inheritedEvtWriteFD)

	rawLnFile := os.NewFile(uintptr(inheritedListenerFD), "sub2api-inherited-listener")
	if rawLnFile == nil {
		return nil, fmt.Errorf("inherited listener fd %d is invalid", inheritedListenerFD)
	}
	rawLn, err := net.FileListener(rawLnFile)
	_ = rawLnFile.Close()
	if err != nil {
		return nil, fmt.Errorf("reconstruct inherited listener: %w", err)
	}
	mLn := newManagedListener(rawLn)

	ctrlRead := os.NewFile(uintptr(inheritedCtrlReadFD), "sub2api-ctrl-read")
	evtWrite := os.NewFile(uintptr(inheritedEvtWriteFD), "sub2api-evt-write")
	if ctrlRead == nil || evtWrite == nil {
		_ = mLn.Close()
		return nil, fmt.Errorf("inherited control pipes are invalid")
	}

	var (
		evtMu                sync.Mutex
		evtClosed            bool
		readyOnce            sync.Once
		readyErr             error
		closeOnce            sync.Once
		triggerMu            sync.Mutex
		triggered            bool
		draining             bool
		serviceStopTriggered bool
		osStopCount          int
		shutdownCh           = make(chan ShutdownSignal, 1)
		preemptCh            = make(chan struct{})
		forceCh              = make(chan struct{})
		preempted            bool
		forced               bool
	)

	writeEvent := func(evt string) error {
		evtMu.Lock()
		defer evtMu.Unlock()
		if evtClosed {
			return fmt.Errorf("supervisor event pipe closed")
		}
		_, wErr := fmt.Fprintf(evtWrite, "%s\n", evt)
		return wErr
	}

	closePreemptLocked := func() {
		if !preempted {
			preempted = true
			close(preemptCh)
		}
	}

	closeForceLocked := func() {
		if !forced {
			forced = true
			close(forceCh)
		}
	}

	triggerDrain := func() {
		triggerMu.Lock()
		defer triggerMu.Unlock()
		if !triggered {
			triggered = true
			draining = true
			shutdownCh <- ShutdownSignal{
				Mode:         ModeBlueGreenDrain,
				PreemptCh:    preemptCh,
				ForceAbortCh: forceCh,
			}
		}
	}

	triggerServiceStop := func(fromOSSignal bool) {
		triggerMu.Lock()
		defer triggerMu.Unlock()
		if fromOSSignal {
			osStopCount++
		}
		if !triggered {
			triggered = true
			draining = false
			serviceStopTriggered = true
			shutdownCh <- ShutdownSignal{
				Mode:         ModeServiceStop,
				PreemptCh:    preemptCh,
				ForceAbortCh: forceCh,
			}
			return
		}
		// If already draining under blue-green switch and a full service stop arrives,
		// tighten the drain window to ShutdownTimeoutSeconds without force-aborting.
		if draining {
			draining = false
			serviceStopTriggered = true
			closePreemptLocked()
			return
		}
		// Only a second OS stop signal (e.g. second Ctrl+C or second direct kill -TERM
		// to this worker) escalates to force abort; a single OS signal arriving alongside
		// supervisor's cmdShutdown (systemd KillMode=control-group or first Ctrl+C) must
		// NOT prematurely close ForceAbortCh.
		if fromOSSignal && serviceStopTriggered && osStopCount >= 2 {
			closeForceLocked()
		}
	}

	forceAbort := func() {
		triggerMu.Lock()
		defer triggerMu.Unlock()
		closePreemptLocked()
		closeForceLocked()
		draining = false
		serviceStopTriggered = true
		if !triggered {
			triggered = true
			shutdownCh <- ShutdownSignal{
				Mode:         ModeServiceStop,
				PreemptCh:    preemptCh,
				ForceAbortCh: forceCh,
			}
		}
	}

	isTriggered := func() bool {
		triggerMu.Lock()
		defer triggerMu.Unlock()
		return triggered
	}

	requestReload := func() error {
		return writeEvent(evtReload)
	}
	sysutil.SetSupervisorReloadFunc(requestReload)

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR2, syscall.SIGHUP)

	doneCh := make(chan struct{})
	go func() {
		for {
			select {
			case <-doneCh:
				return
			case sig := <-sigCh:
				switch sig {
				case syscall.SIGUSR2, syscall.SIGHUP:
					// Forward reload signals sent directly to worker PID or via pkill/killall.
					_ = requestReload()
				case syscall.SIGINT, syscall.SIGTERM:
					triggerServiceStop(true)
				}
			}
		}
	}()

	go func() {
		scanner := bufio.NewScanner(ctrlRead)
		for scanner.Scan() {
			switch strings.TrimSpace(scanner.Text()) {
			case cmdDrain:
				triggerDrain()
			case cmdShutdown:
				triggerServiceStop(false)
			case cmdForceShutdown:
				forceAbort()
			}
		}
		// Pipe EOF means the supervisor closed control or died unexpectedly.
		triggerServiceStop(false)
	}()

	return &Runtime{
		listener:   mLn,
		managedLn:  mLn,
		supervised: true,
		notifyReady: func() error {
			readyOnce.Do(func() {
				if isTriggered() {
					readyErr = fmt.Errorf("worker shutting down before READY")
					return
				}
				// Ensure http.Server.Serve has entered Accept() before signaling READY.
				select {
				case <-mLn.acceptingCh:
				case <-doneCh:
					readyErr = fmt.Errorf("worker closed before entering Accept")
					return
				case <-time.After(10 * time.Second):
				}
				if isTriggered() {
					readyErr = fmt.Errorf("worker shutting down before READY")
					return
				}
				readyErr = writeEvent(evtReady)
			})
			return readyErr
		},
		waitShutdown: func() ShutdownSignal {
			return <-shutdownCh
		},
		closeFn: func() {
			closeOnce.Do(func() {
				mLn.ReleaseServe()
				sysutil.SetSupervisorReloadFunc(nil)
				signal.Stop(sigCh)
				close(doneCh)
				_ = ctrlRead.Close()
				evtMu.Lock()
				evtClosed = true
				_ = evtWrite.Close()
				evtMu.Unlock()
			})
		},
	}, nil
}

func newStandaloneUnixRuntime() *Runtime {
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
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR2, syscall.SIGHUP)
	doneCh := make(chan struct{})

	go func() {
		for {
			select {
			case <-doneCh:
				return
			case sig := <-sigCh:
				switch sig {
				case syscall.SIGUSR2, syscall.SIGHUP:
					log.Println("[Server] Received reload signal in standalone mode (SUB2API_NO_SUPERVISOR=1); ignoring")
				case syscall.SIGINT, syscall.SIGTERM:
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
	}
}
