package service

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// OpenAICompatSessionCache is an optional GatewayCache capability. A successful
// read with an empty state is authoritative, including after expiry or deletion.
type OpenAICompatSessionCache interface {
	GetOpenAICompatSession(ctx context.Context, key string) (OpenAICompatSessionState, time.Duration, error)
	UpdateOpenAICompatSession(ctx context.Context, key string, update OpenAICompatSessionUpdate, ttl time.Duration) error
}

type OpenAICompatSessionUpdate struct {
	ResponseID          *string // nil leaves the ID unchanged, an empty string removes it.
	TurnState           string
	DisableContinuation bool
}

type OpenAICompatSessionState struct {
	ResponseID           string
	TurnState            string
	ContinuationDisabled bool
}

type openAICompatSessionResponseBinding struct {
	OpenAICompatSessionState
	ExpiresAt time.Time
}

func (b openAICompatSessionResponseBinding) sessionExpiresAt() time.Time { return b.ExpiresAt }
func (b openAICompatSessionResponseBinding) sessionCost() int {
	return len(b.ResponseID) + len(b.TurnState)
}
func (b openAICompatSessionResponseBinding) cloneSessionValue() sessionMemoryValue {
	b.ResponseID = strings.Clone(b.ResponseID)
	b.TurnState = strings.Clone(b.TurnState)
	return b
}

func openAICompatContinuationEnabled(account *Account, model string) bool {
	if account == nil || account.Type != AccountTypeAPIKey {
		return false
	}
	return shouldAutoInjectPromptCacheKeyForCompat(model)
}

func trimAnthropicCompatResponsesInputToLatestTurn(req *apicompat.ResponsesRequest) {
	if req == nil || len(req.Input) == 0 {
		return
	}

	var items []apicompat.ResponsesInputItem
	if err := json.Unmarshal(req.Input, &items); err != nil || len(items) == 0 {
		return
	}

	start := latestAnthropicCompatResponsesInputTurnStart(items)
	trimmed := append([]apicompat.ResponsesInputItem(nil), items[start:]...)
	if len(trimmed) == len(items) {
		return
	}
	if input, err := json.Marshal(trimmed); err == nil {
		req.Input = input
	}
}

func latestAnthropicCompatResponsesInputTurnStart(items []apicompat.ResponsesInputItem) int {
	if len(items) == 0 {
		return 0
	}

	start := len(items) - 1
	last := items[start]
	switch {
	case last.Type == "function_call_output":
		for start > 0 && items[start-1].Type == "function_call_output" {
			start--
		}
	case last.Type == "message" && last.Role == "user":
		for start > 0 && items[start-1].Type == "function_call_output" {
			start--
		}
	default:
		return start
	}

	return expandAnthropicCompatResponsesInputToolCallStart(items, start)
}

func expandAnthropicCompatResponsesInputToolCallStart(items []apicompat.ResponsesInputItem, start int) int {
	if start < 0 || start >= len(items) {
		return start
	}

	needed := make(map[string]struct{})
	for i := start; i < len(items); i++ {
		if items[i].Type != "function_call_output" {
			continue
		}
		callID := strings.TrimSpace(items[i].CallID)
		if callID != "" {
			needed[callID] = struct{}{}
		}
	}
	if len(needed) == 0 {
		return start
	}

	expandedStart := start
	for i := start - 1; i >= 0 && len(needed) > 0; i-- {
		if items[i].Type != "function_call" {
			continue
		}
		callID := strings.TrimSpace(items[i].CallID)
		if _, ok := needed[callID]; !ok {
			continue
		}
		delete(needed, callID)
		expandedStart = i
	}
	return expandedStart
}

func isOpenAICompatPreviousResponseNotFound(statusCode int, upstreamMsg string, upstreamBody []byte) bool {
	if statusCode != http.StatusBadRequest && statusCode != http.StatusNotFound {
		return false
	}
	check := func(s string) bool {
		lower := strings.ToLower(strings.TrimSpace(s))
		return strings.Contains(lower, "previous_response_not_found") ||
			lower == "previous_response_id is not available for this user" ||
			(strings.Contains(lower, "previous response") && strings.Contains(lower, "not found")) ||
			(strings.Contains(lower, "unsupported parameter") && strings.Contains(lower, "previous_response_id"))
	}
	if check(upstreamMsg) || check(string(upstreamBody)) {
		return true
	}
	return check(gjson.GetBytes(upstreamBody, "error.code").String()) ||
		check(gjson.GetBytes(upstreamBody, "error.message").String())
}

func isOpenAICompatPreviousResponseUnsupported(statusCode int, upstreamMsg string, upstreamBody []byte) bool {
	if statusCode != http.StatusBadRequest {
		return false
	}
	check := func(s string) bool {
		lower := strings.ToLower(strings.TrimSpace(s))
		if !strings.Contains(lower, "previous_response_id") {
			return false
		}
		return strings.Contains(lower, "unsupported parameter") ||
			strings.Contains(lower, "only supported on responses websocket") ||
			strings.Contains(lower, "not supported") ||
			strings.Contains(lower, "is not available for this user") ||
			strings.Contains(lower, "requires an openai api-key account for http requests")
	}
	if check(upstreamMsg) || check(string(upstreamBody)) {
		return true
	}
	return check(gjson.GetBytes(upstreamBody, "error.code").String()) ||
		check(gjson.GetBytes(upstreamBody, "error.message").String())
}

func openAICompatSessionResponseKey(c *gin.Context, account *Account, promptCacheKey string) string {
	key := strings.TrimSpace(promptCacheKey)
	if account == nil || key == "" {
		return ""
	}
	apiKeyID := int64(0)
	if c != nil {
		apiKeyID = getAPIKeyIDFromContext(c)
	}
	return strings.Join([]string{
		strconv.FormatInt(account.ID, 10),
		strconv.FormatInt(apiKeyID, 10),
		key,
	}, "\x00")
}

func (s *OpenAIGatewayService) openAICompatSession(ctx context.Context, c *gin.Context, account *Account, promptCacheKey string) OpenAICompatSessionState {
	key := openAICompatSessionResponseKey(c, account, promptCacheKey)
	if s == nil || key == "" {
		return OpenAICompatSessionState{}
	}
	if cache, ok := s.cache.(OpenAICompatSessionCache); ok {
		cacheCtx, cancel := withOpenAIWSStateStoreRedisTimeout(ctx, openAITurnStateRedisTimeout)
		defer cancel()
		// Do not hold the local write lock over network I/O. A late Redis
		// snapshot must not replace a newer fallback written in the meantime.
		before, _ := s.openaiCompatSessionResponses.Load(key)
		start := time.Now()
		state, ttl, err := cache.GetOpenAICompatSession(cacheCtx, key)
		if err == nil {
			s.openaiCompatSessionMu.Lock()
			if current, _ := s.openaiCompatSessionResponses.Load(key); current == before {
				s.storeOpenAICompatSession(key, state, start.Add(ttl))
			}
			s.openaiCompatSessionMu.Unlock()
			return state
		}
	}
	return s.localOpenAICompatSession(key)
}

func (s *OpenAIGatewayService) localOpenAICompatSession(key string) OpenAICompatSessionState {
	raw, _ := s.openaiCompatSessionResponses.Load(key)
	binding, ok := raw.(openAICompatSessionResponseBinding)
	if !ok || !binding.ExpiresAt.After(time.Now()) {
		return OpenAICompatSessionState{}
	}
	return binding.OpenAICompatSessionState
}

func (s *OpenAIGatewayService) storeOpenAICompatSession(key string, state OpenAICompatSessionState, expiresAt time.Time) {
	if state == (OpenAICompatSessionState{}) {
		s.openaiCompatSessionResponses.Delete(key)
		return
	}
	s.openaiCompatSessionResponses.Store(key, openAICompatSessionResponseBinding{OpenAICompatSessionState: state, ExpiresAt: expiresAt})
}

func (state *OpenAICompatSessionState) apply(update OpenAICompatSessionUpdate) {
	if update.TurnState != "" {
		state.TurnState = update.TurnState
	}
	if update.DisableContinuation {
		state.ContinuationDisabled = true
		state.ResponseID = ""
	} else if update.ResponseID != nil && !state.ContinuationDisabled {
		state.ResponseID = *update.ResponseID
	}
}

func (s *OpenAIGatewayService) updateOpenAICompatSession(ctx context.Context, key string, update OpenAICompatSessionUpdate) {
	if s == nil || key == "" {
		return
	}
	ttl := s.openAIWSResponseStickyTTL()
	// Serialize local read-modify-write only. Redis merges fields atomically.
	s.openaiCompatSessionMu.Lock()
	state := s.localOpenAICompatSession(key)
	state.apply(update)
	s.storeOpenAICompatSession(key, state, time.Now().Add(ttl))
	s.openaiCompatSessionMu.Unlock()

	if cache, ok := s.cache.(OpenAICompatSessionCache); ok {
		cacheCtx, cancel := withOpenAIWSStateStoreRedisTimeout(ctx, openAITurnStateRedisTimeout)
		defer cancel()
		_ = cache.UpdateOpenAICompatSession(cacheCtx, key, update, ttl)
	}
}

func (s *OpenAIGatewayService) getOpenAICompatSessionResponseID(ctx context.Context, c *gin.Context, account *Account, promptCacheKey string) string {
	state := s.openAICompatSession(ctx, c, account, promptCacheKey)
	if state.ContinuationDisabled {
		return ""
	}
	return state.ResponseID
}

func (s *OpenAIGatewayService) bindOpenAICompatSessionResponseID(ctx context.Context, c *gin.Context, account *Account, promptCacheKey, responseID string) {
	if id := strings.TrimSpace(responseID); id != "" {
		s.updateOpenAICompatSession(ctx, openAICompatSessionResponseKey(c, account, promptCacheKey), OpenAICompatSessionUpdate{ResponseID: &id})
	}
}

func (s *OpenAIGatewayService) deleteOpenAICompatSessionResponseID(ctx context.Context, c *gin.Context, account *Account, promptCacheKey string) {
	s.updateOpenAICompatSession(ctx, openAICompatSessionResponseKey(c, account, promptCacheKey), OpenAICompatSessionUpdate{ResponseID: new(string)})
}

func (s *OpenAIGatewayService) disableOpenAICompatSessionContinuation(ctx context.Context, c *gin.Context, account *Account, promptCacheKey string) {
	s.updateOpenAICompatSession(ctx, openAICompatSessionResponseKey(c, account, promptCacheKey), OpenAICompatSessionUpdate{DisableContinuation: true})
}

func (s *OpenAIGatewayService) isOpenAICompatSessionContinuationDisabled(ctx context.Context, c *gin.Context, account *Account, promptCacheKey string) bool {
	return s.openAICompatSession(ctx, c, account, promptCacheKey).ContinuationDisabled
}

func (s *OpenAIGatewayService) getOpenAICompatSessionTurnState(ctx context.Context, c *gin.Context, account *Account, promptCacheKey string) string {
	return s.openAICompatSession(ctx, c, account, promptCacheKey).TurnState
}

func (s *OpenAIGatewayService) bindOpenAICompatSessionTurnState(ctx context.Context, c *gin.Context, account *Account, promptCacheKey, turnState string) {
	if state := strings.TrimSpace(turnState); state != "" {
		s.updateOpenAICompatSession(ctx, openAICompatSessionResponseKey(c, account, promptCacheKey), OpenAICompatSessionUpdate{TurnState: state})
	}
}
