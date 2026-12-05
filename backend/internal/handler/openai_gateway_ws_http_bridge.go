package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	responsesWSBridgeMaxErrorBody       = 64 << 10
	responsesWSBridgeMaxResponseIDs     = 1024
	responsesWSBridgeMaxResponseIDBytes = 256
	responsesWSBridgeMaxHistoryTurns    = 64
	responsesWSBridgeHistoryPath        = "http_only"
)

const (
	responsesWSBridgePreviousCode  = "previous_response_not_found"
	responsesWSBridgePlatformError = "previous_response_id cannot continue across platforms or routes; send the full input without it"
)

// ResponsesWebSocketWithHTTPBridge uses the registered Responses POST route for
// HTTP-only providers, including the route's normal request middleware.
func (h *OpenAIGatewayHandler) ResponsesWebSocketWithHTTPBridge(responsesPOST http.Handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		h.responsesWebSocket(c, responsesPOST)
	}
}

// Routing of OpenAI and Grok sessions remains with the existing WS ingress.
func isResponsesWSHTTPBridgePlatform(platform string) bool {
	return platform == service.PlatformAntigravity || platform == service.PlatformAnthropic ||
		(domain.UsesOpenAIGateway(platform) && !isResponsesWebSocketCompositePlatform(platform))
}

type responsesWSHTTPBridge struct {
	dispatch http.Handler
	request  *http.Request
	// A native relay can return before its client reader has stopped handling
	// an internal POST. Serialize that turn with connection cleanup.
	mu     sync.Mutex
	closed bool

	maxEventSize        int
	writeFrame          func(context.Context, []byte) error
	lastHTTPModel       string
	history             map[string]responsesWSBridgeHistory
	historyOrder        []string
	capacity            service.ResponsesWSBridgeHistory
	keyID               int64
	groupID             int64
	responseIDs         map[string]struct{}
	responseIDsOverflow bool
}

type responsesWSBridgeHistory struct {
	routePlatform   string
	accountPlatform string
	items           []json.RawMessage
	bytes           int
}

type responsesWSBridgePending struct {
	input  []json.RawMessage
	output *service.ResponsesWSReplayOutput
	bytes  int
}

type responsesWSBridgeScopeKey struct{}

// responsesWSBridgeScope is local to one synchronous, internal HTTP dispatch.
type responsesWSBridgeScope struct {
	keyID, groupID          int64
	routePlatform           string
	previousAccountPlatform string
	accountPlatform         string
}

func responsesWSBridgeScopeFromContext(c *gin.Context) *responsesWSBridgeScope {
	scope, _ := c.Request.Context().Value(responsesWSBridgeScopeKey{}).(*responsesWSBridgeScope)
	return scope
}

func (s *responsesWSBridgeScope) allowsRoute(c *gin.Context, apiKey *service.APIKey) bool {
	if s == nil {
		return true
	}
	return apiKey.ID == s.keyID && apiKey.Group != nil && apiKey.Group.ID == s.groupID &&
		effectiveAPIKeyPlatform(c, apiKey) == s.routePlatform
}

func (s *responsesWSBridgeScope) acceptAccount(selection *service.AccountSelectionResult) bool {
	if s == nil {
		return true
	}
	platform := selection.Account.Platform
	if s.previousAccountPlatform != "" && platform != s.previousAccountPlatform {
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
		return false
	}
	s.accountPlatform = platform
	return true
}

func (b *responsesWSHTTPBridge) handle(
	ctx context.Context, payload []byte, model, platform string,
) (bool, error) {
	if b == nil {
		return false, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return true, context.Canceled
	}
	bridgeTurn := isResponsesWSHTTPBridgePlatform(platform)
	var previous string
	var invalidPrevious, noncanonicalInput, previousIsBridged bool
	if bridgeTurn || len(b.responseIDs) > 0 || b.responseIDsOverflow {
		gjson.ParseBytes(payload).ForEach(func(key, value gjson.Result) bool {
			switch {
			case strings.EqualFold(key.String(), "previous_response_id"):
				previousID := strings.TrimSpace(value.String())
				_, isBridged := b.responseIDs[previousID]
				previousIsBridged = previousIsBridged || isBridged
				if previousID != "" {
					invalidPrevious = invalidPrevious || key.Raw != `"previous_response_id"` || value.Type != gjson.String
					previous = previousID
				}
			case strings.EqualFold(key.String(), "input"):
				noncanonicalInput = noncanonicalInput || key.Raw != `"input"`
			}
			return true
		})
	}
	reject := func(status int, code, message string) (bool, error) {
		return true, b.writeFrame(ctx, responsesWSBridgeError(status, "invalid_request_error", code, message))
	}
	if !bridgeTurn {
		if previous != "" && (previousIsBridged || b.responseIDsOverflow) {
			return reject(http.StatusBadRequest, responsesWSBridgePreviousCode, responsesWSBridgePlatformError)
		}
		b.lastHTTPModel = ""
		return false, nil
	}
	if event := gjson.GetBytes(payload, "type"); event.Exists() && event.String() != "response.create" {
		return reject(http.StatusBadRequest, "invalid_event_type", "This model requires a response.create event")
	}

	var history responsesWSBridgeHistory
	if previous != "" {
		if invalidPrevious || noncanonicalInput {
			return reject(http.StatusBadRequest, "invalid_payload", "Use previous_response_id and input fields for Responses WebSocket replay")
		}
		var ok bool
		history, ok = b.history[previous]
		if !ok {
			if previousIsBridged {
				b.capacity.LogLimit(responsesWSBridgeHistoryPath, "missing_snapshot")
				return true, service.NewResponsesWSBridgeHistoryCloseError()
			}
			return reject(http.StatusBadRequest, responsesWSBridgePreviousCode, responsesWSBridgePlatformError)
		}
		if history.routePlatform != platform {
			return reject(http.StatusBadRequest, responsesWSBridgePreviousCode, responsesWSBridgePlatformError)
		}
	}

	pending := &responsesWSBridgePending{}
	defer func() {
		b.capacity.Release(pending.bytes)
		b.capacity.LogSize(responsesWSBridgeHistoryPath)
	}()
	var reserveInput func(int) bool
	if !noncanonicalInput {
		reserveInput = func(size int) bool {
			if !b.reserve(size, previous) {
				return false
			}
			pending.bytes = size
			return true
		}
	}
	body, input, err := service.PrepareResponsesWSReplay(payload, history.items, previous != "",
		service.ResponsesWSBridgeHistoryLimit, reserveInput)
	switch {
	case errors.Is(err, service.ErrResponsesWSReplayTooLarge):
		b.capacity.LogLimit(responsesWSBridgeHistoryPath, "connection")
		if previous != "" {
			return true, service.NewResponsesWSBridgeHistoryCloseError()
		}
	case errors.Is(err, service.ErrResponsesWSBridgeHistoryLimit):
		if previous != "" {
			return true, service.NewResponsesWSBridgeHistoryCloseError()
		}
	case errors.Is(err, service.ErrResponsesWSReplayMissingToolCall):
		return reject(http.StatusBadRequest, responsesWSBridgePreviousCode, "Responses WebSocket replay is missing a matching tool call; send the full input without previous_response_id")
	case err != nil:
		return reject(http.StatusBadRequest, "invalid_payload", "Invalid response.create replay input")
	}
	if err == nil && reserveInput != nil {
		pending.input = service.CloneResponsesWSBridgeReplayItems(input)
		pending.output = service.NewResponsesWSReplayOutput(func(size int) bool {
			if !b.reserve(size, "") {
				return false
			}
			pending.bytes += size
			return true
		})
	}
	b.lastHTTPModel = model
	scope := &responsesWSBridgeScope{
		keyID: b.keyID, groupID: b.groupID, routePlatform: platform,
		previousAccountPlatform: history.accountPlatform,
	}
	return true, b.forward(ctx, body, model, scope, pending)
}

func (b *responsesWSHTTPBridge) rememberResponseID(id string) {
	if id == "" || b.responseIDsOverflow {
		return
	}
	if _, exists := b.responseIDs[id]; exists {
		return
	}
	if len(id) > responsesWSBridgeMaxResponseIDBytes || len(b.responseIDs) >= responsesWSBridgeMaxResponseIDs {
		// Fail closed for foreign IDs if we cannot remember every bridged ID.
		b.responseIDsOverflow = true
		return
	}
	b.responseIDs[id] = struct{}{}
}

func (b *responsesWSHTTPBridge) forgetHistory(id string) {
	b.capacity.Release(b.history[id].bytes)
	delete(b.history, id)
	if index := slices.Index(b.historyOrder, id); index >= 0 {
		b.historyOrder = slices.Delete(b.historyOrder, index, index+1)
	}
}

// reserve evicts older snapshots from this connection under pressure. Keep a
// referenced snapshot until the new turn owns a copy of its input.
func (b *responsesWSHTTPBridge) reserve(size int, keep string) bool {
	if size <= service.ResponsesWSBridgeHistoryLimit {
		for !b.capacity.TryReserve(size) {
			victim := 0
			if len(b.historyOrder) > 0 && b.historyOrder[0] == keep {
				victim++
			}
			if victim >= len(b.historyOrder) {
				b.capacity.LogReservationFailure(responsesWSBridgeHistoryPath, size)
				return false
			}
			b.forgetHistory(b.historyOrder[victim])
		}
		return true
	}
	b.capacity.LogLimit(responsesWSBridgeHistoryPath, "connection")
	return false
}

func (b *responsesWSHTTPBridge) saveHistory(id string, history responsesWSBridgeHistory) {
	for len(b.historyOrder) >= responsesWSBridgeMaxHistoryTurns {
		b.forgetHistory(b.historyOrder[0])
	}
	if b.history == nil {
		b.history = make(map[string]responsesWSBridgeHistory)
	}
	b.history[id] = history
	b.historyOrder = append(b.historyOrder, id)
}

func (b *responsesWSHTTPBridge) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	for _, history := range b.history {
		b.capacity.Release(history.bytes)
	}
	b.history, b.historyOrder = nil, nil
	b.capacity.LogSize(responsesWSBridgeHistoryPath)
}

func (b *responsesWSHTTPBridge) forward(
	ctx context.Context, payload []byte, model string, scope *responsesWSBridgeScope,
	pending *responsesWSBridgePending,
) error {
	body, err := sjson.DeleteBytes(payload, "type")
	if err == nil {
		body, err = sjson.DeleteBytes(body, "generate")
	}
	if err == nil {
		body, err = sjson.SetBytes(body, "stream", true)
	}
	if err == nil && !gjson.GetBytes(body, "model").Exists() {
		body, err = sjson.SetBytes(body, "model", model)
	}
	if err != nil {
		return b.writeFrame(ctx, responsesWSBridgeError(http.StatusBadRequest, "invalid_request_error",
			"invalid_payload", "Invalid response.create payload"))
	}

	// Use the same public path, host and client headers. Start a fresh request
	// context so native WS routing, pricing and reservation state cannot leak
	// into the HTTP admission or usage record. Preserve cancellation.
	requestCtx, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(ctx, cancel)
	defer cancel()
	defer stop()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	req := b.request.Clone(context.WithValue(requestCtx, responsesWSBridgeScopeKey{}, scope))
	for _, header := range req.Header.Values("Connection") {
		for name := range strings.SplitSeq(header, ",") {
			req.Header.Del(strings.TrimSpace(name))
		}
	}
	for _, header := range []string{
		"Connection", "Upgrade", "Proxy-Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding",
		"Content-Encoding", "Content-Length", "Accept-Encoding", "Sec-WebSocket-Key", "Sec-WebSocket-Version",
		"Sec-WebSocket-Protocol", "Sec-WebSocket-Extensions",
	} {
		req.Header.Del(header)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Method = http.MethodPost
	req.TransferEncoding = nil
	req.Trailer = nil
	requestmodel.ResetRequestBody(req, body)
	req.GetBody = nil

	var responseID, completedID string
	var ambiguousID bool
	writer := &responsesWSBridgeWriter{
		header:       make(http.Header),
		maxEventSize: b.maxEventSize,
		writeFrame: func(event []byte) error {
			if err := b.writeFrame(ctx, event); err != nil {
				cancel()
				return err
			}
			id := gjson.GetBytes(event, "response.id").String()
			if id != "" && id != responseID {
				_, known := b.responseIDs[id]
				_, replayable := b.history[id]
				ambiguousID = ambiguousID || known || replayable || responseID != ""
				if known || replayable {
					b.forgetHistory(id)
				}
				responseID = id
				b.rememberResponseID(id)
			}
			if pending.output != nil {
				eventType := gjson.GetBytes(event, "type").String()
				pending.output.AddEvent(eventType, event)
				if status := gjson.GetBytes(event, "response.status").String(); (eventType == "response.completed" || eventType == "response.done") &&
					(status == "" || status == "completed") {
					completedID = id
				}
			}
			return nil
		},
	}
	b.dispatch.ServeHTTP(writer, req)
	if err := writer.finish(); err != nil {
		return err
	}
	if completedID != "" && len(completedID) <= responsesWSBridgeMaxResponseIDBytes && !ambiguousID && scope.accountPlatform != "" {
		if output, complete := pending.output.Snapshot(); complete {
			size := service.ResponsesWSBridgeReplayItemsBytes(pending.input) + service.ResponsesWSBridgeReplayItemsBytes(output)
			items := append(pending.input, output...)
			b.saveHistory(completedID, responsesWSBridgeHistory{
				routePlatform: scope.routePlatform, accountPlatform: scope.accountPlatform,
				items: items, bytes: size,
			})
			pending.bytes -= size
		}
	}
	return nil
}

type responsesWSBridgeWriter struct {
	header       http.Header
	status       int
	stream       bool
	maxEventSize int
	partial      []byte
	data         []byte
	event        string
	errorBody    []byte
	writeFrame   func([]byte) error
	writeErr     error
	terminal     bool
	malformed    bool
}

func (w *responsesWSBridgeWriter) Header() http.Header { return w.header }

func (w *responsesWSBridgeWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	mediaType, _, _ := mime.ParseMediaType(w.header.Get("Content-Type"))
	w.stream = status < http.StatusBadRequest && mediaType == "text/event-stream"
}

func (w *responsesWSBridgeWriter) Flush() { w.WriteHeader(http.StatusOK) }

func (w *responsesWSBridgeWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	if !w.stream {
		n := min(len(p), responsesWSBridgeMaxErrorBody-len(w.errorBody))
		w.errorBody = append(w.errorBody, p[:n]...)
		return len(p), nil
	}
	for rest := p; len(rest) > 0 && !w.malformed && !w.terminal; {
		line, after, complete := bytes.Cut(rest, []byte("\n"))
		if len(line) > w.maxEventSize-len(w.partial) {
			w.malformed = true
			break
		}
		w.partial = append(w.partial, line...)
		if !complete {
			break
		}
		w.readLine(bytes.TrimSuffix(w.partial, []byte("\r")))
		w.partial = w.partial[:0]
		if w.writeErr != nil {
			return 0, w.writeErr
		}
		rest = after
	}
	return len(p), nil
}

func (w *responsesWSBridgeWriter) readLine(line []byte) {
	if len(line) == 0 {
		w.emitEvent()
		return
	}
	field, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	switch string(field) {
	case "event":
		w.event = string(value)
	case "data":
		if len(w.data) > 0 {
			w.data = append(w.data, '\n')
		}
		if len(value) > w.maxEventSize-len(w.data) {
			w.malformed = true
			return
		}
		w.data = append(w.data, value...)
	}
}

func (w *responsesWSBridgeWriter) emitEvent() {
	data := bytes.TrimSpace(w.data)
	event := w.event
	w.data = w.data[:0]
	w.event = ""
	if w.terminal || len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return
	}
	if !gjson.ValidBytes(data) || data[0] != '{' {
		w.malformed = true
		return
	}
	eventType := gjson.GetBytes(data, "type").String()
	if eventType == "" && event != "" {
		typed, err := sjson.SetBytes(data, "type", event)
		if err != nil {
			w.malformed = true
			return
		}
		data = typed
		eventType = event
	}
	if eventType == "" && gjson.GetBytes(data, "error").Exists() {
		data = responsesWSBridgeHTTPError(http.StatusBadGateway, data)
		eventType = "error"
	}
	if eventType == "" {
		w.malformed = true
		return
	}
	switch eventType {
	case "response.completed", "response.done", "response.incomplete", "response.failed", "response.cancelled", "response.canceled", "error":
		w.terminal = true
	}
	w.writeErr = w.writeFrame(data)
}

func (w *responsesWSBridgeWriter) finish() error {
	if w.writeErr != nil || w.terminal {
		return w.writeErr
	}
	if w.status >= http.StatusBadRequest {
		return w.writeFrame(responsesWSBridgeHTTPError(w.status, w.errorBody))
	}
	return w.writeFrame(responsesWSBridgeError(http.StatusBadGateway, "upstream_error",
		"incomplete_response_stream", "Responses HTTP stream ended before a terminal event"))
}

func responsesWSBridgeHTTPError(status int, body []byte) []byte {
	fields := gjson.GetManyBytes(body, "error.type", "error.code", "error.message")
	return responsesWSBridgeError(status, fields[0].String(), fields[1].String(), fields[2].String())
}

func responsesWSBridgeError(status int, errorType, code, message string) []byte {
	if errorType == "" {
		errorType = "upstream_error"
	}
	if message == "" {
		message = http.StatusText(status)
	}
	event, _ := json.Marshal(gin.H{
		"type": "error", "sequence_number": 0, "status": status,
		"error": gin.H{"type": errorType, "code": code, "message": message},
	})
	return event
}

var _ http.ResponseWriter = (*responsesWSBridgeWriter)(nil)
var _ http.Flusher = (*responsesWSBridgeWriter)(nil)
