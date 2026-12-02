package service

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func isOpenAIResponsesMessageRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "user", "assistant", "system", "developer":
		return true
	default:
		return false
	}
}

func isBlankOrNullOpenAIResponsesItemType(typeField gjson.Result) bool {
	if !typeField.Exists() || typeField.Type == gjson.Null {
		return true
	}
	return typeField.Type == gjson.String && strings.TrimSpace(typeField.Str) == ""
}

func needsOpenAIResponsesMessageTypeDefault(item gjson.Result) bool {
	if !item.IsObject() {
		return false
	}
	role := item.Get("role")
	if !role.Exists() || role.Type != gjson.String || !isOpenAIResponsesMessageRole(role.Str) {
		return false
	}
	return isBlankOrNullOpenAIResponsesItemType(item.Get("type"))
}

// normalizeOpenAIResponsesInputItemTypes backfills "type":"message" on
// OpenAI Responses EasyInputMessage items (items carrying a message role such
// as user/assistant/system/developer with an omitted, null, or blank type).
// OpenAI's spec allows omitting type on EasyInputMessage, while strict
// OpenAI-compatible upstreams reject missing item types with 400.
func normalizeOpenAIResponsesInputItemTypes(body []byte) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}
	root := parseRawJSONView(body)
	if !root.IsObject() || !gjson.ValidBytes(body) || !utf8.Valid(body) {
		return body, false, nil
	}
	if hasDuplicateJSONObjectKeys(root) {
		return normalizeOpenAIResponsesInputItemTypesDecoded(body)
	}

	input := root.Get("input")
	if !input.IsArray() {
		return body, false, nil
	}

	needsNormalization := false
	hasDupItemKeys := false
	input.ForEach(func(_, item gjson.Result) bool {
		if !item.IsObject() {
			return true
		}
		if hasDuplicateJSONObjectKeys(item) {
			hasDupItemKeys = true
			return false
		}
		if needsOpenAIResponsesMessageTypeDefault(item) {
			needsNormalization = true
		}
		return true
	})
	if hasDupItemKeys {
		return normalizeOpenAIResponsesInputItemTypesDecoded(body)
	}
	if !needsNormalization {
		return body, false, nil
	}

	rebuiltItems := make([]string, 0)
	var itemErr error
	index := 0
	input.ForEach(func(_, item gjson.Result) bool {
		if !needsOpenAIResponsesMessageTypeDefault(item) {
			rebuiltItems = append(rebuiltItems, item.Raw)
			index++
			return true
		}
		updated, err := sjson.SetBytes([]byte(item.Raw), "type", "message")
		if err != nil {
			itemErr = fmt.Errorf("set input.%d.type: %w", index, err)
			return false
		}
		rebuiltItems = append(rebuiltItems, string(updated))
		index++
		return true
	})
	if itemErr != nil {
		return nil, false, itemErr
	}
	return replaceOpenAIRawInput(body, input, rebuiltItems), true, nil
}

// Preserve Go encoding/json last-wins semantics when duplicate keys exist.
func normalizeOpenAIResponsesInputItemTypesDecoded(body []byte) ([]byte, bool, error) {
	var reqBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &reqBody); err != nil {
		return body, false, fmt.Errorf("normalize Responses input item types: %w", err)
	}
	items, ok := reqBody["input"].([]any)
	if !ok {
		return body, false, nil
	}

	changed := false
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		role, ok := item["role"].(string)
		if !ok || !isOpenAIResponsesMessageRole(role) {
			continue
		}
		rawType, hasType := item["type"]
		if !hasType || rawType == nil {
			item["type"] = "message"
			changed = true
			continue
		}
		if typ, ok := rawType.(string); ok && strings.TrimSpace(typ) == "" {
			item["type"] = "message"
			changed = true
		}
	}
	if !changed {
		return body, false, nil
	}
	normalized, err := marshalOpenAIUpstreamJSON(reqBody)
	if err != nil {
		return body, false, fmt.Errorf("serialize normalized Responses input item types: %w", err)
	}
	return normalized, true, nil
}
