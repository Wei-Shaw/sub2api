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

// Claude refuses (reasoning_extraction) when earlier assistant turns show
// reasoning as visible text, so it must not reach a Claude upstream. The
// decision follows the mapped model, not the model name the client sent.
// /v1/responses accepts the same legacy messages shape, so both entries are covered.
func TestForwardAsChatCompletions_HistoryReasoning(t *testing.T) {
	testForwardHistoryReasoning(t, "/v1/chat/completions", (*GatewayService).ForwardAsChatCompletions)
}

func TestForwardAsResponses_LegacyMessagesHistoryReasoning(t *testing.T) {
	testForwardHistoryReasoning(t, "/v1/responses", (*GatewayService).ForwardAsResponses)
}

func testForwardHistoryReasoning(
	t *testing.T,
	path string,
	forward func(*GatewayService, context.Context, *gin.Context, *Account, []byte, *ParsedRequest) (*ForwardResult, error),
) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name         string
		clientModel  string
		mapping      map[string]any
		wantKept     bool
		accountType  string
		wantUpstream string
	}{
		{
			name: "oauth alias resolves once before history conversion", accountType: AccountTypeOAuth,
			clientModel: "public-alias", wantUpstream: "claude-opus-4-5-20251101",
			mapping: map[string]any{"public-alias": "claude-opus-4-5", "claude-opus-4-5": "deepseek-v4-pro"},
		},
		{
			name: "setup token wildcard resolves to claude", accountType: AccountTypeSetupToken,
			clientModel: "public-alias", wantUpstream: "claude-opus-4-6",
			mapping: map[string]any{"public-*": "claude-opus-4-6"},
		},
		{name: "claude", clientModel: "claude-opus-4-6"},
		{name: "alias mapped to claude", clientModel: "my-model", mapping: map[string]any{"my-model": "claude-opus-4-6"}},
		{name: "alias mapped to short claude name", clientModel: "my-model", mapping: map[string]any{"my-model": "opus-4-5"}},
		{name: "alias mapped to provider-qualified claude id", clientModel: "my-model", mapping: map[string]any{"my-model": "us.anthropic.claude-opus-4-6-v1"}},
		{name: "claude name mapped to deepseek", clientModel: "claude-opus-4-6", mapping: map[string]any{"claude-opus-4-6": "deepseek-v4-pro"}, wantKept: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(`{"model":"` + tt.clientModel + `","messages":[
				{"role":"user","content":"list the columns"},
				{"role":"assistant","content":"","reasoning_content":"SECRET-A","tool_calls":[{"id":"call_1","type":"function","function":{"name":"terminal","arguments":"{\"command\":\"dir\"}"}}]},
				{"role":"tool","tool_call_id":"call_1","content":"customers.xlsx"},
				{"role":"assistant","content":[{"type":"thinking","thinking":"SECRET-B"},{"type":"text","text":"visible answer"}]},
				{"role":"user","content":"go on"},
				{"role":"assistant","content":"","reasoning_content":"SECRET-C"},
				{"role":"user","content":"what next?"}
			],"tools":[{"type":"function","function":{"name":"terminal","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}]}`)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))

			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"invalid_request_error","message":"stop after request capture"}}`)),
			}}
			accountType := tt.accountType
			credentials := map[string]any{"access_token": "test-token"}
			if accountType == "" {
				accountType = AccountTypeAPIKey
				credentials = map[string]any{"api_key": "test-key"}
			}
			if tt.mapping != nil {
				credentials["model_mapping"] = tt.mapping
			}
			account := &Account{ID: 1, Platform: PlatformAnthropic, Type: accountType, Credentials: credentials}
			svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}

			_, err := forward(svc, context.Background(), c, account, body, nil)
			require.Error(t, err)
			require.NotEmpty(t, upstream.lastBody)

			sent := string(upstream.lastBody)
			for _, reasoning := range []string{"SECRET-A", "SECRET-B", "SECRET-C"} {
				require.Equal(t, tt.wantKept, strings.Contains(sent, reasoning), reasoning)
			}
			if tt.wantUpstream != "" {
				require.Equal(t, tt.wantUpstream, gjson.GetBytes(upstream.lastBody, "model").String())
			}
			require.Contains(t, sent, "visible answer")
			require.Contains(t, sent, "what next?")

			var toolUses, toolResults int
			for _, message := range gjson.GetBytes(upstream.lastBody, "messages").Array() {
				for _, block := range message.Get("content").Array() {
					switch block.Get("type").String() {
					case "tool_use":
						toolUses++
						require.Equal(t, "dir", block.Get("input.command").String())
					case "tool_result":
						toolResults++
					case "text":
						require.NotEmpty(t, block.Get("text").String())
					}
				}
				require.NotEmpty(t, message.Get("content").Value())
			}
			require.Equal(t, 1, toolUses)
			require.Equal(t, 1, toolResults)
		})
	}
}
