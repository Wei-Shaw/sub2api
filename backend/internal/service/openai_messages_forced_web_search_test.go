//go:build unit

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
	hostedWebSearchTool = `{"type":"web_search_20250305","name":"web_search","max_uses":8}`
	clientWebSearchTool = `{"name":"web_search","description":"Search our docs","input_schema":{"type":"object","properties":{"q":{"type":"string"}}}}`
	clientReadTool      = `{"name":"Read","input_schema":{"type":"object","properties":{}}}`

	forceWebSearch    = `{"type":"tool","name":"web_search"}`
	hostedChoice      = `{"type":"web_search"}`
	functionWebSearch = `{"type":"function","name":"web_search"}`
)

func forcedWebSearchAccounts() map[string]*Account {
	return map[string]*Account{
		"api key": {
			ID: 1, Name: "openai-apikey", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
		},
		"oauth": {
			ID: 2, Name: "openai-oauth", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1,
			Credentials: map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-acc"},
		},
	}
}

func TestForwardAsAnthropic_ForcedWebSearchToolChoice(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name   string
		tools  string
		choice string
		want   string
	}{
		{"hosted", hostedWebSearchTool, forceWebSearch, hostedChoice},
		{"hosted beside a function", clientReadTool + "," + hostedWebSearchTool, forceWebSearch, hostedChoice},
		{"newer version", `{"type":"web_search_20260209","name":"web_search"}`, forceWebSearch, hostedChoice},
		{"hosted under another name", `{"type":"web_search_20250305","name":"lookup"}`, `{"type":"tool","name":"lookup"}`, hostedChoice},
		{"disable_parallel_tool_use", hostedWebSearchTool, `{"type":"tool","name":"web_search","disable_parallel_tool_use":true}`, hostedChoice},
		{"client function", clientWebSearchTool, forceWebSearch, functionWebSearch},
		{"client function after hosted", hostedWebSearchTool + "," + clientWebSearchTool, forceWebSearch, functionWebSearch},
		{"client function before hosted", clientWebSearchTool + "," + hostedWebSearchTool, forceWebSearch, functionWebSearch},
		{"other function forced", clientReadTool + "," + hostedWebSearchTool, `{"type":"tool","name":"Read"}`, `{"type":"function","name":"Read"}`},
		{"auto", hostedWebSearchTool, `{"type":"auto"}`, `"auto"`},
		{"any", hostedWebSearchTool, `{"type":"any"}`, `"required"`},
	}
	for accountName, account := range forcedWebSearchAccounts() {
		for _, tt := range tests {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", accountName, tt.name, stream), func(t *testing.T) {
					body := fmt.Appendf(nil, `{"model":"gpt-5.4","max_tokens":16,"stream":%t,"messages":[{"role":"user","content":"search"}],"tools":[%s],"tool_choice":%s}`, stream, tt.tools, tt.choice)
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
					upstream := &httpUpstreamRecorder{resp: openAICompatSSECompletedResponse("resp_search", "gpt-5.4")}
					svc := &OpenAIGatewayService{httpUpstream: upstream, cfg: &config.Config{}}

					_, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "gpt-5.4")
					require.NoError(t, err)
					require.JSONEq(t, tt.want, gjson.GetBytes(upstream.lastBody, "tool_choice").Raw)
				})
			}
		}
	}
}

func TestForwardCountTokensAsAnthropic_ForcedWebSearchToolChoice(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for accountName, account := range forcedWebSearchAccounts() {
		t.Run(accountName, func(t *testing.T) {
			body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"search"}],"tools":[` + hostedWebSearchTool + `],"tool_choice":` + forceWebSearch + `}`)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(body))
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"object":"response.input_tokens","input_tokens":42}`)),
			}}
			svc := &OpenAIGatewayService{httpUpstream: upstream, cfg: &config.Config{}}

			require.NoError(t, svc.ForwardCountTokensAsAnthropic(context.Background(), c, account, body, "gpt-5.4"))
			require.JSONEq(t, hostedChoice, gjson.GetBytes(upstream.lastBody, "tool_choice").Raw)
		})
	}
}

func TestForwardAsAnthropicForGrokOmitsForcedWebSearchToolChoice(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tier := range []string{"free", "supergrok"} {
		t.Run(tier, func(t *testing.T) {
			body := []byte(`{"model":"grok","max_tokens":32,"stream":false,"messages":[{"role":"user","content":"search"}],"tools":[` + clientReadTool + "," + hostedWebSearchTool + `],"tool_choice":` + forceWebSearch + `}`)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
			c.Set("api_key", &APIKey{ID: 5401})
			account := healthyGrokOAuthGatewayTestAccount(54, "access-token")
			account.Credentials["subscription_tier"] = tier
			repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{54: account}}}
			upstream := &httpUpstreamRecorder{resp: grokMessagesSSECompletedResponse("resp_grok_search", 3)}
			svc := &OpenAIGatewayService{httpUpstream: upstream, grokTokenProvider: NewGrokTokenProvider(repo, nil), accountRepo: repo}

			_, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "search-session", "")
			require.NoError(t, err)
			require.NotEmpty(t, gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String())
			require.JSONEq(t, `["function","web_search"]`, gjson.GetBytes(upstream.lastBody, "tools.#.type").Raw)
			require.False(t, gjson.GetBytes(upstream.lastBody, "tool_choice").Exists())
		})
	}
}
