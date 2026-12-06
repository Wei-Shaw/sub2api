package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

const (
	geminiResponsesStateDefaultTTL      = 24 * time.Hour
	geminiResponsesStateWriteTimeout    = 5 * time.Second
	geminiResponsesStateMaxPayloadBytes = 4 * 1024 * 1024 // 4 MiB
	geminiResponsesStateMaxIDBytes      = 256
	geminiResponsesLocalCacheMaxEntries = 256
)

// ErrGeminiResponsesStateNotFound indicates no stored Responses state exists for
// the given previous_response_id (or it belongs to another tenant).
var ErrGeminiResponsesStateNotFound = errors.New("gemini responses state not found")

// GeminiResponsesStateCache is an optional GatewayCache capability backed by Redis
// in production. It persists conversation state across stateless Gemini /v1beta
// turns so /v1/responses requests with previous_response_id can replay history.
type GeminiResponsesStateCache interface {
	SetGeminiResponsesState(ctx context.Context, responseID string, payload []byte, ttl time.Duration) error
	GetGeminiResponsesState(ctx context.Context, responseID string) ([]byte, error)
}

type geminiResponsesStoredState struct {
	UserID   int64             `json:"user_id,omitempty"`
	APIKeyID int64             `json:"api_key_id,omitempty"`
	Items    []json.RawMessage `json:"items"`
}

type geminiResponsesLocalStateEntry struct {
	payload   []byte
	expiresAt time.Time
}

type geminiResponsesLocalStateStore struct {
	mu      sync.Mutex
	entries map[string]geminiResponsesLocalStateEntry
}

func (s *geminiResponsesLocalStateStore) Set(responseID string, payload []byte, ttl time.Duration) {
	if s == nil || responseID == "" || len(payload) == 0 {
		return
	}
	if ttl <= 0 {
		ttl = geminiResponsesStateDefaultTTL
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]geminiResponsesLocalStateEntry)
	}
	if len(s.entries) >= geminiResponsesLocalCacheMaxEntries {
		// Evict expired entries first, then oldest entry if still full.
		var oldestKey string
		var oldestExp time.Time
		for k, entry := range s.entries {
			if !now.Before(entry.expiresAt) {
				delete(s.entries, k)
				continue
			}
			if oldestKey == "" || entry.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = entry.expiresAt
			}
		}
		if len(s.entries) >= geminiResponsesLocalCacheMaxEntries && oldestKey != "" {
			delete(s.entries, oldestKey)
		}
	}
	s.entries[responseID] = geminiResponsesLocalStateEntry{
		payload:   append([]byte(nil), payload...),
		expiresAt: now.Add(ttl),
	}
}

func (s *geminiResponsesLocalStateStore) Get(responseID string) ([]byte, bool) {
	if s == nil || responseID == "" {
		return nil, false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[responseID]
	if !ok {
		return nil, false
	}
	if !now.Before(entry.expiresAt) {
		delete(s.entries, responseID)
		return nil, false
	}
	return append([]byte(nil), entry.payload...), true
}

func geminiResponsesOwnerFromContext(c *gin.Context) openAIHTTPResponseOwner {
	if c == nil {
		return openAIHTTPResponseOwner{}
	}
	if raw, ok := c.Get(openAIHTTPResponseOwnerContextKey); ok {
		if owner, ok := raw.(openAIHTTPResponseOwner); ok && (owner.userID > 0 || owner.apiKeyID > 0) {
			return owner
		}
	}
	if raw, ok := c.Get("api_key"); ok {
		if key, ok := raw.(*APIKey); ok && key != nil {
			return openAIHTTPResponseOwner{userID: key.UserID, apiKeyID: key.ID}
		}
	}
	return openAIHTTPResponseOwner{}
}

func geminiResponsesOwnerAuthorized(stored geminiResponsesStoredState, caller openAIHTTPResponseOwner) bool {
	if stored.UserID > 0 {
		return caller.userID == stored.UserID
	}
	if stored.APIKeyID > 0 {
		return caller.apiKeyID == stored.APIKeyID
	}
	return true
}

func (s *GeminiMessagesCompatService) loadGeminiResponsesState(
	ctx context.Context,
	c *gin.Context,
	responseID string,
) (*geminiResponsesStoredState, error) {
	responseID = strings.TrimSpace(responseID)
	if responseID == "" || len(responseID) > geminiResponsesStateMaxIDBytes {
		return nil, ErrGeminiResponsesStateNotFound
	}

	var payload []byte
	if stateCache, ok := s.cache.(GeminiResponsesStateCache); ok && stateCache != nil {
		var err error
		payload, err = stateCache.GetGeminiResponsesState(ctx, responseID)
		if err != nil {
			if errors.Is(err, ErrGeminiResponsesStateNotFound) {
				return nil, ErrGeminiResponsesStateNotFound
			}
			logger.L().Warn("gemini_responses: failed to read state cache",
				zap.String("response_id", responseID),
				zap.Error(err),
			)
			return nil, err
		}
	} else {
		var found bool
		payload, found = s.localResponsesState.Get(responseID)
		if !found {
			return nil, ErrGeminiResponsesStateNotFound
		}
	}

	if len(payload) == 0 {
		return nil, ErrGeminiResponsesStateNotFound
	}

	var stored geminiResponsesStoredState
	if err := json.Unmarshal(payload, &stored); err != nil {
		return nil, ErrGeminiResponsesStateNotFound
	}

	caller := geminiResponsesOwnerFromContext(c)
	if !geminiResponsesOwnerAuthorized(stored, caller) {
		return nil, ErrGeminiResponsesStateNotFound
	}
	return &stored, nil
}

func (s *GeminiMessagesCompatService) saveGeminiResponsesState(
	ctx context.Context,
	c *gin.Context,
	responseID string,
	resolvedInputItems []json.RawMessage,
	outputs []apicompat.ResponsesOutput,
) {
	responseID = strings.TrimSpace(responseID)
	if responseID == "" || len(responseID) > geminiResponsesStateMaxIDBytes {
		return
	}

	outputItems := responsesOutputToInputItems(outputs)
	combined := make([]json.RawMessage, 0, len(resolvedInputItems)+len(outputItems))
	combined = append(combined, resolvedInputItems...)
	combined = append(combined, outputItems...)
	if len(combined) == 0 {
		return
	}

	owner := geminiResponsesOwnerFromContext(c)
	payload, err := json.Marshal(geminiResponsesStoredState{
		UserID:   owner.userID,
		APIKeyID: owner.apiKeyID,
		Items:    combined,
	})
	if err != nil {
		return
	}
	if len(payload) > geminiResponsesStateMaxPayloadBytes {
		logger.L().Debug("gemini_responses: skipping state cache write because payload exceeds limit",
			zap.String("response_id", responseID),
			zap.Int("payload_bytes", len(payload)),
		)
		return
	}

	if stateCache, ok := s.cache.(GeminiResponsesStateCache); ok && stateCache != nil {
		// Detach from request cancellation so clients closing the connection right
		// after receiving response.completed do not abort Redis persistence.
		writeBaseCtx := context.Background()
		if ctx != nil {
			writeBaseCtx = context.WithoutCancel(ctx)
		}
		writeCtx, cancel := context.WithTimeout(writeBaseCtx, geminiResponsesStateWriteTimeout)
		defer cancel()
		if err := stateCache.SetGeminiResponsesState(writeCtx, responseID, payload, geminiResponsesStateDefaultTTL); err != nil {
			logger.L().Warn("gemini_responses: failed to write state cache",
				zap.String("response_id", responseID),
				zap.Error(err),
			)
		}
		return
	}
	s.localResponsesState.Set(responseID, payload, geminiResponsesStateDefaultTTL)
}

func (s *GeminiMessagesCompatService) resolveGeminiResponsesPreviousHistory(
	ctx context.Context,
	c *gin.Context,
	body []byte,
) (rewrittenBody []byte, resolvedInputItems []json.RawMessage, shouldStore bool, prevID string, err error) {
	shouldStore = true
	if storeVal := gjson.GetBytes(body, "store"); storeVal.Exists() && storeVal.Type == gjson.False {
		shouldStore = false
	}

	var currentInputRaw json.RawMessage
	if inputVal := gjson.GetBytes(body, "input"); inputVal.Exists() {
		currentInputRaw = json.RawMessage(inputVal.Raw)
	}
	currentItems, err := normalizeResponsesInputToItems(currentInputRaw)
	if err != nil {
		return nil, nil, shouldStore, "", err
	}

	prevID = strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String())
	if prevID == "" {
		return body, currentItems, shouldStore, "", nil
	}

	stored, err := s.loadGeminiResponsesState(ctx, c, prevID)
	if err != nil {
		return nil, nil, shouldStore, prevID, err
	}

	combined := make([]json.RawMessage, 0, len(stored.Items)+len(currentItems))
	combined = append(combined, stored.Items...)
	combined = append(combined, currentItems...)

	combinedJSON, err := json.Marshal(combined)
	if err != nil {
		return nil, nil, shouldStore, prevID, err
	}

	updated, err := sjson.SetRawBytes(body, "input", combinedJSON)
	if err != nil {
		return nil, nil, shouldStore, prevID, err
	}
	updated, err = sjson.DeleteBytes(updated, "previous_response_id")
	if err != nil {
		return nil, nil, shouldStore, prevID, err
	}

	return updated, combined, shouldStore, prevID, nil
}

func normalizeResponsesInputToItems(inputRaw json.RawMessage) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(inputRaw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, err
		}
		itemBytes, err := json.Marshal(map[string]any{
			"type":    "message",
			"role":    "user",
			"content": text,
		})
		if err != nil {
			return nil, err
		}
		return []json.RawMessage{itemBytes}, nil
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, err
		}
		return items, nil
	case '{':
		return []json.RawMessage{append([]byte(nil), trimmed...)}, nil
	default:
		return nil, errors.New("invalid responses input format")
	}
}

func responsesOutputToInputItems(outputs []apicompat.ResponsesOutput) []json.RawMessage {
	if len(outputs) == 0 {
		return nil
	}
	items := make([]json.RawMessage, 0, len(outputs))
	for _, out := range outputs {
		switch out.Type {
		case "message":
			role := out.Role
			if role == "" {
				role = "assistant"
			}
			parts := make([]map[string]any, 0, len(out.Content))
			for _, part := range out.Content {
				switch part.Type {
				case "output_text", "":
					if part.Text != "" {
						parts = append(parts, map[string]any{
							"type": "output_text",
							"text": part.Text,
						})
					}
				case "refusal":
					if part.Refusal != "" {
						parts = append(parts, map[string]any{
							"type":    "refusal",
							"refusal": part.Refusal,
						})
					}
				}
			}
			if len(parts) == 0 {
				continue
			}
			raw, err := json.Marshal(map[string]any{
				"type":    "message",
				"role":    role,
				"content": parts,
			})
			if err == nil {
				items = append(items, raw)
			}
		case "function_call":
			item := map[string]any{
				"type":      "function_call",
				"id":        out.ID,
				"call_id":   out.CallID,
				"name":      out.Name,
				"arguments": out.Arguments,
			}
			if out.Namespace != "" {
				item["namespace"] = out.Namespace
			}
			raw, err := json.Marshal(item)
			if err == nil {
				items = append(items, raw)
			}
		case "custom_tool_call":
			raw, err := json.Marshal(map[string]any{
				"type":    "custom_tool_call",
				"id":      out.ID,
				"call_id": out.CallID,
				"name":    out.Name,
				"input":   out.Input,
			})
			if err == nil {
				items = append(items, raw)
			}
		case "tool_search_call":
			var args any = json.RawMessage("{}")
			if trimmed := strings.TrimSpace(out.Arguments); trimmed != "" {
				if gjson.Valid(trimmed) {
					args = json.RawMessage(trimmed)
				} else {
					args = trimmed
				}
			}
			raw, err := json.Marshal(map[string]any{
				"type":      "tool_search_call",
				"id":        out.ID,
				"call_id":   out.CallID,
				"execution": "client",
				"arguments": args,
			})
			if err == nil {
				items = append(items, raw)
			}
		}
	}
	return items
}
