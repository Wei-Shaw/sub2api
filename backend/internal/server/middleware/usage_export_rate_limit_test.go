//go:build unit

package middleware

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestUsageExportRateLimitSharedAndFailClosed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	makeReplica := func() *gin.Engine {
		p := NewPanelRateLimiter(client, nil) // no configurable panel guard or admin exemption needed
		t.Cleanup(func() { _ = p.Close() })
		r := gin.New()
		r.GET("/test", func(c *gin.Context) {
			c.Set(string(ContextKeyUser), AuthSubject{UserID: 42})
			if id := c.GetHeader("X-Test-Key-ID"); id != "" {
				c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), &adminaccess.Principal{KeyID: id, Policy: adminaccess.Policy{FullAccess: true}}))
			}
		}, p.UsageExport(), func(c *gin.Context) { c.Status(http.StatusNoContent) })
		return r
	}
	a, b := makeReplica(), makeReplica()
	call := func(r *gin.Engine, id string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/test", nil)
		req.Header.Set("X-Test-Key-ID", id)
		r.ServeHTTP(w, req)
		return w
	}
	for i := 0; i < usageExportKeyRPM/2; i++ {
		require.Equal(t, 204, call(a, "key-a").Code)
		require.Equal(t, 204, call(b, "key-a").Code)
	}
	w := call(b, "key-a")
	require.Equal(t, 429, w.Code)
	require.Equal(t, "60", w.Header().Get("Retry-After"))
	for i := usageExportKeyRPM; i < usageExportGlobalRPM; i++ {
		require.Equal(t, 204, call(a, "key-b").Code)
	}
	w = call(b, "") // a JWT/legacy admin also shares the global export budget
	require.Equal(t, 429, w.Code)
	require.Equal(t, "60", w.Header().Get("Retry-After"))
	server.FastForward(time.Minute)
	require.Equal(t, 204, call(a, "").Code)
	server.Close()
	w = call(b, "key-c")
	require.Equal(t, 503, w.Code)
	require.Equal(t, "5", w.Header().Get("Retry-After"))
	require.Contains(t, w.Body.String(), "USAGE_EXPORT_LIMITER_UNAVAILABLE")
}

func TestUsageExportRateLimitStalledRedis(t *testing.T) {
	gin.SetMode(gin.TestMode)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			defer func() { _ = conn.Close() }()
			<-stop // TCP connected; never reply to the Redis handshake.
		}
	}()
	client := redis.NewClient(&redis.Options{Addr: listener.Addr().String(), DialTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second})
	t.Cleanup(func() { _ = client.Close() })
	p := NewPanelRateLimiter(client, nil)
	t.Cleanup(func() { _ = p.Close() })
	options := p.usageExportClient.Options()
	require.True(t, options.ContextTimeoutEnabled)
	require.Zero(t, options.MaxRetries)
	r := newPanelTestRouter(p.UsageExport(), &panelTestIdentity{userID: 1})
	start := time.Now()
	w := performPanelRequest(r, "192.0.2.1:1234")
	require.Equal(t, 503, w.Code)
	require.Less(t, time.Since(start), usageExportRedisTimeout+500*time.Millisecond)
}

func TestUsageExportAuthenticationBudgetIsSeparate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	before, after := UsageExportAuthBudget()
	started := make(chan struct{})
	release := make(chan struct{})
	p := &PanelRateLimiter{usageExportLimiter: &fakePanelAllower{}}
	r.GET("/test", before, func(c *gin.Context) {
		ctx := c.Request.Context()
		if _, ok := ctx.Deadline(); !ok {
			c.AbortWithStatus(500)
			return
		}
		if c.GetHeader("X-Fail-Auth") != "" {
			<-ctx.Done()
			c.AbortWithStatus(401)
			return
		}
		c.Set(string(ContextKeyUser), AuthSubject{UserID: 42})
	}, after, p.UsageExport(), func(c *gin.Context) {
		if deadline, ok := c.Request.Context().Deadline(); !ok || time.Until(deadline) < 3*time.Second || c.Request.Context().Err() != nil {
			c.AbortWithStatus(500)
			return
		}
		if c.GetHeader("X-Blocked-Export") != "" {
			close(started)
			<-release
		}
		c.Status(204)
	})
	call := func(header string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/test", nil)
		req.Header.Set(header, "1")
		r.ServeHTTP(w, req)
		return w.Code
	}
	first := make(chan int, 1)
	go func() { first <- call("X-Blocked-Export") }()
	select {
	case <-started:
	case status := <-first:
		t.Fatalf("blocked export did not reach handler: %d", status)
	}
	authFailures := make(chan int, usageExportAuthConcurrency)
	for i := 0; i < usageExportAuthConcurrency; i++ {
		go func() { authFailures <- call("X-Fail-Auth") }()
	}
	for i := 0; i < usageExportAuthConcurrency; i++ {
		require.Equal(t, 401, <-authFailures)
	}
	close(release)
	require.Equal(t, 204, <-first)
	require.Equal(t, 204, call("X-Test"))
}

type usageExportTestComplianceSettings struct {
	service.SettingRepository
	read func(context.Context) error
}

func (s usageExportTestComplianceSettings) GetValue(ctx context.Context, _ string) (string, error) {
	return "", s.read(ctx)
}

func TestUsageExportComplianceUsesRestoredAccessContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var reads int
	settings := service.NewSettingService(usageExportTestComplianceSettings{read: func(ctx context.Context) error {
		reads++
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		require.Greater(t, time.Until(deadline), usageExportAuthTimeout)
		require.NoError(t, ctx.Err())
		return service.ErrSettingNotFound
	}}, nil)
	before, after := UsageExportAuthBudget()
	p := &PanelRateLimiter{usageExportLimiter: &fakePanelAllower{}}
	r := gin.New()
	r.GET("/test", before, func(c *gin.Context) {
		if c.GetHeader("X-Test-Skip-Access") == "" {
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), usageExportAccessKey{}, &usageExportAccessContext{settings: settings}))
		}
		c.Set(string(ContextKeyUser), AuthSubject{UserID: 42})
	}, after, p.UsageExport(), UsageExportCompliance(), func(c *gin.Context) { c.Status(204) })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/test", nil))
	require.Equal(t, http.StatusLocked, w.Code)
	require.Equal(t, 1, reads)

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Header.Set("X-Test-Skip-Access", "1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Equal(t, 1, reads)
}

func TestUsageExportRateLimitConcurrentSlots(t *testing.T) {
	gin.SetMode(gin.TestMode)
	p := &PanelRateLimiter{usageExportLimiter: &fakePanelAllower{}}
	r := gin.New()
	entered := make(chan struct{}, usageExportConcurrency)
	release := make(chan struct{})
	var reads atomic.Int32
	r.GET("/test", func(c *gin.Context) {
		c.Set(string(ContextKeyUser), AuthSubject{UserID: 42})
	}, p.UsageExport(), func(c *gin.Context) {
		if reads.Add(1) <= usageExportConcurrency {
			entered <- struct{}{}
			<-release
		}
		c.Status(http.StatusNoContent)
	})
	done := make(chan int, usageExportConcurrency)
	for i := 0; i < usageExportConcurrency; i++ {
		go func() { done <- performPanelRequest(r, "192.0.2.1:1234").Code }()
	}
	for i := 0; i < usageExportConcurrency; i++ {
		<-entered
	}
	w := performPanelRequest(r, "192.0.2.1:1234")
	close(release)
	for i := 0; i < usageExportConcurrency; i++ {
		require.Equal(t, 204, <-done)
	}
	require.Equal(t, 429, w.Code)
	require.Equal(t, "1", w.Header().Get("Retry-After"))
	require.EqualValues(t, usageExportConcurrency, reads.Load())
	require.Equal(t, 204, performPanelRequest(r, "192.0.2.1:1234").Code)
}
