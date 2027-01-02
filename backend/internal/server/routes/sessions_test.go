package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSessionAdminRoutesRefuseMachineCredentials(t *testing.T) {
	router := gin.New()
	group := router.Group("/api/v1/admin", func(c *gin.Context) {
		c.Set("auth_method", c.GetHeader("Test-Method"))
		c.Next()
	})
	registerSessionRoutes(group, &handler.Handlers{Admin: &handler.AdminHandlers{Sessions: &admin.SessionHandler{}}})
	for _, method := range []string{"", "admin_api_key", service.AuditAuthMethodMCPOAuth} {
		for _, route := range router.Routes() {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(route.Method, route.Path, nil)
			req.Header.Set("Test-Method", method)
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusForbidden, w.Code, route.Path)
			require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
		}
	}
}

func TestSessionAdminAllowsJWTButRejectsMalformedInput(t *testing.T) {
	router := gin.New()
	group := router.Group("/api/v1/admin", func(c *gin.Context) {
		c.Set("auth_method", "jwt")
		c.Next()
	})
	registerSessionRoutes(group, &handler.Handlers{Admin: &handler.AdminHandlers{Sessions: &admin.SessionHandler{}}})
	for _, path := range []string{"/traffic?before=not-a-uuid", "/traffic?user_id=oops", "/traffic?client=" + strings.Repeat("x", 65), "/requests/bad", "/history/bad", "/usage?from=2025-01-01&to=2026-01-01", "/usage?from=bad"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/sessions"+path, nil))
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
	}
}
