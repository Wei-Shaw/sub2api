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
)

// Each case makes the gateway rewrite the request body and checks that the
// integers in the tool schema and in the tool call history reach the upstream.
func TestAnthropicRequestPreservesLargeIntegers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const largeInt = "1234567890123456789"

	const okResponse = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	const signatureError = `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid signature in thinking block"}}`

	const thinkingEnabled = `"thinking":{"type":"enabled","budget_tokens":1024},`
	const signedThinking = `{"type":"thinking","thinking":"look it up","signature":"stale"},`

	vertexAccount := newVertexServiceAccount(301)
	vertexAccount.Credentials["service_account_json"] = `{"client_email":"svc@vertex-proj.iam.gserviceaccount.com","private_key":"key","project_id":"vertex-proj"}`

	forward := func(svc *GatewayService, c *gin.Context, account *Account, parsed *ParsedRequest) error {
		_, err := svc.Forward(context.Background(), c, account, parsed)
		return err
	}
	countTokens := func(svc *GatewayService, c *gin.Context, account *Account, parsed *ParsedRequest) error {
		return svc.ForwardCountTokens(context.Background(), c, account, parsed)
	}

	cases := []struct {
		name     string
		account  *Account
		thinking string
		// block precedes the tool call in the assistant message and has to be
		// gone from the request that succeeds.
		block string
		// toolExtra appends extra fields inside the tool_use object (e.g. a stale signature).
		toolExtra string
		// rejections are the 400 bodies answered before the request succeeds.
		rejections []string
		success    string
		run        func(*GatewayService, *gin.Context, *Account, *ParsedRequest) error
	}{
		{
			name:    "empty text block",
			account: newAnthropicOAuthAccountForPartialUsageTest(),
			block:   `{"type":"text","text":""},`,
			success: okResponse,
			run:     forward,
		},
		{
			name:    "empty text block passthrough",
			account: newAnthropicAPIKeyAccountForTest(),
			block:   `{"type":"text","text":""},`,
			success: okResponse,
			run:     forward,
		},
		{
			name:    "emulated web search block",
			account: newAnthropicOAuthAccountForPartialUsageTest(),
			block:   `{"type":"server_tool_use","id":"` + webSearchToolUseIDPrefix + `1","name":"web_search","input":{"query":"q"}},`,
			success: okResponse,
			run:     forward,
		},
		{
			name:    "unsigned thinking block",
			account: newAnthropicOAuthAccountForPartialUsageTest(),
			block:   `{"type":"thinking","thinking":"look it up"},`,
			success: okResponse,
			run:     forward,
		},
		{
			name:       "signature retry",
			account:    newAnthropicOAuthAccountForPartialUsageTest(),
			thinking:   thinkingEnabled,
			block:      signedThinking,
			rejections: []string{signatureError},
			success:    okResponse,
			run:        forward,
		},
		{
			name:       "tool signature strip retry",
			account:    newAnthropicOAuthAccountForPartialUsageTest(),
			toolExtra:  `"signature":"stale_tool",`,
			rejections: []string{signatureError},
			success:    okResponse,
			run:        forward,
		},
		{
			name:       "count_tokens signature retry",
			account:    newAnthropicOAuthAccountForPartialUsageTest(),
			thinking:   thinkingEnabled,
			block:      signedThinking,
			rejections: []string{signatureError},
			success:    `{"input_tokens":1}`,
			run:        countTokens,
		},
		{
			name:    "vertex service account",
			account: vertexAccount,
			success: okResponse,
			run:     forward,
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":2048,` + tt.thinking +
				`"tools":[{"name":"get_order","input_schema":{"type":"object","properties":{"order_id":{"type":"integer","maximum":` + largeInt + `}}}}],` +
				`"messages":[{"role":"user","content":"check my order"},` +
				`{"role":"assistant","content":[` + tt.block + `{"type":"tool_use","id":"toolu_1","name":"get_order",` + tt.toolExtra + `"input":{"order_id":` + largeInt + `}}]},` +
				`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"shipped"}]}]}`)
			parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
			require.NoError(t, err)

			upstream := &queuedHTTPUpstreamStub{}
			respond := func(status int, body string) {
				upstream.responses = append(upstream.responses, &http.Response{
					StatusCode: status,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				})
			}
			for _, rejection := range tt.rejections {
				respond(http.StatusBadRequest, rejection)
			}
			respond(http.StatusOK, tt.success)

			cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
			svc := &GatewayService{
				cfg:                  cfg,
				responseHeaderFilter: compileResponseHeaderFilter(cfg),
				httpUpstream:         upstream,
				rateLimitService:     &RateLimitService{},
				deferredService:      &DeferredService{},
				settingService:       NewSettingService(&gatewayTTLSettingRepo{}, cfg),
				claudeTokenProvider:  NewClaudeTokenProvider(nil, &vertexModelsTokenCacheStub{token: "vertex-token"}, nil),
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			require.NoError(t, tt.run(svc, c, tt.account, parsed))
			require.Len(t, upstream.requestBodies, len(tt.rejections)+1)
			sent := string(upstream.requestBodies[len(tt.rejections)])
			if tt.block != "" {
				require.NotContains(t, sent, strings.TrimSuffix(tt.block, ","))
			}
			if tt.toolExtra != "" {
				require.NotContains(t, sent, strings.TrimSuffix(tt.toolExtra, ","))
			}
			require.Equal(t, 2, strings.Count(sent, largeInt), sent)
		})
	}
}
