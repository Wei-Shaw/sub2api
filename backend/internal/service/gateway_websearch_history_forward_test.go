//go:build unit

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

func TestForwardStripsWebSearchHistoryBlocks(t *testing.T) {
	gin.SetMode(gin.TestMode)
	apiKeyAccount := func(passthrough bool, mappedModel string) *Account {
		account := newAnthropicAPIKeyAccountForTest()
		account.Extra["anthropic_passthrough"] = passthrough
		if mappedModel != "" {
			account.Credentials["model_mapping"] = map[string]any{"claude-sonnet-4-6": mappedModel}
		}
		return account
	}
	bedrock := &Account{
		ID: 301, Name: "bedrock", Platform: PlatformAnthropic, Type: AccountTypeBedrock, Concurrency: 1, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"auth_mode": "apikey", "api_key": "bedrock-key", "aws_region": "us-east-1"},
	}
	countTokens := func(svc *GatewayService, c *gin.Context, account *Account, parsed *ParsedRequest) error {
		return svc.ForwardCountTokens(context.Background(), c, account, parsed)
	}
	messages := func(svc *GatewayService, c *gin.Context, account *Account, parsed *ParsedRequest) error {
		_, err := svc.Forward(context.Background(), c, account, parsed)
		return err
	}
	searched := []string{"text", "server_tool_use", "web_search_tool_result", "text"}
	cases := []struct {
		name    string
		forward func(*GatewayService, *gin.Context, *Account, *ParsedRequest) error
		account *Account
		body    string
		want    []string
	}{
		{"count_tokens, emulated, OAuth", countTokens, newAnthropicOAuthAccountForPartialUsageTest(), emulatedWebSearchBody, []string{"text", "text", "text"}},
		{"count_tokens, emulated, API key", countTokens, apiKeyAccount(false, ""), emulatedWebSearchBody, []string{"text", "text", "text"}},
		{"count_tokens, emulated, passthrough", countTokens, apiKeyAccount(true, ""), emulatedWebSearchBody, []string{"text", "text", "text"}},
		{"count_tokens, genuine, OAuth", countTokens, newAnthropicOAuthAccountForPartialUsageTest(), genuineWebSearchBody, searched},
		{"count_tokens, genuine, API key", countTokens, apiKeyAccount(false, ""), genuineWebSearchBody, searched},
		{"count_tokens, genuine, passthrough", countTokens, apiKeyAccount(true, ""), genuineWebSearchBody, searched},
		{"count_tokens, genuine, API key mapped to GLM", countTokens, apiKeyAccount(false, "glm-4.7"), genuineWebSearchBody, []string{"text", "text"}},
		{"count_tokens, genuine, passthrough mapped to GLM", countTokens, apiKeyAccount(true, "glm-4.7"), genuineWebSearchBody, []string{"text", "text"}},
		{"messages, emulated, Bedrock", messages, bedrock, emulatedWebSearchBody, []string{"text", "text", "text"}},
		{"messages, genuine, Bedrock", messages, bedrock, genuineWebSearchBody, searched},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := ParseGatewayRequest(NewRequestBodyRef([]byte(tt.body)), PlatformAnthropic)
			require.NoError(t, err)
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"input_tokens":1,"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`)),
			}}}
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
			svc := &GatewayService{
				cfg:                  cfg,
				responseHeaderFilter: compileResponseHeaderFilter(cfg),
				httpUpstream:         upstream,
				rateLimitService:     &RateLimitService{},
				settingService:       NewSettingService(&gatewayTTLSettingRepo{}, cfg),
			}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			require.NoError(t, tt.forward(svc, c, tt.account, parsed))
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Len(t, upstream.requestBodies, 1)
			require.Equal(t, tt.want, collectContentTypes(t, upstream.requestBodies[0]))
		})
	}
}
