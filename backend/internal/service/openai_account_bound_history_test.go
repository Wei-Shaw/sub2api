package service

import (
	"bytes"
	"context"
	"fmt"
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

const (
	accountBoundHistoryUpstreamBody = `{"error":{"message":"this request contains account-bound history or file references; resend a self-contained input on the original account or start a new session","type":"upstream_error"}}`
	accountBoundHistoryOKBody       = `{"id":"resp_1","object":"response","model":"gpt-5.2","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`

	accountBoundHistoryInput = `{"type":"compaction","id":"cmp_1","encrypted_content":"cipher-compaction"},` +
		`{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"earlier"}]},` +
		`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"cipher-reasoning"},` +
		`{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read","arguments":"{\"file_id\":\"not-a-reference\"}"},` +
		`{"type":"function_call_output","call_id":"call_1","output":"result"},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"continue"}]}`
)

func accountBoundHistoryRequest(extraFields, extraItems string) string {
	return `{"model":"gpt-5.2","stream":false,"store":false,"instructions":"test"` + extraFields +
		`,"input":[` + accountBoundHistoryInput + extraItems + `]}`
}

func forwardAccountBoundHistory(t *testing.T, passthrough bool, body string, upstreamResponses ...*http.Response) (*httpUpstreamRecorder, *httptest.ResponseRecorder, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(body)))
	c.Request.Header.Set("Content-Type", "application/json")
	upstream := &httpUpstreamRecorder{responses: upstreamResponses}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 1, Name: "relay", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://relay.example.test"},
		Extra:       map[string]any{"openai_passthrough": passthrough, "openai_responses_supported": true},
		Status:      StatusActive, Schedulable: true,
	}
	_, err := svc.Forward(context.Background(), c, account, []byte(body))
	return upstream, rec, err
}

func accountBoundHistoryResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestOpenAIForward_AccountBoundHistoryRetriesOnceSelfContained(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprintf("passthrough=%v", passthrough), func(t *testing.T) {
			upstream, rec, err := forwardAccountBoundHistory(t, passthrough, accountBoundHistoryRequest("", ""),
				accountBoundHistoryResponse(http.StatusBadRequest, accountBoundHistoryUpstreamBody),
				accountBoundHistoryResponse(http.StatusOK, accountBoundHistoryOKBody),
			)

			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Len(t, upstream.bodies, 2)
			require.Contains(t, string(upstream.bodies[0]), "cipher-reasoning")
			require.Contains(t, string(upstream.bodies[0]), "cipher-compaction")

			retry := upstream.bodies[1]
			for _, bound := range []string{"encrypted_content", "rs_1", "cmp_1", "msg_1", "fc_1"} {
				require.NotContains(t, string(retry), bound)
			}
			input := gjson.GetBytes(retry, "input")
			require.Len(t, input.Array(), 4)
			require.Equal(t, "earlier", input.Get("0.content.0.text").String())
			require.Equal(t, "call_1", input.Get("1.call_id").String())
			require.Equal(t, "call_1", input.Get("2.call_id").String())
			require.Equal(t, "result", input.Get("2.output").String())
			require.Equal(t, "continue", input.Get("3.content.0.text").String())
		})
	}
}

func TestOpenAIForward_AccountBoundHistoryRetriesAtMostOnce(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprintf("passthrough=%v", passthrough), func(t *testing.T) {
			upstream, rec, err := forwardAccountBoundHistory(t, passthrough, accountBoundHistoryRequest("", ""),
				accountBoundHistoryResponse(http.StatusBadRequest, accountBoundHistoryUpstreamBody),
				accountBoundHistoryResponse(http.StatusBadRequest, accountBoundHistoryUpstreamBody),
				accountBoundHistoryResponse(http.StatusOK, accountBoundHistoryOKBody),
			)

			require.Error(t, err)
			require.Len(t, upstream.bodies, 2)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), "account-bound history or file references")
		})
	}
}

func TestOpenAIForward_AccountBoundHistoryDoesNotRetryWithFileReference(t *testing.T) {
	body := accountBoundHistoryRequest("", `,{"type":"message","role":"user","content":[{"type":"input_file","file_id":"file-1"}]}`)
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprintf("passthrough=%v", passthrough), func(t *testing.T) {
			upstream, rec, err := forwardAccountBoundHistory(t, passthrough, body,
				accountBoundHistoryResponse(http.StatusBadRequest, accountBoundHistoryUpstreamBody),
				accountBoundHistoryResponse(http.StatusOK, accountBoundHistoryOKBody),
			)

			require.Error(t, err)
			require.Len(t, upstream.bodies, 1)
			require.Equal(t, http.StatusBadRequest, rec.Code)
		})
	}
}

func TestBuildOpenAISelfContainedRetryBody(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		retry bool
	}{
		{"encrypted history", accountBoundHistoryRequest("", ""), true},
		{"empty references", accountBoundHistoryRequest(`,"previous_response_id":"","conversation":null,"tools":[{"type":"code_interpreter","container":{"type":"auto","file_ids":[]}}]`, ""), true},
		{"tool schema property named file_id", accountBoundHistoryRequest(`,"tools":[{"type":"function","name":"read","parameters":{"type":"object","properties":{"file_id":{"type":"string"}}}}]`, ""), true},
		{"previous_response_id", accountBoundHistoryRequest(`,"previous_response_id":"resp_1"`, ""), false},
		{"conversation", accountBoundHistoryRequest(`,"conversation":{"id":"conv_1"}`, ""), false},
		{"item_reference", accountBoundHistoryRequest("", `,{"type":"item_reference","id":"msg_9"}`), false},
		{"image file_id", accountBoundHistoryRequest("", `,{"type":"message","role":"user","content":[{"type":"input_image","file_id":"file-1"}]}`), false},
		{"file in tool output", accountBoundHistoryRequest("", `,{"type":"function_call_output","call_id":"call_2","output":[{"type":"input_file","file_id":"file-1"}]}`), false},
		{"nested ciphertext", accountBoundHistoryRequest("", `,{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"cipher"}]}`), false},
		{"vector store", accountBoundHistoryRequest(`,"tools":[{"type":"file_search","vector_store_ids":["vs_1"]}]`, ""), false},
		{"container id", accountBoundHistoryRequest(`,"tools":[{"type":"code_interpreter","container":"cntr_1"}]`, ""), false},
		{"nothing encrypted", `{"input":[{"type":"message","id":"msg_1","role":"user","content":"hi"}]}`, false},
		{"only ciphertext", `{"input":[{"type":"reasoning","encrypted_content":"cipher"}]}`, false},
		{"string input", `{"input":"hi"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			retryBody, retry, err := buildOpenAISelfContainedRetryBody([]byte(tt.body))
			require.NoError(t, err)
			require.Equal(t, tt.retry, retry)
			if retry {
				require.NotContains(t, string(retryBody), "encrypted_content")
			}
		})
	}
}

func TestIsOpenAIAccountBoundHistoryError(t *testing.T) {
	require.True(t, isOpenAIAccountBoundHistoryError(http.StatusBadRequest, []byte(accountBoundHistoryUpstreamBody)))
	require.False(t, isOpenAIAccountBoundHistoryError(http.StatusInternalServerError, []byte(accountBoundHistoryUpstreamBody)))
	require.False(t, isOpenAIAccountBoundHistoryError(http.StatusBadRequest, []byte(`{"error":{"message":"invalid value: 'this request contains account-bound history or file references'"}}`)))
	require.False(t, isOpenAIAccountBoundHistoryError(http.StatusBadRequest, []byte(`{"error":{"message":"model not found"}}`)))
}
