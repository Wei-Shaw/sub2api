package service

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// openAIChatStreamError 是 Chat Completions 流内的报错。vLLM 报错后仍会发 [DONE]。
type openAIChatStreamError struct {
	payload []byte
	message string
}

func (e *openAIChatStreamError) Error() string { return "upstream stream error: " + e.message }

func parseOpenAIChatStreamError(payload string) *openAIChatStreamError {
	if !gjson.Get(payload, "error").IsObject() {
		return nil
	}
	return &openAIChatStreamError{payload: []byte(payload), message: extractOpenAISSEErrorMessage([]byte(payload))}
}

// openAIChatStreamRejection 返回 err 里错在请求本身的流内报错，没有则返回 nil。
func openAIChatStreamRejection(err error) *openAIChatStreamError {
	var streamErr *openAIChatStreamError
	if !errors.As(err, &streamErr) {
		return nil
	}
	payload := streamErr.payload
	// vLLM 的 CamelCase type 加数字 code、只有 type 的 content_filter，换成仓库认得的写法再分类。
	switch upstream := gjson.GetBytes(payload, "error"); upstream.Get("type").String() + " " + upstream.Get("code").String() {
	case "BadRequestError 400", "UnprocessableEntityError 422", "content_filter ":
		if normalized, setErr := sjson.SetBytes(payload, "error.type", "bad_request_error"); setErr == nil {
			payload = normalized
		}
	}
	status, _ := openAIStreamExplicitErrorStatus(payload)
	if isOpenAIStreamDeterministicClientError(payload, streamErr.message) || isOpenAIUpstreamSafetyRefusal(cmp.Or(status, http.StatusOK), payload) {
		return streamErr
	}
	return nil
}

// rejectedChatStreamError 给出请求被拒时回给客户端的错误并标记为请求级失败，否则 status 为 0。
func (s *OpenAIGatewayService) rejectedChatStreamError(c *gin.Context, account *Account, err error) (status int, errType, code, message string) {
	rejection := openAIChatStreamRejection(err)
	if rejection == nil {
		return 0, "", "", ""
	}
	status = http.StatusBadRequest
	errType, code, _, message = openAINonStreamingClientErrorPayload(account, rejection.payload, s.sanitizeOpenAICompatClientErrorMessage(c, account, rejection.message))
	explicit, _ := openAIStreamExplicitErrorStatus(rejection.payload)
	if ruleStatus, ruleType, ruleMessage, matched := applyErrorPassthroughRule(c, account.Platform, cmp.Or(explicit, status), rejection.payload, status, errType, message); matched {
		status, errType, message = ruleStatus, ruleType, firstNonEmpty(ruleMessage, message)
	}
	MarkOpsRequestScopedError(c, errType)
	setOpsUpstreamError(c, http.StatusBadRequest, message, "")
	return status, errType, firstNonEmpty(code, errType), message
}

// failChatStreamAsResponses 接着本流的 id 和序号发 response.failed；没发过事件时只回被拒的请求。
func (s *OpenAIGatewayService) failChatStreamAsResponses(c *gin.Context, account *Account, state *apicompat.ChatCompletionsToResponsesStreamState, err error) {
	status, errType, code, message := s.rejectedChatStreamError(c, account, err)
	if status == 0 {
		if !state.CreatedSent {
			return
		}
		code, message = "upstream_error", "Upstream request failed"
	}
	MarkResponseCommitted(c)
	failure := gin.H{"type": errType, "code": code, "message": message}
	if !state.CreatedSent && !isOpenAISSEStreamCommitted(c) {
		c.JSON(status, gin.H{"error": failure})
		return
	}
	MarkOpsStreamErrorValue(c, OpsStreamError{
		ErrType: cmp.Or(errType, "upstream_error"), Code: code, Message: message,
		IntendedStatus: cmp.Or(status, http.StatusBadGateway), RequestScoped: status != 0,
	})
	source, _ := json.Marshal(gin.H{"sequence_number": state.SequenceNumber, "error": failure})
	_, _ = fmt.Fprint(c.Writer, buildOpenAIResponseFailedSSE(cmp.Or(state.CreatedID, state.ResponseID), state.Model, state.Created, source, ""))
	c.Writer.Flush()
}
