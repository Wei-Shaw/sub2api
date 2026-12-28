//go:build unit

package routes

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/sessiontrace"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSessionWebSocketUsesAdminAuthAndPushesRows(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	mock.ExpectExec("DELETE FROM gateway_session_views").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DELETE FROM gateway_session_recordings").WillReturnResult(sqlmock.NewResult(0, 0))
	rec := sessiontrace.NewRecorder(db, config.SessionRecordingConfig{Enabled: true, RetentionDays: 7}, nil)
	defer func() { require.NoError(t, rec.Shutdown(context.Background())) }()
	require.Eventually(t, func() bool { return mock.ExpectationsWereMet() == nil }, time.Second, time.Millisecond)
	mock.ExpectExec("INSERT INTO gateway_session_recordings").WillReturnResult(sqlmock.NewResult(1, 1))
	cfg := &config.Config{JWT: config.JWTConfig{Secret: "test-secret", ExpireHour: 1}}
	auth := service.NewAuthService(nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	u := &scopedRouteUsers{}
	user, err := u.GetByID(t.Context(), 9)
	require.NoError(t, err)
	token, err := auth.GenerateToken(t.Context(), user)
	require.NoError(t, err)
	router := gin.New()
	group := router.Group("/api/v1/admin", gin.HandlerFunc(middleware.NewAdminAuthMiddleware(auth, service.NewUserService(u, nil, nil, nil), nil, nil)))
	registerSessionRoutes(group, &handler.Handlers{Admin: &handler.AdminHandlers{Sessions: &admin.SessionHandler{Recorder: rec}}})
	srv := httptest.NewServer(router)
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/admin/sessions/ws"
	d := websocket.Dialer{HandshakeTimeout: 2 * time.Second, Subprotocols: []string{"sub2api-admin"}}
	_, resp, err := d.Dial(url, nil)
	require.Error(t, err)
	require.NotNil(t, resp)
	require.Equal(t, 401, resp.StatusCode)
	d.Subprotocols = append(d.Subprotocols, "jwt."+token)
	_, resp, err = d.Dial(url, http.Header{"Origin": {"https://other.invalid"}})
	require.Error(t, err)
	require.NotNil(t, resp)
	require.Equal(t, 403, resp.StatusCode)
	conn, resp, err := d.Dial(url, http.Header{"Origin": {srv.URL}})
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	require.Equal(t, "sub2api-admin", conn.Subprotocol())
	require.NotContains(t, resp.Header.Get("Sec-WebSocket-Protocol"), token)
	require.Contains(t, resp.Header.Get("Cache-Control"), "no-store")
	next := func() gjson.Result {
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(1500*time.Millisecond)))
		_, b, err := conn.ReadMessage()
		require.NoError(t, err)
		for _, hidden := range []string{token, "secret-message", "redact-me", "prompt", "packets", "headers", "answer"} {
			require.NotContains(t, string(b), hidden)
		}
		return gjson.ParseBytes(b)
	}
	require.Equal(t, "ready", next().Get("type").String())
	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"example-model","input":"secret-message"}`))
	req.Header.Set("Authorization", "Bearer redact-me")
	req, finish := rec.Track(req, sessiontrace.Identity{KeyID: 3, GroupID: 4096, UserID: 2, Route: "/v1/responses"})
	_, err = io.ReadAll(req.Body)
	require.NoError(t, err)
	start := next()
	require.Equal(t, "changes", start.Get("type").String())
	require.Equal(t, "example-model", start.Get("rows.0.model").String())
	require.Equal(t, int64(4096), start.Get("rows.0.group_id").Int())
	require.True(t, start.Get("rows.0.live").Bool())
	finish(502)
	end := next()
	require.Equal(t, start.Get("rows.0.id").String(), end.Get("rows.0.id").String())
	require.False(t, end.Get("rows.0.live").Bool())
	require.Equal(t, int64(502), end.Get("rows.0.status").Int())
	require.NoError(t, mock.ExpectationsWereMet())
	require.NoError(t, rec.Shutdown(context.Background()))
	_, _, err = conn.ReadMessage()
	require.True(t, websocket.IsCloseError(err, websocket.CloseGoingAway))
}

func TestSessionWebSocketEndsAtJWTExpiryAndRejectsData(t *testing.T) {
	for _, tc := range []struct {
		name string
		send bool
		code int
	}{
		{"expired", false, 4003},
		{"read_only", true, websocket.ClosePolicyViolation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			mock.ExpectExec("DELETE FROM gateway_session_views").WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec("DELETE FROM gateway_session_recordings").WillReturnResult(sqlmock.NewResult(0, 0))
			rec := sessiontrace.NewRecorder(db, config.SessionRecordingConfig{Enabled: true, RetentionDays: 7}, nil)
			defer func() { require.NoError(t, rec.Shutdown(context.Background())) }()
			router := gin.New()
			g := router.Group("/api/v1/admin", func(c *gin.Context) {
				c.Set("auth_method", "jwt")
				ttl := 180 * time.Millisecond
				if tc.send {
					ttl = time.Minute
				}
				c.Set(middleware.ContextKeyAdminSocketAccess, middleware.AdminSocketAccess{ExpiresAt: time.Now().Add(ttl), Check: func(context.Context) bool { return true }})
				c.Next()
			})
			registerSessionRoutes(g, &handler.Handlers{Admin: &handler.AdminHandlers{Sessions: &admin.SessionHandler{Recorder: rec}}})
			srv := httptest.NewServer(router)
			defer srv.Close()
			url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/admin/sessions/ws"
			conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Origin": {srv.URL}})
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			require.NoError(t, conn.SetReadDeadline(time.Now().Add(2500*time.Millisecond)))
			_, raw, err := conn.ReadMessage()
			require.NoError(t, err)
			require.Equal(t, "ready", gjson.GetBytes(raw, "type").String())
			if tc.send {
				require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte("ignored")))
			}
			_, _, err = conn.ReadMessage()
			require.True(t, websocket.IsCloseError(err, tc.code), "%v", err)
		})
	}
}
