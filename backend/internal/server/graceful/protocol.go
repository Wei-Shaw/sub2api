// Package graceful implements zero-downtime process-level blue-green reloads
// without external proxy dependencies.
//
// On Unix platforms (Linux, macOS, FreeBSD, NetBSD, OpenBSD), the main process
// acts as a lightweight resident supervisor (preserving PID 1 in Docker and
// MainPID in systemd Type=simple) that holds the listening TCP socket and
// passes it via file descriptor inheritance to blue/green worker subprocesses.
// On Windows and other non-Unix platforms, it transparently runs in direct
// single-process mode.
package graceful

import (
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	// CheckFlag is probed by the supervisor before spawning a replacement binary
	// so rollbacks to legacy pre-feature binaries are detected and handed off cleanly.
	CheckFlag     = "graceful-check"
	CheckResponse = "sub2api-graceful-v1"

	WorkerEnv             = "SUB2API_WORKER"
	NoSupervisorEnv       = "SUB2API_NO_SUPERVISOR"
	WorkerGenerationEnv   = "SUB2API_WORKER_GENERATION"
	WorkerReadyTimeoutEnv = "SUB2API_WORKER_READY_TIMEOUT_SECONDS"

	defaultWorkerReadyTimeout = 300 * time.Second

	cmdDrain         = "DRAIN"
	cmdShutdown      = "SHUTDOWN"
	cmdForceShutdown = "FORCE_SHUTDOWN"

	evtReady  = "READY"
	evtReload = "RELOAD"
)

// ShutdownMode distinguishes a blue-green worker retirement (where the new
// worker is already serving traffic and long streams may drain for minutes)
// from a full service stop (SIGTERM/SIGINT).
type ShutdownMode int

const (
	ModeServiceStop ShutdownMode = iota
	ModeBlueGreenDrain
)

// ShutdownSignal carries the shutdown trigger and cancellation channels for a worker.
type ShutdownSignal struct {
	Mode ShutdownMode
	// PreemptCh closes if a full service stop (SHUTDOWN / SIGTERM / SIGINT)
	// arrives while a retiring blue worker is in a long ModeBlueGreenDrain.
	PreemptCh <-chan struct{}
	// ForceAbortCh closes if a second stop signal arrives, skipping any pre-drain delay.
	ForceAbortCh <-chan struct{}
}

// SupervisorConfig configures the resident master supervisor.
type SupervisorConfig struct {
	ExecutablePath         string
	Args                   []string
	ResolveAddress         func() string
	ResolveHardStopTimeout func() time.Duration
	ReadyTimeout           time.Duration
	KillTimeout            time.Duration
	HardStopTimeout        time.Duration
}

// Runtime manages listener inheritance and supervisor handshake inside a worker
// (or standalone process on Windows / SUB2API_NO_SUPERVISOR=1).
type Runtime struct {
	listener     net.Listener
	managedLn    *managedListener
	supervised   bool
	notifyReady  func() error
	waitShutdown func() ShutdownSignal
	closeFn      func()
}

// managedListener coordinates two critical zero-downtime invariants with Go's net/http:
//  1. Ready invariant: closes acceptingCh right before entering the first Accept() call
//     so READY is never reported before http.Server.Serve is actively accepting.
//  2. Drain invariant: StopAccepting closes the underlying OS socket FD immediately
//     (routing 100% of new connections to the green worker) while parking Serve's
//     Accept() call until ReleaseServe() is called right before http.Server.Shutdown,
//     giving already-accepted StateNew connections time to finish readRequest()
//     without being dropped by net/http's early `if c.server.shuttingDown()` check.
type managedListener struct {
	net.Listener
	acceptOnce     sync.Once
	acceptingCh    chan struct{}
	stopAcceptOnce sync.Once
	releaseOnce    sync.Once
	releaseServeCh chan struct{}
	stoppedMu      sync.Mutex
	stopped        bool
	closeErr       error
}

func newManagedListener(inner net.Listener) *managedListener {
	return &managedListener{
		Listener:       inner,
		acceptingCh:    make(chan struct{}),
		releaseServeCh: make(chan struct{}),
	}
}

func (l *managedListener) Accept() (net.Conn, error) {
	l.acceptOnce.Do(func() {
		close(l.acceptingCh)
	})
	conn, err := l.Listener.Accept()
	if err != nil {
		l.stoppedMu.Lock()
		park := l.stopped
		l.stoppedMu.Unlock()
		if park {
			<-l.releaseServeCh
			return nil, net.ErrClosed
		}
	}
	return conn, err
}

func (l *managedListener) StopAccepting() {
	l.stopAcceptOnce.Do(func() {
		l.stoppedMu.Lock()
		l.stopped = true
		l.closeErr = l.Listener.Close()
		l.stoppedMu.Unlock()
	})
}

func (l *managedListener) ReleaseServe() {
	l.releaseOnce.Do(func() {
		close(l.releaseServeCh)
	})
}

func (l *managedListener) Close() error {
	l.StopAccepting()
	l.ReleaseServe()
	l.stoppedMu.Lock()
	err := l.closeErr
	l.stoppedMu.Unlock()
	return err
}

// HandoffGraceWindow gives connections already Accept()ed by the retiring worker
// microseconds before StopAccepting() enough time to parse HTTP request headers
// and enter StateActive before http.Server.Shutdown flips server.inShutdown.
const HandoffGraceWindow = 250 * time.Millisecond

// PrepareBlueGreenDrain stops accepting new connections on this worker's socket FD,
// closes idle keep-alive connections so clients reconnect to the green worker, and
// waits briefly for just-accepted connections to enter StateActive before Shutdown.
func (r *Runtime) PrepareBlueGreenDrain(server *http.Server, sig ShutdownSignal) {
	if r == nil || r.managedLn == nil {
		return
	}
	r.managedLn.StopAccepting()
	if server != nil {
		server.SetKeepAlivesEnabled(false)
	}
	timer := time.NewTimer(HandoffGraceWindow)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-sig.PreemptCh:
	case <-sig.ForceAbortCh:
	}
	r.managedLn.ReleaseServe()
}

// Listener returns the inherited net.Listener when supervised, or nil in standalone mode.
func (r *Runtime) Listener() net.Listener {
	if r == nil {
		return nil
	}
	return r.listener
}

// Supervised reports whether this process is managed by the parent supervisor.
func (r *Runtime) Supervised() bool {
	return r != nil && r.supervised
}

// NotifyReady informs the supervisor that the HTTP server is accepting requests.
func (r *Runtime) NotifyReady() error {
	if r == nil || r.notifyReady == nil {
		return nil
	}
	return r.notifyReady()
}

// WaitShutdown blocks until the worker is instructed to drain or stop.
func (r *Runtime) WaitShutdown() ShutdownSignal {
	if r == nil || r.waitShutdown == nil {
		closed := make(chan struct{})
		close(closed)
		return ShutdownSignal{Mode: ModeServiceStop, PreemptCh: closed, ForceAbortCh: closed}
	}
	return r.waitShutdown()
}

// Close releases control pipes and signal subscriptions on worker exit.
func (r *Runtime) Close() {
	if r != nil && r.closeFn != nil {
		r.closeFn()
	}
}
