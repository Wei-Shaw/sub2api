//go:build unit

package handler

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func cnPoolPolicyAccount(platform, protocol string) *service.Account {
	account := poolKimiAccount(45001, 41011, 0)
	account.Platform = platform
	account.Credentials["api_protocol"] = protocol
	account.Credentials["model_mapping"] = map[string]any{"my-model": "deepseek-flash", "channel-model": "deepseek-flash"}
	return account
}

func cnPoolPolicyBody(endpoint, effort, thinking string) string {
	if endpoint == "responses" {
		return fmt.Sprintf(`{"model":"my-model","stream":false,"input":"hello","reasoning":{"effort":%q}}`, effort)
	}
	if endpoint == "chat/completions" {
		return fmt.Sprintf(`{"model":"my-model","stream":false,"messages":[{"role":"user","content":"hello"}],"reasoning_effort":%q}`, effort)
	}
	body := `{"model":"my-model","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"hello"}]`
	if effort != "" {
		body += fmt.Sprintf(`,"output_config":{"effort":%q}`, effort)
	}
	if thinking != "" {
		body += fmt.Sprintf(`,"thinking":{"type":%q,"budget_tokens":2048}`, thinking)
	}
	return body + "}"
}

func cnPoolPolicyServe(h *compositePoolMessagesHarness, c *gin.Context, endpoint string) {
	switch endpoint {
	case "messages":
		h.handler.Messages(c)
	case "responses":
		h.handler.Responses(c)
	default:
		h.handler.ChatCompletions(c)
	}
}

func cnPoolPolicyResponse(call compositePoolUpstreamCall, _ int) *http.Response {
	if strings.HasSuffix(call.Path, "/messages") {
		if gjson.GetBytes(call.Body, "stream").Bool() {
			return anthropicMessagesSSEStreamResponse()
		}
		return anthropicMessagesOKResponse()
	}
	if strings.HasSuffix(call.Path, "/responses") {
		if gjson.GetBytes(call.Body, "stream").Bool() {
			return openAIResponsesSSEOKResponse("deepseek-flash")
		}
		return openAIResponsesOKResponse("deepseek-flash", 11, 7)
	}
	return chatCompletionsOKResponse("deepseek-flash", 11, 7)
}

func cnPoolOutboundEffort(body []byte) string {
	for _, path := range []string{"output_config.effort", "reasoning.effort", "reasoning_effort"} {
		if value := gjson.GetBytes(body, path).String(); value != "" {
			return value
		}
	}
	return ""
}

func TestCompositePoolCNSelectedAccountReasoningPolicy(t *testing.T) {
	for _, platform := range []string{service.PlatformDeepseek, service.PlatformKimi, service.PlatformZhipu, service.PlatformMiniMax} {
		for _, protocol := range []string{service.APIProtocolAnthropic, service.APIProtocolChatCompletions, service.APIProtocolResponses} {
			for _, endpoint := range []string{"messages", "chat/completions", "responses"} {
				for _, action := range []string{"mapping", "deny_mapping", "deny_ceiling", "deny_minimal", "downgrade"} {
					t.Run(strings.Join([]string{platform, protocol, endpoint, action}, "/"), func(t *testing.T) {
						h := newCompositePoolMessagesHarness(t, []*service.Account{cnPoolPolicyAccount(platform, protocol)})
						h.openAIUpstream.respond = cnPoolPolicyResponse
						h.gwUpstream.respond = cnPoolPolicyResponse
						target, ceiling, overLimit := "high", "", ""
						if action == "deny_mapping" {
							target = "deny"
						}
						if action == "deny_ceiling" || action == "downgrade" {
							ceiling = "low"
						}
						if action == "deny_ceiling" {
							overLimit = "deny"
						}
						if action == "deny_minimal" {
							target, ceiling, overLimit = "low", "minimal", "deny"
						}
						h.group.MaxReasoningEffort, h.group.MaxReasoningEffortOverLimit = ceiling, overLimit
						h.group.ReasoningEffortMappings = []service.ReasoningEffortMapping{
							{From: "low", To: target, MatchType: "exact", Model: "my-model"},
							{From: "high", To: "deny", MatchType: "exact", Model: "my-model"},
						}
						body := cnPoolPolicyBody(endpoint, "low", "")
						c, rec := h.newRequest(t, "/v1/"+endpoint, body, service.PlatformAnthropic, platform)
						cnPoolPolicyServe(h, c, endpoint)
						calls := append(h.openAIUpstream.snapshot(), h.gwUpstream.snapshot()...)
						if strings.HasPrefix(action, "deny") {
							require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
							require.Empty(t, calls)
							return
						}
						require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
						require.Len(t, calls, 1)
						want := "high"
						if action == "downgrade" {
							want = "low"
						}
						require.Equal(t, want, cnPoolOutboundEffort(calls[0].Body), string(calls[0].Body))
						require.Equal(t, "deepseek-flash", gjson.GetBytes(calls[0].Body, "model").String())
						logs := h.usageRepo.snapshot()
						require.Len(t, logs, 1)
						require.NotNil(t, logs[0].RequestedReasoningEffort)
						require.Equal(t, "low", *logs[0].RequestedReasoningEffort)
						require.Equal(t, "my-model", logs[0].Model)
						probe := []byte(`{"model":"my-model","reasoning_effort":"low"}`)
						unbound, changed, err := service.ApplyOpenAIReasoningEffortPolicyFromContext(c.Request.Context(), probe)
						require.NoError(t, err)
						require.False(t, changed)
						require.Equal(t, probe, unbound)
					})
				}
			}
		}
	}
}

func TestCompositePoolCNMessagesExplicitOnlyReasoningPolicy(t *testing.T) {
	for _, entry := range []string{"generic", "openai"} {
		for _, platform := range []string{service.PlatformDeepseek, service.PlatformKimi, service.PlatformZhipu, service.PlatformMiniMax} {
			for _, protocol := range []string{service.APIProtocolAnthropic, service.APIProtocolChatCompletions, service.APIProtocolResponses} {
				for _, ceiling := range []string{"low", "minimal"} {
					for _, thinking := range []string{"enabled", "disabled"} {
						for _, effort := range []string{"", " ", "none"} {
							t.Run(strings.Join([]string{entry, platform, protocol, ceiling, thinking, "effort=" + effort}, "/"), func(t *testing.T) {
								account := cnPoolPolicyAccount(platform, protocol)
								if platform == service.PlatformZhipu {
									account.Credentials["model_mapping"] = map[string]any{"my-model": "glm-5.3"}
								}
								accounts := []*service.Account{account}
								h := newCompositePoolMessagesHarness(t, accounts)
								h.openAIUpstream.respond, h.gwUpstream.respond = cnPoolPolicyResponse, cnPoolPolicyResponse
								h.group.MaxReasoningEffort, h.group.MaxReasoningEffortOverLimit = ceiling, "deny"
								h.group.ReasoningEffortMappings = []service.ReasoningEffortMapping{{From: "none", To: "high"}, {From: "high", To: "deny"}}
								c, rec := h.newRequest(t, "/v1/messages", cnPoolPolicyBody("messages", effort, thinking), service.PlatformAnthropic, platform)
								if entry == "openai" {
									handler := configureCNPoolPolicyServices(t, h, accounts, nil)
									c, rec = h.newRequest(t, "/v1/messages", cnPoolPolicyBody("messages", effort, thinking), platform)
									handler.Messages(c)
								} else {
									h.handler.Messages(c)
								}
								calls := append(h.openAIUpstream.snapshot(), h.gwUpstream.snapshot()...)
								if strings.TrimSpace(effort) != "" {
									require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
									require.Empty(t, calls)
								} else {
									require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
									require.Len(t, calls, 1)
								}
							})
						}
					}
				}
			}
		}
	}
}

func configureCNPoolPolicyServices(t *testing.T, h *compositePoolMessagesHarness, accounts []*service.Account, channel *service.ChannelService) *OpenAIGatewayHandler {
	t.Helper()
	cfg := h.handler.cfg
	snapshot := service.NewSchedulerSnapshotService(&platformScopedSchedulerCache{fakeSchedulerCache{accounts: accounts}}, nil, nil, nil, nil)
	billing := service.NewBillingService(cfg, nil)
	concurrency := service.NewConcurrencyService(&fakeConcurrencyCache{})
	openAI := service.NewOpenAIGatewayService(
		nil, h.usageRepo, nil, nil, nil, nil, nil, cfg, snapshot, nil, billing, nil, nil,
		h.openAIUpstream, service.NewDeferredService(nil, nil, 0), nil, nil, nil, channel, nil, nil, nil,
	)
	h.handler.openAIGatewayService = openAI
	h.handler.gatewayService = service.NewGatewayService(
		nil, &fakeGroupRepo{group: h.group}, h.usageRepo, nil, nil, nil, nil, nil,
		cfg, snapshot, nil, billing, nil, nil, nil, h.gwUpstream,
		nil, nil, nil, nil, nil, nil, nil, channel, nil, nil, nil, nil,
	)
	handler := NewOpenAIGatewayHandler(openAI, concurrency, h.handler.billingCacheService, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
	require.Empty(t, handler.missingResponsesDependencies())
	h.handler.openAIHandler = handler
	return handler
}

func TestCompositePoolCNOpenAIHandlerSelectedAccountPolicy(t *testing.T) {
	for _, platform := range []string{service.PlatformDeepseek, service.PlatformKimi, service.PlatformZhipu, service.PlatformMiniMax} {
		for _, protocol := range []string{service.APIProtocolAnthropic, service.APIProtocolChatCompletions, service.APIProtocolResponses} {
			for _, endpoint := range []string{"messages", "chat/completions", "responses"} {
				for _, target := range []string{"high", "deny"} {
					t.Run(strings.Join([]string{platform, protocol, endpoint, target}, "/"), func(t *testing.T) {
						accounts := []*service.Account{cnPoolPolicyAccount(platform, protocol)}
						h := newCompositePoolMessagesHarness(t, accounts)
						handler := configureCNPoolPolicyServices(t, h, accounts, nil)
						h.openAIUpstream.respond = cnPoolPolicyResponse
						h.group.ReasoningEffortMappings = []service.ReasoningEffortMapping{
							{From: "low", To: target, MatchType: "exact", Model: "my-model"},
							{From: "high", To: "deny"},
						}
						c, rec := h.newRequest(t, "/v1/"+endpoint, cnPoolPolicyBody(endpoint, "low", ""), platform)
						switch endpoint {
						case "messages":
							handler.Messages(c)
						case "responses":
							handler.Responses(c)
						default:
							handler.ChatCompletions(c)
						}
						calls := h.openAIUpstream.snapshot()
						if target == "deny" {
							require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
							require.Empty(t, calls)
						} else {
							require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
							require.Len(t, calls, 1)
							require.Equal(t, target, cnPoolOutboundEffort(calls[0].Body), string(calls[0].Body))
						}
						require.Empty(t, h.gwUpstream.snapshot())
					})
				}
			}
		}
	}
}

func TestCompositePoolCNPublicModelPolicySurvivesChannelRewrite(t *testing.T) {
	for _, entry := range []string{"generic", "openai"} {
		for _, endpoint := range []string{"messages", "chat/completions", "responses"} {
			for _, protocol := range []string{service.APIProtocolAnthropic, service.APIProtocolChatCompletions, service.APIProtocolResponses} {
				for _, target := range []string{"high", "deny"} {
					t.Run(strings.Join([]string{entry, endpoint, protocol, target}, "/"), func(t *testing.T) {
						accounts := []*service.Account{cnPoolPolicyAccount(service.PlatformKimi, protocol)}
						accounts[0].Credentials["model_mapping"] = map[string]any{"my-model": "unmapped-should-not-forward", "channel-model": "deepseek-flash"}
						h := newCompositePoolMessagesHarness(t, accounts)
						channel := service.NewChannelService(&poolAttemptFakeChannelRepo{
							channels: []service.Channel{{
								ID: 1, Status: service.StatusActive, GroupIDs: []int64{h.group.ID},
								ModelMapping: map[string]map[string]string{service.PlatformKimi: {"my-model": "channel-model"}},
							}},
							platforms: map[int64]string{h.group.ID: service.PlatformComposite},
						}, nil, nil, nil, nil)
						handler := configureCNPoolPolicyServices(t, h, accounts, channel)
						h.openAIUpstream.respond, h.gwUpstream.respond = cnPoolPolicyResponse, cnPoolPolicyResponse
						h.group.ReasoningEffortMappings = []service.ReasoningEffortMapping{
							{From: "low", To: target, MatchType: "exact", Model: "my-model"},
							{From: "low", To: "deny", MatchType: "exact", Model: "channel-model"},
							{From: "high", To: "deny"},
						}
						platforms := []string{service.PlatformKimi}
						if entry == "generic" {
							platforms = append(platforms, service.PlatformAnthropic)
						}
						c, rec := h.newRequest(t, "/v1/"+endpoint, cnPoolPolicyBody(endpoint, "low", ""), platforms...)
						c.Request = c.Request.WithContext(service.WithCompositeRouteDecision(c.Request.Context(), service.CompositeRouteDecision{
							Matched: true, PublicModel: "my-model", CandidatePlatforms: platforms,
						}))
						if entry == "generic" {
							cnPoolPolicyServe(h, c, endpoint)
						} else {
							switch endpoint {
							case "messages":
								handler.Messages(c)
							case "responses":
								handler.Responses(c)
							default:
								handler.ChatCompletions(c)
							}
						}
						calls := append(h.openAIUpstream.snapshot(), h.gwUpstream.snapshot()...)
						if target == "deny" {
							require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
							require.Empty(t, calls)
							return
						}
						require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
						require.Len(t, calls, 1)
						require.Equal(t, "high", cnPoolOutboundEffort(calls[0].Body), string(calls[0].Body))
						require.Equal(t, "deepseek-flash", gjson.GetBytes(calls[0].Body, "model").String())
					})
				}
			}
		}
	}
}

func TestCompositePoolCNReasoningFailoverIsolation(t *testing.T) {
	for _, first := range []string{service.PlatformKimi, service.PlatformOpenAI, service.PlatformAnthropic} {
		for _, second := range []string{service.PlatformKimi, service.PlatformOpenAI, service.PlatformAnthropic} {
			if first == second {
				continue
			}
			for _, endpoint := range []string{"messages", "chat/completions", "responses"} {
				for _, effort := range []string{"low", ""} {
					if effort == "" && endpoint != "messages" {
						continue
					}
					thinkingModes := []string{""}
					if endpoint == "messages" {
						thinkingModes = []string{"disabled"}
						if effort != "" {
							thinkingModes = append(thinkingModes, "")
						}
					}
					for _, thinking := range thinkingModes {
						t.Run(strings.Join([]string{first, second, endpoint, "effort=" + effort, "thinking=" + thinking}, "/"), func(t *testing.T) {
							makeAccount := func(platform string, id int64, priority int) *service.Account {
								if platform == service.PlatformOpenAI {
									return poolOpenAIAccount(id, 41011, priority)
								}
								if platform == service.PlatformAnthropic {
									return poolAnthropicAccount(id, 41011, priority)
								}
								account := cnPoolPolicyAccount(platform, service.APIProtocolChatCompletions)
								account.ID, account.Priority = id, priority
								account.AccountGroups = []service.AccountGroup{{AccountID: id, GroupID: 41011}}
								return account
							}
							h := newCompositePoolMessagesHarness(t, []*service.Account{makeAccount(first, 45101, 0), makeAccount(second, 45102, 5)})
							h.group.AllowMessagesDispatch = true
							h.group.MaxReasoningEffort = "high"
							h.group.ReasoningEffortMappings = []service.ReasoningEffortMapping{
								{From: "low", To: "high", MatchType: "exact", Model: "my-model"},
								{From: "high", To: "deny"},
								{From: "none", To: "medium"},
							}
							respond := func(call compositePoolUpstreamCall, index int) *http.Response {
								if call.AccountID == 45101 {
									return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"api_error","message":"retry elsewhere"}}`))}
								}
								return cnPoolPolicyResponse(call, index)
							}
							h.openAIUpstream.respond, h.gwUpstream.respond = respond, respond
							body := cnPoolPolicyBody(endpoint, effort, thinking)
							c, rec := h.newRequest(t, "/v1/"+endpoint, body, first, second)
							c.Request = c.Request.WithContext(service.WithCompositeRouteDecision(c.Request.Context(), service.CompositeRouteDecision{
								Matched: true, PublicModel: "my-model", CandidatePlatforms: []string{first, second},
							}))
							cnPoolPolicyServe(h, c, endpoint)
							require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
							calls := append(h.openAIUpstream.snapshot(), h.gwUpstream.snapshot()...)
							require.Len(t, calls, 2)
							require.ElementsMatch(t, []int64{45101, 45102}, []int64{calls[0].AccountID, calls[1].AccountID})
							for _, call := range calls {
								platform := first
								if call.AccountID == 45102 {
									platform = second
								}
								if thinking == "disabled" && platform == service.PlatformOpenAI {
									require.Equal(t, "medium", cnPoolOutboundEffort(call.Body), "OpenAI #8161 none mapping survives CN failover")
								} else if thinking == "disabled" && service.IsCNProvider(platform) {
									require.Equal(t, "none", cnPoolOutboundEffort(call.Body), "disabled thinking overrides output effort during conversion without applying synthesized-none mappings to CN")
								} else if effort != "" {
									require.Equal(t, "high", cnPoolOutboundEffort(call.Body), string(call.Body))
								} else {
									require.NotEqual(t, "medium", cnPoolOutboundEffort(call.Body), "CN/Anthropic must not inherit OpenAI synthesized-none mapping")
								}
							}
							_, resolved := service.ResolvedTargetPlatformFromContext(c.Request.Context())
							require.False(t, resolved)
							probe := []byte(`{"model":"my-model","reasoning_effort":"low"}`)
							unchanged, changed, err := service.ApplyOpenAIReasoningEffortPolicyFromContext(c.Request.Context(), probe)
							require.NoError(t, err)
							require.False(t, changed)
							require.Equal(t, probe, unchanged)
							logs := h.usageRepo.snapshot()
							require.Len(t, logs, 1)
							require.EqualValues(t, 45102, logs[0].AccountID)
							if effort != "" {
								require.NotNil(t, logs[0].RequestedReasoningEffort)
								require.Equal(t, "low", *logs[0].RequestedReasoningEffort)
							}
						})
					}
				}
			}
		}
	}
}

func TestCompositePoolCNGLMFinalCeiling(t *testing.T) {
	for _, entry := range []string{"generic", "openai"} {
		for _, endpoint := range []string{"messages", "chat/completions", "responses"} {
			for _, protocol := range []string{service.APIProtocolAnthropic, service.APIProtocolChatCompletions, service.APIProtocolResponses} {
				for _, model := range []string{"glm-4.6", "glm-5.3"} {
					for _, overLimit := range []string{"deny", "downgrade"} {
						t.Run(strings.Join([]string{entry, endpoint, protocol, model, overLimit}, "/"), func(t *testing.T) {
							account := cnPoolPolicyAccount(service.PlatformZhipu, protocol)
							account.Credentials["model_mapping"] = map[string]any{"my-model": model}
							accounts := []*service.Account{account}
							h := newCompositePoolMessagesHarness(t, accounts)
							handler := configureCNPoolPolicyServices(t, h, accounts, nil)
							h.openAIUpstream.respond, h.gwUpstream.respond = cnPoolPolicyResponse, cnPoolPolicyResponse
							h.group.MaxReasoningEffort, h.group.MaxReasoningEffortOverLimit = "medium", overLimit
							platforms := []string{service.PlatformZhipu}
							if entry == "generic" {
								platforms = append(platforms, service.PlatformAnthropic)
							}
							c, rec := h.newRequest(t, "/v1/"+endpoint, cnPoolPolicyBody(endpoint, " MeDiUm ", ""), platforms...)
							if entry == "generic" {
								cnPoolPolicyServe(h, c, endpoint)
							} else {
								switch endpoint {
								case "messages":
									handler.Messages(c)
								case "responses":
									handler.Responses(c)
								default:
									handler.ChatCompletions(c)
								}
							}
							calls := append(h.openAIUpstream.snapshot(), h.gwUpstream.snapshot()...)
							raisesEffort := endpoint == "messages" || protocol != service.APIProtocolAnthropic
							if model == "glm-4.6" || (overLimit == "deny" && raisesEffort) {
								require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
								require.Contains(t, gjson.GetBytes(rec.Body.Bytes(), "error.message").String(), (&service.ReasoningEffortOverLimitError{Requested: " MeDiUm ", Max: "medium"}).Error())
								require.Empty(t, calls)
							} else {
								require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
								require.Len(t, calls, 1)
								require.Equal(t, "low", cnPoolOutboundEffort(calls[0].Body), string(calls[0].Body))
								logs := h.usageRepo.snapshot()
								require.Len(t, logs, 1)
								require.NotNil(t, logs[0].ReasoningEffort)
								require.Equal(t, "low", *logs[0].ReasoningEffort)
								require.NotNil(t, logs[0].RequestedReasoningEffort)
								require.Equal(t, "medium", *logs[0].RequestedReasoningEffort)
							}
						})
					}
				}
			}
		}
	}
}

func TestCompositePoolCNSameAccountRetryKeepsCanonicalPolicy(t *testing.T) {
	for _, entry := range []string{"generic", "openai"} {
		for _, endpoint := range []string{"messages", "chat/completions", "responses"} {
			t.Run(entry+"/"+endpoint, func(t *testing.T) {
				account := cnPoolPolicyAccount(service.PlatformKimi, service.APIProtocolChatCompletions)
				account.Credentials["pool_mode"], account.Credentials["pool_mode_retry_count"] = true, 1
				accounts := []*service.Account{account}
				h := newCompositePoolMessagesHarness(t, accounts)
				handler := configureCNPoolPolicyServices(t, h, accounts, nil)
				h.group.ReasoningEffortMappings = []service.ReasoningEffortMapping{{From: "low", To: "high"}, {From: "high", To: "deny"}}
				h.openAIUpstream.respond = func(call compositePoolUpstreamCall, index int) *http.Response {
					if index == 0 {
						return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"rate_limit_error","message":"retry this account"}}`))}
					}
					return cnPoolPolicyResponse(call, index)
				}
				platforms := []string{service.PlatformKimi}
				if entry == "generic" {
					platforms = append(platforms, service.PlatformAnthropic)
				}
				c, rec := h.newRequest(t, "/v1/"+endpoint, cnPoolPolicyBody(endpoint, "low", ""), platforms...)
				if entry == "generic" {
					cnPoolPolicyServe(h, c, endpoint)
				} else {
					switch endpoint {
					case "messages":
						handler.Messages(c)
					case "responses":
						handler.Responses(c)
					default:
						handler.ChatCompletions(c)
					}
				}
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				calls := h.openAIUpstream.snapshot()
				require.Len(t, calls, 2)
				for _, call := range calls {
					require.Equal(t, account.ID, call.AccountID)
					require.Equal(t, "high", cnPoolOutboundEffort(call.Body), string(call.Body))
				}
				require.Empty(t, h.gwUpstream.snapshot())
				logs := h.usageRepo.snapshot()
				require.Len(t, logs, 1)
				require.NotNil(t, logs[0].RequestedReasoningEffort)
				require.Equal(t, "low", *logs[0].RequestedReasoningEffort)
			})
		}
	}
}

func TestCompositePoolResponsesCNFailoverToNativeGeminiKeepsPolicyLocal(t *testing.T) {
	cnAccount := cnPoolPolicyAccount(service.PlatformKimi, service.APIProtocolChatCompletions)
	geminiAccount := poolKimiAccount(45002, 41011, 5)
	geminiAccount.Platform = service.PlatformGemini
	geminiAccount.Credentials = map[string]any{
		"api_key":       "google-key",
		"base_url":      "https://generativelanguage.googleapis.com",
		"model_mapping": map[string]any{"my-model": "gemini-4-hydrogen"},
	}
	h := newCompositePoolMessagesHarness(t, []*service.Account{cnAccount, geminiAccount})
	h.group.MaxReasoningEffort, h.group.MaxReasoningEffortOverLimit = "high", "deny"
	h.group.ReasoningEffortMappings = []service.ReasoningEffortMapping{
		{From: "low", To: "high", MatchType: "exact", Model: "my-model"},
		{From: "high", To: "deny"},
	}
	h.openAIUpstream.respond = func(call compositePoolUpstreamCall, _ int) *http.Response {
		require.Equal(t, cnAccount.ID, call.AccountID)
		require.Equal(t, "high", cnPoolOutboundEffort(call.Body), string(call.Body))
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"api_error","message":"retry elsewhere"}}`)),
		}
	}
	geminiUpstream := &geminiResponsesHandlerUpstreamStub{
		respond: func(_ int, req *http.Request, _ []byte) *http.Response {
			probe := []byte(`{"model":"my-model","reasoning_effort":"max"}`)
			unchanged, changed, err := service.ApplyOpenAIReasoningEffortPolicyFromContext(req.Context(), probe)
			require.NoError(t, err)
			require.False(t, changed)
			require.Equal(t, probe, unchanged)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Gemini fallback"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":5}}`)),
			}
		},
	}
	h.handler.geminiCompatService = service.NewGeminiMessagesCompatService(nil, nil, nil, nil, nil, nil, geminiUpstream, nil, h.handler.cfg)
	c, rec := h.newRequest(t, "/v1/responses", cnPoolPolicyBody("responses", "low", ""), service.PlatformKimi, service.PlatformGemini)
	h.handler.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "Gemini fallback", gjson.GetBytes(rec.Body.Bytes(), "output.0.content.0.text").String())
	require.Len(t, h.openAIUpstream.snapshot(), 1)
	require.Empty(t, h.gwUpstream.snapshot())
	require.Len(t, geminiUpstream.urls, 1)
	require.Contains(t, geminiUpstream.urls[0], "/v1beta/models/gemini-4-hydrogen:generateContent")
	require.Equal(t, "low", gjson.GetBytes(geminiUpstream.bodies[0], "generationConfig.thinkingConfig.thinkingLevel").String())
	_, resolved := service.ResolvedTargetPlatformFromContext(c.Request.Context())
	require.False(t, resolved)
	logs := h.usageRepo.snapshot()
	require.Len(t, logs, 1)
	require.Equal(t, geminiAccount.ID, logs[0].AccountID)
	require.Equal(t, "my-model", logs[0].Model)
	require.NotNil(t, logs[0].RequestedReasoningEffort)
	require.Equal(t, "low", *logs[0].RequestedReasoningEffort)
}
