//go:build unit

package main

import (
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/drain"
	"github.com/Wei-Shaw/sub2api/internal/server/graceful"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type shutdownHarness struct {
	server      *http.Server
	url         string
	releaseSlow chan struct{}
	releaseWS   chan struct{}
	entered     chan string
}

func newShutdownHarness(t *testing.T) *shutdownHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)

	h := &shutdownHarness{
		releaseSlow: make(chan struct{}),
		releaseWS:   make(chan struct{}),
		entered:     make(chan string, 4),
	}
	r := gin.New()
	r.Use(drain.TrackWebSocketSessions())
	r.GET("/fast", func(c *gin.Context) { c.String(http.StatusOK, "fast") })
	r.GET("/slow", func(c *gin.Context) {
		h.entered <- "slow"
		<-h.releaseSlow
		c.String(http.StatusOK, "slow")
	})
	r.GET("/ws", func(c *gin.Context) {
		conn, _, err := c.Writer.Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		h.entered <- "ws"
		<-h.releaseWS
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	h.server = &http.Server{Handler: r, ReadHeaderTimeout: 5 * time.Second}
	h.url = "http://" + ln.Addr().String()
	go func() { _ = h.server.Serve(ln) }()
	return h
}

func (h *shutdownHarness) get(path string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, h.url+path, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	return client.Do(req)
}

func (h *shutdownHarness) startWebSocket(t *testing.T) {
	t.Helper()
	conn, err := net.Dial("tcp", h.url[len("http://"):])
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = io.WriteString(conn, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	require.NoError(t, err)
	require.Equal(t, "ws", <-h.entered)
}

func TestShutdownServer_BlueGreenDrainWaitsForHTTPAndWebSocketAndStopsBackground(t *testing.T) {
	h := newShutdownHarness(t)
	slow := make(chan *http.Response, 1)
	go func() {
		resp, err := h.get("/slow")
		if err == nil {
			slow <- resp
		}
		close(slow)
	}()
	require.Equal(t, "slow", <-h.entered)
	h.startWebSocket(t)

	var bgStopped atomic.Bool
	preemptCh := make(chan struct{})
	forceCh := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdownServer(
			h.server,
			config.ServerConfig{ShutdownTimeoutSeconds: 5, GracefulReloadTimeoutSeconds: 30},
			graceful.ShutdownSignal{
				Mode:         graceful.ModeBlueGreenDrain,
				PreemptCh:    preemptCh,
				ForceAbortCh: forceCh,
			},
			func() { bgStopped.Store(true) },
		)
	}()

	require.Eventually(t, bgStopped.Load, time.Second, 10*time.Millisecond)
	require.True(t, drain.Draining())

	// Listener closes immediately on ModeBlueGreenDrain (green worker already serves).
	require.Eventually(t, func() bool {
		_, err := h.get("/fast")
		return err != nil
	}, time.Second, 10*time.Millisecond)

	// In-flight HTTP stream finishes.
	close(h.releaseSlow)
	got := <-slow
	require.NotNil(t, got)
	_ = got.Body.Close()
	require.Equal(t, http.StatusOK, got.StatusCode)

	// Still waiting for hijacked WebSocket session.
	select {
	case <-done:
		t.Fatal("blue-green drain returned while WebSocket session was still open")
	case <-time.After(200 * time.Millisecond):
	}

	close(h.releaseWS)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("blue-green drain did not finish after WebSocket session closed")
	}
}

func TestShutdownServer_BlueGreenDrainPreemptedByFullServiceStop(t *testing.T) {
	h := newShutdownHarness(t)
	h.startWebSocket(t)
	t.Cleanup(func() { close(h.releaseWS) })

	preemptCh := make(chan struct{})
	forceCh := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdownServer(
			h.server,
			config.ServerConfig{ShutdownTimeoutSeconds: 1, GracefulReloadTimeoutSeconds: 600},
			graceful.ShutdownSignal{
				Mode:         graceful.ModeBlueGreenDrain,
				PreemptCh:    preemptCh,
				ForceAbortCh: forceCh,
			},
			nil,
		)
	}()

	// Preempt the 10-minute drain with a 1-second full service stop.
	close(preemptCh)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("preempted blue-green drain must tighten timeout to ShutdownTimeoutSeconds")
	}
}

func TestShutdownServer_ServiceStopDrainsAndSecondSignalSkipsDrain(t *testing.T) {
	h := newShutdownHarness(t)
	forceCh := make(chan struct{})
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		shutdownServer(
			h.server,
			config.ServerConfig{ShutdownDrainSeconds: 60, ShutdownTimeoutSeconds: 5},
			graceful.ShutdownSignal{
				Mode:         graceful.ModeServiceStop,
				PreemptCh:    forceCh,
				ForceAbortCh: forceCh,
			},
			nil,
		)
	}()

	// During the drain window, requests are still served.
	require.Eventually(t, drain.Draining, time.Second, 10*time.Millisecond)
	resp, err := h.get("/fast")
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// Second signal skips the 60s drain wait.
	close(forceCh)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("second signal must skip the drain wait")
	}
	require.Less(t, time.Since(start), 3*time.Second)
}

func TestShutdownServer_SlowBackgroundStopDoesNotBlockHTTPShutdown(t *testing.T) {
	h := newShutdownHarness(t)
	bgStarted := make(chan struct{})
	releaseBG := make(chan struct{})
	t.Cleanup(func() { close(releaseBG) })

	preemptCh := make(chan struct{})
	forceCh := make(chan struct{})
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		shutdownServer(
			h.server,
			config.ServerConfig{ShutdownTimeoutSeconds: 5, GracefulReloadTimeoutSeconds: 30},
			graceful.ShutdownSignal{
				Mode:         graceful.ModeServiceStop,
				PreemptCh:    preemptCh,
				ForceAbortCh: forceCh,
			},
			func() {
				close(bgStarted)
				<-releaseBG
			},
		)
	}()

	select {
	case <-bgStarted:
	case <-time.After(time.Second):
		t.Fatal("onDrainStart was not invoked")
	}

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdownServer blocked on slow onDrainStart instead of shutting down HTTP server immediately")
	}
	require.Less(t, time.Since(start), time.Second)
}
