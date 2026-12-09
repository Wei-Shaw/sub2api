package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 2026-11-16：月卡分组（composite）走**异步**出图接口时，原来直接读 apiKey.Group.Platform
// 拿到 "composite" → 404「平台不支持」，而同步接口却能出图（它用的是中间件解析后的平台）。
// skill 走的正是异步接口，所以月卡用户在 skill 里出不了图。
//
// 这条用例锁住三件事：
//  1. composite + 已解析出真实平台（openai）→ 放行（202）
//  2. composite + 没解析出来 → 照旧拒绝（fail-closed，不猜平台）
//  3. 非 composite 的非图片平台（anthropic）→ 照旧拒绝
func TestAsyncImageHandlerCompositePlatformGate(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newRouter := func(group *service.Group, resolved string) *gin.Engine {
		store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
		tasks := service.NewImageTaskServiceWithUploader(store, nil, time.Hour, time.Minute)
		h := &AsyncImageHandler{tasks: tasks}
		h.execute = func(_ string, c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"created": 1, "data": []gin.H{{"url": "https://example.test/i.png"}}})
		}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			ctx := c.Request.Context()
			if resolved != "" {
				ctx = service.WithResolvedTargetPlatform(ctx, resolved)
				c.Request = c.Request.WithContext(ctx)
			}
			c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
				ID:      9,
				UserID:  7,
				GroupID: &group.ID,
				Group:   group,
			})
			c.Next()
		})
		router.POST("/v1/images/generations/async", h.Submit)
		return router
	}

	post := func(router *gin.Engine) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async",
			strings.NewReader(`{"model":"gpt-image-2","prompt":"a cat"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	monthly := &service.Group{ID: 40, Platform: service.PlatformComposite, AllowImageGeneration: true, SubscriptionType: service.SubscriptionTypeSubscription}

	t.Run("月卡(composite) + 解析出 openai → 放行", func(t *testing.T) {
		w := post(newRouter(monthly, service.PlatformOpenAI))
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	})

	t.Run("composite 但没解析出平台 → 仍然拒绝（fail-closed）", func(t *testing.T) {
		w := post(newRouter(monthly, ""))
		require.Equal(t, http.StatusNotFound, w.Code)
		require.Contains(t, w.Body.String(), "Images API is not supported for this platform")
	})

	t.Run("anthropic 分组 → 仍然拒绝", func(t *testing.T) {
		group := &service.Group{ID: 19, Platform: service.PlatformAnthropic, AllowImageGeneration: true}
		w := post(newRouter(group, ""))
		require.Equal(t, http.StatusNotFound, w.Code)
	})
}
