//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	chatFallbackText     = `data: {"id":"chatcmpl_1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"role":"assistant","content":"half"},"finish_reason":null}]}` + "\n\n"
	chatFallbackFinish   = `data: {"id":"chatcmpl_1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	chatFallbackUsage    = `data: {"id":"chatcmpl_1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}}` + "\n\n"
	chatFallbackCutLine  = `data: {"id":"chatcmpl_1","choices":[{"index":0,"delta":{"content":" rest"},"finish_reason":"stop"}],"usage":{"prompt_tok`
	chatFallbackDone     = "data: [DONE]\n\n"
	chatFallbackError    = `data: {"error":{"message":"engine died","type":"InternalServerError","param":null,"code":500}}` + "\n\n"
	chatFallbackFilter   = `data: {"error":{"message":"prohibited content","code":"content_filter"}}` + "\n\n"
	chatFallbackVLLM400  = `data: {"error":{"message":"invalid tool name","type":"BadRequestError","param":null,"code":400}}` + "\n\n"
	chatFallbackVLLMBusy = `data: {"error":{"message":"engine busy, please try again","type":"BadRequestError","param":null,"code":400}}` + "\n\n"
	chatFallbackRejected = `data: {"error":{"message":"too many tokens","type":"invalid_request_error","code":"context_length_exceeded"}}` + "\n\n"
)

// readerFunc lets a test act at the point where the upstream closes.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// A Chat Completions stream only completes the client's response if it carried
// [DONE], usage or a finish_reason, and no error.
func TestChatFallbackStreamEnding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	routes := []struct {
		path, body, completed, failed string
		forward                       func(*OpenAIGatewayService, *gin.Context, []byte) (*OpenAIForwardResult, error)
	}{
		{
			path: "/v1/responses", body: `{"model":"gpt-5.4","input":"hello","stream":true}`,
			completed: "event: response.completed", failed: "event: response.failed\n",
			forward: func(s *OpenAIGatewayService, c *gin.Context, body []byte) (*OpenAIForwardResult, error) {
				return s.Forward(context.Background(), c, forceChatResponsesFallbackAccount(), body)
			},
		},
		{
			path: "/v1/messages", body: `{"model":"gpt-5.4","max_tokens":8,"messages":[{"role":"user","content":"hello"}],"stream":true}`,
			completed: "event: message_stop", failed: "event: error\n",
			forward: func(s *OpenAIGatewayService, c *gin.Context, body []byte) (*OpenAIForwardResult, error) {
				return s.ForwardAsAnthropic(context.Background(), c, forceChatMessagesFallbackAccount(), body, "", "")
			},
		},
	}
	tests := []struct {
		name, stream, wantErr string
		wantTokens            int
		rejected, clientGone  bool
	}{
		{name: "no terminal signal", stream: chatFallbackText, wantErr: "ended before any terminal chunk"},
		{name: "last line cut", stream: chatFallbackText + chatFallbackCutLine, wantErr: "ended before any terminal chunk"},
		{name: "empty", wantErr: "ended before any terminal chunk"},
		{name: "error", stream: chatFallbackText + chatFallbackError, wantErr: "engine died"},
		{name: "error then DONE", stream: chatFallbackText + chatFallbackError + chatFallbackDone, wantErr: "engine died"},
		{name: "usage then error", stream: chatFallbackText + chatFallbackUsage + chatFallbackError, wantErr: "engine died", wantTokens: 4},
		{name: "error then text and usage", stream: chatFallbackText + chatFallbackError + strings.ReplaceAll(chatFallbackText, "half", "late") + chatFallbackUsage + chatFallbackDone, wantErr: "engine died", wantTokens: 4},
		{name: "error before any output", stream: chatFallbackError + chatFallbackDone, wantErr: "engine died"},
		{name: "rejected", stream: chatFallbackText + chatFallbackRejected + chatFallbackDone, wantErr: "too many tokens", rejected: true},
		{name: "rejected before any output", stream: chatFallbackRejected + chatFallbackDone, wantErr: "too many tokens", rejected: true},
		{name: "content filter", stream: chatFallbackText + chatFallbackFilter, wantErr: "prohibited content", rejected: true},
		{name: "content filter before any output", stream: chatFallbackFilter + chatFallbackDone, wantErr: "prohibited content", rejected: true},
		{name: "vLLM bad request", stream: chatFallbackText + chatFallbackVLLM400 + chatFallbackDone, wantErr: "invalid tool name", rejected: true},
		{name: "vLLM bad request before any output", stream: chatFallbackVLLM400 + chatFallbackDone, wantErr: "invalid tool name", rejected: true},
		{name: "vLLM temporary failure", stream: chatFallbackText + chatFallbackVLLMBusy + chatFallbackDone, wantErr: "try again"},
		{name: "finish_reason only", stream: chatFallbackText + chatFallbackFinish},
		{name: "usage only", stream: chatFallbackText + chatFallbackUsage, wantTokens: 4},
		{name: "null error", stream: strings.Replace(chatFallbackText, "{", `{"error":null,`, 1) + chatFallbackDone},
		{name: "DONE", stream: chatFallbackText + chatFallbackFinish + chatFallbackUsage + chatFallbackDone, wantTokens: 4},
		{name: "client gone, no terminal signal", stream: chatFallbackText, clientGone: true},
		{name: "client gone, error", stream: chatFallbackText + chatFallbackRejected, clientGone: true},
	}
	for _, route := range routes {
		for _, tt := range tests {
			t.Run(route.path+" "+tt.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, route.path, bytes.NewReader([]byte(route.body))).WithContext(ctx)
				first, rest := tt.stream, ""
				if tt.clientGone {
					first, rest = chatFallbackText, strings.TrimPrefix(tt.stream, chatFallbackText)
				}
				upstream := &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: io.NopCloser(io.MultiReader(strings.NewReader(first), readerFunc(func([]byte) (int, error) {
						if tt.clientGone {
							cancel()
						}
						return 0, io.EOF
					}), strings.NewReader(rest))),
				}}
				svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}

				result, err := route.forward(svc, c, []byte(route.body))

				out := rec.Body.String()
				started := strings.HasPrefix(tt.stream, chatFallbackText)
				require.Equal(t, tt.rejected, IsOpsRequestScopedError(c), "a rejected request is not the account's failure")
				if tt.wantErr == "" {
					require.NoError(t, err)
					require.Contains(t, out, "half")
					require.Contains(t, out, route.completed)
				} else {
					require.Error(t, err)
					require.NotContains(t, out, route.completed)
				}
				if tt.wantErr == "" || started {
					require.NotNil(t, result)
					require.Equal(t, tt.wantTokens, result.Usage.InputTokens)
					require.Equal(t, tt.wantTokens/4, result.Usage.OutputTokens)
				}
				if tt.wantErr != "" && started {
					require.ErrorContains(t, err, tt.wantErr)
					require.Contains(t, out, "half", "output sent before the failure is kept")
					require.NotContains(t, out, "late")
				}
				if strings.Contains(out, "event: response.failed\n") {
					marked, ok := GetOpsStreamError(c)
					require.True(t, ok, "remote compact outcomes are read from this mark")
					require.Equal(t, tt.rejected, marked.RequestScoped)
				}
				switch {
				case tt.rejected && started:
					_, failure, _ := strings.Cut(out, route.failed)
					require.Contains(t, failure, tt.wantErr)
				case tt.rejected:
					require.Equal(t, http.StatusBadRequest, rec.Code)
					require.Equal(t, "invalid_request_error", gjson.Get(out, "error.type").String())
					require.Equal(t, tt.wantErr, gjson.Get(out, "error.message").String())
				case tt.wantErr != "" && !started:
					require.Empty(t, out)
				}
			})
		}
	}
}

// Error passthrough rules see a rejected request as a 400 with the upstream's own words.
func TestChatFallbackRejectionMatchesPassthroughRules(t *testing.T) {
	gin.SetMode(gin.TestMode)
	forward := map[string]func(*OpenAIGatewayService, *gin.Context, []byte) error{
		"/v1/responses": func(s *OpenAIGatewayService, c *gin.Context, body []byte) error {
			_, err := s.Forward(context.Background(), c, forceChatResponsesFallbackAccount(), body)
			return err
		},
		"/v1/messages": func(s *OpenAIGatewayService, c *gin.Context, body []byte) error {
			_, err := s.ForwardAsAnthropic(context.Background(), c, forceChatMessagesFallbackAccount(), body, "", "")
			return err
		},
	}
	for path, run := range forward {
		for _, tt := range []struct{ rejection, keyword, message string }{
			{chatFallbackRejected, "context_length_exceeded", "too many tokens"},
			{chatFallbackFilter, "content_filter", "prohibited content"},
			{chatFallbackVLLM400, "BadRequestError", "invalid tool name"},
		} {
			for _, rule := range []struct {
				name, platform string
				status         int
				matches        bool
			}{
				{"400", PlatformOpenAI, http.StatusBadRequest, true},
				{"502", PlatformOpenAI, http.StatusBadGateway, false},
				{"other platform", PlatformAnthropic, http.StatusBadRequest, false},
			} {
				t.Run(path+" "+tt.keyword+" "+rule.name, func(t *testing.T) {
					body := []byte(`{"model":"gpt-5.4","input":"hello","max_tokens":8,"messages":[{"role":"user","content":"hello"}],"stream":true}`)
					for _, stream := range []string{tt.rejection, chatFallbackText + tt.rejection} {
						rec := httptest.NewRecorder()
						c, _ := gin.CreateTestContext(rec)
						c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
						configured := newNonFailoverPassthroughRule(rule.status, tt.keyword, http.StatusTeapot, "custom text")
						configured.Platforms = []string{rule.platform}
						rules := &ErrorPassthroughService{}
						rules.setLocalCache([]*model.ErrorPassthroughRule{configured})
						BindErrorPassthroughService(c, rules)
						svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
							StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
							Body: io.NopCloser(strings.NewReader(stream)),
						}}}

						require.Error(t, run(svc, c, body))

						wantStatus, wantMessage := http.StatusBadRequest, tt.message
						if rule.matches {
							wantStatus, wantMessage = http.StatusTeapot, "custom text"
						}
						if stream == tt.rejection {
							require.Equal(t, wantStatus, rec.Code)
						}
						require.Contains(t, rec.Body.String(), wantMessage)
						require.True(t, IsOpsRequestScopedError(c))
					}
				})
			}
		}
	}
}

// An upstream may keep the connection open after the error.
func TestChatFallbackErrorThenHungUpstreamKeepsError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-5.4","input":"hello","stream":true}`)
	for _, tt := range []struct {
		name, stream, wantErr string
		wantPenalty           int
	}{
		{name: "error", stream: chatFallbackError, wantErr: "engine died", wantPenalty: 1},
		{name: "rejected", stream: chatFallbackRejected, wantErr: "too many tokens"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
			repo := &errorPolicyRepoStub{}
			settings := NewSettingService(&settingRepoStub{values: map[string]string{
				SettingKeyStreamTimeoutSettings: `{"enabled":true,"action":"temp_unsched","temp_unsched_minutes":1,"threshold_count":1,"threshold_window_minutes":1}`,
			}}, nil)
			svc := &OpenAIGatewayService{
				cfg:              ccIdleTimeoutTestConfig(1),
				rateLimitService: &RateLimitService{accountRepo: repo, settingService: settings},
				httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: newHangingUpstreamBody(t, chatFallbackText+tt.stream),
				}},
			}

			var err error
			requireReturnsWithin(t, 10*time.Second, func() {
				_, err = svc.Forward(context.Background(), c, forceChatResponsesFallbackAccount(), body)
			})

			require.ErrorContains(t, err, tt.wantErr)
			require.Equal(t, tt.name == "rejected", IsOpsRequestScopedError(c))
			require.Equal(t, tt.wantPenalty, repo.tempCalls)
		})
	}
}

// Whether a failure before any output may be replayed on another account.
func TestChatStreamErrorIsUpstreamReadFailure(t *testing.T) {
	require.Nil(t, parseOpenAIChatStreamError(`{"error":null,"choices":[]}`))
	for line, want := range map[string]bool{
		chatFallbackError: true, chatFallbackVLLMBusy: true,
		chatFallbackRejected: false, chatFallbackFilter: false, chatFallbackVLLM400: false,
		`data: {"error":{"message":"prohibited content","code":"content_filter","status_code":500}}`: true,
		`data: {"error":{"message":"bad schema","type":"UnprocessableEntityError","code":422}}`:      false,
		`data: {"error":{"message":"high risk","type":"content_filter"}}`:                            false,
		`data: {"error":{"message":"invalid key","type":"BadRequestError","code":401}}`:              true,
	} {
		require.Equal(t, want, isOpenAIUpstreamStreamReadFailure(parseOpenAIChatStreamError(strings.TrimPrefix(line, "data: "))), line)
	}
}
