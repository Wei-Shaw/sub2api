package routes

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// deepseekFilesAnthropicBetaHeader is the Anthropic-compatible Files API beta flag.
const deepseekFilesAnthropicBetaHeader = "files-api-2025-04-14"

// gatewayFilesRouteUsesDeepseek reports whether POST /v1/files or
// DELETE /v1/files/:file_id should be handled by DeepSeek file management
// instead of upstream staged-video uploads.
func gatewayFilesRouteUsesDeepseek(platform string, anthropicFilesBeta, videoBridgeEnabled bool) bool {
	switch platform {
	case service.PlatformDeepseek:
		return true
	case service.PlatformComposite:
		if anthropicFilesBeta {
			return true
		}
		return !videoBridgeEnabled
	default:
		return false
	}
}

// hasAnthropicFilesBetaHeader reports whether the request carries the Anthropic
// Files API beta flag in its anthropic-beta header. Header names are matched
// case-insensitively by net/http; the value is compared case-insensitively.
func hasAnthropicFilesBetaHeader(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	return strings.Contains(strings.ToLower(c.GetHeader("anthropic-beta")), deepseekFilesAnthropicBetaHeader)
}
