package handler

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func videoCallerOwner(subject middleware2.AuthSubject, apiKey *service.APIKey) (openaivideo.OwnerHash, bool) {
	if apiKey == nil || apiKey.ID <= 0 || subject.UserID <= 0 {
		return openaivideo.OwnerHash{}, false
	}
	secret := strings.TrimSpace(apiKey.Key)
	if secret == "" {
		secret = "id:" + strconv.FormatInt(apiKey.ID, 10)
	}
	return openaivideo.DeriveOwnerHash(subject.UserID, apiKey.ID, secret)
}

// IsVideoReadBridgeEnabledForAPIKey reports whether temporary MP4 staging and
// server-side video_read bridging are enabled for apiKey's group.
func (h *OpenAIGatewayHandler) IsVideoReadBridgeEnabledForAPIKey(ctx context.Context, apiKey *service.APIKey) bool {
	return h != nil && h.gatewayService != nil && h.gatewayService.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, apiKey)
}

// UploadVideoFile handles POST /v1/files for temporary in-memory MP4 staging.
func (h *OpenAIGatewayHandler) UploadVideoFile(c *gin.Context) {
	apiKey, hasAPIKey := middleware2.GetAPIKeyFromContext(c)
	subject, hasSubject := middleware2.GetAuthSubjectFromContext(c)
	if !hasAPIKey || !hasSubject {
		openaivideo.RejectUnread(c)
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	if h == nil || h.gatewayService == nil || !h.gatewayService.IsCodexVideoReadBridgeEnabledForAPIKey(c.Request.Context(), apiKey) {
		openaivideo.RejectUnread(c)
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
			"error": gin.H{
				"type":    "not_found_error",
				"message": "Files API is not enabled",
			},
		})
		return
	}
	owner, ok := videoCallerOwner(subject, apiKey)
	h.gatewayService.VideoStore().Upload(c, owner, ok)
}

// DeleteVideoFile handles DELETE /v1/files/:file_id for staged MP4 cleanup.
func (h *OpenAIGatewayHandler) DeleteVideoFile(c *gin.Context) {
	apiKey, hasAPIKey := middleware2.GetAPIKeyFromContext(c)
	subject, hasSubject := middleware2.GetAuthSubjectFromContext(c)
	if !hasAPIKey || !hasSubject {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	if h == nil || h.gatewayService == nil || !h.gatewayService.IsCodexVideoReadBridgeEnabledForAPIKey(c.Request.Context(), apiKey) {
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
			"error": gin.H{
				"type":    "not_found_error",
				"message": "Files API is not enabled",
			},
		})
		return
	}
	owner, ok := videoCallerOwner(subject, apiKey)
	h.gatewayService.VideoStore().Delete(c, owner, ok)
}

func (h *OpenAIGatewayHandler) prepareResponsesVideoRead(
	c *gin.Context,
	apiKey *service.APIKey,
	subject middleware2.AuthSubject,
	body []byte,
	legacyCompact bool,
	nativeV2 bool,
	requestPlatform string,
) (videoRead bool, handled bool) {
	if h == nil || h.gatewayService == nil || !openaivideo.MayContainVideoReference(body) {
		return false, false
	}
	fileID, matched, refErr := openaivideo.Reference(body)
	if !matched {
		return false, false
	}
	if !h.gatewayService.IsCodexVideoReadBridgeEnabledForAPIKey(c.Request.Context(), apiKey) {
		return false, false
	}
	if legacyCompact || nativeV2 {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "video_read is not supported on compaction requests")
		return true, true
	}
	if !isBareOpenAIResponsesPath(c) {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "video_read is only supported on the root /v1/responses endpoint")
		return true, true
	}
	if refErr != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", refErr.Error())
		return true, true
	}
	owner, ownerOK := videoCallerOwner(subject, apiKey)
	videoBytes, found := h.gatewayService.VideoStore().Lookup(owner, ownerOK, fileID)
	if !found {
		h.errorResponse(c, http.StatusNotFound, "invalid_request_error", "Video file not found")
		return true, true
	}
	if requestPlatform != service.PlatformOpenAI {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "video_read requires an OpenAI OAuth model")
		return true, true
	}
	c.Request = c.Request.WithContext(openaivideo.WithFile(c.Request.Context(), fileID, videoBytes))
	return true, false
}
