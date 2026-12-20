//go:build unit

package main

import (
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/drain"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// shutdownHarness serves /fast, a long /slow request and a hijacked /ws session
// (a stand-in for a WebSocket handler, which hijacks and serves until the end).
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
	h := &shutdownHarness{releaseSlow: make(chan struct{}), releaseWS: make(chan struct{}), entered: make(chan string, 4)}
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

func (h *shutdownHarness) get(path string, header http.Header) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, h.url+path, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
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

func runShutdown(h *shutdownHarness, cfg config.ServerConfig, quit chan os.Signal) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdownServer(h.server, cfg, quit)
	}()
	return done
}

func TestShutdownServerDrainsBeforeClosing(t *testing.T) {
	h := newShutdownHarness(t)
	slow := make(chan *http.Response, 1)
	go func() {
		resp, err := h.get("/slow", nil)
		if err == nil {
			slow <- resp
		}
		close(slow)
	}()
	require.Equal(t, "slow", <-h.entered)
	h.startWebSocket(t)

	done := runShutdown(h, config.ServerConfig{ShutdownDrainSeconds: 1, ShutdownTimeoutSeconds: 10}, make(chan os.Signal, 1))

	// During the drain window new requests are still served.
	time.Sleep(100 * time.Millisecond)
	require.True(t, drain.Draining())
	resp, err := h.get("/fast", nil)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// After the window the listener closes, but shutdown waits for the
	// in-flight request and the WebSocket session.
	time.Sleep(1200 * time.Millisecond)
	_, err = h.get("/fast", nil)
	require.Error(t, err, "the listener is closed after the drain window")
	close(h.releaseSlow)
	got := <-slow
	require.NotNil(t, got, "the in-flight request finishes")
	_ = got.Body.Close()
	require.Equal(t, http.StatusOK, got.StatusCode)
	select {
	case <-done:
		t.Fatal("shutdown returned while a WebSocket session was open")
	case <-time.After(300 * time.Millisecond):
	}
	close(h.releaseWS)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not return after the session ended")
	}
}

func TestShutdownServerSecondSignalSkipsDrain(t *testing.T) {
	h := newShutdownHarness(t)
	quit := make(chan os.Signal, 1)
	start := time.Now()
	done := runShutdown(h, config.ServerConfig{ShutdownDrainSeconds: 60, ShutdownTimeoutSeconds: 5}, quit)
	quit <- os.Interrupt
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a second signal must skip the drain wait")
	}
	require.Less(t, time.Since(start), 3*time.Second)
}

func TestShutdownServerDefaultKeepsOldBehaviour(t *testing.T) {
	h := newShutdownHarness(t)
	h.startWebSocket(t)
	t.Cleanup(func() { close(h.releaseWS) })

	// No drain: the listener closes at once and WebSocket sessions are not waited for.
	done := runShutdown(h, config.ServerConfig{ShutdownTimeoutSeconds: 5}, make(chan os.Signal, 1))
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("default shutdown must not wait for WebSocket sessions")
	}
	_, err := h.get("/fast", nil)
	require.Error(t, err)
}
