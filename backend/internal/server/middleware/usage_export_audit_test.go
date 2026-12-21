package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUsageExportAuditOmitsUntrustedQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &auditCaptureRepository{}
	audit := service.NewAuditLogService(repo, nil)
	audit.Start()
	r := gin.New()
	r.GET("/api/v1/admin/usage/export", func(c *gin.Context) {
		c.Set(string(ContextKeyUser), AuthSubject{UserID: 77})
	}, gin.HandlerFunc(NewAuditLogMiddleware(audit)), func(c *gin.Context) {
		c.Status(http.StatusBadRequest)
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/admin/usage/export?api_key_id=synthetic-secret-not-a-number", nil))
	audit.Stop()
	repo.mu.Lock()
	defer repo.mu.Unlock()
	require.Len(t, repo.logs, 1)
	log := repo.logs[0]
	require.Equal(t, "admin.usage.export", log.Action)
	require.Equal(t, http.StatusBadRequest, log.StatusCode)
	require.NotNil(t, log.ActorUserID)
	require.EqualValues(t, 77, *log.ActorUserID)
	require.NotContains(t, log.Extra, "query")
}
