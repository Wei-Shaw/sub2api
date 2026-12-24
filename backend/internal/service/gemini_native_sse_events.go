package service

import "strings"

// geminiNativeSSEEvents decodes events for native response diagnostics without
// changing the forwarded bytes. Input is a complete physical LF-delimited line
// (or the final unterminated line) from boundedSSELineReader, not arbitrary
// network chunks. That reader bounds allocations before this buffer grows.
type geminiNativeSSEEvents struct {
	started bool
	data    strings.Builder
}

func (s *geminiNativeSSEEvents) observeWireLine(wire string, emit func(string)) {
	if !s.started {
		s.started = true
		// SSE permits one UTF-8 BOM at the very beginning of the stream only.
		wire = strings.TrimPrefix(wire, "\ufeff")
	}
	for len(wire) > 0 {
		end := strings.IndexAny(wire, "\r\n")
		if end < 0 {
			s.observeLine(wire, emit)
			return
		}
		s.observeLine(wire[:end], emit)
		ending := wire[end]
		wire = wire[end+1:]
		if ending == '\r' {
			// CRLF is one line ending; standalone CR and LF also end a line.
			wire = strings.TrimPrefix(wire, "\n")
		}
	}
}

func (s *geminiNativeSSEEvents) observeLine(line string, emit func(string)) {
	if line == "" {
		s.flush(emit)
	} else if strings.HasPrefix(line, "data:") {
		_, _ = s.data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		_ = s.data.WriteByte('\n')
	} else if line == "data" {
		_ = s.data.WriteByte('\n')
	}
}

func (s *geminiNativeSSEEvents) hasPending() bool {
	payload := strings.TrimSpace(s.data.String())
	return payload != "" && payload != "[DONE]"
}

func (s *geminiNativeSSEEvents) flush(emit func(string)) {
	payload := strings.TrimSpace(s.data.String())
	s.data.Reset()
	if payload != "" && payload != "[DONE]" {
		emit(payload)
	}
}
