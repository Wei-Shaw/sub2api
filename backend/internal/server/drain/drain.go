// Package drain tracks in-flight WebSocket sessions and server draining state
// so retiring workers finish active streams before exiting.
//
// Standard http.Server.Shutdown waits for non-hijacked HTTP handlers (including
// long SSE streams) but not for hijacked WebSocket connections, which are
// counted and awaited here.
package drain

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

var (
	draining          atomic.Bool
	webSocketSessions atomic.Int64
)

const waitPollInterval = 50 * time.Millisecond

// Begin marks the instance as draining so /health reports 503.
func Begin() {
	draining.Store(true)
}

// Draining reports whether Begin has been called.
func Draining() bool {
	return draining.Load()
}

// TrackWebSocketSessions counts gateway WebSocket sessions for the lifetime of
// their handler. Admin dashboard sockets (/api/v1/admin/*) are excluded because
// they stay open indefinitely and reconnect automatically.
func TrackWebSocketSessions() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !isWebSocketUpgrade(c.Request) || strings.HasPrefix(c.Request.URL.Path, "/api/v1/admin/") {
			c.Next()
			return
		}
		webSocketSessions.Add(1)
		defer webSocketSessions.Add(-1)
		c.Next()
	}
}

// OpenWebSocketSessions returns the current number of tracked gateway WebSocket sessions.
func OpenWebSocketSessions() int64 {
	return webSocketSessions.Load()
}

// WaitWebSocketSessions blocks until all tracked gateway WebSocket sessions end
// or ctx expires, returning the number of sessions still open.
func WaitWebSocketSessions(ctx context.Context) int64 {
	if open := webSocketSessions.Load(); open <= 0 {
		return 0
	}
	ticker := time.NewTicker(waitPollInterval)
	defer ticker.Stop()
	for {
		open := webSocketSessions.Load()
		if open <= 0 {
			return 0
		}
		select {
		case <-ctx.Done():
			return open
		case <-ticker.C:
		}
	}
}

func isWebSocketUpgrade(r *http.Request) bool {
	if r == nil || r.Method != http.MethodGet {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for _, raw := range r.Header.Values("Connection") {
		for _, token := range strings.Split(raw, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}
