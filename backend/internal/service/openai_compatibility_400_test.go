package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const unsupportedContent400 = `{"error":{"type":"invalid_request_error","message":"Unsupported content type","code":"unsupported_content_type","param":"messages[0].content"}}`

func TestShouldFailoverOnOpenAI400(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{unsupportedContent400, true},
		{`{"error":{"type":"invalid_request_error","message":"  UNSUPPORTED CONTENT TYPE  ","code":null}}`, true},
		{`{"error":{"type":"invalid_request_error","message":"Unsupported content type","code":"invalid_request_error"}}`, true},
		{`{"error":{"type":"invalid_request_error","message":"context length exceeded"}}`, false},
		{`{"error":{"type":"invalid_request_error","message":"Unsupported content type","code":"content_policy_violation"}}`, false},
		{`{"error":{"type":"invalid_request_error","message":"Unsupported content type","code":"model_not_found"}}`, false},
		{`{"error":{"type":"invalid_request_error","message":"Missing required parameter: content"},"input":"Unsupported content type"}`, false},
		{`{"error":{"type":"invalid_request_error","message":"Invalid value: Unsupported content type"}}`, false},
		{`{"error":{"type":"invalid_request_error","message":"Unsupported parameter"}}`, false},
		{`{"error":{"type":"invalid_request_error","message":"{\"error\":{\"message\":\"Unsupported content type\"}}"}}`, false},
		{`{"error":{"type":"some_other_error","message":"Unsupported content type"}}`, false},
		{unsupportedContent400[:len(unsupportedContent400)-1], false},
		{"Unsupported content type", false},
	} {
		require.Equal(t, tc.want, shouldFailoverOnOpenAI400([]byte(tc.body)), tc.body)
	}
}

func TestOpenAICompatibility400Forward(t *testing.T) {
	const responsesInput = `"input":[{"role":"user","content":[{"type":"input_text","text":"hello"}]}]`
	const chatInput = `"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]`
	const responsesOK = `{"id":"resp_B","status":"completed","object":"response","model":"gpt-5.2","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"reply from B"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`
	const chatOK = `{"id":"chat_B","model":"gpt-5.2","choices":[{"index":0,"message":{"role":"assistant","content":"reply from B"},"finish_reason":"stop"}]}`

	for _, route := range []struct {
		name, path, upstreamPath, input, successBody string
		passthrough                                  bool
	}{
		{"native responses", "/v1/responses", "/v1/responses", responsesInput, responsesOK, false},
		{"passthrough responses", "/v1/responses", "/v1/responses", responsesInput, responsesOK, true},
		{"raw chat", "/v1/chat/completions", "/v1/chat/completions", chatInput, chatOK, false},
		{"chat via responses", "/v1/chat/completions", "/v1/responses", chatInput, "data: {\"type\":\"response.completed\",\"response\":" + responsesOK + "}\n\n", false},
		{"responses via chat", "/v1/responses", "/v1/chat/completions", responsesInput, chatOK, false},
	} {
		t.Run(route.name, func(t *testing.T) {
			for _, scenario := range []string{"switch", "disabled", "unmatched", "oauth", "written stream", "marked committed", "previous response", "turn state", "unmanaged"} {
				t.Run(scenario, func(t *testing.T) {
					request := `{"model":"gpt-5.2",` + route.input + `}`
					if scenario == "previous response" {
						request = `{"previous_response_id":"resp_A","model":"gpt-5.2",` + route.input + `}`
					}
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(request))
					if scenario == "turn state" {
						c.Request.Header.Set(openAICodexTurnStateHeader, "state from account A")
					}
					if scenario == "written stream" {
						c.Writer.Header().Set("Content-Type", "text/event-stream")
						_, err := c.Writer.WriteString("data: already sent\n\n")
						require.NoError(t, err)
						c.Writer.Flush()
					}
					if scenario == "marked committed" {
						MarkResponseCommitted(c)
					}
					errBody := unsupportedContent400
					if scenario == "unmatched" {
						errBody = openAIInvalidFunctionParametersBody
					}
					rejection := newOpenAIUpstreamErrorResponse(http.StatusBadRequest, errBody)
					success := newOpenAIUpstreamErrorResponse(http.StatusOK, route.successBody)
					if route.name == "chat via responses" {
						success.Header.Set("Content-Type", "text/event-stream")
					}
					upstream := &httpUpstreamRecorder{responses: []*http.Response{rejection, success}}
					repo := &tempUnschedulableOpenAIAccountRepo{}
					cfg := &config.Config{Gateway: config.GatewayConfig{FailoverOn400: scenario != "disabled"}}
					svc := &OpenAIGatewayService{cfg: cfg, accountRepo: repo, httpUpstream: upstream, rateLimitService: NewRateLimitService(repo, nil, cfg, nil, nil)}
					if scenario == "unmanaged" {
						svc.accountRepo = nil
					}
					account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
						Credentials: map[string]any{"api_key": "sk-test", "access_token": "oauth-test"},
						Extra:       map[string]any{"openai_passthrough": route.passthrough, "openai_responses_supported": route.upstreamPath == "/v1/responses"},
					}
					if scenario == "oauth" {
						account.Type = AccountTypeOAuth
					}
					if scenario == "switch" {
						// These would retry on A or cool its model down if the generic policy ran.
						account.Credentials["pool_mode"] = true
						account.Credentials["pool_mode_retry_status_codes"] = []any{float64(400)}
						account.Credentials["temp_unschedulable_enabled"] = true
						account.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
							"error_code": float64(400), "keywords": []any{"Unsupported content type"},
							"scope": "model", "duration_minutes": float64(1),
						}}
					}
					forward := func(a *Account) (*OpenAIForwardResult, error) {
						if route.path == "/v1/chat/completions" {
							return svc.ForwardAsChatCompletions(context.Background(), c, a, []byte(request), "", "")
						}
						return svc.Forward(context.Background(), c, a, []byte(request))
					}
					_, err := forward(account)
					require.Error(t, err)
					require.Len(t, upstream.requests, 1)
					var fo *UpstreamFailoverError
					if scenario != "switch" {
						require.False(t, errors.As(err, &fo), "%v", err)
						if scenario != "written stream" {
							require.Equal(t, http.StatusBadRequest, rec.Code)
						}
						if scenario == "disabled" {
							want := `{"error":{"code":"unsupported_content_type","message":"Unsupported content type","param":"messages[0].content","type":"invalid_request_error"}}`
							if route.passthrough {
								want = `{"error":{"message":"Upstream request failed","type":"upstream_error"}}`
							} else if route.path == "/v1/chat/completions" {
								want = `{"error":{"message":"Unsupported content type","type":"invalid_request_error"}}`
							}
							require.Equal(t, want, rec.Body.String())
						}
						return
					}
					require.Equal(t, route.upstreamPath, upstream.lastReq.URL.Path)
					require.ErrorAs(t, err, &fo)
					require.Equal(t, http.StatusBadRequest, fo.StatusCode)
					require.JSONEq(t, unsupportedContent400, string(fo.ResponseBody))
					require.JSONEq(t, unsupportedContent400, string(fo.ClientResponseBody))
					require.Equal(t, GatewayFailureStageRequestCompatibility, fo.Stage)
					require.Equal(t, OpenAIUnsupportedContentTypeReason, fo.Reason)
					require.Equal(t, GatewayFailureScopeRequest, fo.Scope)
					require.False(t, fo.ShouldReportAccountScheduleFailure())
					require.False(t, fo.RetryableOnSameAccount)
					require.True(t, fo.ShouldRetryNextAccount())
					require.Zero(t, repo.modelRateLimitAccountID)
					require.False(t, c.Writer.Written())
					require.False(t, IsResponseCommitted(c))
					require.Empty(t, rec.Body.String())
					events := c.MustGet(OpsUpstreamErrorsKey).([]*OpsUpstreamErrorEvent)
					require.Len(t, events, 1)
					require.Equal(t, "failover_on_400", events[0].Kind)
					require.Equal(t, route.passthrough, events[0].Passthrough)
					require.Equal(t, account.ID, events[0].AccountID)
					require.Equal(t, http.StatusBadRequest, events[0].UpstreamStatusCode)
					b := *account
					b.ID = 2
					result, err := forward(&b)
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Len(t, upstream.requests, 2)
					require.Equal(t, http.StatusOK, rec.Code)
					require.Contains(t, rec.Body.String(), "reply from B")
					require.NotContains(t, rec.Body.String(), "Unsupported content type")
				})
			}
		})
	}
}

func TestOpenAICompatibility400BoundState(t *testing.T) {
	for _, field := range []string{
		`"previous_response_id":"resp_1"`, `"conversation":{"id":"conv_1"}`,
		`"input":[{"type":"item_reference","id":"msg_1"}]`,
		`"input":[{"type":"reasoning","encrypted_content":"opaque"}]`,
		`"messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"file-1"}}]}]`,
	} {
		require.True(t, openAI400RequestHasBoundState(gjson.Parse(fmt.Sprintf("{%s}", field))), field)
	}
}

func TestOpenAI400RequestCanReplay(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"input":"previous_response_id"}`, true},
		{`{"messages":[{"content":"hi"}],"tools":[{"type":"function","function":{"parameters":{"properties":{"file_id":{"type":"string"}}}}]}`, true},
		{`{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}]}`, true},
		{`{"input":[{"role":"user","content":[{"type":"unrecognized","text":"hi"}]}]}`, false},
		{`{"input":"hello","tools":[{"type":"file_search","vector_store_ids":["vs_A"]}]}`, false},
		{`{"input":[{"role":"user","content":"hi"},{"type":"function_call_output","call_id":"call_A","output":"ok"}]}`, false},
		{`{"input":[{"role":"user","content":"hi"},{"type":"function_call","call_id":"call_A","name":"test","arguments":"{}"},{"type":"function_call_output","call_id":"call_A","output":"ok"}]}`, true},
		{`{"model":"gpt-5.2"}`, false},
	} {
		require.Equal(t, tc.want, openAI400RequestCanReplay([]byte(tc.body)), tc.body)
	}
}

func TestOpenAI400ContentPartRequiredFields(t *testing.T) {
	for _, tc := range []struct {
		part string
		want bool
	}{
		{`{"type":"input_text","text":123}`, false},
		{`{"type":"output_text","text":"answer"}`, true},
		{`{"type":"input_image"}`, false},
		{`{"type":"image_url","image_url":{}}`, false},
		{`{"type":"image_url","image_url":{"url":"https://example.org/image.png"}}`, true},
		{`{"type":"input_file"}`, false},
		{`{"type":"input_file","file_url":"https://example.org/file.pdf"}`, true},
		{`{"type":"file","file":{}}`, false},
		{`{"type":"file","file":{"filename":"file.pdf","file_data":"data:application/pdf;base64,AA=="}}`, true},
		{`{"type":"input_audio","input_audio":{"format":"wav"}}`, false},
		{`{"type":"input_audio","input_audio":{"format":"wav","data":"AA=="}}`, true},
	} {
		body := []byte(`{"input":[{"role":"user","content":[{"type":"input_text","text":"hello"},` + tc.part + `]}]}`)
		t.Run(tc.part, func(t *testing.T) { require.Equal(t, tc.want, openAI400RequestCanReplay(body)) })
	}
}

func TestOpenAICompatibility400IgnoresResponsesSubpath(t *testing.T) {
	c, _ := newOpenAIUpstreamErrorTestContext(t)
	c.Request.URL.Path = "/v1/responses/resp_A/cancel"
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{FailoverOn400: true}}, accountRepo: &stubOpenAIAccountRepo{}}
	ctx := svc.withOpenAI400FailoverRequest(context.Background(), account, []byte(`{"input":"hello"}`))
	resp := newOpenAIUpstreamErrorResponse(http.StatusBadRequest, unsupportedContent400)
	require.Nil(t, svc.failoverOpenAICompatibility400(ctx, c, account, resp, []byte(unsupportedContent400), false))
}
