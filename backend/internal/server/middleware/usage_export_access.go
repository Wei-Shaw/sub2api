package middleware

import (
	"context"
	"errors"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// UsageExportAccess supplies bounded repositories to the same admin auth and
// compliance checks used by normal management routes.
type UsageExportAccess struct {
	db *repository.UsageExportAuthDB
}

func ProvideUsageExportAccess(db *repository.UsageExportAuthDB) *UsageExportAccess {
	return &UsageExportAccess{db: db}
}

type usageExportAccessContext struct {
	settings *service.SettingService
	users    *service.UserService
	revoke   func(context.Context, string) error
}

type usageExportAccessKey struct{}

func usageExportAccess(ctx context.Context) *usageExportAccessContext {
	value, _ := ctx.Value(usageExportAccessKey{}).(*usageExportAccessContext)
	return value
}

func (a *UsageExportAccess) Use(panel *PanelRateLimiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if a == nil || a.db == nil {
			AbortWithError(c, http.StatusServiceUnavailable, "USAGE_EXPORT_AUTH_UNAVAILABLE", "Usage export authentication unavailable")
			return
		}
		settings, users := a.db.Services()
		if settings == nil || users == nil {
			AbortWithError(c, http.StatusServiceUnavailable, "USAGE_EXPORT_AUTH_UNAVAILABLE", "Usage export authentication unavailable")
			return
		}
		access := &usageExportAccessContext{settings: settings, users: users}
		if panel != nil && panel.usageExportClient != nil {
			access.revoke = repository.NewRefreshTokenCache(panel.usageExportClient).DeleteTokenFamily
		}
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), usageExportAccessKey{}, access))
	}
}

func UsageExportCompliance() gin.HandlerFunc {
	return func(c *gin.Context) {
		access := usageExportAccess(c.Request.Context())
		if access == nil || access.settings == nil {
			AbortWithError(c, http.StatusServiceUnavailable, "USAGE_EXPORT_AUTH_UNAVAILABLE", "Usage export access unavailable")
			return
		}
		AdminComplianceGuard(access.settings)(c)
	}
}

func usageExportSessionBindingEnabled(c *gin.Context, access *usageExportAccessContext) (bool, error) {
	enabled, err := access.settings.ReadSessionBindingEnabled(c.Request.Context())
	if errors.Is(err, service.ErrSettingNotFound) {
		return false, nil
	}
	return enabled, err
}
