package service

import (
	"errors"
	"strings"

	"github.com/tidwall/gjson"
)

var errInvalidResponsesDelta = errors.New("invalid upstream Responses delta")

// newBoundedSSESplit caps bytes and lines. Keep the header with the payload
// until validation so a rejected event cannot prefix the downstream error.
type responsesEvent struct {
	lines []string
	data  []string
	name  string
}

func (e *responsesEvent) add(line string) {
	e.lines = append(e.lines, line)
	switch {
	case line == "event":
		e.name = ""
	case line == "data":
		e.data = append(e.data, "")
	case strings.HasPrefix(line, "event:"):
		e.name = strings.TrimSpace(line[6:])
	case strings.HasPrefix(line, "data:"):
		e.data = append(e.data, strings.TrimPrefix(line[5:], " "))
	}
}

func (e *responsesEvent) reset() {
	clear(e.lines)
	clear(e.data)
	e.lines = e.lines[:0]
	e.data = e.data[:0]
	e.name = ""
}

func isResponsesDelta(name string) bool {
	return name == "response.output_text.delta" || name == "response.function_call_arguments.delta"
}

func (e *responsesEvent) payload() (string, bool) {
	data := strings.Join(e.data, "\n")
	if len(e.data) == 0 {
		return "", true
	}
	if !gjson.Valid(data) {
		// A truncated type may be invisible to a JSON path lookup.
		cut := isResponsesDelta(e.name) || isResponsesDelta(gjson.Get(data, "type").String()) ||
			strings.Contains(data, `"response.output_text.`) || strings.Contains(data, `"response.function_call_arguments.`)
		return data, !cut
	}
	if len(e.data) > 1 {
		// JSON line breaks outside strings are whitespace. Feed one document to
		// the existing routing, transformation and usage code, retaining comments.
		lines := e.lines[:0]
		for _, line := range e.lines {
			if line != "data" && !strings.HasPrefix(line, "data:") {
				lines = append(lines, line)
			}
		}
		clear(e.lines[len(lines):])
		e.lines = append(lines, "data: "+strings.ReplaceAll(data, "\n", " "))
	}
	return data, true
}
