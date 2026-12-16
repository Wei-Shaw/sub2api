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
	"time"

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

	maxJSONResponseBytes = 1 << 20
	maxMCPResponseBytes  = 64 << 20
	maxErrorBodyBytes    = 512
)

var (
	finalizeRetryDelay = 250 * time.Millisecond
	finalizeTimeout    = 60 * time.Second
	blobBackoffBase    = 125 * time.Millisecond
	maxBlobRetryDelay  = 10 * time.Second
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
	Do        HTTPDoFunc
	Token     string
	AccountID string
	FedRAMP   bool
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
	created, err := r.postBackendJSON(ctx, filesURL, createBody)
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
	if err := args.SetRaw("modalities", `["frames"]`); err != nil {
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

	session := &mcpSession{remote: r}
	defer session.close(ctx)
	if err := session.initialize(ctx); err != nil {
		return nil, err
	}
	result, err := session.request(ctx, call.Bytes(), "1")
	if err != nil {
		return nil, err
	}
	return framesFromResult(result)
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
	if r.FedRAMP {
		req.Header.Set("X-OpenAI-FedRAMP", "true")
	}
}

func (r Remote) postBackendJSON(ctx context.Context, target string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("openaivideo: build request: %w", err)
	}
	r.setAuthHeaders(req)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.Do(req)
	if err != nil {
		return nil, fmt.Errorf("openaivideo: request %s: %w", target, err)
	}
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
		return nil, fmt.Errorf("openaivideo: read %s response: %w", target, err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode > 299 {
		return nil, fmt.Errorf("openaivideo: request %s failed with status %d: %s", target, resp.StatusCode, errorBody(payload))
	}
	return payload, nil
}

func (r Remote) finalize(ctx context.Context, fileID string, body []byte) error {
	target := filesURL + "/" + fileID + "/uploaded"
	finalizeCtx := ctx
	var cancel context.CancelFunc
	if finalizeTimeout > 0 {
		finalizeCtx, cancel = context.WithTimeout(ctx, finalizeTimeout)
		defer cancel()
	}
	for {
		payload, err := r.postBackendJSON(finalizeCtx, target, body)
		if err != nil {
			if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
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
	for attempt := 1; ; attempt++ {
		requestID := uuid.NewString()
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, target.String(), bytes.NewReader(data))
		if err != nil {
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
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			var urlErr *url.Error
			if errors.As(errDo, &urlErr) {
				errDo = urlErr.Err
			}
			failure = fmt.Errorf("openaivideo: blob upload to %s failed after %d ms (azure_client_request_id=%s): %v",
				host, nowFunc().Sub(started).Milliseconds(), requestID, errDo)
			retryable = true
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes))
			closeBody(resp)
			if resp.StatusCode >= http.StatusOK && resp.StatusCode <= 299 {
				return nil
			}
			failure = fmt.Errorf("openaivideo: blob upload to %s failed with status %d (azure_client_request_id=%s, azure_request_id=%s, azure_error_code=%s)",
				host, resp.StatusCode, requestID, headerOr(resp.Header, "x-ms-request-id"), headerOr(resp.Header, "x-ms-error-code"))
			retryable = resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout
			serverDelay, hasDelay = blobRetryAfter(resp.Header)
		}
		if !retryable || attempt >= maxBlobAttempts {
			return failure
		}
		delay := serverDelay
		if !hasDelay {
			delay = backoff(blobBackoffBase, attempt)
		}
		if err = sleepContext(ctx, delay); err != nil {
			return err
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
	remote    Remote
	sessionID string
	protocol  string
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
	if rpcErr := ojson.GetBytes(message, "error"); rpcErr.Exists() {
		return nil, fmt.Errorf("openaivideo: MCP error %d: %s", rpcErr.Get("code").Int(), truncate(rpcErr.Get("message").String()))
	}
	result := ojson.GetBytes(message, "result")
	if !result.Exists() {
		return nil, errors.New("openaivideo: MCP response has no result")
	}
	return []byte(result.Raw), nil
}

func (s *mcpSession) post(ctx context.Context, body []byte, id string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("openaivideo: build MCP request: %w", err)
	}
	s.setHeaders(req)
	req.Header.Set("Accept", "text/event-stream, application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.remote.Do(req)
	if err != nil {
		return nil, fmt.Errorf("openaivideo: MCP request: %w", err)
	}
	defer closeBody(resp)
	if session := resp.Header.Get("Mcp-Session-Id"); session != "" && s.sessionID == "" {
		s.sessionID = session
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode > 299 {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusTooManyRequests {
			return nil, NewPostUploadStatusError(resp.StatusCode)
		}
		payload, _ := readLimited(resp.Body, maxErrorBodyBytes)
		if resp.StatusCode == http.StatusNotFound && s.sessionID != "" {
			return nil, errors.New("openaivideo: MCP session expired with 404 Not Found")
		}
		return nil, fmt.Errorf("openaivideo: MCP request failed with status %d: %s", resp.StatusCode, errorBody(payload))
	}
	if id == "" {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes))
		return nil, nil
	}
	limitedBody := &limitedReader{r: resp.Body, remaining: maxMCPResponseBytes}
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	switch mediaType {
	case "text/event-stream":
		return readEventStream(limitedBody, id)
	case "application/json":
		payload, errRead := io.ReadAll(limitedBody)
		if errRead != nil {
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
	if s.sessionID == "" || ctx.Err() != nil {
		return
	}
	closeCtx := ctx
	var cancel context.CancelFunc
	if mcpCloseTimeout > 0 {
		closeCtx, cancel = context.WithTimeout(ctx, mcpCloseTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(closeCtx, http.MethodDelete, mcpURL, nil)
	if err != nil {
		return
	}
	s.setHeaders(req)
	resp, err := s.remote.Do(req)
	if err != nil {
		return
	}
	closeBody(resp)
}

func readEventStream(body io.Reader, id string) ([]byte, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), maxMCPResponseBytes)
	var (
		data      bytes.Buffer
		hasData   bool
		eventName string
	)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if hasData && (eventName == "" || eventName == "message") && isResponseFor(data.Bytes(), id) {
				return append([]byte(nil), data.Bytes()...), nil
			}
			data.Reset()
			hasData = false
			eventName = ""
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "data":
			if hasData {
				_ = data.WriteByte('\n')
			}
			_, _ = data.WriteString(value)
			hasData = true
		case "event":
			eventName = value
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("openaivideo: read MCP event stream: %w", err)
	}
	if hasData && (eventName == "" || eventName == "message") && isResponseFor(data.Bytes(), id) {
		return append([]byte(nil), data.Bytes()...), nil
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

func framesFromResult(result []byte) ([]string, error) {
	var payload struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
		} `json:"content"`
	}
	if err := json.Unmarshal(result, &payload); err != nil {
		return nil, fmt.Errorf("openaivideo: decode video_view result: %w", err)
	}
	var text string
	frames := make([]string, 0, maxFrames)
	for _, block := range payload.Content {
		switch block.Type {
		case "text":
			if text == "" {
				text = block.Text
			}
		case "image":
			if len(frames) == maxFrames {
				continue
			}
			if !validImageMIME(block.MimeType) {
				return nil, fmt.Errorf("openaivideo: video_view returned unsupported image type %q", truncate(block.MimeType))
			}
			if !validStdBase64(block.Data) {
				return nil, errors.New("openaivideo: video_view returned invalid base64 image data")
			}
			frames = append(frames, "data:"+block.MimeType+";base64,"+block.Data)
		}
	}
	if payload.IsError {
		return nil, fmt.Errorf("openaivideo: video_view failed: %s", truncate(text))
	}
	if len(frames) == 0 {
		return nil, fmt.Errorf("openaivideo: video_view returned no frames: %s", truncate(text))
	}
	return frames, nil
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
	r         io.Reader
	remaining int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.remaining <= 0 {
		return 0, fmt.Errorf("response exceeds %d bytes", maxMCPResponseBytes)
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.r.Read(p)
	l.remaining -= int64(n)
	return n, err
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
