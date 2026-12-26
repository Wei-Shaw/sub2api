package middleware

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// ClaudeCodeVersionCheck checks the inbound version without granting Claude Code
// identity to OpenAI requests. That identity also controls group fallback.
func ClaudeCodeVersionCheck(settings *service.SettingService, maxBodySize int64) func(gin.HandlerFunc) gin.HandlerFunc {
	validator := service.NewClaudeCodeValidator()
	return func(next gin.HandlerFunc) gin.HandlerFunc {
		return func(c *gin.Context) {
			version := validator.ExtractVersion(c.GetHeader("User-Agent"))
			if version == "" || settings == nil {
				next(c)
				return
			}
			minVersion, maxVersion := settings.GetClaudeCodeVersionBounds(c.Request.Context())
			message := claudeCodeVersionError(version, minVersion, maxVersion)
			if message == "" {
				next(c)
				return
			}

			// Messages requires the existing strict client check. Only inspect the
			// preread body when the version would otherwise be rejected.
			if strings.HasSuffix(c.Request.URL.Path, "/messages") {
				body, err := httputil.ReadLenientJSONRequestBodyWithPrealloc(c.Request, maxBodySize)
				if err != nil {
					const component = "middleware.claude_code_version"
					if !RejectRequestBodyReadError(c, component, err) {
						AbortWithRequestBodyReadFailure(c, component, err)
					}
					return
				}
				requestmodel.ResetRequestBody(c.Request, body)
				parsed, err := service.ParseGatewayRequest(service.NewRequestBodyRef(body), service.PlatformAnthropic)
				if err != nil || !validator.ValidateParsedRequest(c.Request, parsed) {
					next(c)
					return
				}
			}
			writeGatewayInvalidRequest(c, http.StatusBadRequest, message)
			c.Abort()
		}
	}
}

func claudeCodeVersionError(version, minVersion, maxVersion string) string {
	if minVersion != "" && service.CompareVersions(version, minVersion) < 0 {
		return fmt.Sprintf("Your Claude Code version (%s) is below the minimum required version (%s). Please update: npm update -g @anthropic-ai/claude-code", version, minVersion)
	}
	if maxVersion != "" && service.CompareVersions(version, maxVersion) > 0 {
		return fmt.Sprintf("Your Claude Code version (%s) exceeds the maximum allowed version (%s). "+
			"Please downgrade: npm install -g @anthropic-ai/claude-code@%s && "+
			"set CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 to prevent auto-upgrade", version, maxVersion, maxVersion)
	}
	return ""
}
