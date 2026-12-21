//go:build (linux || darwin || freebsd || netbsd || openbsd) && unit

package graceful_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/sysutil"
	"github.com/Wei-Shaw/sub2api/internal/server/drain"
	"github.com/Wei-Shaw/sub2api/internal/server/graceful"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	helperEnvKey        = "GO_GRACEFUL_TEST_HELPER"
	helperConfigPathEnv = "GO_GRACEFUL_TEST_CONFIG"
)

type helperModeConfig struct {
	Version           string `json:"version"`
	Address           string `json:"address"`
	Legacy            bool   `json:"legacy"`
	NotSub2APILegacy  bool   `json:"not_sub2api_legacy"`
	CrashBeforeReady  bool   `json:"crash_before_ready"`
	HangBeforeReady   bool   `json:"hang_before_ready"`
	ReadyTimeoutMs    int    `json:"ready_timeout_ms"`
	HardStopTimeoutMs int    `json:"hard_stop_timeout_ms"`
	ShutdownDrainMs   int    `json:"shutdown_drain_ms"`
	ShutdownTimeoutMs int    `json:"shutdown_timeout_ms"`
	EnableH2C         bool   `json:"enable_h2c"`
	ExitCode          int    `json:"exit_code"`
}

type versionPayload struct {
	Version         string `json:"version"`
	PID             int    `json:"pid"`
	BootID          string `json:"boot_id"`
	Supervised      bool   `json:"supervised"`
	Generation      string `json:"generation"`
	SkipSlotCleanup bool   `json:"skip_slot_cleanup"`
	Legacy          bool   `json:"legacy"`
}

func TestMain(m *testing.M) {
	if os.Getenv(helperEnvKey) == "1" {
		runHelperProcess()
		return
	}
	os.Exit(m.Run())
}

func readHelperConfig(path string) helperModeConfig {
	data, err := os.ReadFile(path)
	if err != nil {
		return helperModeConfig{Version: "unknown", Address: "127.0.0.1:0"}
	}
	var cfg helperModeConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return helperModeConfig{Version: "invalid", Address: "127.0.0.1:0"}
	}
	return cfg
}

func runHelperProcess() {
	cfgPath := os.Getenv(helperConfigPathEnv)
	mode := readHelperConfig(cfgPath)

	fs := flag.NewFlagSet("sub2api-helper", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	showVersion := fs.Bool("version", false, "")
	var gracefulCheck *bool
	if !mode.Legacy && !mode.NotSub2APILegacy {
		gracefulCheck = fs.Bool(graceful.CheckFlag, false, "")
	}
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}

	if gracefulCheck != nil && *gracefulCheck {
		fmt.Println(graceful.CheckResponse)
		os.Exit(0)
	}
	if *showVersion {
		if mode.NotSub2APILegacy {
			fmt.Printf("other-tool %s\n", mode.Version)
			os.Exit(0)
		}
		fmt.Printf("Sub2API %s\n", mode.Version)
		os.Exit(0)
	}

	if !mode.Legacy && graceful.ShouldSupervise() {
		exePath, err := sysutil.ExecutablePath()
		if err != nil {
			os.Exit(1)
		}
		readyTimeout := 5 * time.Second
		if mode.ReadyTimeoutMs > 0 {
			readyTimeout = time.Duration(mode.ReadyTimeoutMs) * time.Millisecond
		}
		var hardStopTimeout time.Duration
		if mode.HardStopTimeoutMs > 0 {
			hardStopTimeout = time.Duration(mode.HardStopTimeoutMs) * time.Millisecond
		}
		code := graceful.RunSupervisor(graceful.SupervisorConfig{
			ExecutablePath: exePath,
			Args:           os.Args[1:],
			ResolveAddress: func() string {
				latest := readHelperConfig(cfgPath)
				return latest.Address
			},
			ReadyTimeout:    readyTimeout,
			KillTimeout:     200 * time.Millisecond,
			HardStopTimeout: hardStopTimeout,
		})
		os.Exit(code)
	}

	if mode.HangBeforeReady {
		// Simulate a worker deadlocked before InitRuntime() (ignoring SIGTERM too)
		// to verify supervisor escalates to SIGKILL and reaps it cleanly.
		sigIgnore := make(chan os.Signal, 1)
		signal.Notify(sigIgnore, syscall.SIGTERM)
		for {
			time.Sleep(time.Hour)
		}
	}
	if mode.CrashBeforeReady {
		code := mode.ExitCode
		if code == 0 {
			code = 42
		}
		os.Exit(code)
	}

	rt, err := graceful.InitRuntime()
	if err != nil {
		os.Exit(1)
	}
	defer rt.Close()

	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(drain.TrackWebSocketSessions())

	r.GET("/health", func(c *gin.Context) {
		if !mode.Legacy {
			c.Header(sysutil.BootIDHeader, sysutil.BootID())
		}
		if drain.Draining() {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "draining"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	r.GET("/version", func(c *gin.Context) {
		c.JSON(http.StatusOK, versionPayload{
			Version:         mode.Version,
			PID:             os.Getpid(),
			BootID:          sysutil.BootID(),
			Supervised:      rt.Supervised(),
			Generation:      os.Getenv(graceful.WorkerGenerationEnv),
			SkipSlotCleanup: os.Getenv(service.SkipStartupSlotCleanupEnv) == "1",
			Legacy:          mode.Legacy,
		})
	})

	// Hold-open HTTP streaming endpoint: echoes lines sent by client or waits for client EOF/query duration.
	r.GET("/stream", func(c *gin.Context) {
		c.Header("Content-Type", "text/plain; charset=utf-8")
		c.Status(http.StatusOK)
		_, _ = fmt.Fprintf(c.Writer, "start:%s:%d\n", mode.Version, os.Getpid())
		c.Writer.Flush()

		holdDuration := 400 * time.Millisecond
		if raw := c.Query("ms"); raw != "" {
			if d, parseErr := time.ParseDuration(raw + "ms"); parseErr == nil {
				holdDuration = d
			}
		}
		time.Sleep(holdDuration)
		_, _ = fmt.Fprintf(c.Writer, "end:%s:%d\n", mode.Version, os.Getpid())
		c.Writer.Flush()
	})

	// Hijacked WebSocket stand-in: sends greeting and waits until client writes "bye\n" or closes.
	r.GET("/ws", func(c *gin.Context) {
		conn, bufrw, hijackErr := c.Writer.Hijack()
		if hijackErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = fmt.Fprintf(bufrw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\nws:%s:%d\n", mode.Version, os.Getpid())
		_ = bufrw.Flush()
		line, _ := bufrw.ReadString('\n')
		if strings.TrimSpace(line) == "bye" {
			_, _ = fmt.Fprintf(bufrw, "ws-closed:%s:%d\n", mode.Version, os.Getpid())
			_ = bufrw.Flush()
		}
	})

	r.POST("/reload", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"boot_id": sysutil.BootID()})
		go func() {
			time.Sleep(30 * time.Millisecond)
			sysutil.RestartServiceAsync()
		}()
	})

	addr := mode.Address
	if ln := rt.Listener(); ln != nil {
		addr = ln.Addr().String()
	}
	var protocols *http.Protocols
	if mode.EnableH2C {
		protocols = new(http.Protocols)
		protocols.SetHTTP1(true)
		protocols.SetUnencryptedHTTP2(true)
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           r,
		ReadHeaderTimeout: 5 * time.Second,
		Protocols:         protocols,
	}

	errCh := make(chan error, 1)
	go func() {
		var serveErr error
		if ln := rt.Listener(); ln != nil {
			serveErr = srv.Serve(ln)
		} else {
			serveErr = srv.ListenAndServe()
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		close(errCh)
	}()

	_ = rt.NotifyReady()

	select {
	case serveErr := <-errCh:
		if serveErr != nil {
			os.Exit(1)
		}
	case sig := <-waitHelperSignal(rt):
		drain.Begin()
		stopTimeout := 5 * time.Second
		if mode.ShutdownTimeoutMs > 0 {
			stopTimeout = time.Duration(mode.ShutdownTimeoutMs) * time.Millisecond
		}
		if sig.Mode == graceful.ModeServiceStop {
			if mode.ShutdownDrainMs > 0 {
				drainTimer := time.NewTimer(time.Duration(mode.ShutdownDrainMs) * time.Millisecond)
				select {
				case <-drainTimer.C:
				case <-sig.ForceAbortCh:
					drainTimer.Stop()
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
			defer cancel()
			_ = srv.Shutdown(ctx)
			_ = drain.WaitWebSocketSessions(ctx)
			return
		}

		rt.PrepareBlueGreenDrain(srv, sig)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		doneWatch := make(chan struct{})
		defer close(doneWatch)
		go func() {
			reloadTimer := time.NewTimer(15 * time.Second)
			defer reloadTimer.Stop()
			select {
			case <-doneWatch:
				return
			case <-reloadTimer.C:
				cancel()
			case <-sig.ForceAbortCh:
				cancel()
			case <-sig.PreemptCh:
				preemptTimer := time.NewTimer(stopTimeout)
				defer preemptTimer.Stop()
				select {
				case <-doneWatch:
				case <-preemptTimer.C:
					cancel()
				case <-sig.ForceAbortCh:
					cancel()
				}
			}
		}()
		_ = srv.Shutdown(ctx)
		_ = drain.WaitWebSocketSessions(ctx)
	}
}

func waitHelperSignal(rt *graceful.Runtime) <-chan graceful.ShutdownSignal {
	ch := make(chan graceful.ShutdownSignal, 1)
	go func() { ch <- rt.WaitShutdown() }()
	return ch
}

func freeTCPAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return addr
}

func copyTestBinary(t *testing.T, dest string) {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	src, err := os.Open(self)
	require.NoError(t, err)
	defer func() { _ = src.Close() }()

	tmp := dest + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	require.NoError(t, err)
	_, err = io.Copy(out, src)
	require.NoError(t, err)
	require.NoError(t, out.Close())

	// Mirror UpdateService's exact atomic rename sequence (exe -> exe.backup, tmp -> exe).
	if _, statErr := os.Stat(dest); statErr == nil {
		_ = os.Remove(dest + ".backup")
		require.NoError(t, os.Rename(dest, dest+".backup"))
	}
	require.NoError(t, os.Rename(tmp, dest))
}

func writeHelperConfig(t *testing.T, path string, cfg helperModeConfig) {
	t.Helper()
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	tmp := path + ".tmp"
	require.NoError(t, os.WriteFile(tmp, raw, 0o600))
	require.NoError(t, os.Rename(tmp, path))
}

func fetchVersion(addr string) (*versionPayload, error) {
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	resp, err := client.Get("http://" + addr + "/version")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	var p versionPayload
	if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
		return nil, err
	}
	return &p, nil
}

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	_, _ = b.buf.Write(p)
	b.mu.Unlock()
	return os.Stderr.Write(p)
}

func (b *syncLogBuffer) hasWorkerReady(pid int) bool {
	b.mu.Lock()
	content := b.buf.String()
	b.mu.Unlock()
	prefix := fmt.Sprintf("(pid=%d, gen=", pid)
	for {
		idx := strings.Index(content, prefix)
		if idx < 0 {
			return false
		}
		rest := content[idx+len(prefix):]
		closeIdx := strings.IndexByte(rest, ')')
		if closeIdx >= 0 && strings.HasPrefix(rest[closeIdx:], ") is READY") {
			return true
		}
		content = rest
	}
}

func waitSupervisorWorkerReady(t *testing.T, logs *syncLogBuffer, pid int) {
	t.Helper()
	require.Eventually(t, func() bool {
		return logs.hasWorkerReady(pid)
	}, 5*time.Second, 15*time.Millisecond, "supervisor never marked worker pid=%d READY", pid)
}

func startHelperSupervisor(t *testing.T, binPath, cfgPath string) *exec.Cmd {
	cmd, _, _ := startHelperSupervisorFull(t, binPath, cfgPath)
	return cmd
}

func startHelperSupervisorFull(t *testing.T, binPath, cfgPath string) (*exec.Cmd, <-chan error, *syncLogBuffer) {
	t.Helper()
	logs := &syncLogBuffer{}
	cmd := exec.Command(binPath)
	cmd.Env = append(sysutil.CleanSupervisorEnv(os.Environ()),
		helperEnvKey+"=1",
		helperConfigPathEnv+"="+cfgPath,
		graceful.NoSupervisorEnv+"=",
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = logs
	require.NoError(t, cmd.Start())

	waitDone := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		err := cmd.Wait()
		close(exited)
		waitDone <- err
	}()

	t.Cleanup(func() {
		select {
		case <-exited:
			return
		default:
		}
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-exited
			}
		}
	})
	return cmd, waitDone, logs
}

func TestGracefulSupervisor_BlueGreenHotUpgrade_ZeroDroppedRequestsAndDrainsStreamsAndWS(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "sub2api")
	cfgPath := filepath.Join(dir, "mode.json")
	addr := freeTCPAddr(t)

	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "1.0.0", Address: addr})
	supCmd := startHelperSupervisor(t, binPath, cfgPath)
	supervisorPID := supCmd.Process.Pid

	var v1 *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		if err == nil {
			v1 = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	require.Equal(t, "1.0.0", v1.Version)
	require.True(t, v1.Supervised)
	require.False(t, v1.SkipSlotCleanup, "cold boot must NOT skip stale slot cleanup")
	require.NotEqual(t, supervisorPID, v1.PID)

	// Start an in-flight long HTTP stream on v1.
	streamDone := make(chan string, 1)
	streamStarted := make(chan struct{})
	go func() {
		client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := client.Get("http://" + addr + "/stream?ms=900")
		if err != nil {
			streamDone <- "err:" + err.Error()
			return
		}
		defer func() { _ = resp.Body.Close() }()
		reader := bufio.NewReader(resp.Body)
		first, _ := reader.ReadString('\n')
		close(streamStarted)
		rest, _ := io.ReadAll(reader)
		streamDone <- first + string(rest)
	}()
	<-streamStarted

	// Open a hijacked WebSocket session on v1.
	wsConn, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	defer func() { _ = wsConn.Close() }()
	_, err = io.WriteString(wsConn, "GET /ws HTTP/1.1\r\nHost: localhost\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	require.NoError(t, err)
	wsReader := bufio.NewReader(wsConn)
	for {
		line, readErr := wsReader.ReadString('\n')
		require.NoError(t, readErr)
		if strings.HasPrefix(line, "ws:1.0.0:") {
			break
		}
	}

	// Hammer /version continuously across multiple upgrades to prove 0 dropped requests.
	stopLoad := make(chan struct{})
	var reqCount atomic.Int64
	var errCount atomic.Int64
	var loadWG sync.WaitGroup
	for i := 0; i < 4; i++ {
		loadWG.Add(1)
		go func() {
			defer loadWG.Done()
			for {
				select {
				case <-stopLoad:
					return
				default:
				}
				if _, reqErr := fetchVersion(addr); reqErr != nil {
					errCount.Add(1)
				} else {
					reqCount.Add(1)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}

	// Upgrade 1: atomic binary swap (1.0.0 -> 2.0.0) + trigger via worker's /reload API (sysutil.RestartService).
	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "2.0.0", Address: addr})
	resp, err := http.Post("http://"+addr+"/reload", "application/json", nil)
	require.NoError(t, err)
	_ = resp.Body.Close()

	var v2 *versionPayload
	require.Eventually(t, func() bool {
		p, fetchErr := fetchVersion(addr)
		if fetchErr == nil && p.Version == "2.0.0" {
			v2 = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	require.NotEqual(t, v1.PID, v2.PID)
	require.NotEqual(t, v1.BootID, v2.BootID)
	require.True(t, v2.SkipSlotCleanup, "hot-reload replacement worker must automatically skip startup slot cleanup")

	// v1's in-flight HTTP stream must complete cleanly without truncation!
	streamBody := <-streamDone
	require.Contains(t, streamBody, fmt.Sprintf("start:1.0.0:%d", v1.PID))
	require.Contains(t, streamBody, fmt.Sprintf("end:1.0.0:%d", v1.PID))

	// v1 must STILL be alive waiting for its hijacked WebSocket session until client closes it!
	require.NoError(t, syscall.Kill(v1.PID, 0), "retiring v1 worker must stay alive while WebSocket is open")
	_, err = io.WriteString(wsConn, "bye\n")
	require.NoError(t, err)
	wsBye, err := wsReader.ReadString('\n')
	require.NoError(t, err)
	require.Contains(t, wsBye, fmt.Sprintf("ws-closed:1.0.0:%d", v1.PID))

	// Once WebSocket ends, v1 worker exits cleanly and is reaped by supervisor (no zombie).
	require.Eventually(t, func() bool {
		return errors.Is(syscall.Kill(v1.PID, 0), syscall.ESRCH)
	}, 5*time.Second, 25*time.Millisecond)

	// Upgrade 2: second consecutive atomic binary swap (2.0.0 -> 3.0.0, overwriting .backup)
	// triggered by sending SIGUSR2 directly to WORKER v2's PID (as seen in ss/lsof)!
	time.Sleep(300 * time.Millisecond) // clear 250ms coalesce window
	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "3.0.0", Address: addr})
	require.NoError(t, syscall.Kill(v2.PID, syscall.SIGUSR2))

	var v3 *versionPayload
	require.Eventually(t, func() bool {
		p, fetchErr := fetchVersion(addr)
		if fetchErr == nil && p.Version == "3.0.0" {
			v3 = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	require.NotEqual(t, v2.PID, v3.PID)

	close(stopLoad)
	loadWG.Wait()
	require.Positive(t, reqCount.Load())
	require.Zero(t, errCount.Load(), "expected zero failed requests across two consecutive hot upgrades")
	require.NoError(t, syscall.Kill(supervisorPID, 0), "supervisor MainPID must never change")
}

func TestGracefulSupervisor_FailedUpgradeAndCorruptedBinaryKeepBlueWorkerAlive(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "sub2api")
	cfgPath := filepath.Join(dir, "mode.json")
	addr := freeTCPAddr(t)

	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "1.0.0", Address: addr})
	supCmd, _, supLogs := startHelperSupervisorFull(t, binPath, cfgPath)

	var v1 *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		if err == nil {
			v1 = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	waitSupervisorWorkerReady(t, supLogs, v1.PID)

	// Case A: corrupted / wrong-arch binary on disk -> preflight rejects, v1 stays alive.
	require.NoError(t, os.WriteFile(binPath+".bad", []byte(strings.Repeat("not-an-executable-", 20)), 0o755))
	require.NoError(t, os.Rename(binPath+".bad", binPath))
	require.NoError(t, supCmd.Process.Signal(syscall.SIGUSR2))
	time.Sleep(400 * time.Millisecond)

	stillV1, err := fetchVersion(addr)
	require.NoError(t, err)
	require.Equal(t, v1.PID, stillV1.PID)
	require.Equal(t, "1.0.0", stillV1.Version)

	// Case B: valid ELF binary that exits 0 on -version without Sub2API banner -> preflight rejects.
	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "9.9.9", Address: addr, NotSub2APILegacy: true})
	require.NoError(t, supCmd.Process.Signal(syscall.SIGUSR2))
	time.Sleep(400 * time.Millisecond)

	stillV1AfterOtherBin, err := fetchVersion(addr)
	require.NoError(t, err)
	require.Equal(t, v1.PID, stillV1AfterOtherBin.PID, "non-Sub2API binary accepting -version must not trigger legacy exec")

	// Case C: valid binary on disk, but crashes during startup before READY (e.g. bad config edit).
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "2.0.0-broken", Address: addr, CrashBeforeReady: true, ExitCode: 17})
	require.NoError(t, supCmd.Process.Signal(syscall.SIGHUP))
	time.Sleep(500 * time.Millisecond)

	stillV1AfterCrash, err := fetchVersion(addr)
	require.NoError(t, err)
	require.Equal(t, v1.PID, stillV1AfterCrash.PID, "active v1 worker must continue serving when green worker crashes before READY")
}

func TestGracefulSupervisor_LegacyBinaryRollbackExecHandoff(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "sub2api")
	cfgPath := filepath.Join(dir, "mode.json")
	addr := freeTCPAddr(t)

	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "2.0.0", Address: addr})
	supCmd, _, supLogs := startHelperSupervisorFull(t, binPath, cfgPath)
	supervisorPID := supCmd.Process.Pid

	var v2Init *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		if err == nil && p.Version == "2.0.0" {
			v2Init = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	waitSupervisorWorkerReady(t, supLogs, v2Init.PID)

	// Simulate rolling back on disk to a legacy pre-feature release (fails -graceful-check, passes -version).
	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "0.2.30-legacy", Address: addr, Legacy: true})
	require.NoError(t, supCmd.Process.Signal(syscall.SIGUSR2))

	var legacy *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		if err == nil && p.Version == "0.2.30-legacy" {
			legacy = p
			return true
		}
		return false
	}, 8*time.Second, 50*time.Millisecond)

	require.True(t, legacy.Legacy)
	require.False(t, legacy.Supervised)
	require.Equal(t, supervisorPID, legacy.PID, "legacy exec handoff must preserve MainPID / container PID 1")
}

func TestGracefulSupervisor_UnexpectedWorkerCrashRespawnsAutomatically(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "sub2api")
	cfgPath := filepath.Join(dir, "mode.json")
	addr := freeTCPAddr(t)

	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "1.0.0", Address: addr})
	_, _, supLogs := startHelperSupervisorFull(t, binPath, cfgPath)

	var v1 *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		if err == nil {
			v1 = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	waitSupervisorWorkerReady(t, supLogs, v1.PID)

	// Kill active worker with SIGKILL (simulating OOM kill).
	require.NoError(t, syscall.Kill(v1.PID, syscall.SIGKILL))

	var respawned *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		if err == nil && p.PID != v1.PID {
			respawned = p
			return true
		}
		return false
	}, 5*time.Second, 50*time.Millisecond)
	require.Equal(t, "1.0.0", respawned.Version)
}

func TestGracefulSupervisor_ColdBootFailurePropagatesExitCode(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "sub2api")
	cfgPath := filepath.Join(dir, "mode.json")
	addr := freeTCPAddr(t)

	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{
		Version:          "1.0.0-bad-boot",
		Address:          addr,
		CrashBeforeReady: true,
		ExitCode:         29,
	})

	cmd := exec.Command(binPath)
	cmd.Env = append(sysutil.CleanSupervisorEnv(os.Environ()),
		helperEnvKey+"=1",
		helperConfigPathEnv+"="+cfgPath,
	)
	err := cmd.Run()
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 29, exitErr.ExitCode())
}

func TestGracefulSupervisor_PortChangeOnReload(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "sub2api")
	cfgPath := filepath.Join(dir, "mode.json")
	addrA := freeTCPAddr(t)
	addrB := freeTCPAddr(t)

	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "1.0.0", Address: addrA})
	supCmd, _, supLogs := startHelperSupervisorFull(t, binPath, cfgPath)

	var v1 *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addrA)
		if err == nil && p.Version == "1.0.0" {
			v1 = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	waitSupervisorWorkerReady(t, supLogs, v1.PID)

	// Reconfigure to addrB and reload.
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "1.1.0", Address: addrB})
	require.NoError(t, supCmd.Process.Signal(syscall.SIGUSR2))

	require.Eventually(t, func() bool {
		p, err := fetchVersion(addrB)
		return err == nil && p.Version == "1.1.0"
	}, 5*time.Second, 25*time.Millisecond)
}

func TestGracefulSupervisor_SymlinkReleaseSwitchWithClosedStdin(t *testing.T) {
	dir := t.TempDir()
	relV1Dir := filepath.Join(dir, "releases", "v1")
	relV2Dir := filepath.Join(dir, "releases", "v2")
	require.NoError(t, os.MkdirAll(relV1Dir, 0o755))
	require.NoError(t, os.MkdirAll(relV2Dir, 0o755))

	binV1 := filepath.Join(relV1Dir, "sub2api")
	binV2 := filepath.Join(relV2Dir, "sub2api")
	copyTestBinary(t, binV1)
	copyTestBinary(t, binV2)

	currentLink := filepath.Join(dir, "current-sub2api")
	require.NoError(t, os.Symlink(binV1, currentLink))

	cfgPath := filepath.Join(dir, "mode.json")
	addr := freeTCPAddr(t)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "1.0.0-symlink", Address: addr})

	// Launch through the symlink WITH stdin explicitly closed in the child process
	// (`sh -c 'exec "$1" <&-'`) to prove ensureStandardFDs protects FD 0..2 and ExtraFiles FD 3..5.
	cmd := exec.Command("sh", "-c", `exec "$1" <&-`, "sh", currentLink)
	cmd.Env = append(sysutil.CleanSupervisorEnv(os.Environ()),
		helperEnvKey+"=1",
		helperConfigPathEnv+"="+cfgPath,
		graceful.NoSupervisorEnv+"=",
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			_ = cmd.Wait()
		}
	})

	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		return err == nil && p.Version == "1.0.0-symlink"
	}, 5*time.Second, 25*time.Millisecond)

	// Atomically flip symlink currentLink -> binV2 and send SIGUSR2.
	nextLink := currentLink + ".next"
	require.NoError(t, os.Symlink(binV2, nextLink))
	require.NoError(t, os.Rename(nextLink, currentLink))
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "2.0.0-symlink", Address: addr})
	require.NoError(t, cmd.Process.Signal(syscall.SIGUSR2))

	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		return err == nil && p.Version == "2.0.0-symlink"
	}, 5*time.Second, 25*time.Millisecond)
}

func TestGracefulSupervisor_H2CMultiplexedStreamDrain(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "sub2api")
	cfgPath := filepath.Join(dir, "mode.json")
	addr := freeTCPAddr(t)

	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "1.0.0-h2c", Address: addr, EnableH2C: true})
	supCmd, _, supLogs := startHelperSupervisorFull(t, binPath, cfgPath)

	var v1 *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		if err == nil {
			v1 = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	waitSupervisorWorkerReady(t, supLogs, v1.PID)

	clientProtocols := new(http.Protocols)
	clientProtocols.SetUnencryptedHTTP2(true)
	h2Transport := &http.Transport{
		Protocols: clientProtocols,
	}
	defer h2Transport.CloseIdleConnections()
	h2Client := &http.Client{Transport: h2Transport, Timeout: 10 * time.Second}

	// Open an active HTTP/2 Cleartext (H2C) streaming request on v1.
	h2StreamStarted := make(chan struct{})
	h2StreamResult := make(chan string, 1)
	go func() {
		resp, err := h2Client.Get("http://" + addr + "/stream?ms=700")
		if err != nil {
			h2StreamResult <- "err:" + err.Error()
			return
		}
		defer func() { _ = resp.Body.Close() }()
		reader := bufio.NewReader(resp.Body)
		first, _ := reader.ReadString('\n')
		close(h2StreamStarted)
		rest, _ := io.ReadAll(reader)
		h2StreamResult <- fmt.Sprintf("proto=%d.%d|%s%s", resp.ProtoMajor, resp.ProtoMinor, first, string(rest))
	}()
	<-h2StreamStarted

	// Hot-upgrade to v2 while H2C stream is in flight on v1.
	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{Version: "2.0.0-h2c", Address: addr, EnableH2C: true})
	require.NoError(t, supCmd.Process.Signal(syscall.SIGUSR2))

	require.Eventually(t, func() bool {
		resp, err := h2Client.Get("http://" + addr + "/version")
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		var p versionPayload
		if json.NewDecoder(resp.Body).Decode(&p) != nil {
			return false
		}
		return resp.ProtoMajor == 2 && p.Version == "2.0.0-h2c"
	}, 5*time.Second, 25*time.Millisecond)

	gotStream := <-h2StreamResult
	require.Contains(t, gotStream, "proto=2.0|")
	require.Contains(t, gotStream, fmt.Sprintf("start:1.0.0-h2c:%d", v1.PID))
	require.Contains(t, gotStream, fmt.Sprintf("end:1.0.0-h2c:%d", v1.PID))
}

func TestGracefulSupervisor_HungReplacementWorkerTimesOutAndKeepsBlueAlive(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "sub2api")
	cfgPath := filepath.Join(dir, "mode.json")
	addr := freeTCPAddr(t)

	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{
		Version:        "1.0.0",
		Address:        addr,
		ReadyTimeoutMs: 400,
	})
	supCmd, _, supLogs := startHelperSupervisorFull(t, binPath, cfgPath)

	var v1 *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		if err == nil {
			v1 = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	waitSupervisorWorkerReady(t, supLogs, v1.PID)

	// Configure replacement worker to deadlock before READY; supervisor must time out,
	// terminate the hung child, and keep v1 alive without leaking processes.
	writeHelperConfig(t, cfgPath, helperModeConfig{
		Version:         "2.0.0-hung",
		Address:         addr,
		HangBeforeReady: true,
		ReadyTimeoutMs:  300,
	})
	require.NoError(t, supCmd.Process.Signal(syscall.SIGUSR2))
	time.Sleep(1800 * time.Millisecond)

	stillV1, err := fetchVersion(addr)
	require.NoError(t, err)
	require.Equal(t, v1.PID, stillV1.PID)
	require.Equal(t, "1.0.0", stillV1.Version)
}

func TestGracefulSupervisor_FirstSIGTERMHonorsDrainWindowAndSecondForcesAbort(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "sub2api")
	cfgPath := filepath.Join(dir, "mode.json")
	addr := freeTCPAddr(t)

	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{
		Version:           "1.0.0",
		Address:           addr,
		ShutdownDrainMs:   5000,
		ShutdownTimeoutMs: 2000,
		HardStopTimeoutMs: 10000,
	})
	supCmd, waitDone, supLogs := startHelperSupervisorFull(t, binPath, cfgPath)

	var v1 *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		if err == nil {
			v1 = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	waitSupervisorWorkerReady(t, supLogs, v1.PID)

	// Simulate systemd KillMode=control-group / terminal Ctrl+C: first stop signal
	// arrives at both supervisor and worker simultaneously. ForceAbortCh must stay open.
	require.NoError(t, supCmd.Process.Signal(syscall.SIGTERM))
	_ = syscall.Kill(v1.PID, syscall.SIGTERM)

	healthClient := &http.Client{
		Timeout:   2 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	require.Eventually(t, func() bool {
		resp, err := healthClient.Get("http://" + addr + "/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable
	}, 2*time.Second, 20*time.Millisecond, "/health must flip to 503 during drain window")

	// Worker must still be serving traffic throughout the drain window (not force-aborted).
	time.Sleep(400 * time.Millisecond)
	stillServing, err := fetchVersion(addr)
	require.NoError(t, err, "worker must honor ShutdownDrainMs on first SIGTERM")
	require.Equal(t, v1.PID, stillServing.PID)

	// Second SIGTERM skips the remaining ~4.5s drain window immediately.
	secondStopAt := time.Now()
	require.NoError(t, supCmd.Process.Signal(syscall.SIGTERM))
	select {
	case waitErr := <-waitDone:
		require.NoError(t, waitErr)
	case <-time.After(3 * time.Second):
		t.Fatal("second SIGTERM did not force-abort remaining drain window promptly")
	}
	require.Less(t, time.Since(secondStopAt), 2500*time.Millisecond)
}

func TestGracefulSupervisor_BlueGreenDrainPreemptedByFirstSIGTERMHonorsShutdownTimeout(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "sub2api")
	cfgPath := filepath.Join(dir, "mode.json")
	addr := freeTCPAddr(t)

	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{
		Version:           "1.0.0",
		Address:           addr,
		ShutdownTimeoutMs: 3000,
		HardStopTimeoutMs: 10000,
	})
	supCmd, waitDone, supLogs := startHelperSupervisorFull(t, binPath, cfgPath)

	var v1 *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		if err == nil {
			v1 = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	waitSupervisorWorkerReady(t, supLogs, v1.PID)

	// Open an active stream on v1 that outlives the blue-green switch and overlaps full stop.
	streamStarted := make(chan struct{})
	streamResult := make(chan string, 1)
	go func() {
		client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := client.Get("http://" + addr + "/stream?ms=1200")
		if err != nil {
			streamResult <- "err:" + err.Error()
			return
		}
		defer func() { _ = resp.Body.Close() }()
		reader := bufio.NewReader(resp.Body)
		first, _ := reader.ReadString('\n')
		close(streamStarted)
		rest, _ := io.ReadAll(reader)
		streamResult <- first + string(rest)
	}()
	<-streamStarted

	// Trigger blue-green upgrade so v1 enters ModeBlueGreenDrain.
	copyTestBinary(t, binPath)
	writeHelperConfig(t, cfgPath, helperModeConfig{
		Version:           "2.0.0",
		Address:           addr,
		ShutdownTimeoutMs: 3000,
		HardStopTimeoutMs: 10000,
	})
	require.NoError(t, supCmd.Process.Signal(syscall.SIGUSR2))
	var v2 *versionPayload
	require.Eventually(t, func() bool {
		p, err := fetchVersion(addr)
		if err == nil && p.Version == "2.0.0" {
			v2 = p
			return true
		}
		return false
	}, 5*time.Second, 25*time.Millisecond)
	waitSupervisorWorkerReady(t, supLogs, v2.PID)

	// First full service stop arrives (including systemd-style SIGTERM directly to retiring v1).
	// PreemptCh must tighten drain to ShutdownTimeoutMs (3s) WITHOUT prematurely closing ForceAbortCh.
	require.NoError(t, supCmd.Process.Signal(syscall.SIGTERM))
	_ = syscall.Kill(v1.PID, syscall.SIGTERM)

	got := <-streamResult
	require.Contains(t, got, fmt.Sprintf("start:1.0.0:%d", v1.PID))
	require.Contains(t, got, fmt.Sprintf("end:1.0.0:%d", v1.PID),
		"in-flight stream on retiring blue worker must finish within ShutdownTimeoutMs instead of 0ms abort")

	select {
	case waitErr := <-waitDone:
		require.NoError(t, waitErr)
	case <-time.After(5 * time.Second):
		t.Fatal("supervisor did not exit cleanly after preempted blue-green drain completed")
	}
}
