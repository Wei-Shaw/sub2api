package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPreviewUpstreamPricingRequests(t *testing.T) {
	response := func(s string) *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(s))}
	}
	u := &httpUpstreamRecorder{responses: []*http.Response{
		response(`{"data":[{"id":"flash"}]}`),
		response(`{"group_name":"Group A","resolved_rate_multiplier":0.95}`),
		response(`{"data":{"groups":[{"name":"Group A","platform":"openai","models":[{"name":"flash","platform":"openai","pricing":{"billing_mode":"token","input_price":1,"output_price":2}}]}]}}`),
	}}
	svc := &AccountTestService{httpUpstream: u, cfg: upstreamModelSyncTestConfig()}
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-secret", "base_url": "https://provider.example"}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := svc.PreviewUpstreamPricing(ctx, account)
	require.NoError(t, err)
	require.Len(t, u.requests, 3)
	require.Equal(t, "/v1/models", u.requests[0].URL.Path)
	require.Equal(t, "/v1/sub2api/billing", u.requests[1].URL.Path)
	require.Equal(t, "group", u.requests[1].URL.Query().Get("include"))
	require.Equal(t, "/api/v1/model-plaza", u.requests[2].URL.Path)
	require.Empty(t, u.requests[2].Header.Get("Authorization"))
}

func TestParseUpstreamPricing(t *testing.T) {
	billing := []byte(`{"group_name":"Group A","resolved_rate_multiplier":0.95,"peak_rate_enabled":false}`)
	plaza := []byte(`{"data":{"groups":[{"name":"Group A","platform":"deepseek","models":[{"name":"flash","platform":"deepseek","pricing":{"billing_mode":"token","input_price":0.000002,"output_price":0.000008,"cache_read_price":0.00000004}},{"name":"bad","platform":"deepseek","pricing":{"billing_mode":"token","input_price":-1,"output_price":2}},{"name":"other","platform":"deepseek","pricing":{"billing_mode":"token","input_price":1,"output_price":2}}]},{"name":"Group A","platform":"openai","models":[]}]}}`)
	p, err := parseUpstreamPricing("deepseek", []string{"flash", "bad"}, billing, plaza)
	require.NoError(t, err)
	require.Equal(t, "Group A", p.GroupName)
	require.Equal(t, 0.95, p.RateMultiplier)
	require.Len(t, p.Pricing, 1)
	require.Equal(t, []string{"flash"}, p.Pricing[0].Models)
	require.InDelta(t, 0.000002, *p.Pricing[0].InputPrice, 1e-12)
	require.InDelta(t, 0.00000004, *p.Pricing[0].CacheReadPrice, 1e-14)
	require.Contains(t, p.Skipped, "bad")
}

func TestParseUpstreamPricingRejectsAmbiguousOrUnavailable(t *testing.T) {
	billing := []byte(`{"group_name":"Group A","resolved_rate_multiplier":0.95}`)
	duplicate := []byte(`{"data":{"groups":[{"name":"Group A","platform":"deepseek"},{"name":"Group A","platform":"deepseek"}]}}`)
	_, err := parseUpstreamPricing("deepseek", []string{"flash"}, billing, duplicate)
	require.Error(t, err)
	missing := []byte(`{"data":{"groups":[{"name":"group a","platform":"deepseek","models":[]}]}}`)
	_, err = parseUpstreamPricing("deepseek", []string{"flash"}, billing, missing)
	require.Error(t, err)
	invalid := []byte(`{"data":{"groups":[{"name":"Group A","platform":"deepseek","models":[{"name":"flash","platform":"deepseek","pricing":{"billing_mode":"token","input_price":-1,"output_price":-1}}]}]}}`)
	_, err = parseUpstreamPricing("deepseek", []string{"flash"}, billing, invalid)
	require.Error(t, err)
}

func TestParseUpstreamPricingTierSafety(t *testing.T) {
	billing := []byte(`{"group_name":"Group A","resolved_rate_multiplier":1}`)
	plaza := []byte(`{"data":{"groups":[{"name":"Group A","platform":"deepseek","models":[
		{"name":"whole","platform":"deepseek","long_context_basis":"whole_request",
		 "pricing":{"billing_mode":"token","input_price":1,"output_price":2,
		 "intervals":[{"min_tokens":0,"input_price":1,"output_price":2}]}},
		{"name":"marginal","platform":"deepseek","long_context_basis":"marginal",
		 "pricing":{"billing_mode":"token","input_price":1,"output_price":2}},
		{"name":"timed","platform":"deepseek","time_pricing":{},
		 "pricing":{"billing_mode":"token","input_price":1,"output_price":2}},
		{"name":"missing","platform":"deepseek","long_context_basis":"whole_request",
		 "pricing":{"billing_mode":"token","input_price":1,"output_price":2,
		 "intervals":[{"min_tokens":0,"input_price":1}]}}
	]}]}}`)
	preview, err := parseUpstreamPricing("deepseek", []string{"whole", "marginal", "timed", "missing"}, billing, plaza)
	require.NoError(t, err)
	require.Len(t, preview.Pricing, 1)
	require.Equal(t, []string{"whole"}, preview.Pricing[0].Models)
	require.Len(t, preview.Pricing[0].Intervals, 1)
	require.ElementsMatch(t, []string{"marginal", "timed", "missing"}, preview.Skipped)
}
