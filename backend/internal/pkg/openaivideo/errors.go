package openaivideo

import (
	"context"
	"errors"
	"net/http"
)

// UpstreamStatusError reports an upstream HTTP failure without retaining raw
// response bodies or signed upload URLs in its error string.
//
// Only a rejected file creation (before any video bytes are transmitted via PUT)
// may fail over to another credential. Once the blob upload begins, any failure
// is bound to the current request and must never replay onto another account.
type UpstreamStatusError struct {
	code         int
	beforeUpload bool
	headers      http.Header
	rawBody      []byte
}

func NewPreUploadStatusError(code int, headers http.Header, rawBody []byte) UpstreamStatusError {
	var clonedHeaders http.Header
	if headers != nil {
		clonedHeaders = headers.Clone()
	}
	var clonedBody []byte
	if len(rawBody) > 0 {
		clonedBody = append([]byte(nil), rawBody...)
	}
	return UpstreamStatusError{
		code:         code,
		beforeUpload: true,
		headers:      clonedHeaders,
		rawBody:      clonedBody,
	}
}

func NewPostUploadStatusError(code int) UpstreamStatusError {
	return UpstreamStatusError{
		code:         code,
		beforeUpload: false,
	}
}

func (e UpstreamStatusError) StatusCode() int              { return e.code }
func (e UpstreamStatusError) BeforeUpload() bool           { return e.beforeUpload }
func (e UpstreamStatusError) IsRequestScoped() bool        { return !e.beforeUpload }
func (e UpstreamStatusError) IsRequestStop() bool          { return !e.beforeUpload }
func (e UpstreamStatusError) ResponseHeaders() http.Header { return e.headers }
func (e UpstreamStatusError) ResponseBody() []byte         { return e.rawBody }

func (e UpstreamStatusError) Error() string {
	text := http.StatusText(e.code)
	if text == "" {
		text = "upstream failure"
	}
	return "openai video: " + text
}

// TurnError represents a deterministic request-scoped validation or protocol
// error during server-side video inspection. It stops account failover.
type TurnError struct {
	reason string
}

func NewTurnError(reason string) TurnError {
	return TurnError{reason: reason}
}

// ErrUnsupported indicates that the selected account cannot execute server-side
// video inspection because either a direct OpenAI OAuth credential or an
// explicitly enabled OpenAI API key credential is required.
var ErrUnsupported = TurnError{reason: "video_read requires a direct OpenAI OAuth credential or an OpenAI API key with video_read bridge enabled"}

func (e TurnError) Error() string       { return e.reason }
func (TurnError) StatusCode() int       { return http.StatusUnprocessableEntity }
func (TurnError) IsRequestScoped() bool { return true }
func (TurnError) IsRequestStop() bool   { return true }

// ErrIdleTimeout reports that an upstream stream stalled longer than the
// configured idle data interval without delivering bytes or a terminal event.
var ErrIdleTimeout = errors.New("openaivideo: upstream stream idle timeout")

// ErrNoVideoFrames reports that an upstream video_view call completed without
// error (`isError: false`) but returned zero image frames (for example, when a
// follow-up window probes past the end of the clip).
var ErrNoVideoFrames = errors.New("openaivideo: video_view returned no frames")

// ErrVideoToolUnsupported reports that the upstream OAuth account's MCP runtime
// does not expose the hosted video_understanding.video_view tool (for example,
// on plans or workspaces where OpenAI has not enabled video_understanding).
var ErrVideoToolUnsupported = errors.New("openaivideo: video_understanding tool is not available on upstream account")

// NewFrameBudgetExceededError returns the request-scoped TurnError reported
// when sampled video frames exceed the per-request frame memory budget.
func NewFrameBudgetExceededError() TurnError {
	return TurnError{reason: "video frame budget exceeded"}
}

// MemoryLimitError reports that concurrent video frame extraction and replay
// payloads exceeded the shared in-flight working memory budget.
type MemoryLimitError struct {
	reason string
}

func NewMemoryLimitError() MemoryLimitError {
	return MemoryLimitError{reason: "Temporary video processing memory is full; retry later"}
}

func (e MemoryLimitError) Error() string {
	if e.reason == "" {
		return "Temporary video processing memory is full; retry later"
	}
	return e.reason
}
func (MemoryLimitError) StatusCode() int       { return http.StatusServiceUnavailable }
func (MemoryLimitError) IsRequestScoped() bool { return true }
func (MemoryLimitError) IsRequestStop() bool   { return true }

// ModerationError reports that extracted video frames were blocked by content
// moderation before being sent to inference.
type ModerationError struct {
	code   int
	reason string
}

func NewModerationError(code int, reason string) ModerationError {
	if code < http.StatusBadRequest || code > 599 {
		code = http.StatusForbidden
	}
	if reason == "" {
		reason = "Request blocked by content policy"
	}
	return ModerationError{code: code, reason: reason}
}

func (e ModerationError) Error() string       { return e.reason }
func (e ModerationError) StatusCode() int     { return e.code }
func (ModerationError) IsRequestScoped() bool { return true }
func (ModerationError) IsRequestStop() bool   { return true }

// IsAccountNeutralError reports whether err reflects local request validation,
// content moderation, or local working-memory pressure rather than an upstream
// credential/service failure, so account scheduler health scores stay unaffected.
func IsAccountNeutralError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrVideoToolUnsupported) {
		return true
	}
	if _, ok := errors.AsType[ModerationError](err); ok {
		return true
	}
	if _, ok := errors.AsType[MemoryLimitError](err); ok {
		return true
	}
	if _, ok := errors.AsType[TurnError](err); ok {
		return true
	}
	return false
}

// VideoFailure normalizes errors returned from upload, frame inspection, or
// inference turns while preserving context cancellation and typed boundaries.
func VideoFailure(ctx context.Context, err error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, ErrVideoToolUnsupported) {
		return ErrVideoToolUnsupported
	}
	if modErr, ok := errors.AsType[ModerationError](err); ok {
		return modErr
	}
	if memErr, ok := errors.AsType[MemoryLimitError](err); ok {
		return memErr
	}
	if local, ok := errors.AsType[TurnError](err); ok {
		return local
	}
	if status, ok := errors.AsType[UpstreamStatusError](err); ok {
		return status
	}
	if status, ok := errors.AsType[interface {
		error
		StatusCode() int
	}](err); ok {
		if code := status.StatusCode(); code >= http.StatusBadRequest && code <= 599 {
			return NewPostUploadStatusError(code)
		}
	}
	return NewPostUploadStatusError(http.StatusBadGateway)
}
