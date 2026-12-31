package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const openAIStreamEncryptedRecoveryPrompt = "issue-7708-session"

func openAIStreamEncryptedRecoveryBody() []byte {
	return []byte(`{
		"model":"gpt-5",
		"stream":true,
		"prompt_cache_key":"` + openAIStreamEncryptedRecoveryPrompt + `",
		"input":[
			{"type":"reasoning","id":"rs_1","encrypted_content":"stale-ciphertext","summary":[{"type":"summary_text","text":"keep me"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]},
			{"type":"function_call_output","call_id":"call_1","output":"tool result"}
		]
	}`)
}

func openAIStreamEncryptedRecoveryResponse(events ...string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":  []string{"text/event-stream"},
			"X-Request-Id":  []string{"rid-7708"},
			"Cache-Control": []string{"no-cache"},
		},
		Body: io.NopCloser(strings.NewReader(strings.Join(events, ""))),
	}
}

func openAIStreamEncryptedRecoveryCreatedEvent() string {
	return "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_7708\",\"model\":\"gpt-5\"}}\n\n"
}

func openAIStreamEncryptedRecoveryErrorEvent(code, message string) string {
	codeField := ""
	if code != "" {
		codeField = `"code":` + strconv.Quote(code) + `,`
	}
	return "event: error\ndata: {\"type\":\"error\",\"sequence_number\":1,\"error\":{" + codeField +
		`"message":` + strconv.Quote(message) + `,"param":null,"type":"invalid_request_error"}}` + "\n\n"
}

func openAIStreamEncryptedRecoveryCompletedEvent() string {
	return "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_7708\",\"model\":\"gpt-5\",\"usage\":{\"input_tokens\":10,\"output_tokens\":2,\"total_tokens\":12}}}\n\n"
}

func openAIStreamEncryptedRecoveryService(responses ...*http.Response) (*OpenAIGatewayService, *httpUpstreamRecorder) {
	upstream := &httpUpstreamRecorder{responses: responses}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	return &OpenAIGatewayService{
		cfg:           cfg,
		httpUpstream:  upstream,
		toolCorrector: NewCodexToolCorrector(),
	}, upstream
}

func openAIStreamEncryptedRecoveryAccount() *Account {
	return &Account{
		ID:          7708,
		Name:        "openai-apikey",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://example.com",
		},
		Extra: map[string]any{"use_responses_api": true},
	}
}

func openAIStreamEncryptedRecoveryContext() (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	return c, recorder
}

func TestOpenAIStreamInvalidEncryptedContentRecoveryStripsAndRetriesSameAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)

	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", "Encrypted function output content could not be decrypted or decoded."),
		),
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryCompletedEvent(),
		),
	)
	c, recorder := openAIStreamEncryptedRecoveryContext()
	account := openAIStreamEncryptedRecoveryAccount()

	result, err := svc.Forward(context.Background(), c, account, openAIStreamEncryptedRecoveryBody())
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "resp_7708", result.ResponseID)
	require.Equal(t, 10, result.Usage.InputTokens)
	require.Len(t, upstream.bodies, 2, "the stream failure must be retried exactly once")

	require.Equal(t, "stale-ciphertext", gjson.GetBytes(upstream.bodies[0], "input.0.encrypted_content").String())
	require.False(t, gjson.GetBytes(upstream.bodies[1], "input.0.encrypted_content").Exists(), "retry body must drop the stale ciphertext")
	require.Equal(t, "keep me", gjson.GetBytes(upstream.bodies[1], "input.0.summary.0.text").String())
	require.Equal(t, "tool result", gjson.GetBytes(upstream.bodies[1], "input.2.output").String())

	// The upstream failure remains visible in operations even though the turn
	// eventually succeeded.
	rawEvents, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok, "stream invalid_encrypted_content must be recorded as an ops upstream error")
	events, ok := rawEvents.([]*OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.Len(t, events, 1)
	require.Equal(t, "stream_failed", events[0].Kind)
	require.Contains(t, events[0].Message, "Encrypted function output content")

	require.Contains(t, recorder.Body.String(), "response.completed")
}

func TestOpenAIStreamInvalidEncryptedContentLineageStripsNextTurn(t *testing.T) {
	gin.SetMode(gin.TestMode)

	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", "Encrypted function output content could not be decrypted or decoded."),
		),
		openAIStreamEncryptedRecoveryResponse(openAIStreamEncryptedRecoveryCreatedEvent(), openAIStreamEncryptedRecoveryCompletedEvent()),
		openAIStreamEncryptedRecoveryResponse(openAIStreamEncryptedRecoveryCreatedEvent(), openAIStreamEncryptedRecoveryCompletedEvent()),
	)
	account := openAIStreamEncryptedRecoveryAccount()
	body := openAIStreamEncryptedRecoveryBody()

	firstCtx, _ := openAIStreamEncryptedRecoveryContext()
	_, err := svc.Forward(context.Background(), firstCtx, account, body)
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 2)

	// The same client history in the next turn must be stripped before the first
	// upstream request instead of being rejected again.
	secondCtx, _ := openAIStreamEncryptedRecoveryContext()
	_, err = svc.Forward(context.Background(), secondCtx, account, body)
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 3, "second turn should not need its own retry")
	require.False(t, gjson.GetBytes(upstream.bodies[2], "input.0.encrypted_content").Exists())
	require.Equal(t, "keep me", gjson.GetBytes(upstream.bodies[2], "input.0.summary.0.text").String())
}

func TestOpenAIStreamInvalidEncryptedContentRetryIsBounded(t *testing.T) {
	gin.SetMode(gin.TestMode)

	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", "Encrypted function output content could not be decrypted or decoded."),
		),
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", "Encrypted function output content could not be decrypted or decoded."),
		),
	)
	c, recorder := openAIStreamEncryptedRecoveryContext()

	_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), openAIStreamEncryptedRecoveryBody())
	require.Error(t, err)
	require.Len(t, upstream.bodies, 2, "a repeated rejection must not loop")
	require.Contains(t, recorder.Body.String(), "invalid_encrypted_content", "the client still receives the upstream error")
}

func TestOpenAIStreamInvalidEncryptedContentMessageOnlyIsRecovered(t *testing.T) {
	gin.SetMode(gin.TestMode)

	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryErrorEvent("", "Encrypted function output content could not be decrypted or decoded."),
		),
		openAIStreamEncryptedRecoveryResponse(openAIStreamEncryptedRecoveryCreatedEvent(), openAIStreamEncryptedRecoveryCompletedEvent()),
	)
	c, _ := openAIStreamEncryptedRecoveryContext()

	_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), openAIStreamEncryptedRecoveryBody())
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 2)
	require.False(t, gjson.GetBytes(upstream.bodies[1], "input.0.encrypted_content").Exists())
}

func TestOpenAIStreamInvalidEncryptedContentDoesNotReplayAfterOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)

	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n",
			openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", "Encrypted function output content could not be decrypted or decoded."),
		),
	)
	c, recorder := openAIStreamEncryptedRecoveryContext()

	_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), openAIStreamEncryptedRecoveryBody())
	require.Error(t, err)
	require.Len(t, upstream.bodies, 1, "no replay once semantic output has been committed")
	require.Contains(t, recorder.Body.String(), "hello")
}

func TestOpenAIStreamInvalidEncryptedContentWithoutStrippableItemsDoesNotReplay(t *testing.T) {
	gin.SetMode(gin.TestMode)

	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", "Encrypted function output content could not be decrypted or decoded."),
		),
	)
	c, recorder := openAIStreamEncryptedRecoveryContext()
	body := []byte(`{"model":"gpt-5","stream":true,"prompt_cache_key":"` + openAIStreamEncryptedRecoveryPrompt + `","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`)

	_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), body)
	require.Error(t, err)
	require.Len(t, upstream.bodies, 1, "the existing recovery only strips reasoning/compaction ciphertext")
	require.Contains(t, recorder.Body.String(), "invalid_encrypted_content")
}

func TestOpenAIStreamOrdinaryErrorDoesNotTriggerEncryptedContentRecovery(t *testing.T) {
	gin.SetMode(gin.TestMode)

	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryErrorEvent("server_error", "The server had an error while processing your request."),
		),
	)
	c, _ := openAIStreamEncryptedRecoveryContext()

	_, err := svc.Forward(context.Background(), c, openAIStreamEncryptedRecoveryAccount(), openAIStreamEncryptedRecoveryBody())
	require.Error(t, err)
	require.Len(t, upstream.bodies, 1)
}

func TestOpenAIStreamInvalidEncryptedContentResponseFailedIsRecovered(t *testing.T) {
	gin.SetMode(gin.TestMode)

	failedEvent := "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_7708\",\"model\":\"gpt-5\",\"status\":\"failed\",\"error\":{\"code\":\"invalid_encrypted_content\",\"message\":\"Encrypted function output content could not be decrypted or decoded.\"}}}\n\n"
	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIStreamEncryptedRecoveryResponse(openAIStreamEncryptedRecoveryCreatedEvent(), failedEvent),
		openAIStreamEncryptedRecoveryResponse(openAIStreamEncryptedRecoveryCreatedEvent(), openAIStreamEncryptedRecoveryCompletedEvent()),
	)
	c, _ := openAIStreamEncryptedRecoveryContext()
	account := openAIStreamEncryptedRecoveryAccount()
	account.Type = AccountTypeOAuth
	account.Credentials = map[string]any{
		"access_token":       "oauth-access-token",
		"chatgpt_account_id": "acct-7708",
	}

	_, err := svc.Forward(context.Background(), c, account, openAIStreamEncryptedRecoveryBody())
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 2)
	require.False(t, gjson.GetBytes(upstream.bodies[1], "input.0.encrypted_content").Exists())
}

// Codex OAuth streams may emit a bare error and then flip to a successful
// terminal. Recovery must wait for the authoritative response.failed instead of
// replaying a stream that would have succeeded.
func TestOpenAIStreamOAuthBareEncryptedContentErrorWaitsForTerminal(t *testing.T) {
	gin.SetMode(gin.TestMode)

	svc, upstream := openAIStreamEncryptedRecoveryService(
		openAIStreamEncryptedRecoveryResponse(
			openAIStreamEncryptedRecoveryCreatedEvent(),
			openAIStreamEncryptedRecoveryErrorEvent("invalid_encrypted_content", "Encrypted function output content could not be decrypted or decoded."),
			openAIStreamEncryptedRecoveryCompletedEvent(),
		),
	)
	c, _ := openAIStreamEncryptedRecoveryContext()
	account := openAIStreamEncryptedRecoveryAccount()
	account.Type = AccountTypeOAuth
	account.Credentials = map[string]any{
		"access_token":       "oauth-access-token",
		"chatgpt_account_id": "acct-7708",
	}

	result, err := svc.Forward(context.Background(), c, account, openAIStreamEncryptedRecoveryBody())
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.bodies, 1, "a flipped bare error must not be replayed")
	require.Equal(t, "stale-ciphertext", gjson.GetBytes(upstream.bodies[0], "input.0.encrypted_content").String())
}

func TestOpenAIStreamInvalidEncryptedContentClassifier(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		want    bool
	}{
		{"coded error event", `{"type":"error","error":{"code":"invalid_encrypted_content","message":"Encrypted function output content could not be decrypted or decoded."}}`, true},
		{"coded response.failed", `{"type":"response.failed","response":{"error":{"code":"invalid_encrypted_content","message":"bad"}}}`, true},
		{"encrypted function output message without code", `{"type":"error","error":{"message":"Encrypted function output content could not be decrypted or decoded."}}`, true},
		{"wrapped code in message", `{"type":"error","error":{"code":null,"message":"{\"error\":{\"code\":\"invalid_encrypted_content\"}}"}}`, true},
		{"ordinary server error", `{"type":"error","error":{"code":"server_error","message":"overloaded"}}`, false},
		{"unrelated encrypted reasoning wording", `{"type":"error","error":{"message":"The encrypted content could not be verified."}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, openAIStreamInvalidEncryptedContentEvent([]byte(tc.payload)))
		})
	}
}

func TestOpenAIPayloadHasStrippableEncryptedContent(t *testing.T) {
	require.True(t, openAIPayloadHasStrippableEncryptedContent([]byte(`{"input":[{"type":"reasoning","encrypted_content":"cipher"}]}`)))
	require.True(t, openAIPayloadHasStrippableEncryptedContent([]byte(`{"input":[{"type":"compaction","encrypted_content":"cipher"}]}`)))
	require.False(t, openAIPayloadHasStrippableEncryptedContent([]byte(`{"input":[{"type":"message","content":"plain"}]}`)))
	require.False(t, openAIPayloadHasStrippableEncryptedContent(nil))
	// A message whose content[] carries ciphertext fragments is not covered by
	// the existing strip logic (#8301) and must not trigger a replay.
	require.False(t, openAIPayloadHasStrippableEncryptedContent([]byte(`{"input":[{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"cipher"}]}]}`)))
}
