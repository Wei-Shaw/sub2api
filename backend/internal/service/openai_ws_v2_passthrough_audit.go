package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	coderws "github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

const (
	openAIWSPassthroughAuditMaxPendingItems = 128
	openAIWSPassthroughAuditMaxPendingBytes = 4 << 20
)

type pendingWSAuditItem struct {
	id             string
	raw            json.RawMessage
	hasInlineImage bool
	auditedModel   string
	imageEnvelope  []byte
}

func (i pendingWSAuditItem) bufferedBytes() int {
	return len(i.raw) + len(i.imageEnvelope)
}

type openAIWSAuditMergedPayload struct {
	Type         string            `json:"type"`
	Instructions json.RawMessage   `json:"instructions,omitempty"`
	Input        []json.RawMessage `json:"input,omitempty"`
}

// openAIWSPassthroughAuditBuffer tracks connection-scoped session instructions
// and uncommitted conversation items so staged WebSocket frames are audited
// together before reaching upstream.
type openAIWSPassthroughAuditBuffer struct {
	mu sync.Mutex

	maxPendingItems int
	maxPendingBytes int

	sessionInstructions json.RawMessage
	pendingSessionClear bool
	pendingItems        []pendingWSAuditItem
	pendingItemsBytes   int
}

func newOpenAIWSPassthroughAuditBuffer() *openAIWSPassthroughAuditBuffer {
	return &openAIWSPassthroughAuditBuffer{
		maxPendingItems: openAIWSPassthroughAuditMaxPendingItems,
		maxPendingBytes: openAIWSPassthroughAuditMaxPendingBytes,
	}
}

func (b *openAIWSPassthroughAuditBuffer) hasState() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.hasStateLocked()
}

func (b *openAIWSPassthroughAuditBuffer) hasStateLocked() bool {
	return len(b.pendingItems) > 0 || len(b.sessionInstructions) > 0
}

func (b *openAIWSPassthroughAuditBuffer) clearPendingItems() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pendingItems = nil
	b.pendingItemsBytes = 0
}

func (b *openAIWSPassthroughAuditBuffer) confirmDeletedItem(itemID string) {
	if b == nil {
		return
	}
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pendingItems) == 0 {
		return
	}
	dst := b.pendingItems[:0]
	for _, item := range b.pendingItems {
		if item.id == itemID {
			b.pendingItemsBytes -= item.bufferedBytes()
			continue
		}
		dst = append(dst, item)
	}
	clear(b.pendingItems[len(dst):])
	if len(dst) == 0 {
		b.pendingItems = nil
		b.pendingItemsBytes = 0
		return
	}
	b.pendingItems = dst
}

func (b *openAIWSPassthroughAuditBuffer) confirmSessionUpdated(payload []byte) {
	if b == nil || len(payload) == 0 {
		return
	}
	sessionRes := gjson.GetBytes(payload, "session")
	if !sessionRes.Exists() || !sessionRes.IsObject() {
		return
	}
	if isNonEmptyJSONInstruction(sessionRes.Get("instructions")) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pendingSessionClear {
		b.sessionInstructions = nil
		b.pendingSessionClear = false
	}
}

func (b *openAIWSPassthroughAuditBuffer) checkAppendBoundsLocked(newItems []pendingWSAuditItem) error {
	if len(b.pendingItems)+len(newItems) > b.maxPendingItems {
		return NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "websocket audit buffer item limit exceeded", nil)
	}
	totalBytes := len(b.sessionInstructions) + b.pendingItemsBytes
	for _, item := range newItems {
		totalBytes += item.bufferedBytes()
	}
	if totalBytes > b.maxPendingBytes {
		return NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "websocket audit buffer size limit exceeded", nil)
	}
	return nil
}

func (b *openAIWSPassthroughAuditBuffer) checkSessionInstructionsBoundsLocked(newInstructions json.RawMessage) error {
	if len(newInstructions)+b.pendingItemsBytes > b.maxPendingBytes {
		return NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "websocket audit buffer size limit exceeded", nil)
	}
	return nil
}

func (b *openAIWSPassthroughAuditBuffer) appendItemsLocked(items []pendingWSAuditItem) {
	for _, item := range items {
		copied := pendingWSAuditItem{
			id:             item.id,
			raw:            append(json.RawMessage(nil), item.raw...),
			hasInlineImage: item.hasInlineImage,
			auditedModel:   item.auditedModel,
		}
		if len(item.imageEnvelope) > 0 {
			copied.imageEnvelope = append([]byte(nil), item.imageEnvelope...)
		}
		b.pendingItems = append(b.pendingItems, copied)
		b.pendingItemsBytes += copied.bufferedBytes()
	}
}

func (b *openAIWSPassthroughAuditBuffer) handleClientFrame(
	eventType string,
	turnNo int,
	rawPayload []byte,
	effectiveModel string,
	beforeClientFrame func(turn int, payload []byte, auditAll bool, originalModel string) error,
) error {
	if b == nil {
		return nil
	}
	if len(rawPayload) > 0 && !gjson.ValidBytes(rawPayload) {
		return NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "invalid websocket request payload", errors.New("invalid json"))
	}
	switch eventType {
	case "conversation.item.create", "response.append":
		newItems, strippedImage := extractPendingWSAuditItems(eventType, rawPayload)
		b.mu.Lock()
		if err := b.checkAppendBoundsLocked(newItems); err != nil {
			b.mu.Unlock()
			return err
		}
		if strippedImage && len(newItems) > 0 {
			newItems[0].hasInlineImage = true
			newItems[0].auditedModel = normalizeWSAuditModel(effectiveModel)
			rawItemsBytes := 0
			for _, item := range newItems {
				rawItemsBytes += len(item.raw)
			}
			if len(b.sessionInstructions)+b.pendingItemsBytes+rawItemsBytes+len(rawPayload) <= b.maxPendingBytes {
				newItems[0].imageEnvelope = append([]byte(nil), rawPayload...)
			}
		}
		hasState := b.hasStateLocked()
		var combinedPayload []byte
		var combinedErr error
		if len(newItems) > 0 {
			combinedPayload, combinedErr = b.buildCombinedAuditPayloadLocked(b.sessionInstructions, newItems)
		}
		b.mu.Unlock()
		if combinedErr != nil {
			return combinedErr
		}
		if beforeClientFrame != nil {
			if len(newItems) == 0 {
				if err := beforeClientFrame(turnNo, nil, false, effectiveModel); err != nil {
					return err
				}
			} else {
				if strippedImage {
					if err := beforeClientFrame(turnNo, rawPayload, true, effectiveModel); err != nil {
						return err
					}
				}
				if !strippedImage || hasState || len(newItems) > 1 {
					if err := beforeClientFrame(turnNo, combinedPayload, true, effectiveModel); err != nil {
						return err
					}
				}
			}
		}
		if len(newItems) > 0 {
			b.mu.Lock()
			b.appendItemsLocked(newItems)
			b.mu.Unlock()
		}
		return nil
	case "session.update":
		newInstructions, hasExplicitClear, nonEmpty := extractSessionUpdateInstructions(rawPayload)
		if nonEmpty {
			b.mu.Lock()
			if err := b.checkSessionInstructionsBoundsLocked(newInstructions); err != nil {
				b.mu.Unlock()
				return err
			}
			combinedPayload, combinedErr := b.buildCombinedAuditPayloadLocked(newInstructions, nil)
			b.mu.Unlock()
			if combinedErr != nil {
				return combinedErr
			}
			if beforeClientFrame != nil {
				if err := beforeClientFrame(turnNo, combinedPayload, true, effectiveModel); err != nil {
					return err
				}
			}
			b.mu.Lock()
			b.sessionInstructions = append(json.RawMessage(nil), newInstructions...)
			b.pendingSessionClear = false
			b.mu.Unlock()
			return nil
		}
		if beforeClientFrame != nil {
			if err := beforeClientFrame(turnNo, nil, false, effectiveModel); err != nil {
				return err
			}
		}
		if hasExplicitClear {
			b.mu.Lock()
			b.pendingSessionClear = true
			b.mu.Unlock()
		}
		return nil
	default:
		if beforeClientFrame != nil {
			if err := beforeClientFrame(turnNo, nil, false, effectiveModel); err != nil {
				return err
			}
		}
		return nil
	}
}

func (b *openAIWSPassthroughAuditBuffer) auditPendingImagesForModel(
	turnNo int,
	targetModel string,
	beforeClientFrame func(turn int, payload []byte, auditAll bool, originalModel string) error,
) error {
	if b == nil || beforeClientFrame == nil {
		return nil
	}
	normalizedTarget := normalizeWSAuditModel(targetModel)
	type pendingImageAudit struct {
		envelope   []byte
		unretained bool
	}
	b.mu.Lock()
	var toAudit []pendingImageAudit
	for _, item := range b.pendingItems {
		if !item.hasInlineImage || item.auditedModel == normalizedTarget {
			continue
		}
		if len(item.imageEnvelope) == 0 {
			toAudit = append(toAudit, pendingImageAudit{unretained: true})
			continue
		}
		toAudit = append(toAudit, pendingImageAudit{
			envelope: append([]byte(nil), item.imageEnvelope...),
		})
	}
	b.mu.Unlock()

	for _, candidate := range toAudit {
		if candidate.unretained {
			return NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "cannot switch model with oversized pending media", nil)
		}
		if err := beforeClientFrame(turnNo, candidate.envelope, true, targetModel); err != nil {
			return err
		}
	}
	if len(toAudit) > 0 {
		b.mu.Lock()
		for i := range b.pendingItems {
			if b.pendingItems[i].hasInlineImage && len(b.pendingItems[i].imageEnvelope) > 0 {
				b.pendingItems[i].auditedModel = normalizedTarget
			}
		}
		b.mu.Unlock()
	}
	return nil
}

func (b *openAIWSPassthroughAuditBuffer) buildCombinedAuditPayloadLocked(instructions json.RawMessage, extraItems []pendingWSAuditItem) ([]byte, error) {
	items := make([]json.RawMessage, 0, len(b.pendingItems)+len(extraItems))
	for _, item := range b.pendingItems {
		items = append(items, item.raw)
	}
	for _, item := range extraItems {
		items = append(items, item.raw)
	}
	return json.Marshal(openAIWSAuditMergedPayload{
		Type:         "response.create",
		Instructions: instructions,
		Input:        items,
	})
}

func (b *openAIWSPassthroughAuditBuffer) buildResponseCreateAuditPayload(wirePayload []byte) ([]byte, bool, error) {
	if b == nil {
		return wirePayload, false, nil
	}
	b.mu.Lock()
	if !b.hasStateLocked() {
		b.mu.Unlock()
		return wirePayload, false, nil
	}
	if !gjson.ValidBytes(wirePayload) {
		b.mu.Unlock()
		return wirePayload, false, nil
	}
	sessionInstr := append(json.RawMessage(nil), b.sessionInstructions...)
	items := make([]json.RawMessage, 0, len(b.pendingItems)+2)
	for _, item := range b.pendingItems {
		items = append(items, item.raw)
	}
	b.mu.Unlock()

	frameInstr := extractRawInstructionField(wirePayload, "instructions")
	respInstr := extractRawInstructionField(wirePayload, "response.instructions")
	mergedInstructions := mergeInstructionValues(sessionInstr, frameInstr, respInstr)

	items = appendRawResponsesInput(items, gjson.GetBytes(wirePayload, "input"))
	items = appendRawResponsesInput(items, gjson.GetBytes(wirePayload, "response.input"))

	encoded, err := json.Marshal(openAIWSAuditMergedPayload{
		Type:         "response.create",
		Instructions: mergedInstructions,
		Input:        items,
	})
	if err != nil {
		return nil, false, err
	}
	return encoded, true, nil
}

func isOutOfBandResponseCreate(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(gjson.GetBytes(payload, "conversation").String()), "none") ||
		strings.EqualFold(strings.TrimSpace(gjson.GetBytes(payload, "response.conversation").String()), "none")
}

func normalizeWSAuditModel(model string) string {
	return strings.ToLower(strings.TrimSpace(model))
}

func extractPendingWSAuditItems(eventType string, payload []byte) ([]pendingWSAuditItem, bool) {
	var items []pendingWSAuditItem
	var strippedImage bool
	appendFromResult := func(res gjson.Result) {
		if !res.Exists() || res.Type == gjson.Null {
			return
		}
		switch {
		case res.IsArray():
			res.ForEach(func(_, elem gjson.Result) bool {
				if elem.Type == gjson.Null {
					return true
				}
				item, stripped := buildPendingWSAuditItem(elem)
				if len(item.raw) > 0 {
					items = append(items, item)
				}
				strippedImage = strippedImage || stripped
				return true
			})
		default:
			item, stripped := buildPendingWSAuditItem(res)
			if len(item.raw) > 0 {
				items = append(items, item)
			}
			strippedImage = strippedImage || stripped
		}
	}
	if eventType == "response.append" {
		appendFromResult(gjson.GetBytes(payload, "input"))
	}
	appendFromResult(gjson.GetBytes(payload, "item"))
	return items, strippedImage
}

func buildPendingWSAuditItem(res gjson.Result) (pendingWSAuditItem, bool) {
	switch {
	case res.IsObject():
		id := strings.TrimSpace(res.Get("id").String())
		sanitized, stripped := stripOpenAIWSBinaryMediaForAudit([]byte(res.Raw))
		return pendingWSAuditItem{id: id, raw: sanitized}, stripped
	case res.Type == gjson.String:
		if strings.TrimSpace(res.String()) == "" {
			return pendingWSAuditItem{}, false
		}
		return pendingWSAuditItem{raw: compactJSONRaw([]byte(res.Raw))}, false
	default:
		return pendingWSAuditItem{}, false
	}
}

func extractSessionUpdateInstructions(payload []byte) (raw json.RawMessage, hasExplicitSessionClear bool, nonEmpty bool) {
	topRes := gjson.GetBytes(payload, "instructions")
	sessionRes := gjson.GetBytes(payload, "session.instructions")
	var topRaw, sessionRaw json.RawMessage
	if isNonEmptyJSONInstruction(topRes) {
		topRaw = compactJSONRaw([]byte(topRes.Raw))
	}
	if isNonEmptyJSONInstruction(sessionRes) {
		sessionRaw = compactJSONRaw([]byte(sessionRes.Raw))
	}
	merged := mergeInstructionValues(topRaw, sessionRaw)
	if len(merged) > 0 {
		return merged, false, true
	}
	// Only an explicit empty string at session.instructions requests clearing
	// session-level instructions; top-level keys or null values are ignored.
	hasExplicitSessionClear = sessionRes.Exists() && sessionRes.Type == gjson.String && strings.TrimSpace(sessionRes.String()) == ""
	return nil, hasExplicitSessionClear, false
}

func extractRawInstructionField(payload []byte, path string) json.RawMessage {
	res := gjson.GetBytes(payload, path)
	if !isNonEmptyJSONInstruction(res) {
		return nil
	}
	return compactJSONRaw([]byte(res.Raw))
}

func isNonEmptyJSONInstruction(res gjson.Result) bool {
	if !res.Exists() || res.Type == gjson.Null {
		return false
	}
	switch {
	case res.Type == gjson.String:
		return strings.TrimSpace(res.String()) != ""
	case res.IsArray():
		return len(res.Array()) > 0
	case res.IsObject():
		return len(res.Map()) > 0
	default:
		return false
	}
}

func mergeInstructionValues(values ...json.RawMessage) json.RawMessage {
	nonEmpty := make([]json.RawMessage, 0, len(values))
	for _, value := range values {
		if len(value) > 0 {
			nonEmpty = append(nonEmpty, value)
		}
	}
	if len(nonEmpty) == 0 {
		return nil
	}
	if len(nonEmpty) == 1 {
		return nonEmpty[0]
	}
	flattened := make([]json.RawMessage, 0, len(nonEmpty))
	for _, raw := range nonEmpty {
		res := gjson.ParseBytes(raw)
		if res.IsArray() {
			res.ForEach(func(_, child gjson.Result) bool {
				if len(child.Raw) > 0 {
					flattened = append(flattened, compactJSONRaw([]byte(child.Raw)))
				}
				return true
			})
		} else {
			flattened = append(flattened, raw)
		}
	}
	encoded, err := json.Marshal(flattened)
	if err != nil {
		return nonEmpty[0]
	}
	return json.RawMessage(encoded)
}

func appendRawResponsesInput(dst []json.RawMessage, res gjson.Result) []json.RawMessage {
	if !res.Exists() || res.Type == gjson.Null {
		return dst
	}
	switch {
	case res.IsArray():
		res.ForEach(func(_, elem gjson.Result) bool {
			if elem.Type != gjson.Null && len(elem.Raw) > 0 {
				dst = append(dst, compactJSONRaw([]byte(elem.Raw)))
			}
			return true
		})
	case res.Type == gjson.String:
		if strings.TrimSpace(res.String()) != "" {
			dst = append(dst, compactJSONRaw([]byte(res.Raw)))
		}
	case res.IsObject():
		dst = append(dst, compactJSONRaw([]byte(res.Raw)))
	}
	return dst
}

func stripOpenAIWSBinaryMediaForAudit(raw []byte) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	if !bytesContainsAnyMediaHint(trimmed) {
		return compactJSONRaw(trimmed), false
	}
	var doc any
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return compactJSONRaw(trimmed), false
	}
	changed, strippedImage := stripBinaryMediaValue(doc)
	if !changed {
		return compactJSONRaw(trimmed), false
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return compactJSONRaw(trimmed), strippedImage
	}
	return json.RawMessage(encoded), strippedImage
}

var (
	wsAuditMediaHintAudio  = []byte("audio")
	wsAuditMediaHintImage  = []byte("image")
	wsAuditMediaHintData   = []byte("data:")
	wsAuditMediaHintBase64 = []byte("base64")
)

func bytesContainsAnyMediaHint(b []byte) bool {
	return containsASCIIFold(b, wsAuditMediaHintAudio) ||
		containsASCIIFold(b, wsAuditMediaHintImage) ||
		containsASCIIFold(b, wsAuditMediaHintData) ||
		containsASCIIFold(b, wsAuditMediaHintBase64)
}

func stripBinaryMediaValue(v any) (changed bool, strippedImage bool) {
	switch typed := v.(type) {
	case []any:
		for _, elem := range typed {
			c, si := stripBinaryMediaValue(elem)
			changed = changed || c
			strippedImage = strippedImage || si
		}
	case map[string]any:
		typeName := strings.ToLower(strings.TrimSpace(mapStringField(typed, "type")))
		switch typeName {
		case "input_audio", "audio":
			if deleteNonEmptyStringKey(typed, "audio") {
				changed = true
			}
			if deleteNonEmptyStringKey(typed, "data") {
				changed = true
			}
			if nested, ok := typed["input_audio"].(map[string]any); ok {
				if deleteNonEmptyStringKey(nested, "data") {
					changed = true
				}
			}
		case "input_image", "image_url", "image", "computer_screenshot":
			if stripDataURIKey(typed, "image_url") {
				changed, strippedImage = true, true
			}
			if nested, ok := typed["image_url"].(map[string]any); ok {
				if stripDataURIKey(nested, "url") {
					changed, strippedImage = true, true
				}
			}
			if stripDataURIKey(typed, "url") {
				changed, strippedImage = true, true
			}
			if deleteNonEmptyStringKey(typed, "data") {
				changed, strippedImage = true, true
			}
			if deleteNonEmptyStringKey(typed, "base64") {
				changed, strippedImage = true, true
			}
			if src, ok := typed["source"].(map[string]any); ok {
				if deleteNonEmptyStringKey(src, "data") {
					changed, strippedImage = true, true
				}
				if stripDataURIKey(src, "url") {
					changed, strippedImage = true, true
				}
			}
		default:
			if stripDataURIKey(typed, "image_url") {
				changed, strippedImage = true, true
			}
			if nested, ok := typed["image_url"].(map[string]any); ok {
				if stripDataURIKey(nested, "url") {
					changed, strippedImage = true, true
				}
			}
			if nested, ok := typed["input_audio"].(map[string]any); ok {
				if deleteNonEmptyStringKey(nested, "data") {
					changed = true
				}
			}
		}
		for _, child := range typed {
			c, si := stripBinaryMediaValue(child)
			changed = changed || c
			strippedImage = strippedImage || si
		}
	}
	return changed, strippedImage
}

func mapStringField(m map[string]any, key string) string {
	text, _ := m[key].(string)
	return text
}

func deleteNonEmptyStringKey(m map[string]any, key string) bool {
	if s, ok := m[key].(string); ok && strings.TrimSpace(s) != "" {
		delete(m, key)
		return true
	}
	return false
}

func stripDataURIKey(m map[string]any, key string) bool {
	s, ok := m[key].(string)
	if !ok {
		return false
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "data:") {
		delete(m, key)
		return true
	}
	return false
}

func compactJSONRaw(raw []byte) json.RawMessage {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return append(json.RawMessage(nil), bytes.TrimSpace(raw)...)
	}
	return json.RawMessage(buf.Bytes())
}
