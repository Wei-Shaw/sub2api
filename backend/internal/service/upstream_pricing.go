package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// UpstreamPricingPreview contains base prices per token. Account statistics
// apply the account multiplier separately, so never multiply prices here.
type UpstreamPricingPreview struct {
	GroupName      string                `json:"group_name"`
	RateMultiplier float64               `json:"rate_multiplier"`
	AccountRate    float64               `json:"account_rate"`
	Pricing        []ChannelModelPricing `json:"pricing"`
	Skipped        []string              `json:"skipped"`
	Groups         map[string]float64    `json:"groups,omitempty"`
	ModelGroups    map[string][]string   `json:"model_groups,omitempty"`
}

func (s *AccountTestService) PreviewUpstreamPricing(ctx context.Context, account *Account) (*UpstreamPricingPreview, error) {
	if account == nil || account.Type != AccountTypeAPIKey || !(account.IsOpenAI() || account.IsMultiProtocolAPIKey()) {
		return nil, errors.New("Pricing import requires an OpenAI-compatible API key account")
	}
	base := strings.TrimSpace(account.GetCredential("base_url"))
	if base == "" || upstreamBillingProbeTargetIsOfficialAPI(base) ||
		strings.TrimRight(base, "/") != strings.TrimRight(account.GetOpenAIFormatBaseURL(), "/") {
		return nil, errors.New("Pricing import requires a custom Sub2API base URL")
	}
	if account.ProxyID != nil && (account.Proxy == nil || account.Proxy.ID != *account.ProxyID) {
		return nil, errors.New("Upstream account proxy is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	models, _, req, err := s.fetchUpstreamModelListRequest(ctx, account)
	if err != nil || req == nil || !strings.HasSuffix(req.URL.Path, "/v1/models") || req.URL.User != nil {
		return nil, errors.New("Cannot read upstream /v1/models for this account")
	}
	// Keep the validated origin, proxy and any deployment path prefix.
	root := strings.TrimSuffix(req.URL.Path, "/v1/models")
	billing := req.Clone(ctx)
	billing.URL.Path, billing.URL.RawPath = root+"/v1/sub2api/billing", ""
	billing.URL.RawQuery = "include=group"
	body, err := s.readUpstreamModelsResponse(billing, account)
	if upstreamModelListEndpointUnsupported(err) {
		public := req.Clone(ctx)
		public.URL.Path, public.URL.RawPath, public.URL.RawQuery = root+"/api/pricing", "", ""
		public.Header = http.Header{"Accept": {"application/json"}}
		catalog, readErr := s.readUpstreamModelsResponse(public, account)
		if readErr != nil {
			return nil, errors.New("Neither Sub2API billing nor New API pricing is available")
		}
		preview, parseErr := parseNewAPIUpstreamPricing(account.Platform, models, catalog)
		if parseErr != nil {
			return nil, parseErr
		}
		preview.AccountRate = account.BillingRateMultiplier()
		return preview, nil
	}
	if err != nil {
		return nil, errors.New("Cannot read upstream Sub2API billing information")
	}
	plaza := req.Clone(ctx)
	plaza.URL.Path, plaza.URL.RawPath, plaza.URL.RawQuery = root+"/api/v1/model-plaza", "", ""
	plaza.Header = http.Header{"Accept": {"application/json"}}
	catalog, err := s.readUpstreamModelsResponse(plaza, account)
	if err != nil {
		return nil, errors.New("Cannot read upstream public model plaza")
	}
	preview, err := parseUpstreamPricing(account.Platform, models, body, catalog)
	if err != nil {
		return nil, err
	}
	preview.AccountRate = account.BillingRateMultiplier()
	return preview, nil
}

type plazaPriceModel struct {
	Name             string               `json:"name"`
	Platform         string               `json:"platform"`
	Pricing          *ChannelModelPricing `json:"pricing"`
	LongContextBasis string               `json:"long_context_basis"`
	TimePricing      *json.RawMessage     `json:"time_pricing"`
}

func parseUpstreamPricing(platform string, models []string, billingBody, plazaBody []byte) (*UpstreamPricingPreview, error) {
	var billing struct {
		GroupName string  `json:"group_name"`
		Rate      float64 `json:"resolved_rate_multiplier"`
		Peak      bool    `json:"peak_rate_enabled"`
	}
	if json.Unmarshal(billingBody, &billing) != nil || strings.TrimSpace(billing.GroupName) == "" || billing.Rate <= 0 {
		return nil, errors.New("Missing upstream group or base multiplier")
	}
	if billing.Peak {
		return nil, errors.New("Account cost rules cannot represent upstream peak rates")
	}
	var plaza struct {
		Data struct {
			Groups []struct {
				Name     string            `json:"name"`
				Platform string            `json:"platform"`
				Models   []plazaPriceModel `json:"models"`
			} `json:"groups"`
		} `json:"data"`
	}
	if json.Unmarshal(plazaBody, &plaza) != nil {
		return nil, errors.New("Invalid upstream model plaza response")
	}
	var entries map[string]plazaPriceModel
	for _, group := range plaza.Data.Groups {
		if group.Name != billing.GroupName || group.Platform != platform {
			continue
		}
		if entries != nil {
			return nil, errors.New("Ambiguous upstream group name")
		}
		entries = make(map[string]plazaPriceModel)
		for _, m := range group.Models {
			if m.Platform != platform {
				continue
			}
			if _, exists := entries[m.Name]; exists {
				return nil, errors.New("Ambiguous upstream model pricing")
			}
			entries[m.Name] = m
		}
	}
	result := &UpstreamPricingPreview{GroupName: billing.GroupName, RateMultiplier: billing.Rate, Skipped: []string{}}
	for _, id := range models {
		m := entries[id]
		p := m.Pricing
		if strings.Contains(id, "*") || m.TimePricing != nil ||
			(m.LongContextBasis != "" && m.LongContextBasis != "whole_request") ||
			!importableTokenPricing(p) {
			result.Skipped = append(result.Skipped, id)
			continue
		}
		p.ID, p.ChannelID, p.Platform, p.Models = 0, 0, platform, []string{id}
		result.Pricing = append(result.Pricing, *p)
	}
	if len(result.Pricing) == 0 {
		return nil, errors.New("No compatible token prices for this upstream group and API key")
	}
	return result, nil
}

func importableTokenPricing(p *ChannelModelPricing) bool {
	if p == nil || p.BillingMode != BillingModeToken || p.TimePricing != nil ||
		p.InputPrice == nil || *p.InputPrice <= 0 || p.OutputPrice == nil || *p.OutputPrice <= 0 {
		return false
	}
	// Account statistics use the selected tier directly, without inheriting
	// missing prices from the base row or evaluating relative multipliers.
	for _, tier := range p.Intervals {
		if tier.InputPrice == nil || *tier.InputPrice <= 0 || tier.OutputPrice == nil || *tier.OutputPrice <= 0 ||
			tier.InputMultiplier != nil || tier.OutputMultiplier != nil || tier.CacheReadMultiplier != nil || tier.CacheWriteMultiplier != nil {
			return false
		}
	}
	for _, price := range []*float64{p.CacheReadPrice, p.CacheWritePrice, p.CacheWrite1hPrice, p.CacheWrite12hPrice, p.ImageInputPrice, p.ImageOutputPrice} {
		if price != nil && *price < 0 {
			return false
		}
	}
	return validatePricingEntries([]ChannelModelPricing{*p}) == nil
}
