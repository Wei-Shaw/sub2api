package typesafe

import (
	"encoding/json"
	"strings"
)

// ValidationError is the safe subset of a System One 422 detail entry. In
// particular, input and ctx can contain request bodies or inline images.
type ValidationError struct {
	Location []string `json:"loc"`
	Message  string   `json:"msg"`
	Type     string   `json:"type"`
}

func (e *ValidationError) Error() string {
	return strings.Join(e.Location, ".") + ": " + e.Message
}

func invalidField(message string, path ...string) *ValidationError {
	return &ValidationError{Location: append([]string{"body"}, path...), Message: message, Type: "value_error"}
}

func missingField(name string) *ValidationError {
	return &ValidationError{Location: []string{"body", name}, Message: "Field required", Type: "missing"}
}

// BadRequest matches the HTTPBadRequestError detail.message shape. Never use
// an upstream error body as the message.
func BadRequest(message string) map[string]any {
	if len(message) > 1024 {
		message = strings.ToValidUTF8(message[:1024], "") + "…"
	}
	return map[string]any{"detail": map[string]string{"message": message}}
}

// UpstreamValidationError retains a field path without trusting provider
// messages, input previews, credentials or arbitrary location components.
func UpstreamValidationError(raw, request []byte) *ValidationError {
	fallback := invalidField("Invalid System One request")
	var response struct {
		Detail []ValidationError `json:"detail"`
	}
	if len(raw) > 64<<10 || json.Unmarshal(raw, &response) != nil || len(response.Detail) == 0 {
		return fallback
	}
	entry := response.Detail[0]
	if entry.Type == "missing" {
		fallback.Type, fallback.Message = "missing", "Field required"
	}
	if len(entry.Location) == 0 || entry.Location[0] != "body" {
		return fallback
	}
	for i, part := range entry.Location[1:] {
		if i >= 5 {
			break
		}
		if i == 1 && entry.Location[1] == "questions" {
			var envelope struct {
				Questions map[string]json.RawMessage `json:"questions"`
			}
			if len(part) > 128 || json.Unmarshal(request, &envelope) != nil || envelope.Questions[part] == nil {
				break
			}
		} else {
			switch part {
			case "state", "questions", "model", "assets", "type", "instructions", "criteria", "box", "choice", "score", "noul":
			default:
				return fallback
			}
		}
		fallback.Location = append(fallback.Location, part)
	}
	return fallback
}
