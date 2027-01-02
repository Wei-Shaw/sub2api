package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestResolveOpsPlatformPrefersResolvedCompositeTarget(t *testing.T) {
	apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformComposite}}
	ctx := service.WithResolvedTargetPlatform(context.Background(), service.PlatformOpenAI)

	require.Equal(t, service.PlatformOpenAI, resolveOpsPlatform(ctx, apiKey, service.PlatformAnthropic))
}

func TestResolveOpsPlatformCompositePoolUsesSelectedAccountPlatform(t *testing.T) {
	apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformComposite}}
	ctx := context.WithValue(context.Background(), ctxkey.Platform, service.PlatformDeepseek)

	require.Equal(t, service.PlatformDeepseek, resolveOpsPlatform(ctx, apiKey, service.PlatformOpenAI))
}

func TestResolveOpsPlatformCompositeFixedRoutePrefersSelectedAccountOverTarget(t *testing.T) {
	apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformComposite}}
	ctx := service.WithResolvedTargetPlatform(context.Background(), service.PlatformAnthropic)
	ctx = context.WithValue(ctx, ctxkey.Platform, service.PlatformAntigravity)

	require.Equal(t, service.PlatformAntigravity, resolveOpsPlatform(ctx, apiKey, service.PlatformOpenAI))
}

func TestResolveOpsPlatformNonCompositeGroupKeepsGroupPlatformOverSelectedAccount(t *testing.T) {
	apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformAnthropic}}
	ctx := context.WithValue(context.Background(), ctxkey.Platform, service.PlatformAntigravity)

	require.Equal(t, service.PlatformAnthropic, resolveOpsPlatform(ctx, apiKey, service.PlatformOpenAI))
}

func TestResolveOpsPlatformNonCompositeGroupKeepsGroupPlatformOverResolvedTarget(t *testing.T) {
	apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformAnthropic}}
	ctx := service.WithResolvedTargetPlatform(context.Background(), service.PlatformOpenAI)

	require.Equal(t, service.PlatformAnthropic, resolveOpsPlatform(ctx, apiKey, service.PlatformOpenAI))
}

func TestResolveOpsPlatformCompositePreRoutingFallsBackToComposite(t *testing.T) {
	apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformComposite}}

	require.Equal(t, service.PlatformComposite, resolveOpsPlatform(context.Background(), apiKey, service.PlatformOpenAI))
}

func TestOpsErrorLoggerMiddlewarePreservesCompositeConcretePlatform(t *testing.T) {
	groupID := int64(7)
	compositeKey := &service.APIKey{
		ID:      11,
		Key:     "sk-composite-test",
		GroupID: &groupID,
		Group:   &service.Group{ID: groupID, Platform: service.PlatformComposite},
	}

	t.Run("request error with resolved target platform", func(t *testing.T) {
		setupOpsErrorLogTestQueue(t, 2)
		gin.SetMode(gin.TestMode)

		ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/chat/completions", func(c *gin.Context) {
			c.Set(string(middleware2.ContextKeyAPIKey), compositeKey)
			c.Request = c.Request.WithContext(service.WithResolvedTargetPlatform(c.Request.Context(), service.PlatformDeepseek))
			c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{
				"type": "upstream_error", "message": "upstream failed",
			}})
		})

		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))

		require.Equal(t, int64(1), OpsErrorLogQueueLength())
		job := <-opsErrorLogQueue
		require.Equal(t, service.PlatformDeepseek, job.entry.Platform)
		require.NotNil(t, job.entry.GroupID)
		require.Equal(t, groupID, *job.entry.GroupID)
	})

	t.Run("request error in composite pool uses selected account platform", func(t *testing.T) {
		setupOpsErrorLogTestQueue(t, 2)
		gin.SetMode(gin.TestMode)

		ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/chat/completions", func(c *gin.Context) {
			c.Set(string(middleware2.ContextKeyAPIKey), compositeKey)
			setOpsSelectedAccount(c, 101, service.PlatformDeepseek)
			c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{
				"type": "upstream_error", "message": "pool attempt failed",
			}})
		})

		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))

		require.Equal(t, int64(1), OpsErrorLogQueueLength())
		job := <-opsErrorLogQueue
		require.Equal(t, service.PlatformDeepseek, job.entry.Platform)
	})

	t.Run("recovered upstream error prefers failed event platform for composite group", func(t *testing.T) {
		setupOpsErrorLogTestQueue(t, 2)
		gin.SetMode(gin.TestMode)

		ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/chat/completions", func(c *gin.Context) {
			c.Set(string(middleware2.ContextKeyAPIKey), compositeKey)
			setOpsSelectedAccount(c, 202, service.PlatformKimi)
			c.Set(service.OpsUpstreamErrorsKey, []*service.OpsUpstreamErrorEvent{{
				AccountID:          101,
				Platform:           service.PlatformDeepseek,
				UpstreamStatusCode: http.StatusTooManyRequests,
				Message:            "rate limited on deepseek",
			}})
			c.JSON(http.StatusOK, gin.H{"status": "ok"})
		})

		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))

		require.Equal(t, int64(1), OpsErrorLogQueueLength())
		job := <-opsErrorLogQueue
		require.Equal(t, service.PlatformDeepseek, job.entry.Platform)
		require.NotNil(t, job.entry.AccountID)
		require.Equal(t, int64(101), *job.entry.AccountID)
	})

	t.Run("stream error preserves composite concrete platform", func(t *testing.T) {
		setupOpsErrorLogTestQueue(t, 2)
		gin.SetMode(gin.TestMode)

		ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/responses", func(c *gin.Context) {
			c.Set(string(middleware2.ContextKeyAPIKey), compositeKey)
			setOpsSelectedAccount(c, 101, service.PlatformDeepseek)
			service.MarkOpsStreamError(c, "upstream_error", "upstream stream failed", http.StatusBadGateway)
			c.Status(http.StatusOK)
		})

		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))

		require.Equal(t, int64(1), OpsErrorLogQueueLength())
		job := <-opsErrorLogQueue
		require.Equal(t, service.PlatformDeepseek, job.entry.Platform)
	})
}
