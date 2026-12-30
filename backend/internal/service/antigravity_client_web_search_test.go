//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func antigravityWebSearchCallResponse() *http.Response {
	response := antigravityCompatSuccessResponse()
	response.Body = io.NopCloser(strings.NewReader(`data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"web_search","args":{"query":"go"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3}}}` + "\n\n"))
	return response
}

func TestAntigravityMessagesClientWebSearchTool(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		schema = `{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`
		other  = `{"name":"get_weather","input_schema":{"type":"object","properties":{"city":{"type":"string"}}}}`
	)
	tests := []struct {
		name      string
		tools     string
		functions []string
		search    bool
	}{
		{name: "alone", tools: `{"name":"web_search","description":"mine","input_schema":` + schema + `}`, functions: []string{"web_search"}},
		{name: "with another tool", tools: other + `,{"name":"web_search","description":"mine","input_schema":` + schema + `}`, functions: []string{"get_weather", "web_search"}},
		{name: "null type", tools: `{"type":null,"name":"web_search","description":"mine","input_schema":` + schema + `}`, functions: []string{"web_search"}},
		{name: "custom type", tools: `{"type":"custom","name":"web_search","description":"mine","input_schema":` + schema + `}`, functions: []string{"web_search"}},
		{name: "custom type with another tool", tools: other + `,{"type":"custom","name":"web_search","description":"mine","input_schema":` + schema + `}`, functions: []string{"get_weather", "web_search"}},
		{name: "custom type under another name", tools: `{"type":"custom","name":"find_docs","description":"mine","input_schema":` + schema + `}`, functions: []string{"find_docs"}},
		{name: "nested custom", tools: `{"type":"custom","name":"web_search","custom":{"description":"mine","input_schema":` + schema + `}}`, functions: []string{"web_search"}},
		{name: "empty schema", tools: `{"name":"web_search","input_schema":{}}`, functions: []string{"web_search"}},
		{name: "google_search", tools: `{"name":"google_search","input_schema":` + schema + `}`, functions: []string{"google_search"}},
		{name: "versioned name", tools: `{"name":"web_search_20250305","input_schema":` + schema + `}`, functions: []string{"web_search_20250305"}},
		{name: "next to the built-in search", tools: `{"type":"web_search_20250305","name":"web_search"},{"name":"google_search","input_schema":` + schema + `}`, functions: []string{"google_search"}},

		{name: "built-in", tools: `{"type":"web_search_20250305","name":"web_search"}`, search: true},
		{name: "built-in with a schema", tools: `{"type":"web_search_20250305","name":"web_search","input_schema":` + schema + `}`, search: true},
		{name: "name only", tools: `{"name":"web_search"}`, search: true},
		{name: "null schema", tools: `{"name":"web_search","input_schema":null}`, search: true},
		{name: "built-in with another tool", tools: other + `,{"type":"web_search_20250305","name":"web_search"}`, functions: []string{"get_weather"}},
	}
	for _, model := range []string{"gemini-3.1-pro-high", "claude-sonnet-4-6"} {
		for _, tt := range tests {
			t.Run(model+"/"+tt.name, func(t *testing.T) {
				upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityWebSearchCallResponse()}}
				svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
				body := []byte(`{"model":"` + model + `","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"tools":[` + tt.tools + `]}`)
				c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)

				_, err := svc.Forward(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), body, false)

				require.NoError(t, err)
				require.Len(t, upstream.requestBodies, 1)
				sent := gjson.ParseBytes(upstream.requestBodies[0])
				tools := sent.Get("request.tools").Raw
				require.Equal(t, tt.search, strings.Contains(tools, "googleSearch"), tools)
				if tt.search {
					require.Equal(t, "web_search", sent.Get("requestType").String())
					require.Equal(t, "gemini-2.5-flash", sent.Get("model").String())
					require.NotContains(t, tools, "functionDeclarations")
					return
				}
				require.Equal(t, "agent", sent.Get("requestType").String())
				require.Equal(t, model, sent.Get("model").String())
				declared := sent.Get("request.tools.0.functionDeclarations").Array()
				require.Len(t, declared, len(tt.functions), tools)
				for i, name := range tt.functions {
					require.Equal(t, name, declared[i].Get("name").String(), tools)
				}
				if last := declared[len(declared)-1]; strings.Contains(tt.tools, "mine") {
					require.Equal(t, "mine", last.Get("description").String(), tools)
					require.True(t, last.Get("parameters.properties.query").Exists(), tools)
				}
				require.Equal(t, "web_search", gjson.GetBytes(recorder.Body.Bytes(), `content.#(type=="tool_use").name`).String(), recorder.Body.String())
			})
		}
	}
}

func TestAntigravityCompatClaudeModelClientWebSearchTool(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := newAntigravityCompatAccount(AccountTypeOAuth)
	tests := []struct {
		name    string
		body    string
		forward func(*AntigravityGatewayService, *gin.Context, []byte) error
	}{
		{
			name: "/v1/chat/completions",
			body: `{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"web_search"}}]}`,
			forward: func(svc *AntigravityGatewayService, c *gin.Context, body []byte) error {
				_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, nil)
				return err
			},
		},
		{
			name: "/v1/responses",
			body: `{"model":"claude-sonnet-4-6","input":"hi","tools":[{"type":"function","name":"web_search","parameters":{"type":"object","properties":{"query":{"type":"string"}}}}]}`,
			forward: func(svc *AntigravityGatewayService, c *gin.Context, body []byte) error {
				_, err := svc.ForwardAsResponses(context.Background(), c, account, body, nil)
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityWebSearchCallResponse()}}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
			c, _ := newAntigravityCompatContext(http.MethodPost, tt.name, []byte(tt.body))

			require.NoError(t, tt.forward(svc, c, []byte(tt.body)))
			require.Len(t, upstream.requestBodies, 1)
			sent := gjson.ParseBytes(upstream.requestBodies[0])
			require.Equal(t, "claude-sonnet-4-6", sent.Get("model").String())
			require.Equal(t, "web_search", sent.Get("request.tools.0.functionDeclarations.0.name").String(), sent.Get("request.tools").Raw)
			require.NotContains(t, sent.Get("request.tools").Raw, "googleSearch")
		})
	}
}
