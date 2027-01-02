package handler

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// freezeOpenAIStickyBindingAfterUpstreamReject keeps the session's existing
// sticky binding for the rest of the request once an account returned a
// configured request-scoped rejection. The rejecting account remains a valid
// choice for the session's later requests, and the account that serves this
// one request does not take the session over. It returns the selection context
// to use for the next attempt.
func freezeOpenAIStickyBindingAfterUpstreamReject(c *gin.Context, selectionCtx context.Context, failoverErr *service.UpstreamFailoverError) context.Context {
	if !failoverErr.IsOpenAIUpstreamRejectFailover() || c == nil || c.Request == nil {
		return selectionCtx
	}
	// Slot admission binds through the request context; account selection uses
	// its own context, which may also carry per-attempt pool masks.
	c.Request = c.Request.WithContext(service.WithOpenAIStickyBindingFrozen(c.Request.Context()))
	return service.WithOpenAIStickyBindingFrozen(selectionCtx)
}

// writeOpenAIUpstreamRejectExhausted returns the last configured rejection the
// way the non-failover path returns a deterministic upstream 400: operator
// passthrough rules first, then the structured OpenAI error.
func (h *OpenAIGatewayHandler) writeOpenAIUpstreamRejectExhausted(c *gin.Context, failoverErr *service.UpstreamFailoverError, streamStarted bool) {
	if h.applyOpenAIFailoverPassthroughRule(c, failoverErr.StatusCode, failoverErr.ResponseBody, streamStarted) {
		return
	}
	upstreamMsg := service.SanitizeUpstreamErrorMessage(service.ExtractUpstreamErrorMessage(failoverErr.ResponseBody))
	service.SetOpsUpstreamError(c, failoverErr.StatusCode, upstreamMsg, "")
	if !streamStarted {
		service.WriteOpenAIUpstreamClientError(c, failoverErr.StatusCode, failoverErr.ResponseBody, upstreamMsg)
		return
	}
	if upstreamMsg == "" {
		upstreamMsg = "Upstream rejected the request"
	}
	h.handleStreamingAwareError(c, failoverErr.StatusCode, "invalid_request_error", upstreamMsg, true)
}

// writeAnthropicUpstreamRejectExhausted is the Anthropic Messages counterpart.
func (h *OpenAIGatewayHandler) writeAnthropicUpstreamRejectExhausted(c *gin.Context, failoverErr *service.UpstreamFailoverError, streamStarted bool) {
	if status, msg, ok := h.resolveOpenAIFailoverPassthroughRule(c, failoverErr.StatusCode, failoverErr.ResponseBody); ok {
		h.anthropicStreamingAwareError(c, status, "api_error", msg, streamStarted)
		return
	}
	upstreamMsg := service.SanitizeUpstreamErrorMessage(service.ExtractUpstreamErrorMessage(failoverErr.ResponseBody))
	service.SetOpsUpstreamError(c, failoverErr.StatusCode, upstreamMsg, "")
	if upstreamMsg == "" {
		upstreamMsg = "Upstream rejected the request"
	}
	h.anthropicStreamingAwareError(c, failoverErr.StatusCode, "invalid_request_error", upstreamMsg, streamStarted)
}
