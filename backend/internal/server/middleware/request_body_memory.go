package middleware

import (
	"errors"
	"net/http"
	"strings"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
)

// RejectRequestBodyReadError handles early ingress termination before the route
// handler runs. Cancelled clients have no response body and an uncommitted
// response is marked 499, matching the gateway handler's cancellation path.
// A read deadline on HTTP/1 also cancels the request context; timeouts are left
// to AbortWithRequestBodyReadFailure (408).
func RejectRequestBodyReadError(c *gin.Context, component string, err error) bool {
	if err != nil && c != nil && c.Request != nil && c.Request.Context().Err() != nil && !pkghttputil.IsRequestBodyReadTimeout(err) {
		logRequestBodyReadFailure(c, component, pkghttputil.DescribeRequestBodyReadFailure(c.Request, err))
		if !c.Writer.Written() {
			c.Status(499)
		}
		c.Abort()
		return true
	}
	return RejectRequestBodyMemoryOverload(c, err)
}

// RejectRequestBodyMemoryOverload keeps temporary capacity errors distinct
// from invalid JSON and the per-request 413 size limit. Exhaustion is answered
// as a retryable overload; a request that alone exceeds the budget gets 413,
// because retrying it can never succeed.
func RejectRequestBodyMemoryOverload(c *gin.Context, err error) bool {
	if !errors.Is(err, pkghttputil.ErrRequestBodyMemoryBudget) {
		return false
	}
	if errors.Is(err, pkghttputil.ErrRequestBodyExceedsMemoryBudget) {
		writeRequestBodyBufferError(c, http.StatusRequestEntityTooLarge, "Request body is too large for this server to buffer")
	} else {
		c.Header("Retry-After", "1")
		writeRequestBodyBufferError(c, http.StatusServiceUnavailable, "Request body buffering capacity is exhausted; retry later")
	}
	c.Abort()
	return true
}

// writeRequestBodyBufferError writes 503 (overloaded, retryable) or 413 (too
// large) in the error shape of the protocol the client speaks, so SDK retry
// logic classifies it correctly instead of reading it as a model error.
func writeRequestBodyBufferError(c *gin.Context, status int, message string) {
	path := ""
	if c.Request != nil && c.Request.URL != nil {
		path = c.Request.URL.Path
	}
	tooLarge := status == http.StatusRequestEntityTooLarge
	switch {
	case strings.HasPrefix(path, "/v1beta") || strings.HasPrefix(path, "/antigravity/v1beta"):
		GoogleErrorWriter(c, status, message)
	case strings.Contains(path, "/messages"):
		errorType := "overloaded_error"
		if tooLarge {
			errorType = "request_too_large"
		}
		c.JSON(status, gin.H{"type": "error", "error": gin.H{"type": errorType, "message": message}})
	default:
		errorType, code := "service_unavailable_error", "server_is_overloaded"
		if tooLarge {
			errorType, code = "invalid_request_error", "request_too_large"
		}
		c.JSON(status, gin.H{"error": gin.H{"message": message, "type": errorType, "code": code}})
	}
}
