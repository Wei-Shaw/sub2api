package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const invalidEncryptedReasoningUpstreamBody = `{"error":{"message":"invalid encrypted reasoning"}}`

const invalidEncryptedReasoningRequestBody = `{"model":"gpt-5.2","stream":false,"input":[` +
	`{"type":"reasoning","id":"rs_foreign","summary":[],"encrypted_content":"gAAAAforeign"},` +
	`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`

func newInvalidEncryptedReasoningTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newInvalidEncryptedReasoningPassthroughAccount() *Account {
	return &Account{
		ID: 3905, Name: "relay", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://relay.example.test"},
		Extra:       map[string]any{"openai_passthrough": true},
		Status:      StatusActive, Schedulable: true,
	}
}

func newInvalidEncryptedReasoningTestContext(body string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(body)))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, rec
}

func TestOpenAIPassthrough_InvalidEncryptedReasoningRetriesOnceWithoutEncryptedItems(t *testing.T) {
	c, rec := newInvalidEncryptedReasoningTestContext(invalidEncryptedReasoningRequestBody)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		newInvalidEncryptedReasoningTestResponse(http.StatusBadRequest, invalidEncryptedReasoningUpstreamBody),
		newInvalidEncryptedReasoningTestResponse(http.StatusOK,
			`{"id":"resp_1","object":"response","model":"gpt-5.2","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

	_, err := svc.Forward(context.Background(), c, newInvalidEncryptedReasoningPassthroughAccount(), []byte(invalidEncryptedReasoningRequestBody))

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, upstream.bodies, 2)
	require.Contains(t, string(upstream.bodies[0]), "encrypted_content")
	retryBody := upstream.bodies[1]
	require.NotContains(t, string(retryBody), "encrypted_content")
	require.NotContains(t, string(retryBody), "rs_foreign")
	require.Equal(t, "hi", gjson.GetBytes(retryBody, "input.0.content.0.text").String())
}

func TestOpenAIPassthrough_InvalidEncryptedReasoningRetriesAtMostOnce(t *testing.T) {
	c, rec := newInvalidEncryptedReasoningTestContext(invalidEncryptedReasoningRequestBody)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		newInvalidEncryptedReasoningTestResponse(http.StatusBadRequest, invalidEncryptedReasoningUpstreamBody),
		newInvalidEncryptedReasoningTestResponse(http.StatusBadRequest, invalidEncryptedReasoningUpstreamBody),
		newInvalidEncryptedReasoningTestResponse(http.StatusBadRequest, invalidEncryptedReasoningUpstreamBody),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

	_, err := svc.Forward(context.Background(), c, newInvalidEncryptedReasoningPassthroughAccount(), []byte(invalidEncryptedReasoningRequestBody))

	require.Error(t, err)
	require.Len(t, upstream.bodies, 2)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "invalid encrypted reasoning")
}

func TestOpenAIPassthrough_InvalidEncryptedReasoningWithoutEncryptedItemsDoesNotRetry(t *testing.T) {
	body := `{"model":"gpt-5.2","stream":false,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`
	c, rec := newInvalidEncryptedReasoningTestContext(body)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		newInvalidEncryptedReasoningTestResponse(http.StatusBadRequest, invalidEncryptedReasoningUpstreamBody),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

	_, err := svc.Forward(context.Background(), c, newInvalidEncryptedReasoningPassthroughAccount(), []byte(body))

	require.Error(t, err)
	require.Len(t, upstream.bodies, 1)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestIsOpenAIInvalidEncryptedContentError_MessageOnlyVariant(t *testing.T) {
	body := []byte(invalidEncryptedReasoningUpstreamBody)
	require.True(t, isOpenAIInvalidEncryptedContentError(http.StatusBadRequest, "invalid encrypted reasoning", body))
	require.True(t, isOpenAIInvalidEncryptedContentError(http.StatusBadRequest, "", body))
	require.False(t, isOpenAIInvalidEncryptedContentError(http.StatusInternalServerError, "invalid encrypted reasoning", body))
	require.False(t, isOpenAIInvalidEncryptedContentError(http.StatusBadRequest, "model not found", []byte(`{"error":{"message":"model not found"}}`)))
}

func TestClassifyOpenAIWSErrorEvent_InvalidEncryptedReasoningMessage(t *testing.T) {
	reason, recoverable := classifyOpenAIWSErrorEventFromRaw("", "", "Invalid encrypted reasoning")
	require.Equal(t, "invalid_encrypted_content", reason)
	require.True(t, recoverable)
}
