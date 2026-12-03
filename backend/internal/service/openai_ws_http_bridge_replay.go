package service

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/tidwall/gjson"
)

var ErrResponsesWSReplayTooLarge = errors.New("responses websocket replay input exceeds history limit")
var ErrResponsesWSReplayMissingToolCall = errors.New("responses websocket replay does not cover all tool outputs")

// PrepareResponsesWSReplay reuses the ingress replay merge and tool-pairing
// checks for a Responses HTTP request. The returned input items are immutable.
func PrepareResponsesWSReplay(
	payload []byte, history []json.RawMessage, continuing bool, limit int, reserve func(int) bool,
) ([]byte, []json.RawMessage, error) {
	input := gjson.Get(openAIWSPayloadStringView(payload), "input")
	if !ResponsesWSBridgeReplayInputFits(payload, limit) {
		return payload, nil, ErrResponsesWSReplayTooLarge
	}
	items, exists, err := openAIWSExtractNormalizedInputSequence(payload)
	if err != nil {
		return nil, nil, err
	}
	// A standalone string is valid HTTP input, but replay puts it into an
	// array along with output items. Represent it there as a user message.
	if input.Type == gjson.String {
		items = nil
		if text := input.String(); strings.TrimSpace(text) != "" {
			item, err := json.Marshal(map[string]any{
				"type": "message", "role": "user", "content": text,
			})
			if err != nil {
				return nil, nil, err
			}
			items = []json.RawMessage{item}
		}
	}
	items, exists = buildOpenAIWSReplayInputSequenceFromItems(history, continuing, items, exists, continuing)
	size := ResponsesWSBridgeReplayItemsBytes(items)
	if size > limit {
		return payload, nil, ErrResponsesWSReplayTooLarge
	}
	if reserve != nil && !reserve(size) {
		return payload, nil, ErrResponsesWSBridgeHistoryLimit
	}
	if !continuing {
		return payload, items, nil
	}
	replay, safe, err := buildOpenAIWSCurrentTurnRetryPayload(payload, items, exists, "")
	if err == nil && !safe {
		err = ErrResponsesWSReplayMissingToolCall
	}
	return replay, items, err
}
