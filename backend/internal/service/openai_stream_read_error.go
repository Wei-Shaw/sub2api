package service

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	// OpenAIUpstreamHTTP2StreamErrorCode is returned to OpenAI-compatible clients
	// when an upstream HTTP/2 response stream is reset after the request started.
	OpenAIUpstreamHTTP2StreamErrorCode = "upstream_http2_stream_error"
	OpenAIUpstreamStreamReadErrorCode  = "upstream_stream_read_error"
	// OpenAIUpstreamStreamTruncatedCode is returned when an upstream SSE stream
	// closes *cleanly* before delivering any terminal signal. A clean EOF carries
	// no transport error, so without this classification a truncated generation is
	// indistinguishable from a successful one.
	OpenAIUpstreamStreamTruncatedCode = "upstream_stream_truncated"

	// openAIRetryGuidance is OpenAI's own wording for a transient mid-stream
	// failure. Clients that classify errors by message (not code) recognize it
	// and retry, as they do for a direct OpenAI stream drop.
	openAIRetryGuidance = " You can retry your request."
)

// ErrOpenAIUpstreamStreamTruncated marks an upstream SSE stream that ended at
// EOF — without a read error — before any terminal signal arrived.
var ErrOpenAIUpstreamStreamTruncated = errors.New("upstream stream ended before any terminal chunk")

type openAIUpstreamStreamReadError struct {
	cause         error
	clientCode    string
	clientMessage string
}

func (e *openAIUpstreamStreamReadError) Error() string {
	return fmt.Sprintf("stream usage incomplete: %v", e.cause)
}

func (e *openAIUpstreamStreamReadError) Unwrap() error { return e.cause }

func newOpenAIUpstreamStreamReadError(err error) error {
	code, message := classifyOpenAIUpstreamStreamReadError(err)
	return &openAIUpstreamStreamReadError{
		cause:         err,
		clientCode:    code,
		clientMessage: message,
	}
}

// shouldClassifyOpenAIUpstreamStreamReadError excludes cancellation and
// response-size enforcement from upstream retry.
func shouldClassifyOpenAIUpstreamStreamReadError(err error, contexts ...context.Context) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUpstreamResponseBodyTooLarge) {
		return false
	}
	for _, ctx := range contexts {
		if ctx != nil && ctx.Err() != nil {
			return false
		}
	}
	return true
}

// isOpenAIUpstreamStreamReadFailure additionally excludes the local line-size
// limit, which another account cannot fix.
func isOpenAIUpstreamStreamReadFailure(err error, contexts ...context.Context) bool {
	return !errors.Is(err, bufio.ErrTooLong) && shouldClassifyOpenAIUpstreamStreamReadError(err, contexts...)
}

// recordOpenAIStreamReadErrorAfterOutput records an upstream read failure that
// can no longer fail over. It is diagnostics-only and writes nothing downstream.
func (s *OpenAIGatewayService) recordOpenAIStreamReadErrorAfterOutput(
	c *gin.Context,
	account *Account,
	passthrough bool,
	upstreamRequestID string,
	err error,
) {
	var requestContext context.Context
	if c != nil && c.Request != nil {
		requestContext = c.Request.Context()
	}
	if !isOpenAIUpstreamStreamReadFailure(err, requestContext) {
		return
	}
	s.recordOpenAIStreamUpstreamError(
		c, account, passthrough, upstreamRequestID, openAIStreamFailedAfterOutputKind, nil,
		"OpenAI stream disconnected before completion: "+err.Error(),
	)
}

// OpenAIUpstreamStreamReadErrorDetails returns the stable, sanitized client
// classification attached to an upstream stream read failure.
func OpenAIUpstreamStreamReadErrorDetails(err error) (code, message string, ok bool) {
	var streamErr *openAIUpstreamStreamReadError
	if !errors.As(err, &streamErr) || streamErr == nil {
		return "", "", false
	}
	return streamErr.clientCode, streamErr.clientMessage, true
}

func classifyOpenAIUpstreamStreamReadError(err error) (code, message string) {
	if err != nil {
		if errors.Is(err, ErrOpenAIUpstreamStreamTruncated) {
			return OpenAIUpstreamStreamTruncatedCode, "Upstream response stream ended before completion." + openAIRetryGuidance
		}
		lower := strings.ToLower(err.Error())
		// net/http's HTTP/2 stream error is unexported. Its stable text contains
		// "stream error: stream ID ..."; match only the transport signature and
		// never pass the original text to the client.
		if strings.Contains(lower, "stream error: stream id ") ||
			(strings.Contains(lower, "http2:") && strings.Contains(lower, "stream")) {
			return OpenAIUpstreamHTTP2StreamErrorCode, "Upstream HTTP/2 stream failed." + openAIRetryGuidance
		}
	}
	return OpenAIUpstreamStreamReadErrorCode, "Upstream response stream was interrupted." + openAIRetryGuidance
}
