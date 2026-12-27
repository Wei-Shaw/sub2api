package service

import (
	"context"
	"errors"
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
						// Only the second value carries state; outbound requests copy both.
						c.Request.Header.Add(openAICodexTurnStateHeader, "")
						c.Request.Header.Add(openAICodexTurnStateHeader, "state from account A")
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
					if scenario == "written stream" || scenario == "marked committed" || scenario == "previous response" || scenario == "turn state" {
						require.ErrorAs(t, err, &fo)
						require.False(t, fo.ShouldRetryNextAccount())
						require.False(t, fo.ShouldReportAccountScheduleFailure())
						require.JSONEq(t, unsupportedContent400, string(fo.ClientResponseBody))
						require.Len(t, upstream.requests, 1)
						return
					}
					if scenario != "switch" {
						require.False(t, errors.As(err, &fo), "%v", err)
						require.Equal(t, http.StatusBadRequest, rec.Code)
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
					events, ok := c.MustGet(OpsUpstreamErrorsKey).([]*OpsUpstreamErrorEvent)
					require.True(t, ok)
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

func TestOpenAI400RequestCanReplay(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"simple text", `{"input":"previous_response_id"}`, true},
		{"chat function", `{"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}]}`, true},
		{"responses function and inline image", `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"},{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}],"tools":[{"type":"function","name":"local","strict":true}]}`, true},
		{"previous response", `{"input":"hi","previous_response_id":"resp_A"}`, false},
		{"conversation", `{"input":"hi","conversation":{"id":"conv_A"}}`, false},
		{"unknown ID", `{"input":"hi","opaque_id":"abc"}`, false},
		{"null previous response", `{"input":"hi","previous_response_id":null}`, false},
		{"unknown field", `{"input":"hi","unknown":false}`, false},
		{"mixed protocols", `{"input":"hi","messages":[{"role":"user","content":"hi"}]}`, false},
		{"wrong stream type", `{"input":"hi","stream":"true"}`, false},
		{"wrong model type", `{"input":"hi","model":42}`, false},
		{"duplicate input", `{"input":"hi","input":[{"id":"msg_A"}]}`, false},
		{"duplicate content", `{"input":[{"role":"user","content":"hi","content":null}]}`, false},
		{"unknown message field", `{"input":[{"role":"user","content":"hi","future_option":true}]}`, false},
		{"tool message", `{"input":[{"role":"tool","content":"hi"}]}`, false},
		{"missing role", `{"input":[{"content":"hi"}]}`, false},
		{"annotation on text", `{"input":[{"role":"user","content":[{"type":"input_text","text":"hi","annotations":[{"file_id":"file_A"}]}]}]}`, false},
		{"tool environment", `{"input":"hi","tools":[{"type":"function","name":"local","environment":{"container_id":"cntr_A"}}]}`, false},
		{"tool file", `{"input":"hi","tools":[{"type":"function","name":"local","file":{"id":"file_A"}}]}`, false},
		{"nonobject parameters", `{"input":"hi","tools":[{"type":"function","name":"local","parameters":32}]}`, false},
		{"schema file ID", `{"input":"hi","tools":[{"type":"function","name":"local","parameters":{"type":"object","properties":{"file_id":{"type":"string"}}}}]}`, false},
		{"file search", `{"input":"hi","tools":[{"type":"file_search","vector_store_ids":["vs_A"]}]}`, false},
		{"inline tool history", `{"input":[{"role":"user","content":"hi"},{"type":"function_call","call_id":"call_A","name":"test","arguments":"{}"},{"type":"function_call_output","call_id":"call_A","output":"ok"}]}`, false},
		{"item reference", `{"input":[{"type":"item_reference","id":"msg_A"}]}`, false},
		{"encrypted reasoning", `{"input":[{"type":"reasoning","encrypted_content":"opaque"}]}`, false},
		{"external chat image", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.org/image.png"}}]}]}`, false},
		{"unknown image field", `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA==","future":false}]}]}`, false},
		{"unknown chat image field", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AA==","file_id":"file_A"}}]}]}`, false},
		{"unknown tool field", `{"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"local","future":true}}]}`, false},
		{"null tool", `{"input":"hello","tools":[null]}`, false},
		{"empty tools", `{"input":"hello","tools":[]}`, true},
		{"sampling options", `{"model":"gpt-5.2","stream":false,"input":"hi","instructions":"brief","max_output_tokens":30,"temperature":0,"top_p":0.5}`, true},
		{"unknown voice", `{"messages":[{"role":"user","content":"hi"}],"audio":{"voice":"voice_A","format":"wav"}}`, false},
		{"missing input", `{"model":"gpt-5.2"}`, false},
		{"common chat options", `{"messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true},"presence_penalty":0.5,"frequency_penalty":-1,"stop":["\n\n","END"],"seed":7,"user":"u1","store":false,"reasoning_effort":"low","tool_choice":"auto","parallel_tool_calls":false}`, true},
		{"common responses options", `{"input":"hi","reasoning":{"effort":"high","summary":"auto"},"store":true,"tool_choice":"none","parallel_tool_calls":true,"user":"u1"}`, true},
		{"stop string", `{"messages":[{"role":"user","content":"hi"}],"stop":"END"}`, true},
		{"unknown stream option", `{"messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true,"include_obfuscation":true}}`, false},
		{"stream options without usage", `{"messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{}}`, false},
		{"encrypted reasoning option", `{"input":"hi","reasoning":{"effort":"high","encrypted_content":"opaque"}}`, false},
		{"unknown effort", `{"input":"hi","reasoning":{"effort":"extreme"}}`, false},
		{"named tool choice", `{"input":"hi","tool_choice":{"type":"function","name":"local"}}`, false},
		{"too many stops", `{"messages":[{"role":"user","content":"hi"}],"stop":["a","b","c","d","e"]}`, false},
		{"fractional seed", `{"messages":[{"role":"user","content":"hi"}],"seed":1.5}`, false},
		{"penalty out of range", `{"messages":[{"role":"user","content":"hi"}],"presence_penalty":3}`, false},
		{"chat option on responses", `{"input":"hi","stream_options":{"include_usage":true}}`, false},
		{"responses option on chat", `{"messages":[{"role":"user","content":"hi"}],"reasoning":{"effort":"low"}}`, false},
		{"stream options without stream", `{"messages":[{"role":"user","content":"hi"}],"stream_options":{"include_usage":true}}`, false},
		{"stream options with stream false", `{"messages":[{"role":"user","content":"hi"}],"stream":false,"stream_options":{"include_usage":true}}`, false},
		{"seed overflow", `{"messages":[{"role":"user","content":"hi"}],"seed":9223372036854775808}`, false},
		{"negative seed", `{"messages":[{"role":"user","content":"hi"}],"seed":-3}`, true},
		{"broken base64 image", `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,A"}]}]}`, false},
		{"padded base64 image", `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AAA="}]}]}`, true},
		{"four stops", `{"messages":[{"role":"user","content":"hi"}],"stop":["a","b","c","d"]}`, true},
		{"nonstring stop", `{"messages":[{"role":"user","content":"hi"}],"stop":["a",1]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, openAI400RequestCanReplay([]byte(tc.body), gjson.Get(tc.body, "messages").Exists()))
		})
	}
}

func TestOpenAI400ContentPartRequiredFields(t *testing.T) {
	for _, tc := range []struct {
		part string
		want bool
	}{
		{`{"type":"input_text","text":123}`, false},
		{`{"type":"output_text","text":"answer"}`, false},
		{`{"type":"input_image"}`, false},
		{`{"type":"image_url","image_url":{}}`, false},
		{`{"type":"image_url","image_url":{"url":"https://example.org/image.png"}}`, false},
		{`{"type":"input_file"}`, false},
		{`{"type":"input_file","file_url":"https://example.org/file.pdf"}`, false},
		{`{"type":"file","file":{}}`, false},
		{`{"type":"file","file":{"filename":"file.pdf","file_data":"data:application/pdf;base64,AA=="}}`, false},
		{`{"type":"input_audio","input_audio":{"format":"wav"}}`, false},
		{`{"type":"input_audio","input_audio":{"format":"wav","data":"AA=="}}`, false},
	} {
		body := []byte(`{"input":[{"role":"user","content":[{"type":"input_text","text":"hello"},` + tc.part + `]}]}`)
		t.Run(tc.part, func(t *testing.T) { require.Equal(t, tc.want, openAI400RequestCanReplay(body, false)) })
	}
}

func TestOpenAICompatibility400IgnoresResponsesSubpath(t *testing.T) {
	for _, tc := range []struct{ path, body string }{
		{"/v1/responses/resp_A/cancel", `{"input":"hello"}`},
		// The wildcard route forwards the suffix upstream, so a Chat-shaped body must not make it replayable.
		{"/v1/responses/resp_A/chat/completions", `{"messages":[{"role":"user","content":"hello"}]}`},
	} {
		c, _ := newOpenAIUpstreamErrorTestContext(t)
		c.Request.URL.Path = tc.path
		account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{FailoverOn400: true}}, accountRepo: &stubOpenAIAccountRepo{}}
		ctx := svc.WithOpenAI400FailoverRequest(context.Background(), account, []byte(tc.body))
		resp := newOpenAIUpstreamErrorResponse(http.StatusBadRequest, unsupportedContent400)
		require.Nil(t, svc.failoverOpenAICompatibility400(ctx, c, account, resp, []byte(unsupportedContent400), false), tc.path)
	}
}
