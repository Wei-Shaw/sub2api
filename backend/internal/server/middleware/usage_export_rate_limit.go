package middleware

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/gin-gonic/gin"
)

const (
	usageExportKeyRPM          = 60
	usageExportGlobalRPM       = 120
	usageExportConcurrency     = 2
	usageExportAuthConcurrency = 4
	usageExportAuthTimeout     = 2 * time.Second
	usageExportRedisTimeout    = time.Second
	usageExportRequestTimeout  = 5 * time.Second
)

type usageExportAuthState struct {
	parent  context.Context
	cancel  context.CancelFunc
	release func()
}

const usageExportAuthStateKey = "usage_export_auth_state"

// UsageExportAuthBudget wraps only export authentication. Restore the request's
// original deadline after auth so it does not consume the query's separate budget.
func UsageExportAuthBudget() (before, after gin.HandlerFunc) {
	slots := make(chan struct{}, usageExportAuthConcurrency)
	before = func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		select {
		case slots <- struct{}{}:
		default:
			abortPanelRateLimited(c, time.Second)
			return
		}
		parent := c.Request.Context()
		ctx, cancel := context.WithTimeout(parent, usageExportAuthTimeout)
		state := &usageExportAuthState{parent: parent, cancel: cancel, release: func() { <-slots }}
		c.Set(usageExportAuthStateKey, state)
		defer state.finish()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
	after = func(c *gin.Context) {
		value, ok := c.Get(usageExportAuthStateKey)
		if !ok {
			return
		}
		state, ok := value.(*usageExportAuthState)
		if !ok || state == nil {
			AbortWithError(c, http.StatusServiceUnavailable, "USAGE_EXPORT_AUTH_UNAVAILABLE", "Usage export authentication unavailable")
			return
		}
		ctx := c.Request.Context()
		if ctx.Err() != nil {
			AbortWithError(c, http.StatusServiceUnavailable, "USAGE_EXPORT_AUTH_TIMEOUT", "Usage export authentication timed out; retry later")
			return
		}
		parent := state.parent
		if access := usageExportAccess(ctx); access != nil {
			parent = context.WithValue(parent, usageExportAccessKey{}, access)
		}
		if principal := adminaccess.FromContext(ctx); principal != nil {
			parent = adminaccess.WithPrincipal(parent, principal)
		}
		c.Request = c.Request.WithContext(parent)
		state.finish()
	}
	return before, after
}

func (s *usageExportAuthState) finish() {
	if s.release != nil {
		s.cancel()
		s.release()
		s.release = nil
	}
}

// UsageExport enforces an independent Redis-backed budget shared by replicas,
// plus a per-process concurrency cap on authorized database reads.
func (p *PanelRateLimiter) UsageExport() gin.HandlerFunc {
	slots := make(chan struct{}, usageExportConcurrency)
	return func(c *gin.Context) {
		if p == nil || p.usageExportLimiter == nil {
			abortUsageExportLimiterUnavailable(c)
			return
		}
		subject, ok := GetAuthSubjectFromContext(c)
		if !ok || subject.UserID <= 0 {
			AbortWithError(c, http.StatusUnauthorized, "UNAUTHORIZED", "Authorization required")
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			abortPanelRateLimited(c, time.Second)
			return
		}
		identity := "user:" + strconv.FormatInt(subject.UserID, 10)
		if principal := adminaccess.FromContext(c.Request.Context()); principal != nil {
			identity = "admin-key:" + principal.KeyID
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), usageExportRedisTimeout)
		defer cancel()
		allowed := func(key string, limit int) bool {
			result, err := p.usageExportLimiter.Allow(ctx, key, limit, panelRateLimitWindow)
			if err != nil || ctx.Err() != nil {
				slog.Warn("usage export rate limiter unavailable", "error", err, "context_error", ctx.Err())
				abortUsageExportLimiterUnavailable(c)
				return false
			}
			if !result.Allowed {
				abortPanelRateLimited(c, result.RetryAfter)
				return false
			}
			return true
		}
		if allowed("usage-export:identity:"+identity, usageExportKeyRPM) && allowed("usage-export:global", usageExportGlobalRPM) {
			cancel()
			ctx, cancelRequest := context.WithTimeout(c.Request.Context(), usageExportRequestTimeout)
			defer cancelRequest()
			c.Request = c.Request.WithContext(ctx)
			c.Next()
		}
	}
}

func usageExportRedisDialer(tlsConfig *tls.Config) func(context.Context, string, string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: usageExportRedisTimeout}
	if tlsConfig == nil {
		return dialer.DialContext
	}
	return (&tls.Dialer{NetDialer: dialer, Config: tlsConfig}).DialContext
}

func abortUsageExportLimiterUnavailable(c *gin.Context) {
	c.Header("Retry-After", "5")
	AbortWithError(c, http.StatusServiceUnavailable, "USAGE_EXPORT_LIMITER_UNAVAILABLE", "Usage export rate limiter unavailable; retry later")
}
