//go:build linux || darwin || freebsd || netbsd || openbsd

package graceful

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/sysutil"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

const (
	binaryProbeTimeout             = 15 * time.Second
	reloadCoalesceWindow           = 250 * time.Millisecond
	stableWorkerUptime             = 30 * time.Second
	maxConsecutiveCrashBoots       = 5
	supervisorHardStopTimeout      = 30 * time.Second
	supervisorForceHardStopTimeout = 15 * time.Second
	timedOutWorkerKillDelay        = 5 * time.Second
)

type binaryProtocol int

const (
	protocolInvalid binaryProtocol = iota
	protocolModern
	protocolLegacy
)

type workerEventKind int

const (
	workerEvtReady workerEventKind = iota
	workerEvtReload
)

type workerEvent struct {
	pid  int
	kind workerEventKind
}

type workerExit struct {
	pid int
	err error
}

type managedWorker struct {
	pid       int
	gen       int
	startedAt time.Time
	cmd       *exec.Cmd
	readySeen atomic.Bool
	ctrlMu    sync.Mutex
	ctrlWrite *os.File
	closed    bool
}

func (w *managedWorker) sendCommand(command string) bool {
	if w == nil {
		return false
	}
	w.ctrlMu.Lock()
	defer w.ctrlMu.Unlock()
	if w.closed || w.ctrlWrite == nil {
		return false
	}
	_, err := fmt.Fprintf(w.ctrlWrite, "%s\n", command)
	return err == nil
}

func (w *managedWorker) closeCtrl() {
	if w == nil {
		return
	}
	w.ctrlMu.Lock()
	defer w.ctrlMu.Unlock()
	if !w.closed && w.ctrlWrite != nil {
		w.closed = true
		_ = w.ctrlWrite.Close()
	}
}

func (w *managedWorker) signal(sig syscall.Signal) {
	if w == nil || w.cmd == nil || w.cmd.Process == nil {
		return
	}
	_ = w.cmd.Process.Signal(sig)
}

// ShouldSupervise reports whether the current process should act as the
// resident blue-green supervisor rather than running as a worker or standalone.
func ShouldSupervise() bool {
	if os.Getenv(NoSupervisorEnv) == "1" {
		return false
	}
	if os.Getenv(WorkerEnv) == "1" {
		return false
	}
	return true
}

// RunSupervisor starts the lightweight master supervisor and manages zero-downtime
// blue-green worker lifecycles until the service stops.
func RunSupervisor(cfg SupervisorConfig) int {
	if err := ensureStandardFDs(); err != nil {
		log.Printf("[Supervisor] Failed to sanitize stdio descriptors: %v", err)
		return 1
	}

	exePath := strings.TrimSpace(cfg.ExecutablePath)
	if exePath == "" {
		resolved, err := sysutil.ExecutablePath()
		if err != nil {
			log.Printf("[Supervisor] Failed to resolve executable path: %v", err)
			return 1
		}
		exePath = resolved
	}
	absExe, err := filepath.Abs(filepath.Clean(exePath))
	if err != nil {
		log.Printf("[Supervisor] Invalid executable path %q: %v", exePath, err)
		return 1
	}
	exePath = absExe

	readyTimeout := cfg.ReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = resolveWorkerReadyTimeout()
	}
	killTimeout := cfg.KillTimeout
	if killTimeout <= 0 {
		killTimeout = timedOutWorkerKillDelay
	}

	resolveAddr := cfg.ResolveAddress
	if resolveAddr == nil {
		resolveAddr = func() string { return "0.0.0.0:8080" }
	}

	boundConfigAddr := resolveAddr()
	ln, err := net.Listen("tcp", boundConfigAddr)
	if err != nil {
		log.Printf("[Supervisor] Failed to bind %s: %v", boundConfigAddr, err)
		return 1
	}
	log.Printf("[Supervisor] Master process (pid=%d) listening on %s", os.Getpid(), ln.Addr().String())

	sigCh := make(chan os.Signal, 8)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR2, syscall.SIGHUP)
	defer signal.Stop(sigCh)

	evtCh := make(chan workerEvent, 64)
	exitCh := make(chan workerExit, 64)

	var (
		generation           = 0
		active               *managedWorker
		spawning             *managedWorker
		spawningCandidateLn  net.Listener
		spawningCandidateCfg string
		spawningSwitchedLn   bool
		readyTimer           *time.Timer
		readyTimerCh         <-chan time.Time
		respawnTimer         *time.Timer
		respawnTimerCh       <-chan time.Time
		draining             = make(map[int]*managedWorker)

		initialBootDone       = false
		shuttingDown          = false
		forceShutdownSent     = false
		pendingReload         = false
		lastReloadTriggeredAt time.Time
		consecutiveCrashes    = 0
		hardStopTimer         *time.Timer
		hardStopDeadline      time.Time
		hardStopCh            <-chan time.Time
	)

	stopHardStopTimer := func() {
		if hardStopTimer != nil {
			hardStopTimer.Stop()
			hardStopTimer = nil
		}
		hardStopCh = nil
	}
	defer stopHardStopTimer()

	resolveHardStopTimeout := func() time.Duration {
		if cfg.HardStopTimeout > 0 {
			return cfg.HardStopTimeout
		}
		if cfg.ResolveHardStopTimeout != nil {
			if d := cfg.ResolveHardStopTimeout(); d > 0 {
				return d
			}
		}
		return supervisorHardStopTimeout
	}

	stopReadyTimer := func() {
		if readyTimer != nil {
			readyTimer.Stop()
			readyTimer = nil
		}
		readyTimerCh = nil
	}

	startReadyTimer := func() {
		stopReadyTimer()
		readyTimer = time.NewTimer(readyTimeout)
		readyTimerCh = readyTimer.C
	}

	stopRespawnTimer := func() {
		if respawnTimer != nil {
			respawnTimer.Stop()
			respawnTimer = nil
		}
		respawnTimerCh = nil
	}

	allWorkersExited := func() bool {
		return active == nil && spawning == nil && len(draining) == 0
	}

	// resolveTargetBinary follows any symlink on exePath at spawn/reload time so
	// both in-place binary updates and atomic symlink flips launch the new release,
	// while keeping exePath itself as SUB2API_EXECUTABLE_PATH for future reloads.
	resolveTargetBinary := func() string {
		if resolved, resolveErr := filepath.EvalSymlinks(exePath); resolveErr == nil && resolved != "" {
			if abs, absErr := filepath.Abs(resolved); absErr == nil {
				return filepath.Clean(abs)
			}
		}
		return exePath
	}

	spawn := func(targetLn net.Listener, skipSlotCleanup bool) (*managedWorker, error) {
		generation++
		return spawnWorkerProcess(resolveTargetBinary(), exePath, cfg.Args, targetLn, generation, skipSlotCleanup, evtCh, exitCh)
	}

	scheduleCrashRespawn := func(lastErr error) (shouldExit bool, code int) {
		consecutiveCrashes++
		if consecutiveCrashes > maxConsecutiveCrashBoots {
			_ = ln.Close()
			log.Printf("[Supervisor] ERROR: worker failed %d times consecutively (last err: %v); exiting supervisor",
				consecutiveCrashes, lastErr)
			return true, exitCodeFromError(lastErr)
		}
		backoff := time.Duration(consecutiveCrashes-1) * time.Second
		if backoff > 5*time.Second {
			backoff = 5 * time.Second
		}
		if backoff == 0 {
			respawned, respawnErr := spawn(ln, len(draining) > 0)
			if respawnErr != nil {
				_ = ln.Close()
				log.Printf("[Supervisor] ERROR: failed to respawn worker: %v", respawnErr)
				return true, 1
			}
			spawning = respawned
			startReadyTimer()
			return false, 0
		}
		log.Printf("[Supervisor] Scheduling worker respawn in %s (attempt %d/%d)...",
			backoff, consecutiveCrashes, maxConsecutiveCrashBoots)
		stopRespawnTimer()
		respawnTimer = time.NewTimer(backoff)
		respawnTimerCh = respawnTimer.C
		return false, 0
	}

	// Spawn initial worker (cold boot: allow stale process slot cleanup).
	firstWorker, err := spawn(ln, false)
	if err != nil {
		_ = ln.Close()
		log.Printf("[Supervisor] Failed to start initial worker: %v", err)
		return 1
	}
	spawning = firstWorker
	startReadyTimer()

	triggerReload := func() (shouldReturn bool, exitCode int) {
		if shuttingDown {
			return false, 0
		}
		if spawning != nil {
			pendingReload = true
			return false, 0
		}
		if !lastReloadTriggeredAt.IsZero() && time.Since(lastReloadTriggeredAt) < reloadCoalesceWindow {
			return false, 0
		}
		lastReloadTriggeredAt = time.Now()
		stopRespawnTimer()

		targetBin := resolveTargetBinary()
		proto, probeErr := probeBinaryProtocol(targetBin)
		switch proto {
		case protocolInvalid:
			log.Printf("[Supervisor] ERROR: preflight check failed for %s: %v; keeping active worker alive", targetBin, probeErr)
			// Preserve invariant: if we cancelled a pending crash respawn when active == nil, respawn now.
			if active == nil && !shuttingDown {
				return scheduleCrashRespawn(probeErr)
			}
			return false, 0

		case protocolLegacy:
			log.Printf("[Supervisor] Detected legacy binary at %s without graceful worker support; draining workers before exec handoff...", targetBin)
			if active != nil {
				draining[active.pid] = active
				active.sendCommand(cmdDrain)
				active = nil
			}
			for _, w := range draining {
				w.sendCommand(cmdDrain)
			}
			stoppedDuringDrain := waitForLegacyDrain(draining, exitCh, sigCh, killTimeout)
			_ = ln.Close()
			signal.Stop(sigCh)
			if stoppedDuringDrain {
				log.Println("[Supervisor] Service stop received during legacy drain; exiting cleanly")
				return true, 0
			}
			if execErr := execLegacyBinary(targetBin, cfg.Args); execErr != nil {
				log.Printf("[Supervisor] ERROR: failed to exec legacy binary %s: %v", targetBin, execErr)
				return true, 1
			}
			return true, 0

		case protocolModern:
			nextAddr := resolveAddr()
			candidateLn := ln
			switchedLn := false
			if nextAddr != boundConfigAddr {
				newLn, listenErr := net.Listen("tcp", nextAddr)
				if listenErr != nil {
					log.Printf("[Supervisor] ERROR: failed to bind updated address %s: %v; keeping active worker on %s", nextAddr, listenErr, boundConfigAddr)
					if active == nil && !shuttingDown {
						return scheduleCrashRespawn(listenErr)
					}
					return false, 0
				}
				candidateLn = newLn
				switchedLn = true
			}

			skipSlotCleanup := active != nil || len(draining) > 0
			nextWorker, spawnErr := spawn(candidateLn, skipSlotCleanup)
			if spawnErr != nil {
				if switchedLn {
					_ = candidateLn.Close()
				}
				log.Printf("[Supervisor] ERROR: failed to spawn replacement worker: %v; keeping active worker alive", spawnErr)
				if active == nil && !shuttingDown {
					return scheduleCrashRespawn(spawnErr)
				}
				return false, 0
			}
			spawning = nextWorker
			spawningCandidateLn = candidateLn
			spawningCandidateCfg = nextAddr
			spawningSwitchedLn = switchedLn
			startReadyTimer()
			log.Printf("[Supervisor] Spawned replacement green worker (pid=%d, gen=%d); waiting for READY...", nextWorker.pid, nextWorker.gen)
			return false, 0
		}
		return false, 0
	}

	initiateFullStop := func() {
		if !shuttingDown {
			shuttingDown = true
			pendingReload = false
			stopReadyTimer()
			stopRespawnTimer()
			_ = ln.Close()
			if spawningSwitchedLn && spawningCandidateLn != nil {
				_ = spawningCandidateLn.Close()
			}
			// Active and draining workers already completed InitRuntime and read the
			// control pipe; send cmdShutdown without a duplicate SIGTERM so worker
			// signal tracking never misinterprets the first stop as a second force-abort.
			// Fall back to SIGTERM only if the control pipe write fails.
			if active != nil && !active.sendCommand(cmdShutdown) {
				active.signal(syscall.SIGTERM)
			}
			// A spawning worker is not yet serving traffic and may not have initialized
			// its control pipe reader yet, so stop it immediately.
			if spawning != nil {
				spawning.sendCommand(cmdForceShutdown)
				spawning.signal(syscall.SIGTERM)
			}
			for _, w := range draining {
				if !w.sendCommand(cmdShutdown) {
					w.signal(syscall.SIGTERM)
				}
			}
			hardStopTimeout := resolveHardStopTimeout()
			stopHardStopTimer()
			hardStopDeadline = time.Now().Add(hardStopTimeout)
			hardStopTimer = time.NewTimer(hardStopTimeout)
			hardStopCh = hardStopTimer.C
			return
		}
		if !forceShutdownSent {
			forceShutdownSent = true
			log.Println("[Supervisor] Second stop signal received; forcing immediate worker shutdown...")
			if active != nil && !active.sendCommand(cmdForceShutdown) {
				active.signal(syscall.SIGTERM)
			}
			if spawning != nil {
				spawning.sendCommand(cmdForceShutdown)
				spawning.signal(syscall.SIGTERM)
			}
			for _, w := range draining {
				if !w.sendCommand(cmdForceShutdown) {
					w.signal(syscall.SIGTERM)
				}
			}
			forceTimeout := supervisorForceHardStopTimeout
			if cfg.HardStopTimeout > 0 && cfg.HardStopTimeout < forceTimeout {
				forceTimeout = cfg.HardStopTimeout
			}
			if time.Until(hardStopDeadline) > forceTimeout {
				stopHardStopTimer()
				hardStopDeadline = time.Now().Add(forceTimeout)
				hardStopTimer = time.NewTimer(forceTimeout)
				hardStopCh = hardStopTimer.C
			}
		}
	}

	for {
		if shuttingDown && allWorkersExited() {
			return 0
		}

		select {
		case sig := <-sigCh:
			switch sig {
			case syscall.SIGUSR2, syscall.SIGHUP:
				if done, code := triggerReload(); done {
					return code
				}
			case syscall.SIGINT, syscall.SIGTERM:
				initiateFullStop()
				if allWorkersExited() {
					return 0
				}
			}

		case <-respawnTimerCh:
			stopRespawnTimer()
			if shuttingDown || active != nil || spawning != nil {
				continue
			}
			respawned, respawnErr := spawn(ln, len(draining) > 0)
			if respawnErr != nil {
				_ = ln.Close()
				log.Printf("[Supervisor] ERROR: failed to respawn worker after backoff: %v", respawnErr)
				return 1
			}
			spawning = respawned
			startReadyTimer()

		case evt := <-evtCh:
			switch evt.kind {
			case workerEvtReady:
				if shuttingDown || spawning == nil || spawning.pid != evt.pid {
					continue
				}
				stopReadyTimer()
				stopRespawnTimer()
				initialBootDone = true
				consecutiveCrashes = 0

				if spawningSwitchedLn && spawningCandidateLn != nil {
					_ = ln.Close()
					ln = spawningCandidateLn
					boundConfigAddr = spawningCandidateCfg
				}
				spawningCandidateLn = nil
				spawningSwitchedLn = false

				prev := active
				active = spawning
				spawning = nil

				if prev != nil {
					draining[prev.pid] = prev
					prev.sendCommand(cmdDrain)
					log.Printf("[Supervisor] Blue-green switch complete: green worker (pid=%d, gen=%d) is READY; blue worker (pid=%d, gen=%d) is draining",
						active.pid, active.gen, prev.pid, prev.gen)
				} else {
					log.Printf("[Supervisor] Worker (pid=%d, gen=%d) is READY and serving", active.pid, active.gen)
				}

				if pendingReload && !shuttingDown {
					pendingReload = false
					lastReloadTriggeredAt = time.Time{}
					if done, code := triggerReload(); done {
						return code
					}
				}

			case workerEvtReload:
				if done, code := triggerReload(); done {
					return code
				}
			}

		case <-readyTimerCh:
			stopReadyTimer()
			if spawning == nil {
				continue
			}
			timedOut := spawning
			spawning = nil
			if spawningSwitchedLn && spawningCandidateLn != nil {
				_ = spawningCandidateLn.Close()
			}
			spawningCandidateLn = nil
			spawningSwitchedLn = false

			log.Printf("[Supervisor] ERROR: worker (pid=%d, gen=%d) did not report READY within %s; aborting switch",
				timedOut.pid, timedOut.gen, readyTimeout)
			timedOut.sendCommand(cmdForceShutdown)
			timedOut.signal(syscall.SIGTERM)
			timedOut.closeCtrl()

			if !initialBootDone {
				_ = ln.Close()
				// Ensure hung cold-boot child cannot linger after supervisor exits.
				timedOut.signal(syscall.SIGKILL)
				return 1
			}

			draining[timedOut.pid] = timedOut
			// Escalate to SIGKILL if a hung replacement worker ignores SIGTERM.
			time.AfterFunc(killTimeout, func() {
				timedOut.signal(syscall.SIGKILL)
			})

			if active == nil && !shuttingDown {
				if done, code := scheduleCrashRespawn(errors.New("worker startup ready timeout")); done {
					return code
				}
			}

		case ex := <-exitCh:
			if w, ok := draining[ex.pid]; ok {
				w.closeCtrl()
				delete(draining, ex.pid)
				log.Printf("[Supervisor] Retiring worker (pid=%d, gen=%d) finished draining and exited", w.pid, w.gen)
				continue
			}

			if spawning != nil && spawning.pid == ex.pid {
				failed := spawning
				failed.closeCtrl()
				spawning = nil
				stopReadyTimer()
				if spawningSwitchedLn && spawningCandidateLn != nil {
					_ = spawningCandidateLn.Close()
				}
				spawningCandidateLn = nil
				spawningSwitchedLn = false

				if !initialBootDone {
					if failed.readySeen.Load() {
						// Worker emitted READY just before dying (e.g. immediate OOM SIGKILL
						// racing with READY delivery); treat cold boot as succeeded and respawn.
						initialBootDone = true
						if !shuttingDown {
							log.Printf("[Supervisor] Worker (pid=%d, gen=%d) exited right after READY (%v)",
								failed.pid, failed.gen, ex.err)
							if done, code := scheduleCrashRespawn(ex.err); done {
								return code
							}
						}
						continue
					}
					_ = ln.Close()
					return exitCodeFromError(ex.err)
				}

				log.Printf("[Supervisor] ERROR: replacement worker (pid=%d, gen=%d) exited before READY (%v); keeping current worker alive",
					failed.pid, failed.gen, ex.err)
				if active == nil && !shuttingDown {
					if done, code := scheduleCrashRespawn(ex.err); done {
						return code
					}
				}
				continue
			}

			if active != nil && active.pid == ex.pid {
				crashed := active
				crashed.closeCtrl()
				active = nil

				if shuttingDown {
					continue
				}

				// If a replacement worker is already starting, wait for it to take over.
				if spawning != nil {
					log.Printf("[Supervisor] Active worker (pid=%d) exited (%v) while replacement worker (pid=%d) is starting",
						crashed.pid, ex.err, spawning.pid)
					continue
				}

				if time.Since(crashed.startedAt) >= stableWorkerUptime {
					consecutiveCrashes = 0
				}
				log.Printf("[Supervisor] Active worker (pid=%d) exited unexpectedly (%v)", crashed.pid, ex.err)
				if done, code := scheduleCrashRespawn(ex.err); done {
					return code
				}
			}

		case <-hardStopCh:
			log.Println("[Supervisor] Shutdown safety timeout reached; terminating remaining workers")
			if active != nil {
				active.signal(syscall.SIGKILL)
			}
			if spawning != nil {
				spawning.signal(syscall.SIGKILL)
			}
			for _, w := range draining {
				w.signal(syscall.SIGKILL)
			}
			return 0
		}
	}
}

func spawnWorkerProcess(
	targetBinPath string,
	entrypointPath string,
	args []string,
	ln net.Listener,
	generation int,
	skipSlotCleanup bool,
	evtCh chan<- workerEvent,
	exitCh chan<- workerExit,
) (*managedWorker, error) {
	lnFile, err := dupListenerFile(ln)
	if err != nil {
		return nil, err
	}

	ctrlRead, ctrlWrite, err := os.Pipe()
	if err != nil {
		_ = lnFile.Close()
		return nil, fmt.Errorf("create control pipe: %w", err)
	}

	evtRead, evtWrite, err := os.Pipe()
	if err != nil {
		_ = lnFile.Close()
		_ = ctrlRead.Close()
		_ = ctrlWrite.Close()
		return nil, fmt.Errorf("create event pipe: %w", err)
	}

	//nolint:gosec // G204: targetBinPath is the canonical verified path of the sub2api service binary.
	cmd := exec.Command(targetBinPath, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	cmd.ExtraFiles = []*os.File{lnFile, ctrlRead, evtWrite}

	env := sysutil.CleanSupervisorEnv(os.Environ())
	env = setOrReplaceEnv(env, sysutil.ExecutablePathEnv, entrypointPath)
	env = append(env,
		WorkerEnv+"=1",
		WorkerGenerationEnv+"="+strconv.Itoa(generation),
	)
	if skipSlotCleanup {
		env = append(env, service.SkipStartupSlotCleanupEnv+"=1")
	}
	cmd.Env = env

	if err := cmd.Start(); err != nil {
		_ = lnFile.Close()
		_ = ctrlRead.Close()
		_ = ctrlWrite.Close()
		_ = evtRead.Close()
		_ = evtWrite.Close()
		return nil, fmt.Errorf("start worker process: %w", err)
	}

	// Parent closes child-side FDs immediately so pipe EOF tracks process lifetime accurately.
	_ = lnFile.Close()
	_ = ctrlRead.Close()
	_ = evtWrite.Close()

	pid := cmd.Process.Pid
	w := &managedWorker{
		pid:       pid,
		gen:       generation,
		startedAt: time.Now(),
		cmd:       cmd,
		ctrlWrite: ctrlWrite,
	}

	evtDone := make(chan struct{})
	go func() {
		defer close(evtDone)
		defer func() { _ = evtRead.Close() }()
		scanner := bufio.NewScanner(evtRead)
		for scanner.Scan() {
			switch strings.TrimSpace(scanner.Text()) {
			case evtReady:
				w.readySeen.Store(true)
				evtCh <- workerEvent{pid: pid, kind: workerEvtReady}
			case evtReload:
				evtCh <- workerEvent{pid: pid, kind: workerEvtReload}
			}
		}
	}()

	go func() {
		waitErr := cmd.Wait()
		// Wait briefly for the event pipe reader to reach EOF so any READY event
		// written right before exit is recorded on w.readySeen before exitCh fires.
		select {
		case <-evtDone:
		case <-time.After(200 * time.Millisecond):
		}
		exitCh <- workerExit{pid: pid, err: waitErr}
	}()

	return w, nil
}

func probeBinaryProtocol(exePath string) (binaryProtocol, error) {
	if err := sysutil.VerifyBinaryForCurrentPlatform(exePath); err != nil {
		return protocolInvalid, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), binaryProbeTimeout)
	defer cancel()

	//nolint:gosec // G204: exePath is verified above via VerifyBinaryForCurrentPlatform.
	checkCmd := exec.CommandContext(ctx, exePath, "-"+CheckFlag)
	checkCmd.Env = sysutil.CleanSupervisorEnv(os.Environ())
	out, err := checkCmd.CombinedOutput()
	if err == nil && strings.Contains(string(out), CheckResponse) {
		return protocolModern, nil
	}

	// Check whether it is a valid older Sub2API binary (rollback to pre-graceful release).
	ctxVer, cancelVer := context.WithTimeout(context.Background(), binaryProbeTimeout)
	defer cancelVer()

	//nolint:gosec // G204: exePath is verified above via VerifyBinaryForCurrentPlatform.
	verCmd := exec.CommandContext(ctxVer, exePath, "-version")
	verCmd.Env = sysutil.CleanSupervisorEnv(os.Environ())
	verOut, verErr := verCmd.CombinedOutput()
	if verErr == nil && strings.Contains(string(verOut), "Sub2API") {
		return protocolLegacy, nil
	}

	trimmed := strings.TrimSpace(string(verOut))
	if trimmed == "" {
		trimmed = strings.TrimSpace(string(out))
	}
	if len(trimmed) > 256 {
		trimmed = trimmed[:256]
	}
	if verErr == nil {
		if trimmed != "" {
			return protocolInvalid, fmt.Errorf("unexpected -version output: %s", trimmed)
		}
		return protocolInvalid, fmt.Errorf("unexpected empty -version output")
	}
	if trimmed != "" {
		return protocolInvalid, fmt.Errorf("%w: %s", verErr, trimmed)
	}
	return protocolInvalid, verErr
}

func waitForLegacyDrain(draining map[int]*managedWorker, exitCh <-chan workerExit, sigCh <-chan os.Signal, killTimeout time.Duration) (stopped bool) {
	if len(draining) == 0 {
		return false
	}
	if killTimeout <= 0 {
		killTimeout = timedOutWorkerKillDelay
	}
	timeout := time.NewTimer(10 * time.Minute)
	defer timeout.Stop()

	forceSent := false
	for len(draining) > 0 {
		select {
		case ex := <-exitCh:
			if w, ok := draining[ex.pid]; ok {
				w.closeCtrl()
				delete(draining, ex.pid)
			}
		case sig := <-sigCh:
			if sig == syscall.SIGINT || sig == syscall.SIGTERM {
				if !stopped {
					stopped = true
					for _, w := range draining {
						if !w.sendCommand(cmdShutdown) {
							w.signal(syscall.SIGTERM)
						}
					}
				} else if !forceSent {
					forceSent = true
					for _, w := range draining {
						if !w.sendCommand(cmdForceShutdown) {
							w.signal(syscall.SIGTERM)
						}
					}
				}
			}
		case <-timeout.C:
			for _, w := range draining {
				w.sendCommand(cmdForceShutdown)
				w.signal(syscall.SIGTERM)
				w.closeCtrl()
			}
			killTimer := time.NewTimer(killTimeout)
			defer killTimer.Stop()
			for len(draining) > 0 {
				select {
				case ex := <-exitCh:
					delete(draining, ex.pid)
				case <-killTimer.C:
					for _, w := range draining {
						w.signal(syscall.SIGKILL)
					}
					return stopped
				}
			}
			return stopped
		}
	}
	return stopped
}

func execLegacyBinary(exePath string, args []string) error {
	argv := make([]string, 0, 1+len(args))
	argv = append(argv, exePath)
	argv = append(argv, args...)
	cleanEnv := sysutil.CleanSupervisorEnv(os.Environ())
	cleanEnv = removeEnvKey(cleanEnv, sysutil.ExecutablePathEnv)
	//nolint:gosec // G204: exePath passed VerifyBinaryForCurrentPlatform and "-version" probe.
	return syscall.Exec(exePath, argv, cleanEnv)
}

func resolveWorkerReadyTimeout() time.Duration {
	if raw := strings.TrimSpace(os.Getenv(WorkerReadyTimeoutEnv)); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return defaultWorkerReadyTimeout
}

func setOrReplaceEnv(environ []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(environ)+1)
	replaced := false
	for _, kv := range environ {
		if strings.HasPrefix(kv, prefix) {
			if !replaced {
				out = append(out, prefix+val)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, prefix+val)
	}
	return out
}

func removeEnvKey(environ []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if !strings.HasPrefix(kv, prefix) {
			out = append(out, kv)
		}
	}
	return out
}

func exitCodeFromError(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if code := exitErr.ExitCode(); code > 0 {
			return code
		}
	}
	return 1
}
