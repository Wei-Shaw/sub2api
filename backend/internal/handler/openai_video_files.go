package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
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
	if h == nil || h.gatewayService == nil {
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
	store := h.gatewayService.VideoStore()
	hasStaged := store != nil && store.HasFile(owner, ok, c.Param("file_id"))
	if !hasStaged && !h.gatewayService.IsCodexVideoReadBridgeEnabledForAPIKey(c.Request.Context(), apiKey) {
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
			"error": gin.H{
				"type":    "not_found_error",
				"message": "Files API is not enabled",
			},
		})
		return
	}
	store.Delete(c, owner, ok)
}

func (h *OpenAIGatewayHandler) prepareResponsesVideoRead(
	c *gin.Context,
	reqLog *zap.Logger,
	apiKey *service.APIKey,
	subject middleware2.AuthSubject,
	body []byte,
	reqModel string,
	legacyCompact bool,
	nativeV2 bool,
	requestPlatform string,
) (videoRead bool, release func(), handled bool) {
	if h == nil || h.gatewayService == nil || !openaivideo.MayContainVideoReference(body) {
		return false, nil, false
	}
	fileID, matched, refErr := openaivideo.Reference(body)
	if !matched {
		return false, nil, false
	}
	if !h.gatewayService.IsCodexVideoReadBridgeEnabledForAPIKey(c.Request.Context(), apiKey) {
		return false, nil, false
	}
	if legacyCompact || nativeV2 {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "video_read is not supported on compaction requests")
		return true, nil, true
	}
	if !isBareOpenAIResponsesPath(c) {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "video_read is only supported on the root /v1/responses endpoint")
		return true, nil, true
	}
	if refErr != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", refErr.Error())
		return true, nil, true
	}
	owner, ownerOK := videoCallerOwner(subject, apiKey)
	store := h.gatewayService.VideoStore()
	videoBytes, releaseFileLease, found := store.Acquire(owner, ownerOK, fileID)
	if !found {
		h.errorResponse(c, http.StatusNotFound, "invalid_request_error", "Video file not found")
		return true, nil, true
	}
	if requestPlatform != service.PlatformOpenAI {
		if releaseFileLease != nil {
			releaseFileLease()
		}
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "video_read requires an OpenAI OAuth model")
		return true, nil, true
	}
	workingLease, leaseErr := store.AcquireWorkingLease()
	if leaseErr != nil {
		if releaseFileLease != nil {
			releaseFileLease()
		}
		h.errorResponse(c, http.StatusServiceUnavailable, "server_error", leaseErr.Error())
		return true, nil, true
	}
	releaseAll := sync.OnceFunc(func() {
		if workingLease != nil {
			workingLease.ReleaseAll()
		}
		if releaseFileLease != nil {
			releaseFileLease()
		}
	})
	ctx := openaivideo.WithFile(c.Request.Context(), fileID, videoBytes)
	ctx = openaivideo.WithWorkingLease(ctx, workingLease)
	ctx = openaivideo.WithClientModel(ctx, clientRequestedModel(c, reqModel))
	if h.securityAuditCoordinator != nil || h.contentModerationService != nil {
		ctx = openaivideo.WithFrameModerator(ctx, h.buildVideoFrameModerator(c, reqLog, apiKey, subject, reqModel))
	}
	c.Request = c.Request.WithContext(ctx)
	return true, releaseAll, false
}

func (h *OpenAIGatewayHandler) buildVideoFrameModerator(
	c *gin.Context,
	reqLog *zap.Logger,
	apiKey *service.APIKey,
	subject middleware2.AuthSubject,
	reqModel string,
) openaivideo.FrameModeratorFunc {
	return func(ctx context.Context, frames []string) error {
		if len(frames) == 0 {
			return nil
		}
		for _, frame := range frames {
			if err := ctx.Err(); err != nil {
				return err
			}
			frame = strings.TrimSpace(frame)
			if frame == "" {
				continue
			}
			frameBody, err := json.Marshal(map[string]any{
				"input": []map[string]any{{
					"role": "user",
					"content": []map[string]string{{
						"type":      "input_image",
						"image_url": frame,
					}},
				}},
			})
			if err != nil {
				return err
			}
			decision := h.checkSecurityAuditStage(
				c,
				reqLog,
				apiKey,
				subject,
				service.ContentModerationProtocolOpenAIResponses,
				reqModel,
				frameBody,
				"subsequent_turn",
			)
			if decision != nil && !decision.AllowNextStage {
				if err := ctx.Err(); err != nil {
					return err
				}
				h.openAISecurityAuditError(c, decision)
				service.MarkResponseCommitted(c)
				return openaivideo.NewModerationError(securityAuditStatus(decision), securityAuditMessage(decision))
			}
		}
		return nil
	}
}
