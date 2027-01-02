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
	"github.com/Wei-Shaw/sub2api/internal/pkg/websearch"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestWebSearchEmulationLeavesClientToolToUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	SetWebSearchManager(websearch.NewManager(nil, nil))
	t.Cleanup(func() { SetWebSearchManager(nil) })
	setGlobalWebSearchConfig(&WebSearchEmulationConfig{Enabled: true, Providers: []WebSearchProviderConfig{{Type: "brave", APIKey: "k"}}})
	t.Cleanup(clearGlobalWebSearchConfig)

	const schema = `{"type":"object","properties":{"query":{"type":"string"}}}`
	tests := []struct {
		name     string
		tool     string
		emulated bool
	}{
		{name: "client tool", tool: `{"name":"web_search","input_schema":` + schema + `}`},
		{name: "client tool, null type", tool: `{"type":null,"name":"web_search","input_schema":` + schema + `}`},
		{name: "client tool, custom type", tool: `{"type":"custom","name":"web_search","input_schema":` + schema + `}`},
		{name: "client tool, nested schema", tool: `{"type":"custom","name":"web_search","custom":{"input_schema":` + schema + `}}`},
		{name: "client tool, empty schema", tool: `{"name":"web_search","input_schema":{}}`},
		{name: "client google_search", tool: `{"name":"google_search","input_schema":` + schema + `}`},
		{name: "built-in", tool: `{"type":"web_search_20250305","name":"web_search"}`, emulated: true},
		{name: "built-in with a schema", tool: `{"type":"web_search_20250305","name":"web_search","input_schema":` + schema + `}`, emulated: true},
		{name: "name only", tool: `{"name":"web_search"}`, emulated: true},
		{name: "null schema", tool: `{"name":"web_search","input_schema":null}`, emulated: true},
	}
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
	for _, tt := range tests {
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"tools":[` + tt.tool + `]}`)
		newContext := func() (*gin.Context, *httptest.ResponseRecorder) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(body)))
			return c, rec
		}

		t.Run("anthropic/"+tt.name, func(t *testing.T) {
			account := newAnthropicAPIKeyAccountForTest()
			account.Extra = map[string]any{featureKeyWebSearchEmulation: WebSearchModeEnabled}
			upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"tool_use","id":"toolu_1","name":"web_search","input":{"query":"go"}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`)),
			}}
			svc := &GatewayService{
				cfg:                  cfg,
				responseHeaderFilter: compileResponseHeaderFilter(cfg),
				httpUpstream:         upstream,
				rateLimitService:     NewRateLimitService(&rateLimitAccountRepoStub{}, nil, cfg, nil, nil),
				settingService:       newSettingServiceForWebSearchTest(true),
			}
			parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
			require.NoError(t, err)
			c, rec := newContext()

			_, err = svc.Forward(context.Background(), c, account, parsed)

			if tt.emulated {
				require.Error(t, err)
				require.Nil(t, upstream.lastReq)
				return
			}
			require.NoError(t, err)
			require.Equal(t, gjson.Get(tt.tool, "name").String(), gjson.GetBytes(upstream.lastBody, "tools.0.name").String())
			require.Equal(t, "tool_use", gjson.Get(rec.Body.String(), "content.0.type").String(), rec.Body.String())
		})

		t.Run("openai/"+tt.name, func(t *testing.T) {
			account := &Account{
				ID: 202, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "sk-test"},
				Extra:       map[string]any{featureKeyWebSearchEmulation: WebSearchModeEnabled},
			}
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"stop here","type":"invalid_request_error"}}`)),
			}}
			svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, settingService: newSettingServiceForWebSearchTest(true)}
			c, _ := newContext()

			_, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "gpt-5.4")

			require.Error(t, err)
			if tt.emulated {
				require.Nil(t, upstream.lastReq)
				return
			}
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, "function", gjson.GetBytes(upstream.lastBody, "tools.0.type").String(), string(upstream.lastBody))
			require.Equal(t, gjson.Get(tt.tool, "name").String(), gjson.GetBytes(upstream.lastBody, "tools.0.name").String())
		})
	}
}
