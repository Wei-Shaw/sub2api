package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Capture only the candidate text, never the entire conversation or a gin
// context, for the asynchronous billing task. The label is independent.
type CodexPrediction struct {
	marked    bool
	candidate string
}

func InspectCodexPrediction(c *gin.Context, body []byte) CodexPrediction {
	p := CodexPrediction{marked: IsCodexComposerPredictionRequest(c, body)}
	if !p.marked || !gjson.ValidBytes(body) {
		return p
	}
	root := gjson.ParseBytes(body)
	if !unambiguousObject(root) {
		return p
	}
	var header string
	if c != nil && c.Request != nil {
		if len(c.Request.Header.Values(openAIWSTurnMetadataHeader)) > 1 {
			return p
		}
		header = c.GetHeader(openAIWSTurnMetadataHeader)
	}
	client := root.Get("client_metadata")
	if client.Exists() && !unambiguousObject(client) {
		return p
	}
	metadata := client.Get(openAIWSTurnMetadataHeader)
	if !strictPredictionMetadata(header) && !strictPredictionMetadata(metadata.String()) {
		return p
	}
	input := root.Get("input")
	if !input.IsArray() {
		return p
	}
	var last gjson.Result
	valid := true
	input.ForEach(func(_, item gjson.Result) bool {
		if !unambiguousObject(item) {
			valid = false
			return false
		}
		if item.Get("role").String() == "user" {
			last = item
		}
		return true
	})
	if !valid || !last.Exists() {
		return p
	}
	content := last.Get("content")
	if content.IsArray() {
		parts := content.Array()
		if len(parts) != 1 || !unambiguousObject(parts[0]) || parts[0].Get("type").String() != "input_text" {
			return p
		}
		content = parts[0].Get("text")
	}
	if content.Type == gjson.String && len(content.Str) <= predictionBodyLimit {
		p.candidate = strings.Clone(strings.TrimSpace(content.Str))
	}
	return p
}

// Different JSON decoders may disagree about duplicate keys. Fail closed.
func unambiguousObject(value gjson.Result) bool {
	if !value.IsObject() {
		return false
	}
	keys := make(map[string]bool)
	ok := true
	value.ForEach(func(k, _ gjson.Result) bool {
		if keys[k.Str] {
			ok = false
			return false
		}
		keys[k.Str] = true
		return true
	})
	return ok
}

func strictPredictionMetadata(raw string) bool {
	if !gjson.Valid(raw) {
		return false
	}
	meta := gjson.Parse(raw)
	if !unambiguousObject(meta) || meta.Get("thread_source").Str != openAICodexComposerPredictionsTag ||
		meta.Get("turn_trigger").Str != openAICodexComposerPredictionsTag {
		return false
	}
	for _, field := range []string{"prediction_source_thread_id", "prediction_source_turn_id", "prediction_trigger"} {
		if strings.TrimSpace(meta.Get(field).Str) == "" {
			return false
		}
	}
	return true
}

func (s *OpenAIGatewayService) waivePrediction(ctx context.Context, input *OpenAIRecordUsageInput) bool {
	p := input.ComposerPrediction
	if !p.marked || p.candidate == "" || input.CyberBlocked || !input.Account.IsOpenAIOAuth() ||
		input.APIKey.GroupID == nil || !s.settingService.GetFreeCodexComposerPredictions(ctx) {
		return false
	}
	lookup, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	entry := s.predictionConfigForGroup(lookup, *input.APIKey.GroupID)
	return entry.err == nil && entry.config != nil && entry.config.matches(p.candidate)
}

func (cfg *predictionConfig) matches(text string) bool {
	if prompt := strings.TrimSpace(cfg.PromptWithSchema); prompt != "" {
		return text == prompt
	}
	prompt := strings.TrimSpace(cfg.Prompt)
	if prompt == "" {
		return false
	}
	if text == prompt {
		return true
	}
	// The desktop serializes a nullable suggestion and appends a period.
	// A bare prefix check would also accept arbitrary instructions.
	suffix, ok := strings.CutPrefix(text, prompt)
	if !ok {
		return false
	}
	schema, ok := strings.CutPrefix(strings.TrimSpace(suffix), "Return only JSON matching this schema: ")
	if !ok {
		return false
	}
	schema = strings.TrimSuffix(schema, ".")
	if !json.Valid([]byte(schema)) {
		return false
	}
	root := gjson.Parse(schema)
	if !unambiguousObject(root) || root.Get("type").Str != "object" {
		return false
	}
	// Disallow free-form schema annotations and additional fields.
	for key := range root.Map() {
		switch key {
		case "type", "properties", "required", "additionalProperties":
		default:
			return false
		}
	}
	if v := root.Get("additionalProperties"); v.Exists() && v.Type != gjson.False {
		return false
	}
	if v := root.Get("required"); v.Exists() && (!v.IsArray() || len(v.Array()) != 1 || v.Get("0").Str != "suggestion") {
		return false
	}
	props := root.Get("properties")
	if !unambiguousObject(props) || len(props.Map()) != 1 {
		return false
	}
	suggestion := props.Get("suggestion")
	if !unambiguousObject(suggestion) || len(suggestion.Map()) != 1 {
		return false
	}
	typ := suggestion.Get("type")
	if typ.Str == "string" {
		return true
	}
	// Desktop 6710's Zod serializer emits a JSON Schema type union for
	// string().trim().nullable() instead of the older anyOf representation.
	if typ.IsArray() {
		types := typ.Array()
		return len(types) == 2 && types[0].Str == "string" && types[1].Str == "null"
	}
	variants := suggestion.Get("anyOf")
	if !variants.IsArray() || len(variants.Array()) != 2 {
		return false
	}
	for i, typ := range []string{"string", "null"} {
		v := variants.Array()[i]
		if !unambiguousObject(v) || len(v.Map()) != 1 || v.Get("type").Str != typ {
			return false
		}
	}
	return true
}
