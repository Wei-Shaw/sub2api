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

const (
	testCodexAdditionalToolsUUIDID    = "at_01a27eae-8199-71c3-b9ca-174bb9204d26"
	testCodexAdditionalToolsCompactID = "at_01a27eae819971c3b9ca174bb9204d26"
)

// OAuth WebSocket frames keep Codex's hyphenated additional_tools ids (and the
// matching item_reference ids); the HTTP compatibility path still compacts them.
func TestOpenAIWSCompatibilityKeepsAdditionalToolsIDs(t *testing.T) {
	body := []byte(`{"type":"response.create","model":"gpt-5.5","previous_response_id":"resp_prewarm","input":[` +
		`{"type":"additional_tools","id":"` + testCodexAdditionalToolsUUIDID + `","role":"developer","tools":[{"type":"namespace","name":"functions","description":"","tools":[{"type":"custom","name":"exec","description":"run"}]}]},` +
		`{"type":"item_reference","id":"` + testCodexAdditionalToolsUUIDID + `"},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`)
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	for _, normalize := range []struct {
		name string
		fn   func([]byte) ([]byte, bool, error)
	}{
		{"with_config", func(b []byte) ([]byte, bool, error) {
			return normalizeOpenAIResponsesWebSocketCompatibilityBodyWithConfig(nil, b, account, true)
		}},
		{"without_config", func(b []byte) ([]byte, bool, error) {
			return normalizeOpenAIResponsesWebSocketCompatibilityBody(b, account, true)
		}},
	} {
		t.Run("ws_"+normalize.name, func(t *testing.T) {
			out, _, err := normalize.fn(body)
			require.NoError(t, err)
			require.Equal(t, testCodexAdditionalToolsUUIDID, gjson.GetBytes(out, "input.0.id").String())
			require.Equal(t, testCodexAdditionalToolsUUIDID, gjson.GetBytes(out, "input.1.id").String())
		})
	}

	t.Run("apikey_ws_and_http_unchanged", func(t *testing.T) {
		apiKeyAccount := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		for _, opts := range []openAIResponsesCompatibilityOptions{{WebSocket: true, ResponsesLite: true}, {}} {
			out, _, err := normalizeOpenAIResponsesCompatibilityBodyWithOptions(body, apiKeyAccount, opts)
			require.NoError(t, err)
			require.Equal(t, testCodexAdditionalToolsUUIDID, gjson.GetBytes(out, "input.0.id").String())
			require.Equal(t, testCodexAdditionalToolsUUIDID, gjson.GetBytes(out, "input.1.id").String())
		}
	})

	t.Run("http_still_compacts", func(t *testing.T) {
		out, changed, err := normalizeOpenAIResponsesCompatibilityBodyWithOptions(body, account, openAIResponsesCompatibilityOptions{})
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, testCodexAdditionalToolsCompactID, gjson.GetBytes(out, "input.0.id").String())
		require.Equal(t, testCodexAdditionalToolsCompactID, gjson.GetBytes(out, "input.1.id").String())
	})
}

// A WebSocket frame bridged to HTTP gets the HTTP compaction of
// additional_tools ids again for OAuth accounts; API-key accounts are untouched.
func TestOpenAIWSHTTPBridgeCompactsAdditionalToolsIDsForOAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	payload := []byte(`{"type":"response.create","model":"gpt-5.5","stream":true,"input":[` +
		`{"type":"additional_tools","id":"` + testCodexAdditionalToolsUUIDID + `","role":"developer","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]},` +
		`{"type":"item_reference","id":"` + testCodexAdditionalToolsUUIDID + `"},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`)

	for _, tc := range []struct {
		name    string
		account *Account
	}{
		{"oauth", &Account{ID: 101, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1, Credentials: map[string]any{"access_token": "test-token", "chatgpt_account_id": "acct-test"}}},
		{"apikey", &Account{ID: 102, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sse := strings.Join([]string{
				`data: {"type":"response.completed","response":{"id":"resp_ids","model":"gpt-5.5","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`,
				``,
			}, "\n")
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sse)),
			}}
			svc := &OpenAIGatewayService{
				cfg:          &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}},
				httpUpstream: upstream,
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)

			_, err := svc.proxyOpenAIWSHTTPBridgeTurn(
				context.Background(), c, tc.account, "test-token", payload, len(payload),
				"gpt-5.5", "", "", "", "", 1,
				nil,
				func([]byte) error { return nil },
			)
			require.NoError(t, err)
			require.NotEmpty(t, upstream.lastBody)
			if tc.account.Type == AccountTypeOAuth {
				require.Equal(t, testCodexAdditionalToolsCompactID, gjson.GetBytes(upstream.lastBody, `input.#(type=="additional_tools").id`).String())
				require.Equal(t, testCodexAdditionalToolsCompactID, gjson.GetBytes(upstream.lastBody, `input.#(type=="item_reference").id`).String())
			} else {
				require.NotContains(t, string(upstream.lastBody), testCodexAdditionalToolsCompactID)
			}
		})
	}
}
