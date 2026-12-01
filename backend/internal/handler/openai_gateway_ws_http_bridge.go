package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"strings"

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
)

const responsesWSBridgeContinuationError = "previous_response_id cannot continue an HTTP-bridged turn; send the full input without it"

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
	dispatch            http.Handler
	request             *http.Request
	maxEventSize        int
	writeFrame          func(context.Context, []byte) error
	lastHTTPModel       string
	responseIDs         map[string]struct{}
	responseIDsOverflow bool
}

func (b *responsesWSHTTPBridge) handle(
	ctx context.Context, payload []byte, model string, bridgeTurn bool,
) (bool, error) {
	if b == nil {
		return false, nil
	}
	if bridgeTurn || len(b.responseIDs) > 0 || b.responseIDsOverflow {
		var rejectPrevious bool
		gjson.ParseBytes(payload).ForEach(func(key, value gjson.Result) bool {
			if strings.EqualFold(key.String(), "previous_response_id") {
				previous := strings.TrimSpace(value.String())
				_, previousIsBridged := b.responseIDs[previous]
				rejectPrevious = previous != "" && (bridgeTurn || previousIsBridged || b.responseIDsOverflow)
			}
			return !rejectPrevious
		})
		if rejectPrevious {
			return true, b.writeFrame(ctx, responsesWSBridgeError(http.StatusBadRequest, "invalid_request_error",
				"previous_response_not_supported", responsesWSBridgeContinuationError))
		}
	}
	if !bridgeTurn {
		b.lastHTTPModel = ""
		return false, nil
	}
	if event := gjson.GetBytes(payload, "type"); event.Exists() && event.String() != "response.create" {
		return true, b.writeFrame(ctx, responsesWSBridgeError(http.StatusBadRequest, "invalid_request_error",
			"invalid_event_type", "This model requires a response.create event"))
	}
	b.lastHTTPModel = model
	return true, b.forward(ctx, payload, model)
}

func (b *responsesWSHTTPBridge) forward(ctx context.Context, payload []byte, model string) error {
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
	req := b.request.Clone(requestCtx)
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

	writer := &responsesWSBridgeWriter{
		header:       make(http.Header),
		maxEventSize: b.maxEventSize,
		writeFrame: func(event []byte) error {
			if err := b.writeFrame(ctx, event); err != nil {
				cancel()
				return err
			}
			if id := gjson.GetBytes(event, "response.id").String(); id != "" && !b.responseIDsOverflow {
				if _, exists := b.responseIDs[id]; !exists {
					if len(id) > responsesWSBridgeMaxResponseIDBytes || len(b.responseIDs) >= responsesWSBridgeMaxResponseIDs {
						// Fail closed for continuation if we cannot remember all
						// the response IDs that were emitted by the bridge.
						b.responseIDsOverflow = true
					} else {
						b.responseIDs[id] = struct{}{}
					}
				}
			}
			return nil
		},
	}
	b.dispatch.ServeHTTP(writer, req)
	return writer.finish()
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
