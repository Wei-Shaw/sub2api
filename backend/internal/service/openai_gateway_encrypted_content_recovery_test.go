package service

import (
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

func testMap(t *testing.T, value any) map[string]any {
	t.Helper()
	m, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", value)
	}
	return m
}

func testSlice(t *testing.T, value any) []any {
	t.Helper()
	s, ok := value.([]any)
	if !ok {
		t.Fatalf("expected []any, got %T", value)
	}
	return s
}

func TestTrimOpenAIEncryptedContentParts_DropsEncryptedFragments(t *testing.T) {
	reqBody := map[string]any{
		"input": []any{
			map[string]any{
				"type": "agent_message",
				"id":   "amsg_1",
				"content": []any{
					map[string]any{"type": "input_text", "text": "task envelope"},
					map[string]any{"type": "encrypted_content", "encrypted_content": "OPAQUE"},
				},
			},
			map[string]any{"type": "message", "role": "user", "content": "hello"},
		},
	}

	changed := trimOpenAIEncryptedContentParts(reqBody)
	require.True(t, changed)

	input, ok := reqBody["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 2)
	agent, ok := input[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "amsg_1", agent["id"], "the item itself must survive")
	parts, ok := agent["content"].([]any)
	require.True(t, ok)
	require.Len(t, parts, 1)
	part, ok := parts[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "input_text", part["type"])
	require.Equal(t, "task envelope", part["text"])
	message, ok := input[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "hello", message["content"], "unrelated items must be untouched")
}

func TestTrimOpenAIEncryptedContentParts_DropsItemWithOnlyEncryptedContent(t *testing.T) {
	t.Run("array_input", func(t *testing.T) {
		reqBody := map[string]any{
			"input": []any{
				map[string]any{"type": "message", "role": "assistant", "content": []any{
					map[string]any{"type": "encrypted_content", "encrypted_content": "OPAQUE"},
				}},
				map[string]any{"type": "message", "role": "user", "content": "keep"},
			},
		}

		changed := trimOpenAIEncryptedContentParts(reqBody)
		require.True(t, changed)
		input, ok := reqBody["input"].([]any)
		require.True(t, ok)
		require.Len(t, input, 1)
		require.Equal(t, "keep", testMap(t, input[0])["content"])
	})

	t.Run("single_item_input_dropped", func(t *testing.T) {
		reqBody := map[string]any{
			"input": map[string]any{"type": "agent_message", "content": map[string]any{
				"type": "encrypted_content", "encrypted_content": "OPAQUE",
			}},
		}

		changed := trimOpenAIEncryptedContentParts(reqBody)
		require.True(t, changed)
		_, hasInput := reqBody["input"]
		require.False(t, hasInput, "input must be removed when its only item is dropped")
	})
}

func TestTrimOpenAIEncryptedContentParts_PlainContentIsNoop(t *testing.T) {
	reqBody := map[string]any{
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "plain text"},
			map[string]any{"type": "agent_message", "content": []any{
				map[string]any{"type": "input_text", "text": "envelope"},
			}},
		},
	}

	require.False(t, trimOpenAIEncryptedContentParts(reqBody))
}

func TestStripOpenAIUnhydratableEncryptedContent_CoversAllCarriers(t *testing.T) {
	reqBody := map[string]any{
		"input": []any{
			map[string]any{"type": "reasoning", "id": "rs_1", "encrypted_content": "R", "summary": []any{
				map[string]any{"type": "summary_text", "text": "keep summary"},
			}},
			map[string]any{"type": "compaction", "id": "cmp_1", "encrypted_content": "C"},
			map[string]any{"type": "agent_message", "id": "amsg_1", "content": []any{
				map[string]any{"type": "input_text", "text": "envelope"},
				map[string]any{"type": "encrypted_content", "encrypted_content": "A"},
			}},
			map[string]any{"type": "function_call", "call_id": "call_1", "name": "lookup", "arguments": "{}"},
			map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "ok"},
		},
	}

	require.True(t, stripOpenAIUnhydratableEncryptedContent(reqBody))

	input, ok := reqBody["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 4, "compaction item is dropped by the reactive retry")
	reasoning, ok := input[0].(map[string]any)
	require.True(t, ok)
	_, hasEncrypted := reasoning["encrypted_content"]
	require.False(t, hasEncrypted)
	require.Equal(t, "keep summary", testMap(t, testSlice(t, reasoning["summary"])[0])["text"])
	agent, ok := input[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "envelope", testMap(t, testSlice(t, agent["content"])[0])["text"])
	require.Len(t, testSlice(t, agent["content"]), 1)
	require.Equal(t, "lookup", testMap(t, input[2])["name"])
	require.Equal(t, "ok", testMap(t, input[3])["output"])
}

func TestSanitizeOpenAIAccountFailoverEncryptedContent_StripsAccountBoundCiphertext(t *testing.T) {
	body := []byte(`{"model":"gpt-5.1","input":[` +
		`{"type":"message","role":"user","content":"hello"},` +
		`{"type":"reasoning","id":"rs_1","encrypted_content":"R","summary":[{"type":"summary_text","text":"keep"}]},` +
		`{"type":"compaction","id":"cmp_1","encrypted_content":"C"},` +
		`{"type":"agent_message","id":"amsg_1","content":[{"type":"input_text","text":"envelope"},{"type":"encrypted_content","encrypted_content":"A"}]},` +
		`{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"call_1","output":"ok"}` +
		`]}`)

	sanitized, changed, err := SanitizeOpenAIAccountFailoverEncryptedContent(body)
	require.NoError(t, err)
	require.True(t, changed)

	require.Equal(t, "hello", gjson.GetBytes(sanitized, "input.0.content").String())
	require.False(t, gjson.GetBytes(sanitized, "input.1.encrypted_content").Exists())
	require.Equal(t, "keep", gjson.GetBytes(sanitized, "input.1.summary.0.text").String(), "reasoning skeleton must be preserved")
	require.Equal(t, "C", gjson.GetBytes(sanitized, "input.2.encrypted_content").String(), "native compaction must be preserved")
	require.Equal(t, "envelope", gjson.GetBytes(sanitized, "input.3.content.0.text").String())
	require.Equal(t, int64(1), gjson.GetBytes(sanitized, "input.3.content.#").Int())
	require.Equal(t, "lookup", gjson.GetBytes(sanitized, "input.4.name").String())
	require.Equal(t, "ok", gjson.GetBytes(sanitized, "input.5.output").String())

	// The canonical body is immutable.
	require.Contains(t, string(body), `"encrypted_content":"R"`)
	require.Contains(t, string(body), `"encrypted_content":"A"`)
}

func TestSanitizeOpenAIAccountFailoverEncryptedContent_NoEncryptedIsNoop(t *testing.T) {
	body := []byte(`{"model":"gpt-5.1","input":[{"type":"message","role":"user","content":"hi"}]}`)
	sanitized, changed, err := SanitizeOpenAIAccountFailoverEncryptedContent(body)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, string(body), string(sanitized))
}

func TestIsOpenAIInvalidEncryptedContentError_HydrationMessage(t *testing.T) {
	require.True(t, isOpenAIInvalidEncryptedContentError(http.StatusBadRequest,
		"The encrypted content hydration failed.", []byte(`{"error":{"message":"The encrypted content hydration failed."}}`)))
	require.True(t, isOpenAIInvalidEncryptedContentError(http.StatusBadRequest,
		"nested", []byte(`{"error":{"code":"invalid_encrypted_content","message":"nested"}}`)))
	require.False(t, isOpenAIInvalidEncryptedContentError(http.StatusBadRequest,
		"Invalid value for 'temperature'", []byte(`{"error":{"code":"invalid_value","message":"Invalid value for 'temperature'"}}`)))
	require.False(t, isOpenAIInvalidEncryptedContentError(http.StatusInternalServerError,
		"The encrypted content hydration failed.", []byte(`{"error":{"message":"The encrypted content hydration failed."}}`)))
}

// newEncryptedContentRetryService builds a gateway whose upstream returns the
// supplied responses in order; enough state is wired for the non-WS HTTP path.
func newEncryptedContentRetryService(t *testing.T, responses ...*http.Response) (*OpenAIGatewayService, *httpUpstreamRecorder, *gin.Context) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	upstream := &httpUpstreamRecorder{responses: responses}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	return svc, upstream, c
}

func newEncryptedContentRecoveryAccount(id int64) *Account {
	return &Account{
		ID:          id,
		Name:        "openai-oauth",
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

const openAIEncryptedContentRetryBody = `{"model":"gpt-5.1","stream":false,"input":[` +
	`{"type":"agent_message","id":"amsg_1","content":[{"type":"input_text","text":"envelope"},{"type":"encrypted_content","encrypted_content":"OPAQUE"}]},` +
	`{"type":"reasoning","id":"rs_1","encrypted_content":"R","summary":[{"type":"summary_text","text":"keep"}]},` +
	`{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}` +
	`]}`

func TestOpenAIGatewayService_Forward_RetriesStrippingEncryptedContentParts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, upstream, c := newEncryptedContentRetryService(t,
		&http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"invalid_encrypted_content","type":"invalid_request_error","message":"The encrypted content could not be verified."}}`)),
		},
		&http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":1,"output_tokens":2}}`)),
		},
	)

	result, err := svc.Forward(context.Background(), c, newEncryptedContentRecoveryAccount(21), []byte(openAIEncryptedContentRetryBody))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.bodies, 2, "invalid_encrypted_content must retry once on the same account")

	first := upstream.bodies[0]
	require.Equal(t, "OPAQUE", gjson.GetBytes(first, `input.0.content.#(type=="encrypted_content").encrypted_content`).String(),
		"the first attempt must not be pre-sanitized")
	second := upstream.bodies[1]
	require.False(t, gjson.GetBytes(second, `input.0.content.#(type=="encrypted_content")`).Exists(),
		"content[] encrypted fragments must be stripped on retry")
	require.Equal(t, "envelope", gjson.GetBytes(second, "input.0.content.0.text").String(), "plaintext parts must be preserved")
	require.Equal(t, "amsg_1", gjson.GetBytes(second, "input.0.id").String())
	require.False(t, gjson.GetBytes(second, "input.1.encrypted_content").Exists())
	require.Equal(t, "keep", gjson.GetBytes(second, "input.1.summary.0.text").String())
	require.Equal(t, "hello", gjson.GetBytes(second, "input.2.content.0.text").String())
}

func TestOpenAIGatewayService_Forward_RetriesOnHydrationFailedMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, upstream, c := newEncryptedContentRetryService(t,
		&http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"The encrypted content hydration failed."}}`)),
		},
		&http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":1,"output_tokens":2}}`)),
		},
	)

	result, err := svc.Forward(context.Background(), c, newEncryptedContentRecoveryAccount(22), []byte(openAIEncryptedContentRetryBody))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.bodies, 2)
	require.False(t, gjson.GetBytes(upstream.bodies[1], `input.0.content.#(type=="encrypted_content")`).Exists())
}

func TestOpenAIGatewayService_Forward_InvalidEncryptedContentFinalErrorIsRequestScoped(t *testing.T) {
	gin.SetMode(gin.TestMode)
	bad := func() *http.Response {
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"invalid_encrypted_content","type":"invalid_request_error","message":"The encrypted content could not be verified."}}`)),
		}
	}
	svc, upstream, c := newEncryptedContentRetryService(t, bad(), bad())

	result, err := svc.Forward(context.Background(), c, newEncryptedContentRecoveryAccount(23), []byte(openAIEncryptedContentRetryBody))
	require.Nil(t, result)
	require.Error(t, err)
	require.Len(t, upstream.bodies, 2, "recovery must be attempted exactly once")
	require.ErrorIs(t, err, ErrOpenAIInvalidEncryptedContent,
		"the exhausted invalid_encrypted_content failure must be marked request-scoped")
}
