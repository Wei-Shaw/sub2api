package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
)

type geminiOpenAIProtocol int

const (
	geminiOpenAIProtocolChatCompletions geminiOpenAIProtocol = iota
	geminiOpenAIProtocolResponses
)

type geminiOpenAIForwardOptions struct {
	protocol           geminiOpenAIProtocol
	responseFormat     json.RawMessage
	includeUsage       bool
	clientToolMapping  apicompat.ResponsesClientToolMapping
	storeResponseState bool
	resolvedInputItems []json.RawMessage
}

// ForwardAsResponses serves OpenAI Responses API clients through Gemini native
// accounts (/v1beta generateContent / streamGenerateContent, Code Assist OAuth,
// or Vertex AI). When store is enabled (default true), it caches conversation
// state by response ID so subsequent turns with previous_response_id replay
// history against stateless Gemini upstreams.
func (s *GeminiMessagesCompatService) ForwardAsResponses(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
) (*ForwardResult, error) {
	startTime := time.Now()

	normalizedBody, normalized, err := normalizeOpenAIResponsesLegacyIngressWithConfig(s.cfg, body)
	if err != nil {
		return nil, s.writeGeminiResponsesError(c, http.StatusBadRequest, "invalid_request_error", "", "", err.Error())
	}
	if normalized {
		body = normalizedBody
	}

	resolvedBody, resolvedInputItems, shouldStore, prevID, err := s.resolveGeminiResponsesPreviousHistory(ctx, c, body)
	if err != nil {
		if errors.Is(err, ErrGeminiResponsesStateNotFound) {
			return nil, s.writeGeminiResponsesError(
				c,
				http.StatusBadRequest,
				"invalid_request_error",
				"previous_response_not_found",
				"previous_response_id",
				fmt.Sprintf("Previous response with id %q not found.", prevID),
			)
		}
		if prevID != "" {
			return nil, s.writeGeminiResponsesError(c, http.StatusServiceUnavailable, "api_error", "server_error", "", "Failed to load previous response state")
		}
		return nil, s.writeGeminiResponsesError(c, http.StatusBadRequest, "invalid_request_error", "", "", err.Error())
	}

	adaptedBody, clientToolMapping, err := adaptResponsesClientToolsForAnthropic(resolvedBody)
	if err != nil {
		return nil, s.writeGeminiResponsesError(c, http.StatusBadRequest, "invalid_request_error", "", "", err.Error())
	}

	var responsesReq apicompat.ResponsesRequest
	if err := json.Unmarshal(adaptedBody, &responsesReq); err != nil {
		return nil, s.writeGeminiResponsesError(c, http.StatusBadRequest, "invalid_request_error", "", "", "Failed to parse request body")
	}
	if strings.TrimSpace(responsesReq.Model) == "" {
		return nil, s.writeGeminiResponsesError(c, http.StatusBadRequest, "invalid_request_error", "", "model", "model is required")
	}

	originalModel := responsesReq.Model
	clientStream := responsesReq.Stream

	anthropicReq, err := apicompat.ResponsesToAnthropicRequest(&responsesReq)
	if err != nil {
		return nil, s.writeGeminiResponsesError(c, http.StatusBadRequest, "invalid_request_error", "", "", err.Error())
	}
	anthropicReq.Stream = clientStream

	claudeBody, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("marshal responses compat request: %w", err)
	}

	var responseFormat json.RawMessage
	if responsesReq.Text != nil && len(responsesReq.Text.Format) > 0 {
		responseFormat = responsesReq.Text.Format
	}

	return s.forwardClaudeBodyAsOpenAI(ctx, c, account, claudeBody, originalModel, clientStream, startTime, geminiOpenAIForwardOptions{
		protocol:           geminiOpenAIProtocolResponses,
		responseFormat:     responseFormat,
		clientToolMapping:  clientToolMapping,
		storeResponseState: shouldStore,
		resolvedInputItems: resolvedInputItems,
	})
}

func geminiResponseToResponses(
	geminiResp map[string]any,
	originalModel string,
	rawData []byte,
	usageOverride *ClaudeUsage,
) (*apicompat.ResponsesResponse, *ClaudeUsage, error) {
	claudeRespMap, usage := convertGeminiToClaudeMessage(geminiResp, originalModel, rawData, true)
	if usageOverride != nil && (usageOverride.InputTokens > 0 || usageOverride.OutputTokens > 0 || usageOverride.CacheReadInputTokens > 0) {
		usage = usageOverride
		if usageMap, ok := claudeRespMap["usage"].(map[string]any); ok {
			usageMap["input_tokens"] = usage.InputTokens
			usageMap["output_tokens"] = usage.OutputTokens
			if usage.CacheReadInputTokens > 0 {
				usageMap["cache_read_input_tokens"] = usage.CacheReadInputTokens
			}
		}
	}

	claudeBytes, err := json.Marshal(claudeRespMap)
	if err != nil {
		return nil, nil, err
	}
	var anthropicResp apicompat.AnthropicResponse
	if err := json.Unmarshal(claudeBytes, &anthropicResp); err != nil {
		return nil, nil, err
	}
	responsesResp := apicompat.AnthropicToResponsesResponse(&anthropicResp)

	if groundingInfo := extractGeminiGroundingMetadata(geminiResp); groundingInfo != nil {
		var fullText strings.Builder
		for _, item := range responsesResp.Output {
			if item.Type != "message" {
				continue
			}
			for _, part := range item.Content {
				if part.Type == "output_text" && !strings.HasPrefix(part.Text, "![image](data:") {
					_, _ = fullText.WriteString(part.Text)
				}
			}
		}
		if annotations := geminiGroundingToResponsesAnnotations(groundingInfo, fullText.String()); len(annotations) > 0 {
			attached := false
			for i := range responsesResp.Output {
				if responsesResp.Output[i].Type != "message" {
					continue
				}
				for j := range responsesResp.Output[i].Content {
					part := &responsesResp.Output[i].Content[j]
					if part.Type == "output_text" && !strings.HasPrefix(part.Text, "![image](data:") {
						part.Annotations = annotations
						attached = true
						break
					}
				}
				if attached {
					break
				}
			}
		}
		if wsItems := geminiGroundingToResponsesWebSearchItems(groundingInfo); len(wsItems) > 0 {
			responsesResp.Output = append(wsItems, responsesResp.Output...)
		}
	}

	return responsesResp, usage, nil
}

func (s *GeminiMessagesCompatService) writeGeminiResponsesJSON(
	ctx context.Context,
	c *gin.Context,
	responsesResp *apicompat.ResponsesResponse,
	opts geminiOpenAIForwardOptions,
) error {
	respBytes, err := json.Marshal(responsesResp)
	if err != nil {
		return s.writeGeminiResponsesError(c, http.StatusBadGateway, "upstream_error", "upstream_error", "", "Failed to marshal response")
	}
	if restored, changed, restoreErr := apicompat.RestoreResponsesClientToolPayload(respBytes, opts.clientToolMapping); restoreErr == nil && changed {
		respBytes = restored
		if opts.storeResponseState {
			var restoredResp apicompat.ResponsesResponse
			if json.Unmarshal(respBytes, &restoredResp) == nil {
				responsesResp = &restoredResp
			}
		}
	}
	if opts.storeResponseState && responsesResp != nil {
		s.saveGeminiResponsesState(ctx, c, responsesResp.ID, opts.resolvedInputItems, responsesResp.Output)
	}
	c.Data(http.StatusOK, "application/json", respBytes)
	return nil
}

func (s *GeminiMessagesCompatService) writeGeminiResponsesError(c *gin.Context, status int, errType, code, param, message string) error {
	MarkResponseCommitted(c)
	errBody := gin.H{
		"type":    errType,
		"message": message,
	}
	if code != "" {
		errBody["code"] = code
	} else if errType != "" {
		errBody["code"] = errType
	}
	if param != "" {
		errBody["param"] = param
	}
	c.JSON(status, gin.H{
		"error": errBody,
	})
	return fmt.Errorf("%s", message)
}
