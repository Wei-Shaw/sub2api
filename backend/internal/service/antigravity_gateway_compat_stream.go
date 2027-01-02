package service

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
)

type antigravityCompatStreamAdapter interface {
	Emit(*apicompat.AnthropicStreamEvent, *antigravityClientWriter)
	Finalize(*antigravityClientWriter)
	WriteError(*antigravityClientWriter, string)
}

type antigravityChatStreamAdapter struct {
	anthropicState *apicompat.AnthropicEventToResponsesState
	chatState      *apicompat.ResponsesEventToChatState
}

func newAntigravityChatStreamAdapter(model string, includeUsage bool) *antigravityChatStreamAdapter {
	anthropicState := apicompat.NewAnthropicEventToResponsesState()
	anthropicState.Model = model
	chatState := apicompat.NewResponsesEventToChatState()
	chatState.Model = model
	chatState.IncludeUsage = includeUsage
	return &antigravityChatStreamAdapter{
		anthropicState: anthropicState,
		chatState:      chatState,
	}
}

func (a *antigravityChatStreamAdapter) Emit(event *apicompat.AnthropicStreamEvent, writer *antigravityClientWriter) {
	for _, responseEvent := range apicompat.AnthropicEventToResponsesEvents(event, a.anthropicState) {
		a.emitResponseEvent(&responseEvent, writer)
	}
}

func (a *antigravityChatStreamAdapter) Finalize(writer *antigravityClientWriter) {
	for _, responseEvent := range apicompat.FinalizeAnthropicResponsesStream(a.anthropicState) {
		a.emitResponseEvent(&responseEvent, writer)
	}
	for _, chunk := range apicompat.FinalizeResponsesChatStream(a.chatState) {
		if data, err := apicompat.ChatChunkToSSE(chunk); err == nil {
			writer.Write([]byte(data))
		}
	}
	writer.Write([]byte("data: [DONE]\n\n"))
}

func (a *antigravityChatStreamAdapter) WriteError(writer *antigravityClientWriter, reason string) {
	writer.Fprintf("data: {\"error\":{\"message\":%q,\"type\":\"upstream_error\"}}\n\n", reason)
}

func (a *antigravityChatStreamAdapter) emitResponseEvent(event *apicompat.ResponsesStreamEvent, writer *antigravityClientWriter) {
	for _, chunk := range apicompat.ResponsesEventToChatChunks(event, a.chatState) {
		if data, err := apicompat.ChatChunkToSSE(chunk); err == nil {
			writer.Write([]byte(data))
		}
	}
}

type antigravityResponsesStreamAdapter struct {
	anthropicState *apicompat.AnthropicEventToResponsesState
}

func newAntigravityResponsesStreamAdapter(model string) *antigravityResponsesStreamAdapter {
	state := apicompat.NewAnthropicEventToResponsesState()
	state.Model = model
	return &antigravityResponsesStreamAdapter{anthropicState: state}
}

func (a *antigravityResponsesStreamAdapter) Emit(event *apicompat.AnthropicStreamEvent, writer *antigravityClientWriter) {
	for _, responseEvent := range apicompat.AnthropicEventToResponsesEvents(event, a.anthropicState) {
		a.emitResponseEvent(responseEvent, writer)
	}
}

func (a *antigravityResponsesStreamAdapter) Finalize(writer *antigravityClientWriter) {
	for _, responseEvent := range apicompat.FinalizeAnthropicResponsesStream(a.anthropicState) {
		a.emitResponseEvent(responseEvent, writer)
	}
}

func (a *antigravityResponsesStreamAdapter) WriteError(writer *antigravityClientWriter, reason string) {
	writer.Fprintf("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"upstream_error\",\"message\":%q}}\n\n", reason)
}

func (a *antigravityResponsesStreamAdapter) emitResponseEvent(event apicompat.ResponsesStreamEvent, writer *antigravityClientWriter) {
	if data, err := apicompat.ResponsesEventToSSE(event); err == nil {
		writer.Write([]byte(data))
	}
}

type antigravityCompatScanEvent struct {
	line string
	err  error
}

type antigravityCompatStreamSession struct {
	c                           *gin.Context
	model                       string
	processor                   *antigravity.StreamingProcessor
	adapter                     antigravityCompatStreamAdapter
	writer                      *antigravityClientWriter
	counters                    geminiUsageCounters
	usage                       *ClaudeUsage
	cumulativeUsage             *ClaudeUsage
	pendingEvents               []apicompat.AnthropicStreamEvent
	firstTokenMs                *int
	startTime                   time.Time
	meaningfulData              bool
	preContentKeepaliveSent     bool
	preContentKeepaliveInterval time.Duration
	upstreamDataLines           int
	upstreamTail                []string
}

const (
	antigravityCompatPreContentKeepaliveInterval = 15 * time.Second
	// Allow slow first tokens, but do not let comment-only streams reset the idle timer forever.
	antigravityCompatPreContentMaxWait = 2 * time.Minute

	antigravityCompatKeepaliveLine           = ": ping\n\n"
	antigravityCompatEmptyStreamTailLimit    = 5
	antigravityCompatEmptyStreamLineMaxBytes = 512
)

func newAntigravityCompatStreamSession(
	model string,
	startTime time.Time,
	adapter antigravityCompatStreamAdapter,
	writer *antigravityClientWriter,
) *antigravityCompatStreamSession {
	return &antigravityCompatStreamSession{
		model:                       model,
		processor:                   antigravity.NewStreamingProcessor(model),
		adapter:                     adapter,
		writer:                      writer,
		usage:                       &ClaudeUsage{},
		startTime:                   startTime,
		preContentKeepaliveInterval: antigravityCompatPreContentKeepaliveInterval,
	}
}

func (s *antigravityCompatStreamSession) consume(line string) {
	if payload, ok := extractOpenAISSEDataLine(line); ok {
		s.recordUpstreamDataLine(payload)
		if observed := s.counters.observeEnvelope([]byte(payload)); observed != nil {
			s.cumulativeUsage = observed
		}
	}
	claudeEvents := s.processor.ProcessLine(strings.TrimRight(line, "\r\n"))
	if len(claudeEvents) == 0 {
		return
	}
	s.consumeClaudeEvents(claudeEvents)
}

func (s *antigravityCompatStreamSession) recordUpstreamDataLine(payload string) {
	if s.hasMeaningfulData() {
		return
	}
	s.upstreamDataLines++
	truncated := truncateAntigravityCompatTailLine(payload, antigravityCompatEmptyStreamLineMaxBytes)
	if len(s.upstreamTail) == antigravityCompatEmptyStreamTailLimit {
		copy(s.upstreamTail, s.upstreamTail[1:])
		s.upstreamTail[len(s.upstreamTail)-1] = truncated
		return
	}
	s.upstreamTail = append(s.upstreamTail, truncated)
}

func (s *antigravityCompatStreamSession) logEmptyStream() {
	stream := ""
	if s.writer != nil {
		stream = s.writer.prefix
	}
	slog.Warn(
		"antigravity_compat_empty_stream",
		"stream", stream,
		"model", s.model,
		"keepalive_sent", s.preContentKeepaliveSent,
		"upstream_data_lines", s.upstreamDataLines,
		"upstream_tail", s.upstreamTail,
	)
}

func truncateAntigravityCompatTailLine(line string, maxBytes int) string {
	line = strings.TrimSpace(line)
	if maxBytes <= 0 || len(line) <= maxBytes {
		return line
	}
	const ellipsis = "..."
	if maxBytes <= len(ellipsis) {
		return ellipsis[:maxBytes]
	}
	budget := maxBytes - len(ellipsis)
	headBudget := budget / 2
	tailBudget := budget - headBudget

	headEnd := 0
	for idx, r := range line {
		size := utf8.RuneLen(r)
		if idx+size > headBudget {
			break
		}
		headEnd = idx + size
	}

	tailStart := len(line)
	for tailStart > headEnd {
		_, size := utf8.DecodeLastRuneInString(line[:tailStart])
		if len(line)-(tailStart-size) > tailBudget {
			break
		}
		tailStart -= size
	}

	if headEnd >= tailStart {
		return line
	}
	return line[:headEnd] + ellipsis + line[tailStart:]
}

func (s *antigravityCompatStreamSession) hasMeaningfulData() bool {
	return s.meaningfulData || s.processor.HasContent()
}

func (s *antigravityCompatStreamSession) writePreContentKeepalive(now time.Time) {
	// Pre-content keepalive comments keep proxies alive without committing semantic content,
	// so record the comment bytes to allow retry/failover if the upstream stream ends empty.
	if s.hasMeaningfulData() || s.writer.Disconnected() || (!s.preContentKeepaliveSent && now.Sub(s.startTime) < s.preContentKeepaliveInterval) {
		return
	}
	if s.writer.Write([]byte(antigravityCompatKeepaliveLine)) {
		s.preContentKeepaliveSent = true
		RecordOpenAIStreamKeepaliveBytes(s.c, len(antigravityCompatKeepaliveLine))
	}
}

func (s *antigravityCompatStreamSession) finish() (*antigravityStreamResult, error) {
	finalEvents, usage := s.processor.Finish()
	mergeAntigravityCompatUsage(s.usage, usage)
	s.consumeClaudeEvents(finalEvents)
	if s.cumulativeUsage != nil {
		*s.usage = *s.cumulativeUsage
	}
	if s.c != nil && s.usage != nil {
		UpdateOpsCyberPolicyUsage(s.c, s.usage.InputTokens+s.usage.CacheCreationInputTokens+s.usage.CacheReadInputTokens, s.usage.OutputTokens)
	}
	if !s.hasMeaningfulData() && !s.writer.Disconnected() {
		s.logEmptyStream()
		return nil, antigravityCompatEmptyStreamError()
	}
	s.adapter.Finalize(s.writer)
	return s.result(s.writer.Disconnected()), nil
}

func (s *antigravityCompatStreamSession) collectResult(clientDisconnect bool) *antigravityStreamResult {
	_, usage := s.processor.Finish()
	mergeAntigravityCompatUsage(s.usage, usage)
	if s.cumulativeUsage != nil {
		*s.usage = *s.cumulativeUsage
	}
	return s.result(clientDisconnect)
}

func (s *antigravityCompatStreamSession) result(clientDisconnect bool) *antigravityStreamResult {
	return &antigravityStreamResult{
		usage:            s.usage,
		firstTokenMs:     s.firstTokenMs,
		clientDisconnect: clientDisconnect,
	}
}

func (s *antigravityCompatStreamSession) consumeClaudeEvents(data []byte) {
	var eventType string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "event:"):
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			s.consumeClaudeData(eventType, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
}

func (s *antigravityCompatStreamSession) consumeClaudeData(eventType, payload string) {
	var event apicompat.AnthropicStreamEvent
	if json.Unmarshal([]byte(payload), &event) != nil {
		return
	}
	if event.Type == "" {
		event.Type = eventType
	}
	if s.cumulativeUsage != nil && event.Type == "message_delta" && event.Usage != nil {
		event.Usage.InputTokens = s.cumulativeUsage.InputTokens
		event.Usage.OutputTokens = s.cumulativeUsage.OutputTokens
		event.Usage.CacheReadInputTokens = s.cumulativeUsage.CacheReadInputTokens
		event.Usage.CacheCreationInputTokens = s.cumulativeUsage.CacheCreationInputTokens
	}
	if event.Usage != nil {
		mergeAnthropicUsage(s.usage, *event.Usage)
	}
	if event.Message != nil {
		mergeAnthropicUsage(s.usage, event.Message.Usage)
	}
	if s.c != nil && isClaudeModelName(s.model) {
		if MarkClaudeRefusalPayload(s.c, PlatformAntigravity, []byte(payload), s.usage) {
			UpdateOpsCyberPolicyUsage(s.c, s.usage.InputTokens+s.usage.CacheCreationInputTokens+s.usage.CacheReadInputTokens, s.usage.OutputTokens)
		}
	}
	s.emitOrBuffer(event)
}

func (s *antigravityCompatStreamSession) emitOrBuffer(event apicompat.AnthropicStreamEvent) {
	if s.meaningfulData {
		s.adapter.Emit(&event, s.writer)
		return
	}

	s.pendingEvents = append(s.pendingEvents, event)
	if !isMeaningfulAntigravityCompatEvent(&event) {
		return
	}

	s.meaningfulData = true
	s.upstreamTail = nil
	ms := int(time.Since(s.startTime).Milliseconds())
	s.firstTokenMs = &ms
	for i := range s.pendingEvents {
		s.adapter.Emit(&s.pendingEvents[i], s.writer)
	}
	s.pendingEvents = nil
}

func isMeaningfulAntigravityCompatEvent(event *apicompat.AnthropicStreamEvent) bool {
	if event == nil {
		return false
	}
	if event.ContentBlock != nil {
		block := event.ContentBlock
		return block.Type == "tool_use" ||
			block.Text != "" ||
			block.Thinking != "" ||
			block.Source != nil
	}
	if event.Delta != nil {
		delta := event.Delta
		return delta.Text != "" ||
			delta.PartialJSON != "" ||
			delta.Thinking != ""
	}
	return false
}

func mergeAntigravityCompatUsage(dst *ClaudeUsage, src *antigravity.ClaudeUsage) {
	if dst == nil || src == nil {
		return
	}
	dst.InputTokens = src.InputTokens
	dst.OutputTokens = src.OutputTokens
	dst.CacheCreationInputTokens = src.CacheCreationInputTokens
	dst.CacheReadInputTokens = src.CacheReadInputTokens
	dst.ImageOutputTokens = src.ImageOutputTokens
}

func (s *AntigravityGatewayService) handleAntigravityCompatStream(
	c *gin.Context,
	resp *http.Response,
	startTime time.Time,
	originalModel string,
	adapter antigravityCompatStreamAdapter,
	prefix string,
) (*antigravityStreamResult, error) {
	return s.handleAntigravityCompatStreamWithKeepaliveInterval(
		c,
		resp,
		startTime,
		originalModel,
		adapter,
		prefix,
		antigravityCompatPreContentKeepaliveInterval,
		s.antigravityCompatPreContentMaxWait(),
	)
}

// handleAntigravityCompatStreamAfterHeaders starts reading an upstream HTTP 200 SSE
// stream while keeping startTime for TTFT measurement and anchoring the pre-content
// deadline at response-header arrival rather than request start.
func (s *AntigravityGatewayService) handleAntigravityCompatStreamAfterHeaders(
	c *gin.Context,
	resp *http.Response,
	startTime time.Time,
	originalModel string,
	adapter antigravityCompatStreamAdapter,
	prefix string,
) (*antigravityStreamResult, error) {
	return s.handleAntigravityCompatStreamWithTiming(
		c,
		resp,
		startTime,
		time.Now(),
		originalModel,
		adapter,
		prefix,
		s.antigravityCompatPreContentKeepaliveInterval(),
		s.antigravityCompatPreContentMaxWait(),
	)
}

func (s *AntigravityGatewayService) handleAntigravityCompatStreamWithKeepaliveInterval(
	c *gin.Context, resp *http.Response, startTime time.Time, originalModel string,
	adapter antigravityCompatStreamAdapter, prefix string, interval, maxPreContentWait time.Duration,
) (*antigravityStreamResult, error) {
	return s.handleAntigravityCompatStreamWithTiming(c, resp, startTime, startTime, originalModel, adapter, prefix, interval, maxPreContentWait)
}

func (s *AntigravityGatewayService) handleAntigravityCompatStreamWithTiming(
	c *gin.Context, resp *http.Response, startTime, streamStart time.Time, originalModel string,
	adapter antigravityCompatStreamAdapter, prefix string, interval, maxPreContentWait time.Duration,
) (*antigravityStreamResult, error) {
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		return nil, errors.New("streaming not supported")
	}

	writer := newAntigravityClientWriter(c.Writer, flusher, prefix)
	writer.beforeFirstWrite = func() {
		if c.Writer.Written() {
			return
		}
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")
		c.Status(http.StatusOK)
	}
	session := newAntigravityCompatStreamSession(originalModel, startTime, adapter, writer)
	session.c = c
	session.preContentKeepaliveSent = c.Writer.Written()
	session.preContentKeepaliveInterval = interval
	events, stopScanner, maxLineSize, queueBudget := s.startAntigravityCompatScanner(resp.Body)
	defer stopScanner()

	timeout := s.antigravityCompatStreamTimeout()
	timeoutTimer, timeoutCh := newAntigravityCompatTimer(timeout)
	if timeoutTimer != nil {
		defer timeoutTimer.Stop()
	}
	keepaliveTicker, keepaliveCh := s.newAntigravityCompatKeepaliveTicker()
	if keepaliveTicker != nil {
		defer keepaliveTicker.Stop()
	}
	keepaliveStart := startTime
	if session.preContentKeepaliveSent {
		keepaliveStart = streamStart
	}
	preContentDelay := time.Until(keepaliveStart.Add(interval))
	if preContentDelay < 0 {
		preContentDelay = 0
	}
	preContentTimer := time.NewTimer(preContentDelay)
	defer preContentTimer.Stop()
	preContentDeadline := streamStart.Add(maxPreContentWait)
	deadlineDelay := time.Until(preContentDeadline)
	if deadlineDelay < 0 {
		deadlineDelay = 0
	}
	deadlineTimer := time.NewTimer(deadlineDelay)
	defer deadlineTimer.Stop()
	preContentTimeout := func() (*antigravityStreamResult, error) {
		if session.preContentKeepaliveSent {
			writeAntigravityCompatStreamError(c, adapter, writer, "stream_timeout")
			return session.collectResult(false), newAntigravityCompatCommittedNoContentError("pre-content stream timeout")
		}
		return nil, antigravityCompatEmptyStreamError()
	}

	for {
		select {
		case event, open := <-events:
			if open {
				queueBudget.release(len(event.line))
			}
			if !session.hasMeaningfulData() && !writer.Disconnected() && !time.Now().Before(preContentDeadline) {
				return preContentTimeout()
			}
			if !open {
				if !session.hasMeaningfulData() && !writer.Disconnected() {
					return handleAntigravityCompatEmptyStream(c, session)
				}
				return session.finish()
			}
			if event.err != nil {
				return s.handleAntigravityCompatReadError(c, session, event.err, maxLineSize, prefix)
			}
			resetAntigravityCompatTimer(timeoutTimer, timeout)
			s.observeAntigravityGeminiSSELine(c, event.line)
			session.consume(event.line)

		case <-timeoutCh:
			if writer.Disconnected() {
				return session.collectResult(true), nil
			}
			if !session.hasMeaningfulData() {
				return preContentTimeout()
			}
			logger.LegacyPrintf("service.antigravity_gateway", "Stream data interval timeout (%s)", prefix)
			writeAntigravityCompatStreamError(c, adapter, writer, "stream_timeout")
			return session.collectResult(false), fmt.Errorf("stream data interval timeout")

		case <-keepaliveCh:
			if session.hasMeaningfulData() && !writer.Disconnected() {
				writer.Write([]byte(": ping\n\n"))
			}
		case now := <-preContentTimer.C:
			if !session.hasMeaningfulData() && !writer.Disconnected() && !now.Before(preContentDeadline) {
				return preContentTimeout()
			}
			session.writePreContentKeepalive(now)
			if !session.hasMeaningfulData() && !writer.Disconnected() {
				preContentTimer.Reset(interval)
			}
		case <-deadlineTimer.C:
			if !session.hasMeaningfulData() && !writer.Disconnected() {
				return preContentTimeout()
			}
		}
	}
}

func handleAntigravityCompatEmptyStream(_ *gin.Context, session *antigravityCompatStreamSession) (*antigravityStreamResult, error) {
	session.logEmptyStream()
	return nil, antigravityCompatEmptyStreamError()
}

func (s *AntigravityGatewayService) startAntigravityCompatScanner(
	body io.Reader,
) (<-chan antigravityCompatScanEvent, func(), int, *sseQueueBudget) {
	maxLineSize := defaultMaxLineSize
	if s.settingService != nil && s.settingService.cfg != nil && s.settingService.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.settingService.cfg.Gateway.MaxLineSize
	}
	scanner := bufio.NewScanner(body)
	scanBuf := getSSEScannerBuf64K()
	scanner.Buffer(scanBuf[:0], maxLineSize)
	scanner.Split(newBoundedSSESplit(s.antigravitySSEConfig(), maxLineSize, nil))

	queueBudget := newSSEQueueBudget(s.antigravitySSEConfig())
	events := make(chan antigravityCompatScanEvent, 16)
	done := make(chan struct{})
	go func() {
		defer putSSEScannerBuf64K(scanBuf)
		defer close(events)
		send := func(event antigravityCompatScanEvent) bool {
			if !queueBudget.acquire(len(event.line), done) {
				return false
			}
			select {
			case events <- event:
				return true
			case <-done:
				queueBudget.release(len(event.line))
				return false
			}
		}
		for scanner.Scan() {
			if !send(antigravityCompatScanEvent{line: scanner.Text()}) {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			send(antigravityCompatScanEvent{err: err})
		}
	}()
	return events, func() { close(done) }, maxLineSize, queueBudget
}

func (s *AntigravityGatewayService) antigravityCompatStreamTimeout() time.Duration {
	if s.settingService == nil || s.settingService.cfg == nil {
		return 0
	}
	return time.Duration(s.settingService.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
}

func (s *AntigravityGatewayService) antigravityCompatPreContentKeepaliveInterval() time.Duration {
	interval := antigravityCompatPreContentKeepaliveInterval
	if s.settingService != nil && s.settingService.cfg != nil {
		configured := time.Duration(s.settingService.cfg.Gateway.StreamKeepaliveInterval) * time.Second
		if configured > 0 && configured < interval {
			interval = configured
		}
	}
	return interval
}

func (s *AntigravityGatewayService) antigravityCompatPreContentMaxWait() time.Duration {
	if timeout := s.antigravityCompatStreamTimeout(); timeout > antigravityCompatPreContentMaxWait {
		return timeout
	}
	return antigravityCompatPreContentMaxWait
}

func (s *AntigravityGatewayService) newAntigravityCompatKeepaliveTicker() (*time.Ticker, <-chan time.Time) {
	if s.settingService == nil || s.settingService.cfg == nil {
		return nil, nil
	}
	interval := time.Duration(s.settingService.cfg.Gateway.StreamKeepaliveInterval) * time.Second
	if interval <= 0 {
		return nil, nil
	}
	ticker := time.NewTicker(interval)
	return ticker, ticker.C
}

func newAntigravityCompatTimer(timeout time.Duration) (*time.Timer, <-chan time.Time) {
	if timeout <= 0 {
		return nil, nil
	}
	timer := time.NewTimer(timeout)
	return timer, timer.C
}

func resetAntigravityCompatTimer(timer *time.Timer, timeout time.Duration) {
	if timer == nil {
		return
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(timeout)
}

func (s *AntigravityGatewayService) handleAntigravityCompatReadError(
	c *gin.Context,
	session *antigravityCompatStreamSession,
	err error,
	maxLineSize int,
	prefix string,
) (*antigravityStreamResult, error) {
	if !session.hasMeaningfulData() && !session.writer.Disconnected() {
		if session.preContentKeepaliveSent {
			writeAntigravityCompatStreamError(c, session.adapter, session.writer, "stream_read_error")
			return session.collectResult(false), fmt.Errorf("stream read error: %w", err)
		}
		return nil, antigravityCompatEmptyStreamError()
	}
	if disconnect, handled := handleStreamReadError(err, session.writer.Disconnected(), prefix); handled {
		return session.collectResult(disconnect), nil
	}
	if errors.Is(err, bufio.ErrTooLong) {
		logger.LegacyPrintf("service.antigravity_gateway", "SSE line too long (%s): max_size=%d error=%v", prefix, maxLineSize, err)
		writeAntigravityCompatStreamError(c, session.adapter, session.writer, "response_too_large")
		return session.result(false), err
	}
	writeAntigravityCompatStreamError(c, session.adapter, session.writer, "stream_read_error")
	return nil, fmt.Errorf("stream read error: %w", err)
}

func writeAntigravityCompatStreamError(
	c *gin.Context,
	adapter antigravityCompatStreamAdapter,
	writer *antigravityClientWriter,
	reason string,
) {
	adapter.WriteError(writer, reason)
	MarkResponseCommitted(c)
}

func antigravityCompatEmptyStreamError() error {
	logger.LegacyPrintf("service.antigravity_gateway", "Empty Antigravity compatibility stream, triggering failover")
	return &UpstreamFailoverError{
		StatusCode:             http.StatusBadGateway,
		ResponseBody:           []byte(`{"error":"empty stream response from upstream"}`),
		RetryableOnSameAccount: true,
		RequestScopedTransient: true,
	}
}

func (s *AntigravityGatewayService) handleChatCompletionsStreamingFromAntigravity(
	c *gin.Context,
	resp *http.Response,
	startTime time.Time,
	originalModel string,
	includeUsage bool,
) (*antigravityStreamResult, error) {
	return s.handleAntigravityCompatStreamAfterHeaders(
		c,
		resp,
		startTime,
		originalModel,
		newAntigravityChatStreamAdapter(originalModel, includeUsage),
		"antigravity chat completions stream",
	)
}

func (s *AntigravityGatewayService) handleResponsesStreamingFromAntigravity(
	c *gin.Context,
	resp *http.Response,
	startTime time.Time,
	originalModel string,
) (*antigravityStreamResult, error) {
	return s.handleAntigravityCompatStreamAfterHeaders(
		c,
		resp,
		startTime,
		originalModel,
		newAntigravityResponsesStreamAdapter(originalModel),
		"antigravity responses stream",
	)
}
