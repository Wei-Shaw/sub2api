//go:build unit

package drain_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/server/drain"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestHealthReportsDraining(t *testing.T) {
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
	require.Equal(t, http.StatusOK, get().Code)

	drain.Begin()
	w := get()
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.JSONEq(t, `{"status":"draining"}`, w.Body.String())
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

	// Only the gateway session counts: the wait runs out with it open.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	require.Equal(t, int64(1), drain.WaitWebSocketSessions(ctx))

	close(release)
	for _, done := range []chan struct{}{gateway, admin, plain} {
		<-done
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	require.Zero(t, drain.WaitWebSocketSessions(ctx2))
}
