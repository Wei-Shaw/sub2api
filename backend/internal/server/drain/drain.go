// Package drain lets a stopping instance finish its in-flight work while the
// proxy in front moves new requests to another instance (blue-green
// deploys; see server.shutdown_drain_seconds).
//
// http.Server.Shutdown waits for ordinary requests but not for hijacked
// connections, so WebSocket sessions are counted here and waited for
// separately.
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

// waitPollInterval is how often WaitWebSocketSessions rechecks the count.
const waitPollInterval = 100 * time.Millisecond

// Begin marks the instance as draining: /health reports 503 from now on.
func Begin() { draining.Store(true) }

// Draining reports whether Begin was called.
func Draining() bool { return draining.Load() }

// TrackWebSocketSessions counts gateway WebSocket sessions for the lifetime of
// their handler (the handlers serve the whole session before returning). The
// admin dashboard's sockets are left out: they never end on their own, and the
// browser reconnects to the new instance.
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

// WaitWebSocketSessions waits until no tracked session is open or ctx ends,
// and returns how many were still open.
func WaitWebSocketSessions(ctx context.Context) int64 {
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
	return r != nil && strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket")
}
