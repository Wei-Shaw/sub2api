package service

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

const (
	maxOpenAIConcatenatedJSONDocuments = 16
	maxOpenAIConcatenatedJSONBytes     = 16 * 1024 * 1024
)

// splitOpenAIConcatenatedJSONDocuments recognizes the narrow corruption shape
// produced when multiple complete Responses events arrive in one transport
// message. Other malformed payloads are left untouched for normal error paths.
func splitOpenAIConcatenatedJSONDocuments(payload []byte) ([][]byte, bool) {
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || len(payload) > maxOpenAIConcatenatedJSONBytes || json.Valid(payload) {
		return nil, false
	}

	decoder := json.NewDecoder(bytes.NewReader(payload))
	documents := make([][]byte, 0, 2)
	for {
		var raw json.RawMessage
		err := decoder.Decode(&raw)
		if err != nil {
			if err == io.EOF && len(documents) > 1 {
				return documents, true
			}
			return nil, false
		}
		raw = bytes.TrimSpace(raw)
		var envelope struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return nil, false
		}
		eventType := strings.TrimSpace(envelope.Type)
		if eventType == "" || strings.ContainsAny(eventType, "\r\n") {
			return nil, false
		}
		if len(documents) == maxOpenAIConcatenatedJSONDocuments {
			return nil, false
		}
		documents = append(documents, raw)
	}
}

type openAISSEJSONDocumentScanner struct {
	scanner       *bufio.Scanner
	pending       []string
	current       string
	buffered      []string
	inEvent       bool
	joinErrorData bool
	eventName     string
}

func newOpenAISSEJSONDocumentScanner(scanner *bufio.Scanner) *openAISSEJSONDocumentScanner {
	return &openAISSEJSONDocumentScanner{scanner: scanner}
}

// Some relays use an empty data field as a heartbeat. JSON clients try to
// decode it, even when the event is named "keepalive". Look ahead only for
// these prefixes because a blank line inside a multiline payload is legitimate.
// Pass through oversized prefixes and explicitly typed responses/errors.
func (s *openAISSEJSONDocumentScanner) nextLine() (string, bool) {
	if len(s.buffered) > 0 {
		line := s.buffered[0]
		s.buffered[0] = ""
		s.buffered = s.buffered[1:]
		return line, true
	}
	const maxPrefixBytes = 8 * 1024
	const maxPrefixLines = 16
	var prefix []string
	size := 0
	sawEmpty := false
	for s.scanner.Scan() {
		line := s.scanner.Text()
		if !s.inEvent {
			if line == "" && sawEmpty {
				prefix = prefix[:0]
				size, sawEmpty = 0, false
				continue
			}
			if len(prefix) < maxPrefixLines && size+len(line) <= maxPrefixBytes {
				data, isData := extractOpenAISSEDataLine(line)
				empty := (isData && data == "") || line == "data"
				event, _ := extractOpenAISSEEventLine(line)
				if empty || event == "keepalive" || event == "ping" || event == "message" ||
					(len(prefix) > 0 && strings.HasPrefix(line, ":")) ||
					strings.HasPrefix(line, "id:") || strings.HasPrefix(line, "retry:") {
					sawEmpty = sawEmpty || empty
					size += len(line)
					prefix = append(prefix, line)
					continue
				}
			}
		}
		s.inEvent = line != "" && (s.inEvent || !strings.HasPrefix(line, ":"))
		if len(prefix) == 0 {
			return line, true
		}
		s.buffered = append(prefix[1:], line)
		return prefix[0], true
	}
	if len(prefix) > 0 && !sawEmpty {
		s.buffered = prefix[1:]
		return prefix[0], true
	}
	return "", false
}

func (s *openAISSEJSONDocumentScanner) Scan() bool {
	if len(s.pending) > 0 {
		s.current = s.pending[0]
		s.pending = s.pending[1:]
		return true
	}
	if s.scanner == nil {
		return false
	}
	line, ok := s.nextLine()
	if !ok {
		return false
	}

	if s.joinErrorData {
		if name, ok := extractOpenAISSEEventLine(line); ok {
			s.eventName = name
		} else if line == "" {
			s.eventName = ""
		}
	}
	data, ok := extractOpenAISSEDataLine(line)
	if !ok {
		s.current = line
		return true
	}
	if len(data) > maxOpenAIConcatenatedJSONBytes || json.Valid([]byte(data)) {
		s.current = line
		return true
	}
	documents, repaired := splitOpenAIConcatenatedJSONDocuments([]byte(data))
	if !repaired {
		// A JSON document may span several SSE data fields. The underlying
		// split function already bounds the size and line count of one event.
		if s.joinErrorData && (s.eventName == "error" || s.eventName == "response.failed" || strings.HasPrefix(strings.TrimSpace(data), "{")) {
			return s.readContinuedData(line, data)
		}
		s.current = line
		return true
	}

	expanded := make([]string, 0, len(documents)*3)
	for i, document := range documents {
		if i > 0 {
			var envelope struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(document, &envelope)
			expanded = append(expanded, "event: "+strings.TrimSpace(envelope.Type))
		}
		expanded = append(expanded, "data: "+string(document), "")
	}
	s.current = expanded[0]
	s.pending = expanded[1:]
	s.inEvent = false
	return true
}

func (s *openAISSEJSONDocumentScanner) readContinuedData(firstLine, firstData string) bool {
	eventName := s.eventName
	lines := []string{firstLine}
	fields := []string{firstData}
	var metadata []string
	for s.scanner.Scan() {
		line := s.scanner.Text()
		lines = append(lines, line)
		if line == "" {
			s.eventName = ""
			s.inEvent = false
			break
		}
		if data, ok := extractOpenAISSEDataLine(line); ok {
			fields = append(fields, data)
		} else {
			metadata = append(metadata, line)
			if name, ok := extractOpenAISSEEventLine(line); ok {
				eventName = name
			}
		}
	}
	if s.scanner.Err() != nil {
		return false
	}
	var compact bytes.Buffer
	if len(fields) > 1 && json.Compact(&compact, []byte(strings.Join(fields, "\n"))) == nil {
		// Only join errors for classification. Rewriting other multiline events
		// would make them eligible for single-line terminal output repair.
		switch effectiveOpenAISSEEventType(compact.Bytes(), eventName) {
		case "error", "response.failed":
			terminated := lines[len(lines)-1] == ""
			payload := openAICompatPayloadWithEventType(compact.String(), eventName)
			lines = append(metadata, "data: "+payload)
			if terminated {
				lines = append(lines, "")
			}
		}
	}
	s.current, s.pending = lines[0], lines[1:]
	return true
}

func (s *openAISSEJSONDocumentScanner) Text() string {
	return s.current
}

func (s *openAISSEJSONDocumentScanner) Err() error {
	if s.scanner == nil {
		return nil
	}
	return s.scanner.Err()
}
