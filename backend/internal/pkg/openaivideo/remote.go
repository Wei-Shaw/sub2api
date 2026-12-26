package openaivideo

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"encoding/base64"
	"encoding/json"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
)

const (
	backendBaseURL = "https://chatgpt.com/backend-api"
	filesURL       = backendBaseURL + "/files"
	mcpURL         = backendBaseURL + "/ps/mcp"

	fileURIPrefix   = "sediment://"
	fileUseCase     = "codex"
	uploadLimit     = 512 * 1024 * 1024
	maxBlobAttempts = 5

	videoConnectorID     = "connector_openai_video_tool"
	videoViewTool        = "video_understanding.video_view"
	videoViewAction      = "video_view"
	videoViewResourceURI = "/connector_openai_video_tool/implicit_link::connector_openai_video_tool/video_view"

	mcpProtocolVersion = "2025-06-18"
	mcpClientName      = "codex-mcp-client"
	mcpClientVersion   = "0.177.4"
	productSKU         = "codex"
	originator         = "codex_cli_rs"

	viewResolution = 360
	maxFrames      = 12
	maxSourceRef   = 1024

	maxJSONResponseBytes     = 1 << 20
	maxMCPResponseBytes      = 64 << 20
	mcpEnvelopeOverheadBytes = 512 << 10
	workingReadChunkBytes    = 64 << 10
	maxErrorBodyBytes        = 512

	// DefaultMaxTurnFrameBytes is the total data-URL byte budget allowed for
	// extracted video frames across all rounds of one video_read request.
	DefaultMaxTurnFrameBytes = 16 << 20
	// DefaultIdleReadTimeout bounds stalls between upstream stream chunks when
	// no explicit timeout is configured by the caller.
	DefaultIdleReadTimeout = 180 * time.Second
)

var (
	createTimeout      = 30 * time.Second
	blobAttemptTimeout = 60 * time.Second
	blobUploadTimeout  = 2 * time.Minute
	finalizeRetryDelay = 250 * time.Millisecond
	finalizeTimeout    = 60 * time.Second
	blobBackoffBase    = 125 * time.Millisecond
	maxBlobRetryDelay  = 10 * time.Second
	mcpHeaderTimeout   = 30 * time.Second
	mcpCloseTimeout    = 5 * time.Second
	nowFunc            = time.Now
	sleepContext       = defaultSleep
	uploadHostSuffixes = []string{".blob.core.windows.net", ".oaiusercontent.com"}

	blockedUploadHeader = map[string]bool{
		"authorization":       true,
		"proxy-authorization": true,
		"cookie":              true,
		"chatgpt-account-id":  true,
		"x-openai-fedramp":    true,
		"host":                true,
		"content-length":      true,
		"transfer-encoding":   true,
		"connection":          true,
	}
)

// HTTPDoFunc executes a single outbound HTTP request without following redirects.
type HTTPDoFunc func(req *http.Request) (*http.Response, error)

// Remote uploads video files and inspects sampled frames via the hosted video
// understanding service associated with an OpenAI OAuth account.
type Remote struct {
	Do                     HTTPDoFunc
	Token                  string
	AccountID              string
	UserAgent              string
	FedRAMP                bool
	HeaderTimeout          time.Duration
	IdleReadTimeout        time.Duration
	DisableIdleReadTimeout bool
}

func (r Remote) effectiveHeaderTimeout() time.Duration {
	if r.HeaderTimeout > 0 {
		return r.HeaderTimeout
	}
	if r.DisableIdleReadTimeout {
		return 0
	}
	return mcpHeaderTimeout
}

func (r Remote) effectiveIdleReadTimeout() time.Duration {
	if r.DisableIdleReadTimeout {
		return 0
	}
	if r.IdleReadTimeout > 0 {
		return r.IdleReadTimeout
	}
	return DefaultIdleReadTimeout
}

func withStageTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

type frameByteBudgetKey struct{}

// WithFrameByteBudget attaches the remaining per-request frame byte budget to
// ctx so Remote.View enforces it while reading and decoding MCP payloads.
func WithFrameByteBudget(ctx context.Context, remainingBytes int) context.Context {
	return context.WithValue(ctx, frameByteBudgetKey{}, remainingBytes)
}

func frameByteBudgetFromContext(ctx context.Context) int {
	if ctx != nil {
		if v, ok := ctx.Value(frameByteBudgetKey{}).(int); ok {
			if v <= 0 {
				return 0
			}
			if v < DefaultMaxTurnFrameBytes {
				return v
			}
		}
	}
	return DefaultMaxTurnFrameBytes
}

// Upload stores data as an upstream file and returns its sediment:// reference.
// A non-empty model attributes the upload to the video_view action.
func (r Remote) Upload(ctx context.Context, data []byte, model string) (string, error) {
	if err := r.checkReady(); err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", errors.New("openaivideo: empty upload")
	}
	if len(data) > uploadLimit {
		return "", fmt.Errorf("openaivideo: video is too large: %d bytes exceeds the limit of %d bytes", len(data), uploadLimit)
	}

	createDoc := ojson.NewDocString(`{}`)
	if err := setAll(createDoc,
		"file_name", videoFileName(data),
		"file_size", len(data),
		"use_case", fileUseCase,
	); err != nil {
		return "", err
	}
	if model = strings.TrimSpace(model); model != "" {
		if err := setAll(createDoc,
			"codex_connector_id", videoConnectorID,
			"codex_action_name", videoViewAction,
			"codex_model", model,
		); err != nil {
			return "", err
		}
	}
	createBody := createDoc.Bytes()
	createCtx, cancelCreate := withStageTimeout(ctx, createTimeout)
	created, err := r.postBackendJSON(createCtx, ctx, filesURL, createBody)
	cancelCreate()
	if err != nil {
		return "", err
	}
	var createResp struct {
		FileID             string            `json:"file_id"`
		UploadURL          string            `json:"upload_url"`
		UploadHeaders      map[string]string `json:"upload_headers"`
		PDFC2PAReservation bool              `json:"pdf_c2pa_reservation"`
	}
	if err = json.Unmarshal(created, &createResp); err != nil {
		return "", fmt.Errorf("openaivideo: decode file create response: %w", err)
	}
	if !validFileID(createResp.FileID) {
		return "", errors.New("openaivideo: file create response has an invalid file_id")
	}
	uploadURL, err := validateUploadURL(createResp.UploadURL)
	if err != nil {
		return "", err
	}
	if err = putBlob(ctx, r.Do, uploadURL, createResp.UploadHeaders, data); err != nil {
		return "", err
	}

	finalizeDoc := ojson.NewDocString(`{}`)
	if createResp.PDFC2PAReservation {
		if err = finalizeDoc.SetRawBytes("pdf_c2pa_create_request", createBody); err != nil {
			return "", fmt.Errorf("openaivideo: build finalize request: %w", err)
		}
	}
	if err = r.finalize(ctx, createResp.FileID, finalizeDoc.Bytes()); err != nil {
		return "", err
	}
	return fileURIPrefix + createResp.FileID, nil
}

// View returns up to 12 frames of ref between start and end as image data URLs, in order.
// end <= 0 lets the server choose the window end; fps <= 0 uses the server default.
func (r Remote) View(ctx context.Context, ref string, start, end, fps float64) ([]string, error) {
	return r.view(ctx, ref, start, end, fps, nil)
}

func (r Remote) view(ctx context.Context, ref string, start, end, fps float64, audio *soundtrack) ([]string, error) {
	if err := r.checkReady(); err != nil {
		return nil, err
	}
	if len(ref) > maxSourceRef || !strings.HasPrefix(ref, fileURIPrefix) || !validFileID(strings.TrimPrefix(ref, fileURIPrefix)) {
		return nil, errors.New("openaivideo: source ref must be sediment://file_<id>")
	}
	if start < 0 || math.IsNaN(start) || math.IsInf(start, 0) || math.IsNaN(end) || math.IsInf(end, 0) {
		return nil, errors.New("openaivideo: start and end must be finite and start must be >= 0")
	}
	if end > 0 && end <= start {
		return nil, errors.New("openaivideo: end must be greater than start")
	}
	if fps > 60 || math.IsNaN(fps) {
		return nil, errors.New("openaivideo: fps must be in (0, 60]")
	}

	args := ojson.NewDocString(`{}`)
	if err := setAll(args, "source_ref", ref, "start", start); err != nil {
		return nil, err
	}
	if end > 0 {
		if err := args.Set("end", end); err != nil {
			return nil, err
		}
	}
	if fps > 0 {
		if err := args.Set("fps", fps); err != nil {
			return nil, err
		}
	}
	if err := setAll(args, "resolution", viewResolution); err != nil {
		return nil, err
	}
	modalities := []string{"frames"}
	if audio != nil {
		if end <= start || end-start > 30 {
			return nil, NewTurnError("video_read audio requires a positive window of at most 30 seconds")
		}
		modalities = append(modalities, "audio")
	}
	if err := args.Set("modalities", modalities); err != nil {
		return nil, err
	}

	call := ojson.NewDocString(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`)
	if err := setAll(call,
		"params.name", videoViewTool,
		"params._meta._codex_apps.resource_uri", videoViewResourceURI,
		"params._meta._codex_apps.contains_mcp_source", true,
		"params._meta._codex_apps.call_id", "call_"+uuid.NewString(),
	); err != nil {
		return nil, err
	}
	if err := call.SetRawBytes("params.arguments", args.Bytes()); err != nil {
		return nil, err
	}

	frameBudget := frameByteBudgetFromContext(ctx)
	if frameBudget <= 0 {
		return nil, NewFrameBudgetExceededError()
	}

	session := &mcpSession{
		remote:         r,
		toolReadLimit:  int64(frameBudget) + mcpEnvelopeOverheadBytes,
		workingLease:   WorkingLeaseFromContext(ctx),
		headerTimeout:  r.effectiveHeaderTimeout(),
		idleReadTimout: r.effectiveIdleReadTimeout(),
	}
	if session.workingLease != nil {
		defer session.workingLease.ClearReadBytes()
	}
	defer session.close(ctx)
	if err := session.initialize(ctx); err != nil {
		return nil, err
	}
	result, err := session.request(ctx, call.Bytes(), "1")
	if err != nil {
		return nil, err
	}
	frames, retained, err := framesFromResult(result, frameBudget, session.workingLease)
	if err != nil {
		return nil, err
	}
	if audio != nil {
		if err := audio.load(result, end-start, frameBudget-retained, session.workingLease); err != nil {
			session.workingLease.ReleaseFrameBytes(int64(retained))
			return nil, err
		}
	}
	return frames, nil
}

const (
	maxToolsListPages         = 8
	maxToolsListResponseBytes = 8 << 20
)

// ProbeVideoTool checks whether the upstream OAuth account's MCP runtime
// currently exposes video_understanding.video_view before uploading any media
// bytes. It tries a single-RTT stateless tools/list call first and falls back
// to an explicit initialize handshake only when the server rejects uninitialized
// stateless tool listing.
func (r Remote) ProbeVideoTool(ctx context.Context) (bool, error) {
	if err := r.checkReady(); err != nil {
		return false, err
	}
	probeCtx, cancel := withStageTimeout(ctx, createTimeout)
	defer cancel()

	normalizeProbeErr := func(err error) error {
		if err == nil {
			return nil
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if statusErr, ok := errors.AsType[UpstreamStatusError](err); ok && !statusErr.BeforeUpload() {
			return NewPreUploadStatusError(statusErr.StatusCode(), statusErr.ResponseHeaders(), statusErr.ResponseBody())
		}
		return err
	}

	lease := WorkingLeaseFromContext(ctx)
	if lease != nil {
		defer lease.ClearReadBytes()
	}

	fastSession := &mcpSession{
		remote:         r,
		protocol:       mcpProtocolVersion,
		isToolsList:    true,
		workingLease:   lease,
		headerTimeout:  r.effectiveHeaderTimeout(),
		idleReadTimout: r.effectiveIdleReadTimeout(),
	}
	supported, fastErr := fastSession.listHasVideoViewTool(probeCtx)
	fastSession.close(ctx)
	if lease != nil {
		lease.ClearReadBytes()
	}
	if fastErr == nil {
		return supported, nil
	}
	if !shouldRetryToolsListWithInitialize(fastErr) {
		return false, normalizeProbeErr(fastErr)
	}

	fullSession := &mcpSession{
		remote:         r,
		isToolsList:    true,
		workingLease:   lease,
		headerTimeout:  r.effectiveHeaderTimeout(),
		idleReadTimout: r.effectiveIdleReadTimeout(),
	}
	defer fullSession.close(ctx)
	if initErr := fullSession.initialize(probeCtx); initErr != nil {
		return false, normalizeProbeErr(initErr)
	}
	supported, listErr := fullSession.listHasVideoViewTool(probeCtx)
	if listErr != nil {
		return false, normalizeProbeErr(listErr)
	}
	return supported, nil
}

func (r Remote) checkReady() error {
	if strings.TrimSpace(r.Token) == "" {
		return errors.New("openaivideo: missing access token")
	}
	if r.Do == nil {
		return errors.New("openaivideo: missing HTTP transport")
	}
	return nil
}

func (r Remote) setAuthHeaders(req *http.Request) {
	req.Host = "chatgpt.com"
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(r.Token))
	if accountID := strings.TrimSpace(r.AccountID); accountID != "" {
		req.Header.Set("ChatGPT-Account-ID", accountID)
	}
	if ua := strings.TrimSpace(r.UserAgent); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	if r.FedRAMP {
		req.Header.Set("X-OpenAI-FedRAMP", "true")
	}
}

func (r Remote) postBackendJSON(opCtx, parentCtx context.Context, target string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(opCtx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("openaivideo: build request: %w", err)
	}
	r.setAuthHeaders(req)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.Do(req)
	if err != nil {
		if parentCtx != nil && parentCtx.Err() != nil {
			return nil, parentCtx.Err()
		}
		if opCtx.Err() != nil {
			return nil, fmt.Errorf("openaivideo: request %s timed out", target)
		}
		return nil, fmt.Errorf("openaivideo: request %s: %w", target, err)
	}
	stopCloseOnDeadline := context.AfterFunc(opCtx, func() {
		_ = resp.Body.Close()
	})
	defer stopCloseOnDeadline()
	defer closeBody(resp)
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusTooManyRequests {
		rawBody, _ := readLimited(resp.Body, maxErrorBodyBytes)
		if target == filesURL {
			return nil, NewPreUploadStatusError(resp.StatusCode, resp.Header, rawBody)
		}
		return nil, NewPostUploadStatusError(resp.StatusCode)
	}
	payload, err := readLimited(resp.Body, maxJSONResponseBytes)
	if err != nil {
		if parentCtx != nil && parentCtx.Err() != nil {
			return nil, parentCtx.Err()
		}
		if opCtx.Err() != nil {
			return nil, fmt.Errorf("openaivideo: read %s response timed out", target)
		}
		return nil, fmt.Errorf("openaivideo: read %s response: %w", target, err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode > 299 {
		return nil, fmt.Errorf("openaivideo: request %s failed with status %d: %s", target, resp.StatusCode, errorBody(payload))
	}
	return payload, nil
}

func (r Remote) finalize(ctx context.Context, fileID string, body []byte) error {
	target := filesURL + "/" + fileID + "/uploaded"
	finalizeCtx, cancel := withStageTimeout(ctx, finalizeTimeout)
	defer cancel()
	for {
		payload, err := r.postBackendJSON(finalizeCtx, ctx, target, body)
		if err != nil {
			if ctx.Err() == nil && (finalizeCtx.Err() != nil || errors.Is(err, context.DeadlineExceeded)) {
				return fmt.Errorf("openaivideo: upload finalization timed out for %s", fileID)
			}
			return err
		}
		var status struct {
			Status       string `json:"status"`
			DownloadURL  string `json:"download_url"`
			ErrorMessage string `json:"error_message"`
		}
		if err = json.Unmarshal(payload, &status); err != nil {
			return fmt.Errorf("openaivideo: decode finalize response: %w", err)
		}
		switch status.Status {
		case "success":
			if status.DownloadURL == "" {
				return fmt.Errorf("openaivideo: upload for %s failed: missing download_url", fileID)
			}
			return nil
		case "retry":
			if err = sleepContext(finalizeCtx, finalizeRetryDelay); err != nil {
				if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
					return fmt.Errorf("openaivideo: upload finalization timed out for %s", fileID)
				}
				return err
			}
		default:
			message := status.ErrorMessage
			if message == "" {
				message = "upload finalization returned an error"
			}
			return fmt.Errorf("openaivideo: upload for %s failed: %s", fileID, message)
		}
	}
}

// putBlob sends the video bytes to the signed upload URL without credentials.
// Errors report only the hostname because the query string holds the signature.
func putBlob(ctx context.Context, do HTTPDoFunc, target *url.URL, uploadHeaders map[string]string, data []byte) error {
	host := target.Hostname()
	started := nowFunc()
	uploadCtx, cancelUpload := withStageTimeout(ctx, blobUploadTimeout)
	defer cancelUpload()
	for attempt := 1; ; attempt++ {
		requestID := uuid.NewString()
		attemptCtx, cancelAttempt := withStageTimeout(uploadCtx, blobAttemptTimeout)
		req, err := http.NewRequestWithContext(attemptCtx, http.MethodPut, target.String(), bytes.NewReader(data))
		if err != nil {
			cancelAttempt()
			return fmt.Errorf("openaivideo: build blob upload request for %s", host)
		}
		req.ContentLength = int64(len(data))
		req.Header.Set("x-ms-blob-type", "BlockBlob")
		req.Header.Set("x-ms-client-request-id", requestID)
		for name, value := range uploadHeaders {
			if blockedUploadHeader[strings.ToLower(strings.TrimSpace(name))] {
				continue
			}
			req.Header.Set(name, value)
		}

		var (
			failure     error
			retryable   bool
			serverDelay time.Duration
			hasDelay    bool
		)
		resp, errDo := do(req)
		if errDo != nil {
			attemptTimedOut := attemptCtx.Err() != nil && ctx.Err() == nil
			cancelAttempt()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if uploadCtx.Err() != nil {
				return fmt.Errorf("openaivideo: blob upload to %s timed out after %d ms (azure_client_request_id=%s)",
					host, nowFunc().Sub(started).Milliseconds(), requestID)
			}
			var urlErr *url.Error
			if errors.As(errDo, &urlErr) {
				errDo = urlErr.Err
			}
			if attemptTimedOut {
				failure = fmt.Errorf("openaivideo: blob upload attempt to %s timed out after %d ms (azure_client_request_id=%s)",
					host, nowFunc().Sub(started).Milliseconds(), requestID)
			} else {
				failure = fmt.Errorf("openaivideo: blob upload to %s failed after %d ms (azure_client_request_id=%s): %v",
					host, nowFunc().Sub(started).Milliseconds(), requestID, errDo)
			}
			retryable = true
		} else {
			stopCloseOnDeadline := context.AfterFunc(attemptCtx, func() {
				_ = resp.Body.Close()
			})
			_, errDrain := io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes))
			stopCloseOnDeadline()
			closeBody(resp)
			attemptTimedOut := errDrain != nil && attemptCtx.Err() != nil && ctx.Err() == nil
			cancelAttempt()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if attemptTimedOut {
				if uploadCtx.Err() != nil {
					return fmt.Errorf("openaivideo: blob upload to %s timed out after %d ms (azure_client_request_id=%s)",
						host, nowFunc().Sub(started).Milliseconds(), requestID)
				}
				failure = fmt.Errorf("openaivideo: blob upload response read from %s timed out after %d ms (azure_client_request_id=%s)",
					host, nowFunc().Sub(started).Milliseconds(), requestID)
				retryable = true
			} else if resp.StatusCode >= http.StatusOK && resp.StatusCode <= 299 {
				return nil
			} else {
				failure = fmt.Errorf("openaivideo: blob upload to %s failed with status %d (azure_client_request_id=%s, azure_request_id=%s, azure_error_code=%s)",
					host, resp.StatusCode, requestID, headerOr(resp.Header, "x-ms-request-id"), headerOr(resp.Header, "x-ms-error-code"))
				retryable = isRetryableBlobStatus(resp.StatusCode)
				serverDelay, hasDelay = blobRetryAfter(resp.Header)
			}
		}
		if !retryable || attempt >= maxBlobAttempts || uploadCtx.Err() != nil {
			return failure
		}
		delay := serverDelay
		if !hasDelay {
			delay = backoff(blobBackoffBase, attempt)
		}
		if err = sleepContext(uploadCtx, delay); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return fmt.Errorf("openaivideo: blob upload to %s timed out after %d ms (azure_client_request_id=%s)",
				host, nowFunc().Sub(started).Milliseconds(), requestID)
		}
	}
}

func validateUploadURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Opaque != "" {
		return nil, errors.New("openaivideo: upload_url is not an allowed HTTPS upload URL")
	}
	if port := parsed.Port(); port != "" && port != "443" {
		return nil, errors.New("openaivideo: upload_url is not an allowed HTTPS upload URL")
	}
	host := strings.ToLower(parsed.Hostname())
	for _, suffix := range uploadHostSuffixes {
		if len(host) > len(suffix) && strings.HasSuffix(host, suffix) && validHostLabels(strings.TrimSuffix(host, suffix)) {
			return parsed, nil
		}
	}
	return nil, errors.New("openaivideo: upload_url host is not a known upload host")
}

func validHostLabels(prefix string) bool {
	for _, label := range strings.Split(prefix, ".") {
		if label == "" {
			return false
		}
		for i := 0; i < len(label); i++ {
			if !isDNSLabelChar(label[i]) {
				return false
			}
		}
	}
	return true
}

func isDNSLabelChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-'
}

type mcpSession struct {
	remote         Remote
	sessionID      string
	protocol       string
	isToolsList    bool
	toolReadLimit  int64
	workingLease   *WorkingLease
	headerTimeout  time.Duration
	idleReadTimout time.Duration
}

type mcpHTTPStatusError struct {
	code int
	body string
}

func (e mcpHTTPStatusError) Error() string {
	return fmt.Sprintf("openaivideo: MCP request failed with status %d: %s", e.code, e.body)
}

type mcpRPCError struct {
	code int64
	msg  string
}

func (e mcpRPCError) Error() string {
	return fmt.Sprintf("openaivideo: MCP error %d: %s", e.code, e.msg)
}

func shouldRetryToolsListWithInitialize(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := errors.AsType[mcpRPCError](err); ok {
		return true
	}
	if httpErr, ok := errors.AsType[mcpHTTPStatusError](err); ok {
		switch httpErr.code {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusPreconditionRequired:
			return true
		}
	}
	return false
}

func (s *mcpSession) initialize(ctx context.Context) error {
	initDoc := ojson.NewDocString(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"capabilities":{}}}`)
	if err := setAll(initDoc,
		"params.protocolVersion", mcpProtocolVersion,
		"params.clientInfo.name", mcpClientName,
		"params.clientInfo.title", "Codex",
		"params.clientInfo.version", mcpClientVersion,
	); err != nil {
		return err
	}
	result, err := s.request(ctx, initDoc.Bytes(), "0")
	if err != nil {
		return err
	}
	s.protocol = ojson.GetBytes(result, "protocolVersion").String()
	if s.protocol == "" {
		return errors.New("openaivideo: MCP initialize response has no protocolVersion")
	}
	_, err = s.post(ctx, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), "")
	return err
}

func (s *mcpSession) request(ctx context.Context, body []byte, id string) ([]byte, error) {
	message, err := s.post(ctx, body, id)
	if err != nil {
		return nil, err
	}
	if message == nil {
		return nil, errors.New("openaivideo: MCP server accepted a request without a response")
	}
	if rpcErr := ojson.GetBytesNoCopy(message, "error"); rpcErr.Exists() {
		code := rpcErr.Get("code").Int()
		msg := rpcErr.Get("message").String()
		if isUnknownVideoToolRPCError(code, msg, rpcErr.Get("data")) {
			return nil, ErrVideoToolUnsupported
		}
		return nil, mcpRPCError{code: code, msg: truncate(msg)}
	}
	result := ojson.GetBytesNoCopy(message, "result")
	if !result.Exists() {
		return nil, errors.New("openaivideo: MCP response has no result")
	}
	return rawJSONBytesNoCopy(result.Raw), nil
}

func isUnknownVideoToolRPCError(code int64, message string, data ojson.Result) bool {
	if data.IsObject() {
		if toolName := strings.TrimSpace(data.Get("name").String()); toolName != "" && toolName != videoViewTool {
			return false
		}
	}
	switch code {
	case -32001, -32601, -32602:
	default:
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(message))
	return strings.Contains(lower, "unknown tool") ||
		strings.Contains(lower, "tool not found") ||
		(strings.Contains(lower, videoViewTool) && strings.Contains(lower, "not found"))
}

func (s *mcpSession) listHasVideoViewTool(ctx context.Context) (bool, error) {
	cursor := ""
	seenCursors := make(map[string]struct{}, maxToolsListPages)
	for page := 0; page < maxToolsListPages; page++ {
		reqID := strconv.Itoa(100 + page)
		listDoc := ojson.NewDocString(`{"jsonrpc":"2.0","method":"tools/list","params":{}}`)
		if err := listDoc.Set("id", 100+page); err != nil {
			return false, err
		}
		if cursor != "" {
			if err := listDoc.Set("params.cursor", cursor); err != nil {
				return false, err
			}
		}
		result, err := s.request(ctx, listDoc.Bytes(), reqID)
		if err != nil {
			return false, err
		}
		parsed := ojson.ParseBytes(result)
		tools := parsed.Get("tools")
		if !parsed.IsObject() || !tools.IsArray() {
			if s.workingLease != nil {
				s.workingLease.ClearReadBytes()
			}
			return false, errors.New("openaivideo: MCP tools/list response missing tools array")
		}
		for _, tool := range tools.Array() {
			if tool.IsObject() && strings.TrimSpace(tool.Get("name").String()) == videoViewTool {
				if s.workingLease != nil {
					s.workingLease.ClearReadBytes()
				}
				return true, nil
			}
		}
		nextCursor := strings.TrimSpace(parsed.Get("nextCursor").String())
		if s.workingLease != nil {
			s.workingLease.ClearReadBytes()
		}
		if nextCursor == "" {
			return false, nil
		}
		if _, dup := seenCursors[nextCursor]; dup {
			return false, nil
		}
		seenCursors[nextCursor] = struct{}{}
		cursor = nextCursor
	}
	return false, nil
}

func rawJSONBytesNoCopy(raw string) []byte {
	if len(raw) == 0 {
		return nil
	}
	return unsafe.Slice(unsafe.StringData(raw), len(raw))
}

func (s *mcpSession) post(ctx context.Context, body []byte, id string) ([]byte, error) {
	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, mcpURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("openaivideo: build MCP request: %w", err)
	}
	s.setHeaders(req)
	req.Header.Set("Accept", "text/event-stream, application/json")
	req.Header.Set("Content-Type", "application/json")
	var headerTimedOut atomic.Bool
	var headerTimer *time.Timer
	if s.headerTimeout > 0 {
		headerTimer = time.AfterFunc(s.headerTimeout, func() {
			headerTimedOut.Store(true)
			cancelReq()
		})
	}
	resp, err := s.remote.Do(req)
	if headerTimer != nil {
		headerTimer.Stop()
	}
	if err != nil {
		if headerTimedOut.Load() && ctx.Err() == nil {
			return nil, ErrIdleTimeout
		}
		return nil, fmt.Errorf("openaivideo: MCP request: %w", err)
	}
	idleBody := NewIdleTimeoutReader(resp.Body, s.idleReadTimout, cancelReq)
	defer func() { _ = idleBody.Close() }()
	if session := resp.Header.Get("Mcp-Session-Id"); session != "" && s.sessionID == "" {
		s.sessionID = session
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode > 299 {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusTooManyRequests {
			if s.isToolsList {
				rawBody, _ := readLimited(idleBody, maxErrorBodyBytes)
				return nil, NewPreUploadStatusError(resp.StatusCode, resp.Header, rawBody)
			}
			return nil, NewPostUploadStatusError(resp.StatusCode)
		}
		payload, _ := readLimited(idleBody, maxErrorBodyBytes)
		if resp.StatusCode == http.StatusNotFound && s.sessionID != "" {
			return nil, errors.New("openaivideo: MCP session expired with 404 Not Found")
		}
		return nil, mcpHTTPStatusError{code: resp.StatusCode, body: errorBody(payload)}
	}
	if id == "" {
		_, _ = io.Copy(io.Discard, io.LimitReader(idleBody, maxErrorBodyBytes))
		return nil, nil
	}
	readLimit := int64(maxJSONResponseBytes)
	var limitExceededErr error
	var lease *WorkingLease
	if id == "1" {
		readLimit = s.toolReadLimit
		if readLimit <= 0 || readLimit > maxMCPResponseBytes {
			readLimit = DefaultMaxTurnFrameBytes + mcpEnvelopeOverheadBytes
		}
		limitExceededErr = NewFrameBudgetExceededError()
		lease = s.workingLease
	} else if s.isToolsList && id != "0" {
		readLimit = maxToolsListResponseBytes
		lease = s.workingLease
	}
	limitedBody := &limitedReader{
		r:           idleBody,
		limit:       readLimit,
		exceededErr: limitExceededErr,
	}
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	switch mediaType {
	case "text/event-stream":
		return readEventStream(limitedBody, id, int(min(readLimit+1024, maxMCPResponseBytes)), lease)
	case "application/json":
		payload, errRead := readAllWithWorkingLease(limitedBody, readLimit, lease)
		if errRead != nil {
			if errors.Is(errRead, ErrIdleTimeout) {
				return nil, errRead
			}
			if _, ok := errors.AsType[TurnError](errRead); ok {
				return nil, errRead
			}
			if _, ok := errors.AsType[MemoryLimitError](errRead); ok {
				return nil, errRead
			}
			return nil, fmt.Errorf("openaivideo: read MCP response: %w", errRead)
		}
		if !isResponseFor(payload, id) {
			return nil, errors.New("openaivideo: MCP response id does not match the request")
		}
		return payload, nil
	default:
		return nil, fmt.Errorf("openaivideo: unexpected MCP response content type %q", mediaType)
	}
}

func (s *mcpSession) setHeaders(req *http.Request) {
	s.remote.setAuthHeaders(req)
	req.Header.Set("X-OpenAI-Product-Sku", productSKU)
	req.Header.Set("originator", originator)
	if s.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", s.sessionID)
	}
	if s.protocol != "" {
		req.Header.Set("MCP-Protocol-Version", s.protocol)
	}
}

func (s *mcpSession) close(ctx context.Context) {
	if s.sessionID == "" {
		return
	}
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	closeCtx, cancel := withStageTimeout(baseCtx, mcpCloseTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(closeCtx, http.MethodDelete, mcpURL, nil)
	if err != nil {
		return
	}
	s.setHeaders(req)
	resp, err := s.remote.Do(req)
	if err != nil {
		return
	}
	stopCloseOnDeadline := context.AfterFunc(closeCtx, func() {
		_ = resp.Body.Close()
	})
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes))
	stopCloseOnDeadline()
	closeBody(resp)
}

const sseReaderBufBytes = 32 * 1024

func readAllWithWorkingLease(r io.Reader, maxBytes int64, lease *WorkingLease) ([]byte, error) {
	initialCap := int(min(int64(workingReadChunkBytes), max(maxBytes, 512)))
	if lease != nil {
		if err := lease.AddReadBytes(int64(initialCap)); err != nil {
			return nil, err
		}
	}
	buf := make([]byte, 0, initialCap)
	for {
		if len(buf) == cap(buf) {
			oldCap := cap(buf)
			nextCap := oldCap * 2
			if maxBytes > 0 && int64(nextCap) > maxBytes+1 {
				nextCap = int(maxBytes + 1)
			}
			if nextCap <= oldCap {
				nextCap = oldCap + 512
			}
			if lease != nil {
				if err := lease.AddReadBytes(int64(nextCap)); err != nil {
					return nil, err
				}
			}
			grown := make([]byte, len(buf), nextCap)
			copy(grown, buf)
			buf = grown
			if lease != nil && oldCap > 0 {
				lease.ReleaseReadBytes(int64(oldCap))
			}
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, nil
			}
			return nil, err
		}
	}
}

func appendWithWorkingLease(dst, src []byte, maxBytes int, lease *WorkingLease) ([]byte, error) {
	if len(src) == 0 {
		return dst, nil
	}
	need := len(dst) + len(src)
	if maxBytes > 0 && need > maxBytes {
		return nil, bufio.ErrTooLong
	}
	if need > cap(dst) {
		oldCap := cap(dst)
		nextCap := max(oldCap*2, sseReaderBufBytes)
		if nextCap < need {
			nextCap = need
		}
		if maxBytes > 0 && nextCap > maxBytes {
			nextCap = maxBytes
		}
		if lease != nil {
			if err := lease.AddReadBytes(int64(nextCap)); err != nil {
				return nil, err
			}
		}
		grown := make([]byte, len(dst), nextCap)
		copy(grown, dst)
		dst = grown
		if lease != nil && oldCap > 0 {
			lease.ReleaseReadBytes(int64(oldCap))
		}
	}
	return append(dst, src...), nil
}

func readEventStream(body io.Reader, id string, maxTokenBytes int, lease *WorkingLease) ([]byte, error) {
	if maxTokenBytes <= 64*1024 {
		maxTokenBytes = maxJSONResponseBytes
	}
	if lease != nil {
		if err := lease.AddReadBytes(sseReaderBufBytes); err != nil {
			return nil, err
		}
	}
	br := bufio.NewReaderSize(body, sseReaderBufBytes)
	var (
		data      []byte
		hasData   bool
		eventName string
	)
	mapStreamErr := func(err error) error {
		if errors.Is(err, ErrIdleTimeout) {
			return err
		}
		if _, ok := errors.AsType[TurnError](err); ok {
			return err
		}
		if _, ok := errors.AsType[MemoryLimitError](err); ok {
			return err
		}
		if errors.Is(err, bufio.ErrTooLong) && id == "1" {
			return NewFrameBudgetExceededError()
		}
		return fmt.Errorf("openaivideo: read MCP event stream: %w", err)
	}
	discardRestOfLine := func() error {
		for {
			_, err := br.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			return err
		}
	}

	for {
		frag, err := br.ReadSlice('\n')
		partial := errors.Is(err, bufio.ErrBufferFull)
		if len(frag) > 0 || errors.Is(err, io.EOF) {
			if !partial {
				frag = bytes.TrimRight(frag, "\r\n")
			}
			if len(frag) == 0 && !partial {
				if err == nil || hasData {
					if hasData && (eventName == "" || eventName == "message") && isResponseFor(data, id) {
						return data, nil
					}
					data = data[:0]
					hasData = false
					eventName = ""
				}
			} else if len(frag) > 0 && frag[0] == ':' {
				if partial {
					err = discardRestOfLine()
				}
			} else {
				field, value, hasColon := bytes.Cut(frag, []byte(":"))
				if !hasColon && partial {
					// Field name alone exceeded 32 KiB; discard unknown oversized field.
					err = discardRestOfLine()
				} else {
					if hasColon && len(value) > 0 && value[0] == ' ' {
						value = value[1:]
					} else if !hasColon {
						value = nil
					}
					switch string(field) {
					case "data":
						var errAppend error
						if hasData {
							data, errAppend = appendWithWorkingLease(data, []byte("\n"), maxTokenBytes, lease)
						}
						if errAppend == nil {
							data, errAppend = appendWithWorkingLease(data, value, maxTokenBytes, lease)
						}
						for partial && errAppend == nil {
							more, moreErr := br.ReadSlice('\n')
							partial = errors.Is(moreErr, bufio.ErrBufferFull)
							if !partial {
								more = bytes.TrimRight(more, "\r\n")
							}
							data, errAppend = appendWithWorkingLease(data, more, maxTokenBytes, lease)
							err = moreErr
						}
						if errAppend != nil {
							return nil, mapStreamErr(errAppend)
						}
						// Strip a trailing '\r' in the rare case '\r' and '\n' straddled a 32 KiB boundary.
						if len(data) > 0 && data[len(data)-1] == '\r' {
							data = data[:len(data)-1]
						}
						hasData = true
					case "event":
						ev := append([]byte(nil), value...)
						for partial {
							more, moreErr := br.ReadSlice('\n')
							partial = errors.Is(moreErr, bufio.ErrBufferFull)
							if !partial {
								more = bytes.TrimRight(more, "\r\n")
							}
							if len(ev)+len(more) <= 256 {
								ev = append(ev, more...)
							}
							err = moreErr
						}
						eventName = string(bytes.TrimRight(ev, "\r"))
					default:
						if partial {
							err = discardRestOfLine()
						}
					}
				}
			}
		}

		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, mapStreamErr(err)
		}
	}
	if hasData && (eventName == "" || eventName == "message") && isResponseFor(data, id) {
		return data, nil
	}
	return nil, errors.New("openaivideo: MCP event stream ended without a response")
}

func isResponseFor(message []byte, id string) bool {
	parsed := ojson.ParseBytes(message)
	if parsed.Get("method").Exists() {
		return false
	}
	return strings.TrimSpace(parsed.Get("id").Raw) == id && (parsed.Get("result").Exists() || parsed.Get("error").Exists())
}

func framesFromResult(result []byte, maxFrameBytes int, lease *WorkingLease) ([]string, int, error) {
	if maxFrameBytes <= 0 {
		maxFrameBytes = DefaultMaxTurnFrameBytes
	}
	if len(result) == 0 || !ojson.ValidBytes(result) {
		return nil, 0, errors.New("openaivideo: decode video_view result: invalid JSON")
	}
	parsed := ojson.ParseBytes(result)
	if !parsed.IsObject() {
		return nil, 0, errors.New("openaivideo: decode video_view result: expected JSON object")
	}
	if isErrVal := parsed.Get("isError"); isErrVal.Exists() && isErrVal.Type != ojson.Null && !isErrVal.IsBool() {
		return nil, 0, errors.New("openaivideo: decode video_view result: invalid isError")
	}
	isError := parsed.Get("isError").Bool()
	content := parsed.Get("content")
	if !content.IsArray() {
		return nil, 0, errors.New("openaivideo: decode video_view result: missing content array")
	}
	var text string
	frames := make([]string, 0, maxFrames)
	totalBytes := 0
	var reservedBytes int64
	refundOnErr := func() {
		if lease != nil && reservedBytes > 0 {
			lease.ReleaseFrameBytes(reservedBytes)
			reservedBytes = 0
		}
	}
	for _, block := range content.Array() {
		if !block.IsObject() {
			refundOnErr()
			return nil, 0, errors.New("openaivideo: decode video_view result: invalid content block")
		}
		switch block.Get("type").String() {
		case "text":
			if text == "" {
				text = block.Get("text").String()
			}
		case "image":
			if isError || len(frames) == maxFrames {
				continue
			}
			mimeType := block.Get("mimeType").String()
			if !validImageMIME(mimeType) {
				refundOnErr()
				return nil, 0, fmt.Errorf("openaivideo: video_view returned unsupported image type %q", truncate(mimeType))
			}
			dataStr := block.Get("data").String()
			frameLen := len("data:") + len(mimeType) + len(";base64,") + len(dataStr)
			if totalBytes+frameLen > maxFrameBytes {
				refundOnErr()
				return nil, 0, NewFrameBudgetExceededError()
			}
			if !validStdBase64(dataStr) {
				refundOnErr()
				return nil, 0, errors.New("openaivideo: video_view returned invalid base64 image data")
			}
			if lease != nil {
				if errReserve := lease.AddFrameBytes(int64(frameLen)); errReserve != nil {
					refundOnErr()
					return nil, 0, errReserve
				}
				reservedBytes += int64(frameLen)
			}
			frames = append(frames, "data:"+mimeType+";base64,"+dataStr)
			totalBytes += frameLen
		}
	}
	if isError {
		refundOnErr()
		return nil, 0, fmt.Errorf("openaivideo: video_view failed: %s", truncate(text))
	}
	if len(frames) == 0 {
		refundOnErr()
		return nil, 0, fmt.Errorf("%w: %s", ErrNoVideoFrames, truncate(text))
	}
	return frames, totalBytes, nil
}

func videoFileName(data []byte) string {
	if bytes.HasPrefix(data, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		return "video.webm"
	}
	return "video.mp4"
}

func validImageMIME(mimeType string) bool {
	subtype, ok := strings.CutPrefix(mimeType, "image/")
	if !ok || subtype == "" || len(mimeType) > 100 {
		return false
	}
	for i := 0; i < len(subtype); i++ {
		if !isMIMESubtypeChar(subtype[i]) {
			return false
		}
	}
	return true
}

func isMIMESubtypeChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '+' || c == '-'
}

func validStdBase64(data string) bool {
	if len(data) == 0 || len(data)%4 != 0 {
		return false
	}
	prefixLen := len(data) - 4
	for i := 0; i < prefixLen; i++ {
		if !isStdBase64AlphabetChar(data[i]) {
			return false
		}
	}
	// Reject CR/LF and malformed padding in the final quartet explicitly:
	// base64.StdEncoding.Strict() still ignores CR/LF during decoding.
	c0, c1, c2, c3 := data[prefixLen], data[prefixLen+1], data[prefixLen+2], data[prefixLen+3]
	if !isStdBase64AlphabetChar(c0) || !isStdBase64AlphabetChar(c1) {
		return false
	}
	if c2 == '=' {
		if c3 != '=' {
			return false
		}
	} else if !isStdBase64AlphabetChar(c2) || (!isStdBase64AlphabetChar(c3) && c3 != '=') {
		return false
	}
	var tail [3]byte
	_, err := base64.StdEncoding.Strict().Decode(tail[:], []byte(data[prefixLen:]))
	return err == nil
}

func isStdBase64AlphabetChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/'
}

func validFileID(id string) bool {
	rest, ok := strings.CutPrefix(id, "file_")
	if !ok || rest == "" || len(id) > maxSourceRef-len(fileURIPrefix) {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if !isFileIDChar(rest[i]) {
			return false
		}
	}
	return true
}

func isFileIDChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
}

func isRetryableBlobStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func clampBlobRetryDelay(d time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	if maxBlobRetryDelay > 0 && d > maxBlobRetryDelay {
		return maxBlobRetryDelay
	}
	return d
}

func isASCIIUnsignedDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func blobRetryAfter(header http.Header) (time.Duration, bool) {
	if msRaw := strings.TrimSpace(header.Get("x-ms-retry-after-ms")); msRaw != "" {
		if ms, err := strconv.ParseUint(msRaw, 10, 64); err == nil {
			maxMS := uint64(math.MaxInt64 / int64(time.Millisecond))
			if ms > maxMS {
				ms = maxMS
			}
			return clampBlobRetryDelay(time.Duration(ms) * time.Millisecond), true
		} else if isASCIIUnsignedDigits(msRaw) {
			return clampBlobRetryDelay(time.Duration(math.MaxInt64)), true
		}
	}
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		maxSec := uint64(math.MaxInt64 / int64(time.Second))
		if seconds > maxSec {
			seconds = maxSec
		}
		return clampBlobRetryDelay(time.Duration(seconds) * time.Second), true
	} else if isASCIIUnsignedDigits(value) {
		return clampBlobRetryDelay(time.Duration(math.MaxInt64)), true
	}
	if at, err := http.ParseTime(value); err == nil {
		return clampBlobRetryDelay(max(at.Sub(nowFunc()), 0)), true
	}
	return 0, false
}

func backoff(base time.Duration, attempt int) time.Duration {
	raw := base << (attempt - 1)
	return time.Duration(float64(raw) * (0.9 + 0.2*rand.Float64()))
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func setAll(doc *ojson.Doc, pairs ...any) error {
	for i := 0; i+1 < len(pairs); i += 2 {
		path, ok := pairs[i].(string)
		if !ok {
			return fmt.Errorf("openaivideo: invalid field path %T", pairs[i])
		}
		if err := doc.Set(path, pairs[i+1]); err != nil {
			return fmt.Errorf("openaivideo: build request field %s: %w", path, err)
		}
	}
	return nil
}

type limitedReader struct {
	r           io.Reader
	limit       int64
	read        int64
	exceededErr error
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.limit <= 0 {
		if l.exceededErr != nil {
			return 0, l.exceededErr
		}
		return 0, fmt.Errorf("response exceeds %d bytes", l.limit)
	}
	maxRead := l.limit - l.read + 1
	if maxRead <= 0 {
		if l.exceededErr != nil {
			return 0, l.exceededErr
		}
		return 0, fmt.Errorf("response exceeds %d bytes", l.limit)
	}
	if int64(len(p)) > maxRead {
		p = p[:maxRead]
	}
	n, err := l.r.Read(p)
	if n > 0 {
		l.read += int64(n)
		if l.read > l.limit {
			if l.exceededErr != nil {
				return 0, l.exceededErr
			}
			return 0, fmt.Errorf("response exceeds %d bytes", l.limit)
		}
	}
	return n, err
}

// NewIdleTimeoutReader wraps body so that if no bytes are delivered within
// timeout, cancel is invoked and subsequent reads fail with ErrIdleTimeout.
func NewIdleTimeoutReader(body io.ReadCloser, timeout time.Duration, cancel context.CancelFunc) io.ReadCloser {
	if body == nil || timeout <= 0 {
		return body
	}
	r := &idleTimeoutReader{
		body:    body,
		timeout: timeout,
		cancel:  cancel,
	}
	r.lastActivity.Store(time.Now().UnixNano())
	r.mu.Lock()
	r.timer = time.AfterFunc(timeout, r.onTimer)
	r.mu.Unlock()
	return r
}

type idleTimeoutReader struct {
	body         io.ReadCloser
	timeout      time.Duration
	cancel       context.CancelFunc
	lastActivity atomic.Int64
	timedOut     atomic.Bool

	mu      sync.Mutex
	timer   *time.Timer
	stopped bool
}

func (r *idleTimeoutReader) onTimer() {
	if r.timedOut.Load() {
		return
	}
	elapsed := time.Since(time.Unix(0, r.lastActivity.Load()))
	if elapsed < r.timeout {
		rem := r.timeout - elapsed
		r.mu.Lock()
		if !r.stopped && r.timer != nil {
			r.timer.Reset(rem)
		}
		r.mu.Unlock()
		return
	}
	r.timedOut.Store(true)
	if r.cancel != nil {
		r.cancel()
	}
	_ = r.body.Close()
}

func (r *idleTimeoutReader) Read(p []byte) (int, error) {
	if r.timedOut.Load() {
		return 0, ErrIdleTimeout
	}
	n, err := r.body.Read(p)
	if n > 0 {
		r.lastActivity.Store(time.Now().UnixNano())
	}
	if err != nil && r.timedOut.Load() {
		return n, ErrIdleTimeout
	}
	return n, err
}

func (r *idleTimeoutReader) Close() error {
	r.mu.Lock()
	r.stopped = true
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.mu.Unlock()
	return r.body.Close()
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	payload, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(payload)) > limit {
		return payload[:limit], fmt.Errorf("response exceeds %d bytes", limit)
	}
	return payload, nil
}

func closeBody(resp *http.Response) {
	_ = resp.Body.Close()
}

func headerOr(header http.Header, name string) string {
	if value := header.Get(name); value != "" {
		return value
	}
	return "missing"
}

func errorBody(payload []byte) string {
	return truncate(strings.TrimSpace(string(payload)))
}

func truncate(s string) string {
	if len(s) > maxErrorBodyBytes {
		return s[:maxErrorBodyBytes] + "..."
	}
	return s
}
