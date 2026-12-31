//go:build unit

package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIResponsesUsageReportsConfigurationUpdateEffort(t *testing.T) {
	for _, tc := range []struct {
		name, model, pinned, rawInputEffort, requested, ceiling, wireEffort, forwarded string
	}{
		{"current turn", "gpt-6.1-sol", "medium", "high", "high", "", "high", "high"},
		{"Astra Max", "gpt-6.3-astra", "xhigh", "max", "max", "", "max", "max"},
		{"Astra capped", "gpt-6.3-astra", "low", "max", "max", "high", "high", "high"},
		{"Astra persistent unbounded", "gpt-6.3-astra", "low", "disabled", "persistent", "", "disabled", "persistent"},
		{"Astra persistent capped", "gpt-6.3-astra", "low", "disabled", "persistent", "high", "high", "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const input = `[{"role":"user","content":"hello"},{"type":"configuration_update","reasoning":{"effort":%q}}]`
			body := fmt.Sprintf(`{"model":%q,"input":%s,"reasoning":{"effort":%q}}`, tc.model, fmt.Sprintf(input, tc.rawInputEffort), tc.pinned)
			wire, usage := captureResponsesEffortUsage(t, tc.model, body, tc.ceiling, nil)
			require.Equal(t, tc.pinned, gjson.GetBytes(wire, "reasoning.effort").String())
			require.JSONEq(t, fmt.Sprintf(input, tc.wireEffort), gjson.GetBytes(wire, "input").Raw)
			require.NotNil(t, usage.RequestedReasoningEffort)
			require.Equal(t, tc.requested, *usage.RequestedReasoningEffort)
			require.NotNil(t, usage.ReasoningEffort)
			require.Equal(t, tc.forwarded, *usage.ReasoningEffort)
			user := dto.UsageLogFromService(usage)
			require.NotNil(t, user.ReasoningEffort)
			require.Equal(t, tc.requested, *user.ReasoningEffort)
			admin := dto.UsageLogFromServiceAdmin(usage)
			if tc.requested == tc.forwarded {
				require.Nil(t, admin.UpstreamReasoningEffort)
			} else {
				require.NotNil(t, admin.UpstreamReasoningEffort)
				require.Equal(t, tc.forwarded, *admin.UpstreamReasoningEffort)
			}
		})
	}
}

func TestOpenAIResponsesUsageReportsPersistentModesAndAliases(t *testing.T) {
	for _, tc := range []struct {
		name           string
		upstreamModel  string
		body           string
		ceiling        string
		modelMapping   map[string]any
		wantRequested  string
		wantForwarded  string
		wantAdminArrow string
	}{
		{
			name:          "codex cli top-level disabled unbounded",
			upstreamModel: "gpt-6.3-astra",
			body:          `{"model":"gpt-6.3-astra","input":"hello","reasoning":{"effort":"disabled"}}`,
			wantRequested: "persistent",
			wantForwarded: "persistent",
		},
		{
			name:           "codex cli top-level disabled downgraded",
			upstreamModel:  "gpt-6.3-astra",
			body:           `{"model":"gpt-6.3-astra","input":"hello","reasoning":{"effort":"disabled"}}`,
			ceiling:        "high",
			wantRequested:  "persistent",
			wantForwarded:  "high",
			wantAdminArrow: "high",
		},
		{
			name:          "public responses experimental.persistent unbounded",
			upstreamModel: "gpt-6.3-astra",
			body:          `{"model":"gpt-6.3-astra","input":"hello","tools":[{"type":"clock"}],"reasoning":{"summary":"auto","experimental":{"persistent":{"deadline":"24h"}}}}`,
			wantRequested: "persistent",
			wantForwarded: "persistent",
		},
		{
			name:           "public responses experimental.persistent downgraded",
			upstreamModel:  "gpt-6.3-astra",
			body:           `{"model":"gpt-6.3-astra","input":"hello","tools":[{"type":"clock"}],"reasoning":{"summary":"auto","experimental":{"persistent":{"deadline":"24h"}}}}`,
			ceiling:        "max",
			wantRequested:  "persistent",
			wantForwarded:  "max",
			wantAdminArrow: "max",
		},
		{
			name:           "aliased model mapped to gpt-6.3-astra downgraded",
			upstreamModel:  "gpt-6.3-astra",
			body:           `{"model":"public","input":"hello","reasoning":{"effort":"disabled"}}`,
			ceiling:        "high",
			modelMapping:   map[string]any{"public": "gpt-6.3-astra"},
			wantRequested:  "persistent",
			wantForwarded:  "high",
			wantAdminArrow: "high",
		},
		{
			name:           "aliased experimental.persistent mapped to gpt-6.3-astra downgraded",
			upstreamModel:  "gpt-6.3-astra",
			body:           `{"model":"public","input":"hello","tools":[{"type":"clock"}],"reasoning":{"experimental":{"persistent":{"deadline":"24h"}}}}`,
			ceiling:        "high",
			modelMapping:   map[string]any{"public": "gpt-6.3-astra"},
			wantRequested:  "persistent",
			wantForwarded:  "high",
			wantAdminArrow: "high",
		},
		{
			name:           "aliased experimental.persistent with low effort mapped to gpt-6.3-astra downgraded",
			upstreamModel:  "gpt-6.3-astra",
			body:           `{"model":"public","input":"hello","tools":[{"type":"clock"}],"reasoning":{"effort":"low","experimental":{"persistent":{"deadline":"24h"}}}}`,
			ceiling:        "high",
			modelMapping:   map[string]any{"public": "gpt-6.3-astra"},
			wantRequested:  "persistent",
			wantForwarded:  "high",
			wantAdminArrow: "high",
		},
		{
			name:          "aliased experimental.persistent with low effort mapped to non-gpt63 keeps low",
			upstreamModel: "gpt-6.2-astra",
			body:          `{"model":"public","input":"hello","reasoning":{"effort":"low","experimental":{"persistent":{"deadline":"24h"}}}}`,
			ceiling:       "high",
			modelMapping:  map[string]any{"public": "gpt-6.2-astra"},
			wantRequested: "low",
			wantForwarded: "low",
		},
		{
			name:          "aliased model mapped to non-gpt63 ignores disabled",
			upstreamModel: "gpt-6.2-astra",
			body:          `{"model":"public","input":"hello","reasoning":{"effort":"disabled"}}`,
			ceiling:       "high",
			modelMapping:  map[string]any{"public": "gpt-6.2-astra"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, usage := captureResponsesEffortUsage(t, tc.upstreamModel, tc.body, tc.ceiling, tc.modelMapping)
			user := dto.UsageLogFromService(usage)
			admin := dto.UsageLogFromServiceAdmin(usage)
			if tc.wantRequested == "" {
				require.Nil(t, usage.RequestedReasoningEffort)
				require.Nil(t, usage.ReasoningEffort)
				require.Nil(t, user.ReasoningEffort)
				require.Nil(t, admin.ReasoningEffort)
				require.Nil(t, admin.UpstreamReasoningEffort)
				return
			}
			require.NotNil(t, usage.RequestedReasoningEffort)
			require.Equal(t, tc.wantRequested, *usage.RequestedReasoningEffort)
			require.NotNil(t, usage.ReasoningEffort)
			require.Equal(t, tc.wantForwarded, *usage.ReasoningEffort)
			require.NotNil(t, user.ReasoningEffort)
			require.Equal(t, tc.wantRequested, *user.ReasoningEffort)
			require.NotNil(t, admin.ReasoningEffort)
			require.Equal(t, tc.wantRequested, *admin.ReasoningEffort)
			if tc.wantAdminArrow == "" {
				require.Nil(t, admin.UpstreamReasoningEffort)
			} else {
				require.NotNil(t, admin.UpstreamReasoningEffort)
				require.Equal(t, tc.wantAdminArrow, *admin.UpstreamReasoningEffort)
			}
		})
	}
}

func captureResponsesEffortUsage(t *testing.T, model, body, ceiling string, modelMapping map[string]any) ([]byte, *service.UsageLog) {
	t.Helper()
	upstream := newAstraProCapturedUpstream(&http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(fmt.Sprintf(`{"id":"resp_effort","model":%q,"status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":1}}`, model))),
	})
	creds := map[string]any{"api_key": "test-key"}
	if len(modelMapping) > 0 {
		creds["model_mapping"] = modelMapping
	}
	account := service.Account{
		ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Credentials: creds,
	}
	usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 1)}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(
		&openAIWSUsageHandlerAccountRepoStub{account: account}, usageRepo, nil, nil, nil, nil, nil, cfg,
		nil, nil, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	c, rec := newAstraProFailoverContext(t, body)
	key := c.MustGet(string(middleware.ContextKeyAPIKey)).(*service.APIKey)
	key.Group.Status = service.StatusActive
	key.Group.Hydrated = true
	key.Group.MaxReasoningEffort = ceiling
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, key.Group))
	h.Responses(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	_, _, bodies := upstream.snapshot()
	require.Len(t, bodies, 1)
	require.Len(t, usageRepo.created, 1)
	return bodies[0], <-usageRepo.created
}

type compatEffortPolicyUpstream struct {
	service.HTTPUpstream
	bodies [][]byte
}

func (u *compatEffortPolicyUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.bodies = append(u.bodies, body)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(compatStreamUsagePartialStream + compatStreamUsageCompletion)),
	}, nil
}

func TestGatewayCompatibilityHandlersReasoningEffortPolicy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = "claude-sonnet-4.5"
	for _, endpoint := range []string{"chat/completions", "responses"} {
		for _, platform := range []string{service.PlatformAnthropic, service.PlatformComposite} {
			for _, stream := range []bool{false, true} {
				for _, tc := range []struct {
					name      string
					effort    string
					ceiling   string
					overLimit string
					mappings  []service.ReasoningEffortMapping
					want      string
					denied    bool
				}{
					{name: "ceiling", effort: "high", ceiling: "medium", want: "medium"},
					{name: "mapping", effort: "high", mappings: []service.ReasoningEffortMapping{{From: "high", To: "low"}}, want: "low"},
					{name: "mapping then ceiling", effort: "low", ceiling: "medium", mappings: []service.ReasoningEffortMapping{{From: "low", To: "high"}}, want: "medium"},
					{name: "model mapping", effort: "high", mappings: []service.ReasoningEffortMapping{{From: "high", To: "low", MatchType: "exact", Model: model}}, want: "low"},
					{name: "other model mapping", effort: "high", mappings: []service.ReasoningEffortMapping{{From: "high", To: "low", MatchType: "exact", Model: "other-model"}}, want: "high"},
					{name: "deny ceiling", effort: "high", ceiling: "medium", overLimit: service.ReasoningEffortOverLimitDeny, denied: true},
					{name: "deny mapping", effort: "high", mappings: []service.ReasoningEffortMapping{{From: "high", To: "deny"}}, denied: true},
					{name: "within ceiling", effort: "low", ceiling: "medium", want: "low"},
					{name: "no policy", effort: "high", want: "high"},
					{name: "omitted", ceiling: "medium"},
				} {
					t.Run(fmt.Sprintf("%s/%s/stream=%t/%s", endpoint, platform, stream, tc.name), func(t *testing.T) {
						cfg := &config.Config{}
						groupID := int64(9400)
						group := &service.Group{
							ID: groupID, Hydrated: true, Platform: platform, Status: service.StatusActive, RateMultiplier: 1,
							MaxReasoningEffort: tc.ceiling, MaxReasoningEffortOverLimit: tc.overLimit, ReasoningEffortMappings: tc.mappings,
						}
						account := &service.Account{
							ID: 9401, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
							Status: service.StatusActive, Schedulable: true, Concurrency: 1,
							Credentials:   map[string]any{"api_key": "test-key"},
							AccountGroups: []service.AccountGroup{{AccountID: 9401, GroupID: groupID}},
						}
						cache := &countingGatewaySchedulerCache{fakeSchedulerCache: &fakeSchedulerCache{accounts: []*service.Account{account}}}
						snapshot := service.NewSchedulerSnapshotService(cache, nil, nil, nil, nil)
						upstream := &compatEffortPolicyUpstream{}
						usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 1)}
						billingRepo := &compatStreamUsageBillingRepo{}
						billingCache := service.NewBillingCacheService(newHandlerInflightCache(100), nil, nil, nil, nil, nil, cfg, nil)
						t.Cleanup(billingCache.Stop)
						gateway := service.NewGatewayService(
							nil, &fakeGroupRepo{group: group}, usageRepo, billingRepo, nil, nil, nil, nil, cfg,
							snapshot, nil, service.NewBillingService(cfg, nil), nil, nil, nil, upstream,
							&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
						)
						h := &GatewayHandler{
							gatewayService: gateway, billingCacheService: billingCache, cfg: cfg, maxAccountSwitches: 1,
							concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
						}

						request := map[string]any{"model": model, "stream": stream}
						if endpoint == "chat/completions" {
							request["messages"] = []map[string]string{{"role": "user", "content": "hello"}}
							if tc.effort != "" {
								request["reasoning_effort"] = tc.effort
							}
						} else {
							request["input"] = "hello"
							if tc.effort != "" {
								request["reasoning"] = map[string]string{"effort": tc.effort}
							}
						}
						body, err := json.Marshal(request)
						require.NoError(t, err)
						recorder := httptest.NewRecorder()
						c, _ := gin.CreateTestContext(recorder)
						ctx := context.WithValue(context.Background(), ctxkey.Group, group)
						c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+endpoint, bytes.NewReader(body)).WithContext(ctx)
						c.Request.Header.Set("Content-Type", "application/json")
						apiKey := &service.APIKey{
							ID: 9402, UserID: 9403, GroupID: &groupID, Group: group,
							User: &service.User{ID: 9403, Balance: 100},
						}
						c.Set(string(middleware.ContextKeyAPIKey), apiKey)
						c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9403})
						if endpoint == "chat/completions" {
							h.ChatCompletions(c)
						} else {
							h.Responses(c)
						}

						if tc.denied {
							require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
							errorField := "error.type"
							if endpoint == "responses" {
								errorField = "error.code"
							}
							require.Equal(t, "permission_error", gjson.Get(recorder.Body.String(), errorField).String())
							require.Empty(t, upstream.bodies)
							require.Zero(t, cache.snapshotCalls.Load(), "local policy denial precedes account selection")
							require.Empty(t, usageRepo.created)
							require.Empty(t, billingRepo.commands)
							return
						}
						// Check the final Anthropic request, beyond handler parsing and both protocol conversions.
						require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
						require.Len(t, upstream.bodies, 1)
						require.Equal(t, tc.want, gjson.GetBytes(upstream.bodies[0], "output_config.effort").String())
						require.Equal(t, model, gjson.GetBytes(upstream.bodies[0], "model").String())
						require.Contains(t, recorder.Body.String(), "partial")
						require.Len(t, usageRepo.created, 1)
						usage := <-usageRepo.created
						if tc.effort == "" {
							require.Nil(t, usage.RequestedReasoningEffort)
						} else {
							require.Equal(t, &tc.effort, usage.RequestedReasoningEffort)
							require.Equal(t, &tc.want, usage.ReasoningEffort)
						}
					})
				}
			}
		}
	}
}
