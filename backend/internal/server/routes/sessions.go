package routes

import (
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/sessiontrace"
	"github.com/gin-gonic/gin"
)

func registerSessionRoutes(admin *gin.RouterGroup, h *handler.Handlers) {
	s := h.Admin.Sessions
	g := admin.Group("/sessions")
	g.Use(requireSessionAdmin)
	g.GET("", s.List)
	g.GET("/users", s.Users)
	g.GET("/history/:session", s.History)
	g.GET("/requests/:id", s.Detail)
	g.GET("/usage", s.Usage)
	g.GET("/prices", s.Prices)
	g.PUT("/prices", s.UpdatePrices)
}

func requireSessionAdmin(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("Pragma", "no-cache")
	// Never grant access through machine credentials, including admin API keys.
	if c.GetString("auth_method") != "jwt" {
		response.Forbidden(c, "Session inspection requires an administrator login")
		c.Abort()
		return
	}
	c.Next()
}

func captureGatewaySession(h *handler.Handlers) gin.HandlerFunc {
	if h == nil || h.Admin == nil || h.Admin.Sessions == nil || !h.Admin.Sessions.Recorder.Enabled() {
		return func(c *gin.Context) { c.Next() }
	}
	recorder := h.Admin.Sessions.Recorder
	return func(c *gin.Context) {
		key, ok := middleware.GetAPIKeyFromContext(c)
		if !ok || key == nil || key.User == nil {
			c.Next()
			return
		}
		var groupID int64
		if key.GroupID != nil {
			groupID = *key.GroupID
		}
		if !recorder.EnabledFor(groupID) {
			c.Next()
			return
		}
		// Only model-bearing requests survive the parser. Do not observe
		// uploads, binary media, control-plane GETs or audio sidebands.
		path := c.FullPath()
		if (c.Request.Method != http.MethodPost && !strings.HasSuffix(path, "/responses")) ||
			strings.HasSuffix(path, "/files") || strings.HasSuffix(path, "/custom-voices") ||
			strings.HasSuffix(path, "/live") || strings.HasSuffix(path, "/realtime/calls") {
			c.Next()
			return
		}
		name := key.User.Username
		if name == "" {
			name = key.User.Email
		}
		id, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string)
		req, end := recorder.Track(c.Request, sessiontrace.Identity{UserID: key.UserID, KeyID: key.ID, GroupID: groupID, KeyName: key.Name, User: name, RequestID: id, Session: service.ExtractClientSessionID(c)})
		if end != nil {
			c.Request = req
			defer func() { end(c.Writer.Status()) }()
		}
		c.Next()
	}
}
