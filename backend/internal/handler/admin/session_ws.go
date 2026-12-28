package admin

import (
	"context"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/sessiontrace"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

const sessionReauthenticate = 4003

// Watch uses the same admin JWT subprotocol and origin policy as Ops. Only
// metadata is pushed. Opening a request still goes through Detail and its audit.
func (h *SessionHandler) Watch(c *gin.Context) {
	if !websocket.IsWebSocketUpgrade(c.Request) {
		response.BadRequest(c, "WebSocket upgrade required")
		return
	}
	value, _ := c.Get(middleware.ContextKeyAdminSocketAccess)
	access, ok := value.(middleware.AdminSocketAccess)
	if !ok || access.Check == nil || !time.Now().Before(access.ExpiresAt) {
		response.Forbidden(c, "Administrator login required")
		return
	}
	headers := middleware.ServerTimingResponseHeader(c)
	if headers == nil {
		headers = make(http.Header)
	}
	headers.Set("Cache-Control", "private, no-store")
	conn, err := upgrader.Upgrade(c.Writer, c.Request, headers)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	if !h.Recorder.Enabled() {
		closeWS(conn, opsWSCloseRealtimeDisabled, "recording_disabled")
		return
	}
	sub := h.Recorder.Subscribe()
	if sub == nil {
		closeWS(conn, websocket.CloseTryAgainLater, "try_again_later")
		return
	}
	defer sub.Close()
	serveSessionEvents(c.Request.Context(), conn, sub, access)
}

type sessionEvent struct {
	Type string `json:"type"`
	*sessiontrace.Changes
}

func serveSessionEvents(parent context.Context, conn *websocket.Conn, sub *sessiontrace.Subscription, access middleware.AdminSocketAccess) {
	ctx, cancel := context.WithDeadline(parent, access.ExpiresAt)
	defer cancel()
	defer func() {
		if ctx.Err() == context.DeadlineExceeded {
			closeWS(conn, sessionReauthenticate, "reauthenticate")
		}
	}()
	conn.SetReadLimit(qpsWSMaxReadBytes)
	if err := conn.SetReadDeadline(time.Now().Add(qpsWSPongWait)); err != nil {
		return
	}
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(qpsWSPongWait)) })
	// Reading control frames detects disconnects even on an idle gateway.
	// No application requests or credentials are accepted after the handshake.
	go func() {
		defer cancel()
		if _, _, err := conn.NextReader(); err == nil {
			closeWS(conn, websocket.ClosePolicyViolation, "read_only")
		}
	}()
	write := func(ev sessionEvent) error {
		if err := conn.SetWriteDeadline(time.Now().Add(qpsWSWriteTimeout)); err != nil {
			return err
		}
		return conn.WriteJSON(ev)
	}
	// Subscribe before telling the client to fetch its initial snapshot.
	if err := write(sessionEvent{Type: "ready"}); err != nil {
		return
	}
	ping := time.NewTicker(qpsWSPingInterval)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			checkCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			allowed := access.Check(checkCtx)
			stop()
			if !allowed {
				closeWS(conn, sessionReauthenticate, "reauthenticate")
				return
			}
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(qpsWSWriteTimeout)); err != nil {
				return
			}
		case _, ok := <-sub.Ready:
			if !ok {
				closeWS(conn, websocket.CloseGoingAway, "shutdown")
				return
			}
			// A one-shot window folds the inbound body and first routing attempt
			// into the same frame. Nothing is scheduled when the feed is idle.
			select {
			case <-time.After(40 * time.Millisecond):
			case <-ctx.Done():
				return
			}
			batch := sub.Take()
			if !batch.Reset && len(batch.Rows)+len(batch.Removed)+len(batch.Progress) == 0 {
				continue
			}
			if !time.Now().Before(access.ExpiresAt) {
				closeWS(conn, sessionReauthenticate, "reauthenticate")
				return
			}
			if err := write(sessionEvent{Type: "changes", Changes: &batch}); err != nil {
				return
			}
		}
	}
}
