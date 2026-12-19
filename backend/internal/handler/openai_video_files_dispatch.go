package handler

import (
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

// IsVideoReadBridgeEnabledForRequest reports whether temporary MP4 staging and
// server-side video_read bridging are enabled for the API key attached to c.
// It mirrors the guard UploadVideoFile applies before accepting a staged upload
// so the shared /v1/files route can decide between DeepSeek file management and
// the upstream video handler.
func (h *OpenAIGatewayHandler) IsVideoReadBridgeEnabledForRequest(c *gin.Context) bool {
	if h == nil || h.gatewayService == nil || c == nil || c.Request == nil {
		return false
	}
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		return false
	}
	return h.gatewayService.IsCodexVideoReadBridgeEnabledForAPIKey(c.Request.Context(), apiKey)
}
