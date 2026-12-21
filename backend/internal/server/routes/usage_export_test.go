//go:build unit

package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type usageExportRouteRepo struct {
	service.UsageLogRepository
	reads atomic.Int64
}

func (r *usageExportRouteRepo) ListUsageExportRows(context.Context, service.UsageExportQuery) ([]service.UsageExportRow, error) {
	r.reads.Add(1)
	ip := "192.0.2.1"
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return []service.UsageExportRow{{ID: 1, APIKeyID: 2, UserID: 9, CreatedAt: at, ActualCost: "1.23", IPAddress: &ip, APIKeyCreatedAt: &at}}, nil
}

type usageExportComplianceRepo struct {
	service.SettingRepository
	reads atomic.Int64
}

func (r *usageExportComplianceRepo) GetValue(context.Context, string) (string, error) {
	r.reads.Add(1)
	return "", service.ErrSettingNotFound
}

func TestUsageExportRateLimitPrecedesCompliance(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := &usageExportComplianceRepo{}
	settings := service.NewSettingService(fixture, &config.Config{})
	settings.SetScopedAdminKeyRepository(&scopedRouteKeys{})
	key, item, err := settings.CreateScopedAdminKey(t.Context(), service.ScopedAdminKeyInput{Name: "Export test", Enabled: true, Policy: adminaccess.Policy{GlobalPermissions: []string{"usage.read"}}}, 9)
	require.NoError(t, err)
	users := service.NewUserService(&scopedRouteUsers{}, nil, nil, nil)
	redisServer := miniredis.RunT(t)
	redisServer.Set("rate_limit:usage-export:identity:admin-key:"+item.ID, "60")
	redisServer.SetTTL("rate_limit:usage-export:identity:admin-key:"+item.ID, time.Minute)
	client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	panel := middleware.NewPanelRateLimiter(client, settings)
	t.Cleanup(func() { _ = panel.Close() })
	repo := &usageExportRouteRepo{}
	usage := adminhandler.NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), nil, nil, nil)
	router := gin.New()
	pass := func(c *gin.Context) { c.Next() }
	RegisterUsageExportRoute(router.Group("/api/v1"), &handler.Handlers{Admin: &handler.AdminHandlers{Usage: usage}}, middleware.NewAdminAuthMiddleware(nil, users, settings, nil), middleware.AuditLogMiddleware(pass), panel, pass, middleware.AdminComplianceGuard(settings))
	call := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/usage/export?start_time=2026-01-01T00:00:00Z&end_time=2026-01-02T00:00:00Z", nil)
		req.Header.Set("x-api-key", key)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, 429, call().Code)
	require.Zero(t, fixture.reads.Load(), "over-budget export must not reach compliance database")
	redisServer.FastForward(time.Minute)
	require.Equal(t, 423, call().Code, "admitted export must still enforce compliance")
	require.EqualValues(t, 1, fixture.reads.Load())
	require.Zero(t, repo.reads.Load())
}

func TestUsageExportRegisteredRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name       string
		policy     adminaccess.Policy
		credential bool
		status     int
	}{
		{"unauthenticated", adminaccess.Policy{}, false, 401},
		{"wrong permission", adminaccess.Policy{GlobalPermissions: []string{"ops.read"}}, true, 403},
		{"scoped read", adminaccess.Policy{GlobalPermissions: []string{"usage.read"}}, true, 200},
		{"full access", adminaccess.Policy{FullAccess: true}, true, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := service.NewSettingService(nil, nil)
			settings.SetScopedAdminKeyRepository(&scopedRouteKeys{})
			key, _, err := settings.CreateScopedAdminKey(context.Background(), service.ScopedAdminKeyInput{Name: "Export test", Enabled: true, Policy: tc.policy, ConfirmFullAccess: tc.policy.FullAccess}, 9)
			require.NoError(t, err)
			users := service.NewUserService(&scopedRouteUsers{}, nil, nil, nil)
			auth := middleware.NewAdminAuthMiddleware(nil, users, settings, nil)
			redisServer := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			repo := &usageExportRouteRepo{}
			usage := adminhandler.NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), nil, nil, nil)
			router := gin.New()
			pass := func(c *gin.Context) { c.Next() }
			panel := middleware.NewPanelRateLimiter(client, nil)
			t.Cleanup(func() { _ = panel.Close() })
			RegisterUsageExportRoute(router.Group("/api/v1"), &handler.Handlers{Admin: &handler.AdminHandlers{Usage: usage}}, auth, middleware.AuditLogMiddleware(pass), panel, pass, middleware.AdminComplianceGuard(nil))
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/usage/export?start_time=2026-01-01T00:00:00Z&end_time=2026-01-02T00:00:00Z", nil)
			if tc.credential {
				req.Header.Set("x-api-key", key)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.status != 200 {
				require.Zero(t, repo.reads.Load())
				return
			}
			require.EqualValues(t, 1, repo.reads.Load())
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			require.JSONEq(t, `{"code":0,"message":"success","data":{"items":[{"id":1,"api_key_id":2,"user_id":9,"created_at":"2026-01-01T00:00:00Z","actual_cost":1.23,"ip_address":"192.0.2.1","api_key_created_at":"2026-01-01T00:00:00Z"}],"next_cursor":null}}`, w.Body.String())
		})
	}
}
