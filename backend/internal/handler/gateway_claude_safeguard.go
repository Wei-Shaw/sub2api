package handler

import (
	"context"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *GatewayHandler) gatewayOpsService() *service.OpsService {
	if h != nil && h.openAIHandler != nil {
		return h.openAIHandler.opsService
	}
	return nil
}

func (h *GatewayHandler) gatewayContentModerationService() *service.ContentModerationService {
	if h == nil {
		return nil
	}
	if h.contentModerationService != nil {
		return h.contentModerationService
	}
	if h.openAIHandler != nil {
		return h.openAIHandler.contentModerationService
	}
	return nil
}

func (h *GatewayHandler) gatewayCyberPolicyLogOnly(ctx context.Context, c *gin.Context, apiKey *service.APIKey) bool {
	if h == nil || apiKey == nil {
		return false
	}
	if h.gatewayService != nil && h.gatewayService.CyberPolicyLogOnly(ctx, apiKey) {
		return true
	}
	if h.settingService != nil && h.settingService.IsCyberPolicyUserAllowlisted(ctx, apiKey.UserID) {
		return true
	}
	if h.openAIHandler != nil && h.openAIHandler.cyberPolicyLogOnly(c, apiKey) {
		return true
	}
	return false
}

// rejectGatewayCyberSessionBlocked checks the cyber/safeguard session-block
// table before account selection on all GatewayHandler entrypoints (/v1/messages,
// /v1/chat/completions, /v1/responses). Fail-open when disabled or unavailable.
func (h *GatewayHandler) rejectGatewayCyberSessionBlocked(c *gin.Context, apiKey *service.APIKey, body []byte, model string, format cyberSessionBlockFormat) bool {
	if h == nil || apiKey == nil || c == nil {
		return false
	}
	if h.openAIHandler != nil && h.openAIHandler.gatewayService != nil {
		return h.openAIHandler.rejectIfCyberSessionBlocked(c, apiKey, body, model, format)
	}
	if h.gatewayService == nil {
		return false
	}
	requestCtx := context.Background()
	if c.Request != nil {
		requestCtx = c.Request.Context()
	}
	if enabled, _ := h.gatewayService.CyberSessionBlockRuntime(requestCtx); !enabled {
		return false
	}
	if h.gatewayCyberPolicyLogOnly(requestCtx, c, apiKey) {
		return false
	}
	clientIP := strings.TrimSpace(ip.GetClientIP(c))
	userAgent := c.GetHeader("User-Agent")
	key := h.gatewayService.FindCyberSessionBlockedForRequest(requestCtx, apiKey.ID, c, body, clientIP, userAgent)
	if key == "" {
		return false
	}
	writeCyberSessionBlockedResponse(c, format)
	if opsSvc := h.gatewayOpsService(); opsSvc != nil {
		c.Set(opsDedicatedErrorRecordedKey, true)
		meta := cyberPolicyOpsErrorMeta{
			Model:           model,
			InboundEndpoint: GetInboundEndpoint(c),
			CreatedAt:       time.Now(),
			SessionBlockKey: key,
			RequestID:       c.Writer.Header().Get("X-Request-Id"),
			APIKeyID:        apiKey.ID,
			GroupID:         apiKey.GroupID,
			APIKeyPrefix:    keyPrefix(apiKey.Key, 8),
			UserAgent:       userAgent,
			ClientIP:        clientIP,
		}
		if v, ok := c.Get(opsStreamKey); ok {
			if b, ok := v.(bool); ok {
				meta.Stream = b
			}
		}
		if c.Request != nil && c.Request.URL != nil {
			meta.RequestPath = c.Request.URL.Path
		}
		meta.Platform = resolveOpsPlatform(requestCtx, apiKey, guessPlatformFromPath(meta.RequestPath))
		if c.Request != nil {
			meta.ClientRequestID, _ = c.Request.Context().Value(ctxkey.ClientRequestID).(string)
		}
		if apiKey.User != nil {
			meta.UserID = apiKey.User.ID
		}
		enqueueOpsErrorLog(opsSvc, buildCyberSessionBlockedOpsEntry(meta))
	}
	return true
}

func (h *GatewayHandler) markGatewayCyberSessionBlocked(ctx context.Context, block service.CyberSessionBlock) {
	if h == nil || len(block.Keys) == 0 {
		return
	}
	if h.gatewayService != nil {
		h.gatewayService.MarkCyberSessionBlocked(ctx, block)
		return
	}
	if h.openAIHandler != nil && h.openAIHandler.gatewayService != nil {
		h.openAIHandler.gatewayService.MarkCyberSessionBlocked(ctx, block)
	}
}

// recordGatewayCyberPolicyIfMarked records Claude Safeguard / refusal (and any
// non-delegated cyber_policy mark) with full parity to OpenAI recordCyberPolicyIfMarked:
// session blocking, risk-control log + violation counting + notice/ban emails,
// request_type=cyber usage row when Forward returned an error without result,
// and ops_error_logs recording.
func (h *GatewayHandler) recordGatewayCyberPolicyIfMarked(
	c *gin.Context,
	apiKey *service.APIKey,
	account *service.Account,
	subscription *service.UserSubscription,
	model string,
	forwardErrored bool,
	requestBody []byte,
	quotaPlatform string,
	pricingAt time.Time,
	channelFields service.ChannelUsageFields,
) {
	if h == nil || c == nil {
		return
	}
	mark := service.GetOpsCyberPolicy(c)
	if mark == nil {
		return
	}
	if c.GetBool(cyberPolicyRecordedKey) {
		return
	}
	c.Set(cyberPolicyRecordedKey, true)
	model = clientRequestedModel(c, model)

	requestID := ""
	if c.Request != nil {
		requestID = contentModerationRequestID(c.Request.Context())
	}
	if requestID == "" {
		requestID = c.Writer.Header().Get("X-Request-Id")
	}

	var userID, apiKeyID int64
	var userEmail, apiKeyName, groupName, apiKeyPrefix string
	var groupID *int64
	if apiKey != nil {
		apiKeyID = apiKey.ID
		apiKeyName = apiKey.Name
		groupID = apiKey.GroupID
		apiKeyPrefix = keyPrefix(apiKey.Key, 8)
		if apiKey.User != nil {
			userID = apiKey.User.ID
			userEmail = apiKey.User.Email
		}
		if apiKey.Group != nil {
			groupName = apiKey.Group.Name
		}
	}

	inboundEndpoint := GetInboundEndpoint(c)
	upstreamEndpoint := ""
	accountPlatform := ""
	var accountID int64
	if account != nil {
		accountID = account.ID
		accountPlatform = account.Platform
		upstreamEndpoint = GetUpstreamEndpoint(c, account.Platform)
	}
	stream := false
	if v, ok := c.Get(opsStreamKey); ok {
		if b, ok := v.(bool); ok {
			stream = b
		}
	}

	requestPath := ""
	if c.Request != nil && c.Request.URL != nil {
		requestPath = c.Request.URL.Path
	}
	requestCtx := context.Background()
	if c.Request != nil {
		requestCtx = c.Request.Context()
	}
	platform := resolveOpsPlatform(requestCtx, apiKey, guessPlatformFromPath(requestPath))
	if strings.TrimSpace(quotaPlatform) == "" {
		quotaPlatform = service.QuotaPlatform(requestCtx, apiKey)
	}

	var clientRequestID, userAgent, clientIPStr string
	if c.Request != nil {
		clientRequestID, _ = c.Request.Context().Value(ctxkey.ClientRequestID).(string)
		userAgent = c.GetHeader("User-Agent")
		clientIPStr = strings.TrimSpace(ip.GetClientIP(c))
	}
	sessionID := service.ExtractClientSessionID(c)
	upstreamModel := strings.TrimSpace(c.GetString(service.OpsUpstreamModelKey))
	if pricingAt.IsZero() {
		pricingAt = service.RequestPricingAtFromContext(requestCtx)
	}
	requestPayloadHash := service.HashUsageRequestPayload(requestBody)

	opsMeta := cyberPolicyOpsErrorMeta{
		RequestID:       requestID,
		ClientRequestID: clientRequestID,
		Platform:        platform,
		Model:           model,
		RequestPath:     requestPath,
		Stream:          stream,
		InboundEndpoint: inboundEndpoint,
		UserAgent:       userAgent,
		APIKeyPrefix:    apiKeyPrefix,
		UserID:          userID,
		APIKeyID:        apiKeyID,
		AccountID:       accountID,
		GroupID:         groupID,
		ClientIP:        clientIPStr,
		CreatedAt:       time.Now(),
	}

	cyberLogOnly := h.gatewayCyberPolicyLogOnly(requestCtx, c, apiKey)
	if apiKey != nil && !cyberLogOnly {
		block := buildCyberSessionBlock(apiKey.ID, c, requestBody)
		if len(block.Keys) > 0 {
			blockCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			h.markGatewayCyberSessionBlocked(blockCtx, block)
			cancel()
		}
	}

	cmSvc := h.gatewayContentModerationService()
	gwSvc := h.gatewayService
	opsSvc := h.gatewayOpsService()
	apiKeySvc := h.apiKeyService

	promptExcerpt := service.ExtractPostModerationAuditText(
		service.InferContentModerationProtocol(inboundEndpoint, requestBody),
		requestBody,
	)
	recordProvider := mark.EffectiveProvider(accountPlatform)
	recordAction := mark.EffectiveAction()
	recordCategory := mark.EffectiveCategory()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if cmSvc != nil {
			cmSvc.RecordCyberPolicyEvent(ctx, service.CyberPolicyRecordInput{
				LogOnly:         cyberLogOnly,
				RequestID:       requestID,
				UserID:          userID,
				UserEmail:       userEmail,
				APIKeyID:        apiKeyID,
				APIKeyName:      apiKeyName,
				GroupID:         groupID,
				GroupName:       groupName,
				Endpoint:        inboundEndpoint,
				Provider:        recordProvider,
				Action:          recordAction,
				Category:        recordCategory,
				Model:           model,
				Prompt:          promptExcerpt,
				UpstreamMessage: mark.Message,
				UpstreamBody:    mark.Body,
				UpstreamStatus:  mark.UpstreamStatus,
				UpstreamInTok:   mark.UpstreamInTok,
				UpstreamOutTok:  mark.UpstreamOutTok,
			})
		}
		if forwardErrored && gwSvc != nil {
			gwSvc.RecordCyberPolicyUsageLog(ctx, service.GatewayCyberPolicyUsageInput{
				APIKey:             apiKey,
				Account:            account,
				Subscription:       subscription,
				QuotaPlatform:      quotaPlatform,
				RequestID:          requestID,
				Model:              model,
				UpstreamModel:      upstreamModel,
				PricingAt:          pricingAt,
				Stream:             stream,
				InputTokens:        mark.UpstreamInTok,
				OutputTokens:       mark.UpstreamOutTok,
				InboundEndpoint:    inboundEndpoint,
				UpstreamEndpoint:   upstreamEndpoint,
				UserAgent:          userAgent,
				IPAddress:          clientIPStr,
				SessionID:          sessionID,
				RequestPayloadHash: requestPayloadHash,
				APIKeyService:      apiKeySvc,
				ChannelUsageFields: channelFields,
			})
		}
		if opsSvc != nil {
			enqueueOpsErrorLog(opsSvc, buildCyberPolicyOpsErrorEntry(opsMeta, mark))
		}
	}()
}

// recordGatewayOpenAISafetyIfMarked records non-Claude / compatible-provider
// upstream safety rejections or refusals observed on GatewayHandler paths.
func (h *GatewayHandler) recordGatewayOpenAISafetyIfMarked(
	c *gin.Context,
	apiKey *service.APIKey,
	account *service.Account,
	model string,
	requestBody []byte,
) {
	if h == nil || c == nil || service.GetOpsCyberPolicy(c) != nil {
		return
	}
	mark := service.GetOpsOpenAISafety(c)
	if mark == nil {
		return
	}
	if c.GetBool(openAISafetyRecordedKey) {
		return
	}
	c.Set(openAISafetyRecordedKey, true)
	cmSvc := h.gatewayContentModerationService()
	if cmSvc == nil {
		return
	}
	model = clientRequestedModel(c, model)
	requestCtx := context.Background()
	requestID := ""
	if c.Request != nil {
		requestCtx = c.Request.Context()
		requestID = contentModerationRequestID(requestCtx)
	}
	if requestID == "" {
		requestID = c.Writer.Header().Get("X-Request-Id")
	}
	inboundEndpoint := GetInboundEndpoint(c)
	upstreamModel := strings.TrimSpace(c.GetString(service.OpsUpstreamModelKey))
	promptExcerpt := service.ExtractPostModerationAuditText(
		service.InferContentModerationProtocol(inboundEndpoint, requestBody),
		requestBody,
	)
	in := service.OpenAISafetyRecordInput{
		LogOnly:           h.gatewayCyberPolicyLogOnly(requestCtx, c, apiKey),
		IsImageModel:      service.IsImageGenerationSafetyModel(model) || service.IsImageGenerationSafetyModel(upstreamModel),
		IsImageGeneration: service.IsExplicitImageGenerationIntent(inboundEndpoint, model, requestBody),
		RequestID:         requestID,
		Endpoint:          inboundEndpoint,
		Model:             model,
		Prompt:            promptExcerpt,
		Category:          mark.Category,
		UpstreamStatus:    mark.UpstreamStatus,
		UpstreamType:      mark.ErrorType,
		UpstreamCode:      mark.Code,
		UpstreamMessage:   mark.Message,
		UpstreamBody:      mark.Body,
		UpstreamRequestID: mark.UpstreamRequestID,
	}
	if apiKey != nil {
		in.APIKeyID = apiKey.ID
		in.APIKeyName = apiKey.Name
		in.GroupID = apiKey.GroupID
		if apiKey.User != nil {
			in.UserID = apiKey.User.ID
			in.UserEmail = apiKey.User.Email
		}
		if apiKey.Group != nil {
			in.GroupName = apiKey.Group.Name
		}
	}
	if account != nil {
		in.Provider = account.Platform
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), imageSafetyRecordTimeout)
		defer cancel()
		cmSvc.RecordOpenAISafetyEvent(ctx, in)
	}()
}
