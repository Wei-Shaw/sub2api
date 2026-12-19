package apicompat

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
)

// ---------------------------------------------------------------------------
// Non-streaming: AnthropicResponse → ResponsesResponse
// ---------------------------------------------------------------------------

const anthropicThinkingEnvelopePrefix = "anthropic-thinking-v1:"

func encodeAnthropicThinking(block AnthropicContentBlock) string {
	// Only fields belonging to the signed thinking block are retained.
	payload, _ := json.Marshal(struct {
		Type      string `json:"type"`
		Thinking  string `json:"thinking"`
		Signature string `json:"signature,omitempty"`
		Data      string `json:"data,omitempty"`
	}{block.Type, block.Thinking, block.Signature, block.Data})
	return anthropicThinkingEnvelopePrefix + base64.RawStdEncoding.EncodeToString(payload)
}

func anthropicCacheCreationInputTokens(usage AnthropicUsage) int {
	if usage.CacheCreationInputTokens > 0 {
		return max(usage.CacheCreationInputTokens, 0)
	}
	if usage.CacheCreation != nil && (usage.CacheCreation.Ephemeral5mInputTokens != nil || usage.CacheCreation.Ephemeral1hInputTokens != nil) {
		cacheCreationTokens := 0
		if usage.CacheCreation.Ephemeral5mInputTokens != nil {
			cacheCreationTokens += max(*usage.CacheCreation.Ephemeral5mInputTokens, 0)
		}
		if usage.CacheCreation.Ephemeral1hInputTokens != nil {
			cacheCreationTokens += max(*usage.CacheCreation.Ephemeral1hInputTokens, 0)
		}
		return cacheCreationTokens
	}
	return max(usage.CacheCreationInputTokens, 0)
}

// decodeAnthropicThinking reverses encodeAnthropicThinking. The caller checks
// the envelope prefix; signature validity stays with the upstream.
func decodeAnthropicThinking(encrypted string) (AnthropicContentBlock, error) {
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(encrypted, anthropicThinkingEnvelopePrefix))
	if err != nil {
		return AnthropicContentBlock{}, fmt.Errorf("invalid Anthropic thinking envelope: %w", err)
	}
	var block AnthropicContentBlock
	if err := json.Unmarshal(raw, &block); err != nil {
		return AnthropicContentBlock{}, fmt.Errorf("invalid Anthropic thinking block: %w", err)
	}
	if (block.Type != "thinking" || block.Signature == "") && (block.Type != "redacted_thinking" || block.Data == "") {
		return AnthropicContentBlock{}, fmt.Errorf("invalid Anthropic signed thinking block")
	}
	return block, nil
}

// AnthropicToResponsesResponse converts an Anthropic Messages response into a
// Responses API response. This is the reverse of ResponsesToAnthropic and
// enables Anthropic upstream responses to be returned in OpenAI Responses format.
func AnthropicToResponsesResponse(resp *AnthropicResponse) *ResponsesResponse {
	id := resp.ID
	if id == "" {
		id = generateResponsesID()
	}

	// Anthropic responses carry no creation timestamp, so stamp now — the same
	// synthesize-what-the-client-requires rule the generated id above follows.
	out := &ResponsesResponse{
		ID:        id,
		Object:    "response",
		CreatedAt: time.Now().Unix(),
		Model:     resp.Model,
	}

	var outputs []ResponsesOutput
	var msgParts []ResponsesContentPart

	for _, block := range resp.Content {
		switch block.Type {
		case "thinking", "redacted_thinking":
			if (claude.IsOpus55(resp.Model) || claude.IsSonnet55(resp.Model) || claude.IsHaiku55(resp.Model) || claude.IsFable52(resp.Model) || claude.IsMythos52(resp.Model)) && (block.Signature != "" || block.Data != "") {
				item := ResponsesOutput{Type: "reasoning", ID: generateItemID(), EncryptedContent: encodeAnthropicThinking(block)}
				if block.Thinking != "" {
					item.Summary = []ResponsesSummary{{Type: "summary_text", Text: block.Thinking}}
				}
				outputs = append(outputs, item)
				continue
			}
			if block.Thinking != "" {
				outputs = append(outputs, ResponsesOutput{
					Type: "reasoning",
					ID:   generateItemID(),
					Summary: []ResponsesSummary{{
						Type: "summary_text",
						Text: block.Thinking,
					}},
				})
			}
		case "text":
			if (claude.IsOpus55(resp.Model) || claude.IsSonnet55(resp.Model) || claude.IsHaiku55(resp.Model) || claude.IsFable52(resp.Model) || claude.IsMythos52(resp.Model)) && block.Text != "" {
				outputs = append(outputs, ResponsesOutput{Type: "message", ID: generateItemID(), Role: "assistant", Status: "completed", Content: []ResponsesContentPart{{Type: "output_text", Text: block.Text}}})
				continue
			}
			if block.Text != "" {
				msgParts = append(msgParts, ResponsesContentPart{
					Type: "output_text",
					Text: block.Text,
				})
			}
		case "tool_use":
			args := "{}"
			if len(block.Input) > 0 {
				args = string(block.Input)
			}
			outputs = append(outputs, ResponsesOutput{
				Type:      "function_call",
				ID:        generateItemID(),
				CallID:    toResponsesCallID(block.ID),
				Name:      block.Name,
				Arguments: args,
				Status:    "completed",
			})
		}
	}

	// Assemble message output item from text parts
	if len(msgParts) > 0 {
		outputs = append(outputs, ResponsesOutput{
			Type:    "message",
			ID:      generateItemID(),
			Role:    "assistant",
			Content: msgParts,
			Status:  "completed",
		})
	}

	if len(outputs) == 0 {
		outputs = append(outputs, ResponsesOutput{
			Type:    "message",
			ID:      generateItemID(),
			Role:    "assistant",
			Content: []ResponsesContentPart{{Type: "output_text", Text: ""}},
			Status:  "completed",
		})
	}
	out.Output = outputs

	// Map stop_reason → status
	out.Status = anthropicStopReasonToResponsesStatus(AnthropicStopReasonString(resp.StopReason), resp.Content)
	if out.Status == "incomplete" {
		out.IncompleteDetails = &ResponsesIncompleteDetails{Reason: "max_output_tokens"}
	}

	// Usage
	// Anthropic's input_tokens excludes cache_read/cache_creation, while OpenAI
	// Responses' input_tokens is the total including cached tokens. Add them back
	// when converting so downstream consumers see OpenAI semantics.
	cacheCreationTokens := anthropicCacheCreationInputTokens(resp.Usage)
	totalInputTokens := resp.Usage.InputTokens +
		resp.Usage.CacheReadInputTokens +
		cacheCreationTokens
	out.Usage = &ResponsesUsage{
		InputTokens:              totalInputTokens,
		OutputTokens:             resp.Usage.OutputTokens,
		TotalTokens:              totalInputTokens + resp.Usage.OutputTokens,
		CacheCreationInputTokens: cacheCreationTokens,
	}
	if resp.Usage.CacheReadInputTokens > 0 {
		out.Usage.InputTokensDetails = &ResponsesInputTokensDetails{
			CachedTokens: resp.Usage.CacheReadInputTokens,
		}
	}
	if details := resp.Usage.OutputTokensDetails; details != nil {
		out.Usage.OutputTokensDetails = responsesReasoningTokensDetails(details.ThinkingTokens, resp.Usage.OutputTokens)
	}

	return out
}

// responsesReasoningTokensDetails reports Anthropic thinking tokens as
// Responses reasoning_tokens, bounded by the output total they belong to.
// Returns nil when there is nothing to report.
func responsesReasoningTokensDetails(thinkingTokens, outputTokens int) *ResponsesOutputTokensDetails {
	reasoningTokens := min(max(thinkingTokens, 0), max(outputTokens, 0))
	if reasoningTokens == 0 {
		return nil
	}
	return &ResponsesOutputTokensDetails{ReasoningTokens: reasoningTokens}
}

// anthropicStopReasonToResponsesStatus maps Anthropic stop_reason to Responses status.
func anthropicStopReasonToResponsesStatus(stopReason string, blocks []AnthropicContentBlock) string {
	switch stopReason {
	case "max_tokens":
		return "incomplete"
	case "end_turn", "tool_use", "stop_sequence":
		return "completed"
	default:
		return "completed"
	}
}

// ---------------------------------------------------------------------------
// Streaming: AnthropicStreamEvent → []ResponsesStreamEvent (stateful converter)
// ---------------------------------------------------------------------------

// AnthropicEventToResponsesState tracks state for converting a sequence of
// Anthropic SSE events into Responses SSE events.
type AnthropicEventToResponsesState struct {
	ResponseID     string
	Model          string
	Created        int64
	SequenceNumber int

	// CreatedSent tracks whether response.created has been emitted.
	CreatedSent bool
	// CompletedSent tracks whether the terminal event has been emitted.
	CompletedSent bool

	// Current output tracking
	OutputIndex     int
	CurrentItemID   string
	CurrentItemType string // "message" | "function_call" | "reasoning"

	// For message output: accumulate text parts
	ContentIndex int
	// TextAccum accumulates the current text part so that output_text.done and
	// content_part.done can carry the full text (deltas carry increments only).
	TextAccum string

	// For function_call: track per-output info
	CurrentCallID string
	CurrentName   string

	// Content of the currently open item, folded into Outputs when it closes.
	CurrentContent             []ResponsesContentPart // message
	CurrentAnnotations         []ResponsesAnnotation  // current open output_text part
	textPartOpen               bool
	CurrentArgs                string // function_call
	CurrentSummary             string // reasoning
	CurrentThinking            AnthropicContentBlock
	PreserveThinkingSignatures bool
	textAccumBuffer            *strings.Builder
	currentArgsBuffer          *strings.Builder
	currentSummaryBuffer       *strings.Builder
	currentSignatureBuffer     *strings.Builder

	// PendingToolInput holds tool arguments that arrived complete on
	// content_block_start instead of as input_json_delta. It is only consumed at
	// content_block_stop, and only when no delta ever arrived, so a canonical
	// Anthropic stream keeps its exact event sequence.
	PendingToolInput string

	// Outputs accumulates every closed output item so that response.completed
	// can carry the full output list. The OpenAI SDK's get_final_response()
	// parses the terminal event's response directly; without this, clients see
	// an empty output_text.
	Outputs []ResponsesOutput

	// Usage from message_start / message_delta. InputTokens here follows
	// Anthropic semantics (excludes cached tokens); they are added back when
	// emitting the OpenAI Responses usage.
	InputTokens              int
	OutputTokens             int
	ReasoningTokens          int // output_tokens_details.thinking_tokens; a reported value (even 0) replaces the previous one
	CacheReadInputTokens     int
	CacheCreationInputTokens int
	CacheCreation            AnthropicCacheCreation

	cacheCreationInputTokensPresent     bool
	cacheCreationInputTokensFromDetails bool

	StopReason string
}

// NewAnthropicEventToResponsesState returns an initialised stream state.
func NewAnthropicEventToResponsesState() *AnthropicEventToResponsesState {
	return &AnthropicEventToResponsesState{
		Created: time.Now().Unix(),
	}
}

func (state *AnthropicEventToResponsesState) mergeCacheCreationUsage(usage AnthropicUsage) {
	if usage.HasCacheCreationInputTokens() && (usage.CacheCreationInputTokens > 0 || state.CacheCreationInputTokens <= 0) {
		state.CacheCreationInputTokens = max(usage.CacheCreationInputTokens, 0)
		state.cacheCreationInputTokensPresent = true
		state.cacheCreationInputTokensFromDetails = false
	}
	if usage.CacheCreation != nil {
		if usage.CacheCreation.Ephemeral5mInputTokens != nil {
			tokens := max(*usage.CacheCreation.Ephemeral5mInputTokens, 0)
			state.CacheCreation.Ephemeral5mInputTokens = &tokens
		}
		if usage.CacheCreation.Ephemeral1hInputTokens != nil {
			tokens := max(*usage.CacheCreation.Ephemeral1hInputTokens, 0)
			state.CacheCreation.Ephemeral1hInputTokens = &tokens
		}
	}
	if (!state.cacheCreationInputTokensPresent || state.cacheCreationInputTokensFromDetails || state.CacheCreationInputTokens <= 0) && (state.CacheCreation.Ephemeral5mInputTokens != nil || state.CacheCreation.Ephemeral1hInputTokens != nil) {
		state.CacheCreationInputTokens = anthropicCacheCreationInputTokens(AnthropicUsage{CacheCreation: &state.CacheCreation})
		state.cacheCreationInputTokensFromDetails = true
	}
}

// AnthropicEventToResponsesEvents converts a single Anthropic SSE event into
// zero or more Responses SSE events, updating state as it goes.
func AnthropicEventToResponsesEvents(
	evt *AnthropicStreamEvent,
	state *AnthropicEventToResponsesState,
) []ResponsesStreamEvent {
	switch evt.Type {
	case "message_start":
		return anthToResHandleMessageStart(evt, state)
	case "content_block_start":
		return anthToResHandleContentBlockStart(evt, state)
	case "content_block_delta":
		return anthToResHandleContentBlockDelta(evt, state)
	case "content_block_stop":
		return anthToResHandleContentBlockStop(evt, state)
	case "message_delta":
		return anthToResHandleMessageDelta(evt, state)
	case "message_stop":
		return anthToResHandleMessageStop(state)
	default:
		return nil
	}
}

// AppendTextAnnotations attaches URL citations / annotations to the active or
// most recent assistant message text part and emits response.output_text.annotation.added
// events for streaming clients.
func (state *AnthropicEventToResponsesState) AppendTextAnnotations(annotations []ResponsesAnnotation) []ResponsesStreamEvent {
	if state == nil || len(annotations) == 0 {
		return nil
	}

	var events []ResponsesStreamEvent
	if state.CurrentItemType == "message" && state.textPartOpen {
		baseIdx := len(state.CurrentAnnotations)
		for i, ann := range annotations {
			annCopy := ann
			state.CurrentAnnotations = append(state.CurrentAnnotations, annCopy)
			events = append(events, makeResponsesEvent(state, "response.output_text.annotation.added", &ResponsesStreamEvent{
				OutputIndex:     state.OutputIndex,
				ContentIndex:    state.ContentIndex,
				ItemID:          state.CurrentItemID,
				AnnotationIndex: baseIdx + i,
				Annotation:      &annCopy,
			}))
		}
		return events
	}

	if state.CurrentItemType == "message" {
		for j := len(state.CurrentContent) - 1; j >= 0; j-- {
			if state.CurrentContent[j].Type != "output_text" {
				continue
			}
			baseIdx := len(state.CurrentContent[j].Annotations)
			state.CurrentContent[j].Annotations = append(state.CurrentContent[j].Annotations, annotations...)
			for i, ann := range annotations {
				annCopy := ann
				events = append(events, makeResponsesEvent(state, "response.output_text.annotation.added", &ResponsesStreamEvent{
					OutputIndex:     state.OutputIndex,
					ContentIndex:    j,
					ItemID:          state.CurrentItemID,
					AnnotationIndex: baseIdx + i,
					Annotation:      &annCopy,
				}))
			}
			return events
		}
	}

	// Message item was already closed (e.g. a function_call followed text): attach
	// to the last assistant message's last output_text part so response.completed
	// carries the annotations, and still emit annotation.added events.
	targetOutputIdx := -1
	targetContentIdx := -1
	targetItemID := ""
	baseIdx := 0
	for i := len(state.Outputs) - 1; i >= 0; i-- {
		if state.Outputs[i].Type != "message" {
			continue
		}
		for j := len(state.Outputs[i].Content) - 1; j >= 0; j-- {
			if state.Outputs[i].Content[j].Type == "output_text" {
				targetOutputIdx = i
				targetContentIdx = j
				targetItemID = state.Outputs[i].ID
				baseIdx = len(state.Outputs[i].Content[j].Annotations)
				state.Outputs[i].Content[j].Annotations = append(state.Outputs[i].Content[j].Annotations, annotations...)
				break
			}
		}
		if targetOutputIdx >= 0 {
			break
		}
	}
	if targetOutputIdx < 0 {
		// No assistant output_text part was emitted; do not emit orphan
		// output_text.annotation.added events referencing a nonexistent item.
		return nil
	}
	for i, ann := range annotations {
		annCopy := ann
		events = append(events, makeResponsesEvent(state, "response.output_text.annotation.added", &ResponsesStreamEvent{
			OutputIndex:     targetOutputIdx,
			ContentIndex:    targetContentIdx,
			ItemID:          targetItemID,
			AnnotationIndex: baseIdx + i,
			Annotation:      &annCopy,
		}))
	}
	return events
}

// EmitWebSearchCall closes any currently open output item, emits the lifecycle
// events for a completed web_search_call output item, and records it in Outputs.
func (state *AnthropicEventToResponsesState) EmitWebSearchCall(item ResponsesOutput) []ResponsesStreamEvent {
	if state == nil {
		return nil
	}
	var events []ResponsesStreamEvent
	events = append(events, closeCurrentResponsesItem(state)...)

	if item.Type == "" {
		item.Type = "web_search_call"
	}
	if item.ID == "" {
		item.ID = generateItemID()
	}
	item.Status = "completed"
	outputIdx := state.OutputIndex

	inProgressItem := item
	inProgressItem.Status = "in_progress"
	events = append(events, makeResponsesEvent(state, "response.output_item.added", &ResponsesStreamEvent{
		OutputIndex: outputIdx,
		Item:        &inProgressItem,
	}))
	events = append(events, makeResponsesEvent(state, "response.web_search_call.in_progress", &ResponsesStreamEvent{
		OutputIndex: outputIdx,
		ItemID:      item.ID,
	}))
	events = append(events, makeResponsesEvent(state, "response.web_search_call.searching", &ResponsesStreamEvent{
		OutputIndex: outputIdx,
		ItemID:      item.ID,
	}))
	events = append(events, makeResponsesEvent(state, "response.web_search_call.completed", &ResponsesStreamEvent{
		OutputIndex: outputIdx,
		ItemID:      item.ID,
	}))
	doneItem := item
	events = append(events, makeResponsesEvent(state, "response.output_item.done", &ResponsesStreamEvent{
		OutputIndex: outputIdx,
		Item:        &doneItem,
	}))

	state.Outputs = append(state.Outputs, item)
	state.OutputIndex++
	return events
}

// FinalizeAnthropicResponsesStream emits synthetic termination events if the
// stream ended without a proper message_stop.
func FinalizeAnthropicResponsesStream(state *AnthropicEventToResponsesState) []ResponsesStreamEvent {
	if !state.CreatedSent || state.CompletedSent {
		return nil
	}

	var events []ResponsesStreamEvent

	// Close any open item
	events = append(events, closeCurrentResponsesItem(state)...)

	status, incompleteDetails := anthropicResponsesStreamTerminalState(state.StopReason)
	events = append(events, makeResponsesCompletedEvent(state, status, incompleteDetails))
	state.CompletedSent = true
	return events
}

// ResponsesEventToSSE formats a ResponsesStreamEvent as an SSE data line.
func ResponsesEventToSSE(evt ResponsesStreamEvent) (string, error) {
	data, err := json.Marshal(evt)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("event: %s\ndata: %s\n\n", evt.Type, data), nil
}

// --- internal handlers ---

func anthToResHandleMessageStart(evt *AnthropicStreamEvent, state *AnthropicEventToResponsesState) []ResponsesStreamEvent {
	if evt.Message != nil {
		state.ResponseID = evt.Message.ID
		state.PreserveThinkingSignatures = state.PreserveThinkingSignatures || claude.IsOpus55(evt.Message.Model) || claude.IsSonnet55(evt.Message.Model) || claude.IsHaiku55(evt.Message.Model) || claude.IsFable52(evt.Message.Model) || claude.IsMythos52(evt.Message.Model)
		if state.Model == "" {
			state.Model = evt.Message.Model
		}
		if evt.Message.Usage.InputTokens > 0 {
			state.InputTokens = evt.Message.Usage.InputTokens
		}
		if evt.Message.Usage.CacheReadInputTokens > 0 {
			state.CacheReadInputTokens = evt.Message.Usage.CacheReadInputTokens
		}
		if details := evt.Message.Usage.OutputTokensDetails; details != nil {
			state.ReasoningTokens = details.ThinkingTokens
		}
		state.mergeCacheCreationUsage(evt.Message.Usage)
	}

	if state.CreatedSent {
		return nil
	}
	state.CreatedSent = true

	// Emit response.created
	return []ResponsesStreamEvent{makeResponsesCreatedEvent(state)}
}

func anthToResHandleContentBlockStart(evt *AnthropicStreamEvent, state *AnthropicEventToResponsesState) []ResponsesStreamEvent {
	if evt.ContentBlock == nil {
		return nil
	}

	var events []ResponsesStreamEvent

	switch evt.ContentBlock.Type {
	case "thinking", "redacted_thinking":
		// 开新 item 前必须先关掉在开的那个，与下面的 tool_use 分支一致。
		// 一个 message item 在它的 text 块 content_block_stop 时是刻意保持打开的
		// （同一 item 里可能还有后续 text 块），所以 thinking 块到来时它仍然开着：
		// 不关就直接被 CurrentItemType/CurrentItemID 覆盖，累积在 CurrentContent
		// 里的助手文本既不会进 state.Outputs，也拿不到 output_item.done，
		// response.completed 于是只带 reasoning——客户端看到的是「成功但无输出」。
		// 交错思考（interleaved-thinking，本仓库在 anthropic-beta 透传里明确支持）
		// 会稳定产生 text → thinking 这个顺序。
		events = append(events, closeCurrentResponsesItem(state)...)

		state.CurrentItemID = generateItemID()
		state.CurrentItemType = "reasoning"
		state.CurrentThinking = *evt.ContentBlock
		state.CurrentSummary = evt.ContentBlock.Thinking
		state.currentSummaryBuffer = nil
		state.currentSignatureBuffer = nil
		state.ContentIndex = 0

		events = append(events, makeResponsesEvent(state, "response.output_item.added", &ResponsesStreamEvent{
			OutputIndex: state.OutputIndex,
			Item: &ResponsesOutput{
				Type: "reasoning",
				ID:   state.CurrentItemID,
			},
		}))

	case "text":
		// If we don't have an open message item, open one
		if state.CurrentItemType != "message" {
			// 走到这里时 CurrentItemType 只可能是 ""（前一个 reasoning/function_call
			// 已在自己的 content_block_stop 里关闭）；保留这次关闭是为了让三个分支
			// 的「开新 item 前先关旧的」保持同一条不变式，而不是留一个仅 text 例外。
			events = append(events, closeCurrentResponsesItem(state)...)

			state.CurrentItemID = generateItemID()
			state.CurrentItemType = "message"
			state.ContentIndex = 0

			events = append(events, makeResponsesEvent(state, "response.output_item.added", &ResponsesStreamEvent{
				OutputIndex: state.OutputIndex,
				Item: &ResponsesOutput{
					Type:   "message",
					ID:     state.CurrentItemID,
					Role:   "assistant",
					Status: "in_progress",
				},
			}))
		}

		// response.content_part.added must precede the output_text.delta events
		// for that part. The message item is added with content: [], and the
		// OpenAI SDK's accumulating stream helper (client.responses.stream) only
		// appends a content part when it sees content_part.added. Without it the
		// following output_text.delta indexes output.content[content_index] and
		// raises IndexError. Raw event iteration
		// (responses.create(stream=True)) does not accumulate, which is why this
		// went unnoticed.
		events = append(events, makeResponsesEvent(state, "response.content_part.added", &ResponsesStreamEvent{
			OutputIndex:  state.OutputIndex,
			ContentIndex: state.ContentIndex,
			ItemID:       state.CurrentItemID,
			Part:         &ResponsesContentPart{Type: "output_text", Text: ""},
		}))
		state.TextAccum = ""
		state.textAccumBuffer = nil
		state.CurrentAnnotations = nil
		state.textPartOpen = true

	case "tool_use":
		// Close previous item if any
		events = append(events, closeCurrentResponsesItem(state)...)

		state.CurrentItemID = generateItemID()
		state.CurrentItemType = "function_call"
		state.CurrentCallID = toResponsesCallID(evt.ContentBlock.ID)
		state.CurrentName = evt.ContentBlock.Name
		// The canonical Anthropic stream leaves input empty here and streams the
		// arguments as input_json_delta, but Anthropic-compatible relays may put
		// the complete arguments on this event and never send a delta. Keep them
		// as a seed rather than emitting now: a delta, if one follows, is
		// authoritative and must not be concatenated onto this JSON.
		state.PendingToolInput = seedToolArguments(evt.ContentBlock.Input)

		events = append(events, makeResponsesEvent(state, "response.output_item.added", &ResponsesStreamEvent{
			OutputIndex: state.OutputIndex,
			Item: &ResponsesOutput{
				Type:   "function_call",
				ID:     state.CurrentItemID,
				CallID: state.CurrentCallID,
				Name:   state.CurrentName,
				Status: "in_progress",
			},
		}))
	}

	return events
}

func anthToResHandleContentBlockDelta(evt *AnthropicStreamEvent, state *AnthropicEventToResponsesState) []ResponsesStreamEvent {
	if evt.Delta == nil {
		return nil
	}

	switch evt.Delta.Type {
	case "text_delta":
		if evt.Delta.Text == "" {
			return nil
		}
		state.TextAccum = appendStreamString(&state.textAccumBuffer, state.TextAccum, evt.Delta.Text)
		return []ResponsesStreamEvent{makeResponsesEvent(state, "response.output_text.delta", &ResponsesStreamEvent{
			OutputIndex:  state.OutputIndex,
			ContentIndex: state.ContentIndex,
			Delta:        evt.Delta.Text,
			ItemID:       state.CurrentItemID,
		})}

	case "thinking_delta":
		if evt.Delta.Thinking == "" {
			return nil
		}
		state.CurrentSummary = appendStreamString(&state.currentSummaryBuffer, state.CurrentSummary, evt.Delta.Thinking)
		return []ResponsesStreamEvent{makeResponsesEvent(state, "response.reasoning_summary_text.delta", &ResponsesStreamEvent{
			OutputIndex:  state.OutputIndex,
			SummaryIndex: 0,
			Delta:        evt.Delta.Thinking,
			ItemID:       state.CurrentItemID,
		})}

	case "input_json_delta":
		if evt.Delta.PartialJSON == "" {
			return nil
		}
		// A real delta supersedes whatever content_block_start carried; keeping
		// both would splice two complete JSON documents together.
		state.PendingToolInput = ""
		state.CurrentArgs = appendStreamString(&state.currentArgsBuffer, state.CurrentArgs, evt.Delta.PartialJSON)
		return []ResponsesStreamEvent{makeResponsesEvent(state, "response.function_call_arguments.delta", &ResponsesStreamEvent{
			OutputIndex: state.OutputIndex,
			Delta:       evt.Delta.PartialJSON,
			ItemID:      state.CurrentItemID,
			CallID:      state.CurrentCallID,
			Name:        state.CurrentName,
		})}

	case "signature_delta":
		// Keep signatures in the opaque bridge envelope, never in visible text.
		if state.PreserveThinkingSignatures {
			state.CurrentThinking.Signature = appendStreamString(&state.currentSignatureBuffer, state.CurrentThinking.Signature, evt.Delta.Signature)
		}
		return nil
	}

	return nil
}

func anthToResHandleContentBlockStop(evt *AnthropicStreamEvent, state *AnthropicEventToResponsesState) []ResponsesStreamEvent {
	switch state.CurrentItemType {
	case "reasoning":
		// Emit reasoning summary done + output item done
		events := []ResponsesStreamEvent{
			makeResponsesEvent(state, "response.reasoning_summary_text.done", &ResponsesStreamEvent{
				OutputIndex:  state.OutputIndex,
				SummaryIndex: 0,
				ItemID:       state.CurrentItemID,
			}),
		}
		events = append(events, closeCurrentResponsesItem(state)...)
		return events

	case "function_call":
		var events []ResponsesStreamEvent
		// No delta ever arrived, so the arguments the upstream put on
		// content_block_start are all there is. Emit them as one delta here so
		// the done event below still repeats exactly what the deltas streamed.
		if state.CurrentArgs == "" && state.PendingToolInput != "" {
			state.CurrentArgs = state.PendingToolInput
			state.currentArgsBuffer = nil
			events = append(events, makeResponsesEvent(state, "response.function_call_arguments.delta", &ResponsesStreamEvent{
				OutputIndex: state.OutputIndex,
				Delta:       state.PendingToolInput,
				ItemID:      state.CurrentItemID,
				CallID:      state.CurrentCallID,
				Name:        state.CurrentName,
			}))
		}
		state.PendingToolInput = ""

		// Emit function_call_arguments.done + output item done.
		// arguments must repeat exactly what the deltas already streamed for this
		// item: clients reconcile the done event against the accumulated
		// function_call_arguments.delta payloads and reject the call as
		// inconsistent_tool_call when the two disagree. Omitting the field left it
		// empty while the deltas carried the whole JSON.
		events = append(events, makeResponsesEvent(state, "response.function_call_arguments.done", &ResponsesStreamEvent{
			OutputIndex: state.OutputIndex,
			ItemID:      state.CurrentItemID,
			CallID:      state.CurrentCallID,
			Name:        state.CurrentName,
			Arguments:   state.CurrentArgs,
		}))
		events = append(events, closeCurrentResponsesItem(state)...)
		return events

	case "message":
		// Text block is done: emit output_text.done then content_part.done (the
		// order OpenAI uses), both carrying the part's full text. The message
		// item itself stays open since more blocks may follow.
		text := state.TextAccum
		state.TextAccum = ""
		state.textAccumBuffer = nil
		annotations := state.CurrentAnnotations
		state.CurrentAnnotations = nil
		state.textPartOpen = false
		contentIndex := state.ContentIndex
		part := ResponsesContentPart{
			Type:        "output_text",
			Text:        text,
			Annotations: annotations,
		}
		state.CurrentContent = append(state.CurrentContent, part)
		// 关掉一个 part 就推进 content_index：上面那句注释说的「item 保持打开，
		// 因为后面可能还有块」正是这里的触发条件。不推进的话，同一 item 里第二个
		// text 块会再发一次 content_part.added(content_index=0)，与第一个 part 撞在
		// 同一下标上——SDK 的累积式 stream helper 按 content[content_index] 写入，
		// 后一个 part 直接覆盖前一个，可见文本丢失。
		// 只在这里推进：新 item 的 content_index 由 closeCurrentResponsesItem 归 0。
		state.ContentIndex++
		return []ResponsesStreamEvent{
			makeResponsesEvent(state, "response.output_text.done", &ResponsesStreamEvent{
				OutputIndex:  state.OutputIndex,
				ContentIndex: contentIndex,
				ItemID:       state.CurrentItemID,
				Text:         text,
			}),
			makeResponsesEvent(state, "response.content_part.done", &ResponsesStreamEvent{
				OutputIndex:  state.OutputIndex,
				ContentIndex: contentIndex,
				ItemID:       state.CurrentItemID,
				Part:         &part,
			}),
		}
	}

	return nil
}

func anthToResHandleMessageDelta(evt *AnthropicStreamEvent, state *AnthropicEventToResponsesState) []ResponsesStreamEvent {
	if evt.Usage != nil {
		if evt.Usage.OutputTokens > 0 {
			state.OutputTokens = evt.Usage.OutputTokens
		}
		if evt.Usage.InputTokens > 0 {
			state.InputTokens = evt.Usage.InputTokens
		}
		if evt.Usage.CacheReadInputTokens > 0 {
			state.CacheReadInputTokens = evt.Usage.CacheReadInputTokens
		}
		if details := evt.Usage.OutputTokensDetails; details != nil {
			state.ReasoningTokens = details.ThinkingTokens
		}
		state.mergeCacheCreationUsage(*evt.Usage)
	}
	if evt.Delta != nil && evt.Delta.StopReason != "" {
		state.StopReason = evt.Delta.StopReason
	}

	return nil
}

func anthToResHandleMessageStop(state *AnthropicEventToResponsesState) []ResponsesStreamEvent {
	if state.CompletedSent {
		return nil
	}

	var events []ResponsesStreamEvent
	events = append(events, closeCurrentResponsesItem(state)...)

	status, incompleteDetails := anthropicResponsesStreamTerminalState(state.StopReason)
	events = append(events, makeResponsesCompletedEvent(state, status, incompleteDetails))
	state.CompletedSent = true
	return events
}

// --- helper functions ---

func anthropicResponsesStreamTerminalState(stopReason string) (string, *ResponsesIncompleteDetails) {
	if stopReason == "max_tokens" {
		return "incomplete", &ResponsesIncompleteDetails{Reason: "max_output_tokens"}
	}
	return "completed", nil
}

// seedToolArguments normalizes a tool_use content block's inline input into a
// seed for the streaming converter. Empty, absent and no-argument payloads
// return "" so the existing "{}" fallback still applies and no empty delta is
// synthesized.
func seedToolArguments(input json.RawMessage) string {
	trimmed := strings.TrimSpace(string(input))
	switch trimmed {
	case "", "{}", "null":
		return ""
	}
	return trimmed
}

func closeCurrentResponsesItem(state *AnthropicEventToResponsesState) []ResponsesStreamEvent {
	if state.CurrentItemType == "" {
		return nil
	}

	// Assemble the full item: both output_item.done and response.completed must
	// carry its content. Emitting only {type,id,status} makes SDK-side
	// accumulation produce an empty output.
	item := ResponsesOutput{
		Type:   state.CurrentItemType,
		ID:     state.CurrentItemID,
		Status: "completed",
	}
	switch state.CurrentItemType {
	case "message":
		item.Role = "assistant"
		item.Content = state.CurrentContent
	case "function_call":
		item.CallID = state.CurrentCallID
		item.Name = state.CurrentName
		args := state.CurrentArgs
		if args == "" {
			args = "{}"
		}
		item.Arguments = args
	case "reasoning":
		if state.PreserveThinkingSignatures && (state.CurrentThinking.Signature != "" || state.CurrentThinking.Data != "") {
			state.CurrentThinking.Thinking = state.CurrentSummary
			item.EncryptedContent = encodeAnthropicThinking(state.CurrentThinking)
		}
		if state.CurrentSummary != "" {
			item.Summary = []ResponsesSummary{{Type: "summary_text", Text: state.CurrentSummary}}
		}
	}
	state.Outputs = append(state.Outputs, item)

	// Reset
	state.CurrentItemType = ""
	state.CurrentItemID = ""
	state.CurrentCallID = ""
	state.CurrentName = ""
	state.CurrentContent = nil
	state.CurrentAnnotations = nil
	state.textPartOpen = false
	state.CurrentArgs = ""
	state.currentArgsBuffer = nil
	state.PendingToolInput = ""
	state.CurrentSummary = ""
	state.currentSummaryBuffer = nil
	state.CurrentThinking = AnthropicContentBlock{}
	state.currentSignatureBuffer = nil
	state.TextAccum = ""
	state.textAccumBuffer = nil
	state.OutputIndex++
	state.ContentIndex = 0

	return []ResponsesStreamEvent{makeResponsesEvent(state, "response.output_item.done", &ResponsesStreamEvent{
		OutputIndex: state.OutputIndex - 1, // Use the index before increment
		Item:        &item,
	})}
}

func makeResponsesCreatedEvent(state *AnthropicEventToResponsesState) ResponsesStreamEvent {
	seq := state.SequenceNumber
	state.SequenceNumber++
	return ResponsesStreamEvent{
		Type:           "response.created",
		SequenceNumber: seq,
		Response: &ResponsesResponse{
			ID:        state.ResponseID,
			Object:    "response",
			CreatedAt: state.Created,
			Model:     state.Model,
			Status:    "in_progress",
			Output:    []ResponsesOutput{},
		},
	}
}

func makeResponsesCompletedEvent(
	state *AnthropicEventToResponsesState,
	status string,
	incompleteDetails *ResponsesIncompleteDetails,
) ResponsesStreamEvent {
	seq := state.SequenceNumber
	state.SequenceNumber++

	// Anthropic's input_tokens excludes cache_read/cache_creation; add them
	// back to match OpenAI Responses semantics where input_tokens is the total.
	totalInputTokens := state.InputTokens + state.CacheReadInputTokens + state.CacheCreationInputTokens
	usage := &ResponsesUsage{
		InputTokens:              totalInputTokens,
		OutputTokens:             state.OutputTokens,
		TotalTokens:              totalInputTokens + state.OutputTokens,
		CacheCreationInputTokens: state.CacheCreationInputTokens,
	}
	if state.CacheReadInputTokens > 0 {
		usage.InputTokensDetails = &ResponsesInputTokensDetails{
			CachedTokens: state.CacheReadInputTokens,
		}
	}
	usage.OutputTokensDetails = responsesReasoningTokensDetails(state.ReasoningTokens, state.OutputTokens)

	eventType := "response.completed"
	if status == "incomplete" {
		eventType = "response.incomplete"
	}

	// Carry the output items accumulated over the stream. The SDK's
	// get_final_response() reads them straight from the terminal event, so an
	// empty list leaves clients with an empty result.
	outputs := state.Outputs
	if outputs == nil {
		outputs = []ResponsesOutput{}
	}

	return ResponsesStreamEvent{
		Type:           eventType,
		SequenceNumber: seq,
		Response: &ResponsesResponse{
			ID:                state.ResponseID,
			Object:            "response",
			CreatedAt:         state.Created,
			Model:             state.Model,
			Status:            status,
			Output:            outputs,
			Usage:             usage,
			IncompleteDetails: incompleteDetails,
		},
	}
}

func makeResponsesEvent(state *AnthropicEventToResponsesState, eventType string, template *ResponsesStreamEvent) ResponsesStreamEvent {
	seq := state.SequenceNumber
	state.SequenceNumber++

	evt := *template
	evt.Type = eventType
	evt.SequenceNumber = seq
	return evt
}

func generateResponsesID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "resp_" + hex.EncodeToString(b)
}

func generateItemID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "item_" + hex.EncodeToString(b)
}
