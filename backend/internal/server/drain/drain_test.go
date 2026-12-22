//go:build unit

package drain_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/sysutil"
	"github.com/Wei-Shaw/sub2api/internal/server/drain"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestHealthReportsDrainingAndBootID(t *testing.T) {
	drain.ResetForTest()
	t.Cleanup(drain.ResetForTest)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	routes.RegisterCommonRoutes(r)

	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))
		return w
	}

	okResp := get()
	require.Equal(t, http.StatusOK, okResp.Code)
	require.Equal(t, sysutil.BootID(), okResp.Header().Get(sysutil.BootIDHeader))

	drain.Begin()
	drainResp := get()
	require.Equal(t, http.StatusServiceUnavailable, drainResp.Code)
	require.JSONEq(t, `{"status":"draining"}`, drainResp.Body.String())
	require.Equal(t, sysutil.BootID(), drainResp.Header().Get(sysutil.BootIDHeader))
}

func TestTrackWebSocketSessions(t *testing.T) {
	drain.ResetForTest()
	t.Cleanup(drain.ResetForTest)
	gin.SetMode(gin.TestMode)

	release := make(chan struct{})
	entered := make(chan struct{}, 4)
	r := gin.New()
	r.Use(drain.TrackWebSocketSessions())
	block := func(c *gin.Context) {
		entered <- struct{}{}
		<-release
	}
	r.GET("/v1/responses", block)
	r.GET("/api/v1/admin/ops/ws/qps", block)

	serve := func(path string, upgrade bool) chan struct{} {
		done := make(chan struct{})
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if upgrade {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "WebSocket")
		}
		go func() {
			defer close(done)
			r.ServeHTTP(httptest.NewRecorder(), req)
		}()
		<-entered
		return done
	}

	gateway := serve("/v1/responses", true)
	admin := serve("/api/v1/admin/ops/ws/qps", true)
	plain := serve("/v1/responses", false)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	require.Equal(t, int64(1), drain.WaitWebSocketSessions(ctx))

	close(release)
	for _, done := range []chan struct{}{gateway, admin, plain} {
		<-done
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	require.Zero(t, drain.WaitWebSocketSessions(ctx2))

	// Forged POST or missing Connection: Upgrade header must not be miscounted as WebSocket.
	forgedEntered := make(chan struct{}, 2)
	forgedRelease := make(chan struct{})
	r.POST("/v1/messages", func(c *gin.Context) {
		forgedEntered <- struct{}{}
		<-forgedRelease
	})
	postReq := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	postReq.Header.Set("Connection", "Upgrade")
	postReq.Header.Set("Upgrade", "websocket")
	postDone := make(chan struct{})
	go func() {
		defer close(postDone)
		r.ServeHTTP(httptest.NewRecorder(), postReq)
	}()
	<-forgedEntered

	missingConnReq := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	missingConnReq.Header.Set("Upgrade", "websocket")
	missingDone := make(chan struct{})
	go func() {
		defer close(missingDone)
		r.ServeHTTP(httptest.NewRecorder(), missingConnReq)
	}()
	<-entered

	require.Zero(t, drain.OpenWebSocketSessions(), "forged non-RFC6455 requests must not increment WS counter")
	close(forgedRelease)
	<-postDone
}
