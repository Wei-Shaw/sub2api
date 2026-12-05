package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// geminiOpenAIOutput selects the last step of the shared native Gemini bridge.
// Both protocols use the same parsed usage and tool invocation state.
type geminiOpenAIOutput struct {
	responses      bool
	includeUsage   bool
	responseFormat json.RawMessage
	clientTools    apicompat.ResponsesClientToolMapping
}

// ForwardAsResponses uses Gemini native endpoints, rather than assuming the
// Gemini account also exposes an Anthropic-compatible /v1/messages endpoint.
func (s *GeminiMessagesCompatService) ForwardAsResponses(
	ctx context.Context, c *gin.Context, account *Account, body []byte,
) (*ForwardResult, error) {
	startTime := time.Now()
	normalized, _, err := normalizeOpenAIResponsesLegacyIngressWithConfig(s.cfg, body)
	if err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	adapted, clientTools, err := adaptResponsesClientToolsForAnthropic(normalized)
	if err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	var req apicompat.ResponsesRequest
	if err := json.Unmarshal(adapted, &req); err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return nil, err
	}
	if strings.TrimSpace(req.Model) == "" {
		err := fmt.Errorf("model is required")
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	anthropicReq, err := apicompat.ResponsesToAnthropicRequest(&req)
	if err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	anthropicReq.Stream = req.Stream
	claudeBody, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("marshal Gemini Responses request: %w", err)
	}
	output := geminiOpenAIOutput{responses: true, clientTools: clientTools}
	if req.Text != nil {
		output.responseFormat = req.Text.Format
		if gjson.GetBytes(req.Text.Format, "type").String() == "json_schema" {
			// Responses keeps schema/name alongside type; the shared Gemini
			// response_format converter expects the Chat json_schema envelope.
			output.responseFormat, err = json.Marshal(map[string]json.RawMessage{
				"type":        json.RawMessage(`"json_schema"`),
				"json_schema": req.Text.Format,
			})
			if err != nil {
				return nil, fmt.Errorf("marshal Gemini Responses text format: %w", err)
			}
		}
	}
	return s.forwardClaudeBodyAsOpenAI(ctx, c, account, claudeBody, req.Model, req.Stream, output, startTime)
}

func (output geminiOpenAIOutput) writeResponse(c *gin.Context, response *apicompat.ResponsesResponse, model string) error {
	if !output.responses {
		c.JSON(http.StatusOK, apicompat.ResponsesToChatCompletions(response, model))
		return nil
	}
	payload, err := json.Marshal(response)
	if err != nil {
		return err
	}
	payload = reverseToolNamesIfPresent(c, payload)
	payload, _, err = apicompat.RestoreResponsesClientToolPayload(payload, output.clientTools)
	if err != nil {
		return err
	}
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
	return nil
}
