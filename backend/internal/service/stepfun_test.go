//go:build unit

package service

import (
	"bytes"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestStepFunProtocolEndpoints(t *testing.T) {
	for mode, root := range map[string]string{
		AccountModePayG:   "https://api.stepfun.com",
		AccountModeCoding: "https://api.stepfun.com/step_plan",
	} {
		t.Run(mode, func(t *testing.T) {
			a := adaptiveProtocolTestAccount(PlatformStepFun, nil)
			a.Credentials["account_mode"] = mode
			require.Equal(t, "step-5", a.providerDefaultTestModel())
			for _, tc := range cnProtocolIngressCases() {
				t.Run(tc.name, func(t *testing.T) {
					body := bytes.ReplaceAll(tc.body, []byte("deepseek-chat"), []byte("step-5"))
					upstream := &httpUpstreamRecorder{err: errors.New("stop after capture")}
					svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
					err := tc.forward(svc, adaptiveProtocolTestContext(tc.path, body), a, body)
					require.Error(t, err)
					require.Len(t, upstream.requests, 1)
					require.Equal(t, root+tc.path, upstream.lastReq.URL.String())
					require.Equal(t, "step-5", gjson.GetBytes(upstream.lastBody, "model").String())
					if tc.path == "/v1/messages" {
						require.Equal(t, "sk-test", upstream.lastReq.Header.Get("x-api-key"))
					} else {
						require.Equal(t, "Bearer sk-test", upstream.lastReq.Header.Get("Authorization"))
					}
				})
			}
		})
	}
}

func TestStepFunConnectionDefaults(t *testing.T) {
	for protocol, path := range map[string]string{
		APIProtocolChatCompletions: "/chat/completions",
		APIProtocolAnthropic:       "/messages",
		APIProtocolResponses:       "/responses",
	} {
		t.Run(protocol, func(t *testing.T) {
			a := adaptiveCNAccountTestAccount(303, PlatformStepFun)
			delete(a.Credentials, "api_base_urls")
			a.Credentials["account_mode"] = AccountModeCoding
			a.Credentials["api_protocol"] = protocol
			response := adaptiveCNChatTestResponse()
			switch protocol {
			case APIProtocolAnthropic:
				response = adaptiveCNAnthropicTestResponse()
			case APIProtocolResponses:
				response = adaptiveCNResponsesTestResponse()
			}
			svc, upstream := adaptiveCNAccountTestService(a, response)
			c, _ := newTestContext()
			require.NoError(t, svc.TestAccountConnection(c, a.ID, "", "", AccountTestModeDefault))
			require.Len(t, upstream.requests, 1)
			require.Equal(t, "https://api.stepfun.com/step_plan/v1"+path, upstream.lastReq.URL.String())
			require.Equal(t, "step-5", gjson.GetBytes(upstream.lastBody, "model").String())
		})
	}
}

func TestStepFunModelRoutingAndPricing(t *testing.T) {
	billing := NewBillingService(nil, nil)
	for _, model := range []string{"step-5", "step-3.7-flash", "step-3.5-flash", "step-3.5-flash-2603"} {
		platform, ok := DetectModelPlatform(model)
		require.True(t, ok)
		require.Equal(t, PlatformStepFun, platform)
		require.True(t, billing.HasIdentifiedPositiveTokenPricing(model))
	}
	platform, ok := DetectModelPlatform("stepfun/deepseek-v4.1-flash")
	require.True(t, ok)
	require.Equal(t, PlatformStepFun, platform)
}

func TestStepFunCodexReasoning(t *testing.T) {
	for model, levels := range map[string][]string{
		"step-5":         {"low", "medium", "high", "xhigh", "max"},
		"step-3.7-flash": {"low", "medium", "high"},
	} {
		d := newConfiguredCodexModelDescriptor(model)
		require.Equal(t, "high", *d.DefaultReasoningLevel)
		var efforts []string
		for _, level := range d.SupportedReasoningLevels {
			efforts = append(efforts, level.Effort)
		}
		require.Equal(t, levels, efforts)
		a := adaptiveProtocolTestAccount(PlatformStepFun, nil)
		require.True(t, accountCodexModelSupportsImageInput(a, model))
		a.Credentials["api_base_urls"] = map[string]any{APIProtocolResponses: "https://relay.example/v1"}
		require.False(t, accountCodexModelSupportsImageInput(a, model))
	}
}

func TestStepPlanUsage(t *testing.T) {
	a := &Account{ID: 7, Platform: PlatformStepFun, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"account_mode": AccountModeCoding, "api_key": "test-key",
	}}
	repo := &zhipuQuotaMockRepo{account: a}
	upstream := &zhipuQuotaMockUpstream{status: http.StatusOK, body: `{
		"plan":{"state":"known","family":"token","name":"Token Plus"},
		"quota":{"state":"known","credit_buckets":[
			{"type":"addon","used_percent":100},
			{"type":"subscription","used_percent":38.5625,"resets_at_ms":null,"expires_at_ms":1769875200000}
		]}}`}
	probe := NewCNProviderQuotaService(repo, nil, upstream, nil)
	result, err := probe.QueryUsage(t.Context(), a.ID)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.True(t, result.Persisted)
	require.Equal(t, "Token Plus", result.PlanLevel)
	require.Equal(t, http.MethodGet, upstream.lastReq.Method)
	require.Equal(t, "https://api.stepfun.com/step_plan/v1/usage", upstream.lastReq.URL.String())
	require.Equal(t, "Bearer test-key", upstream.lastReq.Header.Get("Authorization"))
	require.Equal(t, []CNQuotaTier{{Window: "monthly", UsedPercent: 38.5625}}, result.Tiers)
	require.Equal(t, 38.5625, repo.updates["stepfun_monthly_used_percent"])
	require.Contains(t, repo.updates, "stepfun_monthly_reset_at")
	require.Nil(t, repo.updates["stepfun_monthly_reset_at"])
	for _, invalid := range []string{"null", "-1", "101", `"invalid"`} {
		require.Empty(t, parseStepPlanUsageTiers([]byte(`{"plan":{"family":"token"},"quota":{"state":"known","credit_buckets":[{"type":"subscription","used_percent":`+invalid+`}]}}`)))
	}
}

func TestStepPlanQuotaOnlyOnOfficialEndpoints(t *testing.T) {
	a := &Account{Platform: PlatformStepFun, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModePayG}}
	require.Empty(t, a.GetCodingPlanProvider())
	a.Credentials["account_mode"] = AccountModeCoding
	for _, base := range []string{"https://api.stepfun.com/v1", "http://api.stepfun.com/step_plan", "https://api.stepfun.com.example/step_plan/v1", "https://relay.example/api.stepfun.com/step_plan", "https://api.stepfun.com:8443/step_plan/v1"} {
		a.Credentials["base_url"] = base
		require.Empty(t, a.GetCodingPlanProvider(), base)
	}
	a.Credentials["base_url"] = "https://api.stepfun.com/step_plan"
	require.Equal(t, PlatformStepFun, a.GetCodingPlanProvider())
	a.Credentials["api_protocol"] = APIProtocolAdaptive
	a.Credentials["api_base_urls"] = map[string]any{APIProtocolResponses: "https://relay.example/v1"}
	require.Empty(t, a.GetCodingPlanProvider())
}
