package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const newAPIExpression = `((len <= 272000)) ? (tier("base", p * 8 + c * 40 + cc * 10 + cr * 0.4 + cc1h * 10)) : (tier("long", p * 16 + c * 60 + cc * 20 + cr * 0.8 + cc1h * 20))`

func newAPIBody(t *testing.T, entries ...map[string]any) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{"success": true, "group_ratio": map[string]float64{"G": 0.05}, "data": entries})
	require.NoError(t, err)
	return body
}

func newAPIEntry(name, expr string) map[string]any {
	return map[string]any{"model_name": name, "enable_groups": []string{"G"}, "billing_mode": "tiered_expr", "billing_expr": expr}
}

func TestParseNewAPIUpstreamPricingTiered(t *testing.T) {
	body := newAPIBody(t, newAPIEntry("flash", newAPIExpression), newAPIEntry("unavailable", newAPIExpression))
	p, err := parseNewAPIUpstreamPricing("deepseek", []string{"flash"}, body)
	require.NoError(t, err)
	require.InDelta(t, 0.05, p.Groups["G"], 1e-12)
	require.Equal(t, []string{"G"}, p.ModelGroups["flash"])
	require.Len(t, p.Pricing, 1)
	price := p.Pricing[0]
	require.Equal(t, []string{"flash"}, price.Models)
	require.Len(t, price.Intervals, 2)
	require.NotNil(t, price.Intervals[0].InputPrice)
	require.InDelta(t, 8e-6, *price.Intervals[0].InputPrice, 1e-12)
	require.InDelta(t, 40e-6, *price.Intervals[0].OutputPrice, 1e-12)
	require.InDelta(t, 0.4e-6, *price.Intervals[0].CacheReadPrice, 1e-12)
	require.Equal(t, 272000, *price.Intervals[0].MaxTokens)
	require.Equal(t, 272000, price.Intervals[1].MinTokens)
	require.InDelta(t, 16e-6, *price.Intervals[1].InputPrice, 1e-12)
}

func TestParseNewAPIUpstreamPricingRejectsUnsupported(t *testing.T) {
	for _, expr := range []string{
		`tier("base", p * 8 + param("x") * 2)`,
		`tier("base", p * 8 + p * 9 + c * 40)`,
	} {
		t.Run(expr, func(t *testing.T) {
			p, err := parseNewAPIUpstreamPricing("deepseek", []string{"flash", "bad"}, newAPIBody(t,
				newAPIEntry("flash", newAPIExpression), newAPIEntry("bad", expr)))
			require.NoError(t, err)
			require.Len(t, p.Pricing, 1)
			require.Contains(t, p.Skipped, "bad")
		})
	}
}

func TestParseNewAPIUpstreamPricingDuplicateModel(t *testing.T) {
	body := newAPIBody(t, newAPIEntry("flash", newAPIExpression), newAPIEntry("flash", newAPIExpression))
	p, err := parseNewAPIUpstreamPricing("deepseek", []string{"flash"}, body)
	if err == nil {
		require.Empty(t, p.Pricing)
	}
}

func TestNewAPIAccountCostTierBoundary(t *testing.T) {
	p, err := parseNewAPIUpstreamPricing("deepseek", []string{"flash"}, newAPIBody(t, newAPIEntry("flash", newAPIExpression)))
	require.NoError(t, err)
	require.Len(t, p.Pricing, 1)
	price := p.Pricing[0]
	atBoundary := calculateTokenStatsCost(&price, UsageTokens{InputTokens: 272000, OutputTokens: 1})
	require.NotNil(t, atBoundary)
	require.InDelta(t, 272000*8e-6+40e-6, *atBoundary, 1e-10)
	aboveBoundary := calculateTokenStatsCost(&price, UsageTokens{InputTokens: 272001, OutputTokens: 1})
	require.NotNil(t, aboveBoundary)
	require.InDelta(t, 272001*16e-6+60e-6, *aboveBoundary, 1e-10)

	// Existing tier rules continue using total input and output tokens.
	price.Intervals[0].TierLabel = ""
	legacy := calculateTokenStatsCost(&price, UsageTokens{InputTokens: 272000, OutputTokens: 1})
	require.NotNil(t, legacy)
	require.InDelta(t, 272000*16e-6+60e-6, *legacy, 1e-10)
}

func TestPreviewUpstreamPricingNewAPIFallback(t *testing.T) {
	response := func(status int, body string) *http.Response {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	u := &httpUpstreamRecorder{responses: []*http.Response{
		response(http.StatusOK, `{"data":[{"id":"flash"}]}`),
		response(http.StatusNotFound, `{"error":"not found"}`),
		response(http.StatusOK, string(newAPIBody(t, newAPIEntry("flash", newAPIExpression)))),
	}}
	svc := &AccountTestService{httpUpstream: u, cfg: upstreamModelSyncTestConfig()}
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-secret", "base_url": "https://provider.example"}}
	p, err := svc.PreviewUpstreamPricing(context.Background(), account)
	require.NoError(t, err)
	require.Len(t, p.Pricing, 1)
	require.Len(t, u.requests, 3)
	require.Equal(t, "/api/pricing", u.requests[2].URL.Path)
	require.Empty(t, u.requests[2].Header.Get("Authorization"))
	require.NotContains(t, u.requests[2].URL.String(), "test-secret")
}
