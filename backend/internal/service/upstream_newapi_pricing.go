package service

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

const newAPIInputTier = "New API: input tokens"

// Recognize only two static linear tiers. Never evaluate provider expressions.
var newAPITiers = regexp.MustCompile(`^\(*len\s*<=\s*([0-9]+)\)*\s*\?\s*\(*tier\("[^"]+",\s*([^()]+)\)\)*\s*:\s*\(*tier\("[^"]+",\s*([^()]+)\)\)*$`)
var newAPITerm = regexp.MustCompile(`^(p|c|cc|cc1h|cc12h|cr)\s*\*\s*([0-9]+(?:\.[0-9]+)?)$`)

func newAPITier(expr string) (PricingInterval, bool) {
	iv := PricingInterval{TierLabel: newAPIInputTier}
	fields := map[string]**float64{"p": &iv.InputPrice, "c": &iv.OutputPrice, "cr": &iv.CacheReadPrice, "cc": &iv.CacheWritePrice, "cc1h": &iv.CacheWrite1hPrice, "cc12h": &iv.CacheWrite12hPrice}
	for _, term := range strings.Split(expr, "+") {
		m := newAPITerm.FindStringSubmatch(strings.TrimSpace(term))
		if m == nil || *fields[m[1]] != nil {
			return iv, false
		}
		price, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			return iv, false
		}
		price /= 1e6
		*fields[m[1]] = &price
	}
	return iv, iv.InputPrice != nil && iv.OutputPrice != nil
}

func newAPIPrice(expr string) *ChannelModelPricing {
	m := newAPITiers.FindStringSubmatch(strings.TrimSpace(expr))
	if m == nil {
		return nil
	}
	limit, err := strconv.Atoi(m[1])
	base, ok := newAPITier(m[2])
	long, okLong := newAPITier(m[3])
	if err != nil || limit <= 0 || !ok || !okLong {
		return nil
	}
	base.MaxTokens = &limit
	long.MinTokens = limit
	long.SortOrder = 1
	return &ChannelModelPricing{BillingMode: BillingModeToken, InputPrice: base.InputPrice, OutputPrice: base.OutputPrice,
		CacheReadPrice: base.CacheReadPrice, CacheWritePrice: base.CacheWritePrice, CacheWrite1hPrice: base.CacheWrite1hPrice, CacheWrite12hPrice: base.CacheWrite12hPrice,
		Intervals: []PricingInterval{base, long}}
}

func parseNewAPIUpstreamPricing(platform string, models []string, body []byte) (*UpstreamPricingPreview, error) {
	type entry struct {
		Name   string   `json:"model_name"`
		Mode   string   `json:"billing_mode"`
		Expr   string   `json:"billing_expr"`
		Groups []string `json:"enable_groups"`
	}
	var catalog struct {
		Success bool               `json:"success"`
		Rates   map[string]float64 `json:"group_ratio"`
		Data    []entry            `json:"data"`
	}
	if json.Unmarshal(body, &catalog) != nil || !catalog.Success {
		return nil, errors.New("Invalid New API pricing response")
	}
	byID := make(map[string]entry)
	for _, row := range catalog.Data {
		if _, found := byID[row.Name]; found {
			return nil, errors.New("Ambiguous New API model pricing")
		}
		byID[row.Name] = row
	}
	result := &UpstreamPricingPreview{Groups: map[string]float64{}, ModelGroups: map[string][]string{}, Skipped: []string{}}
	for _, id := range models {
		row := byID[id]
		p := newAPIPrice(row.Expr)
		for _, g := range row.Groups {
			if rate := catalog.Rates[g]; rate > 0 && g != "" && g != "auto" {
				result.Groups[g] = rate
				result.ModelGroups[id] = append(result.ModelGroups[id], g)
			}
		}
		if row.Mode != "tiered_expr" || strings.Contains(id, "*") || len(result.ModelGroups[id]) == 0 || !importableTokenPricing(p) {
			result.Skipped = append(result.Skipped, id)
			continue
		}
		p.Platform = platform
		p.Models = []string{id}
		result.Pricing = append(result.Pricing, *p)
	}
	if len(result.Pricing) == 0 {
		return nil, errors.New("No supported New API two-tier token prices for this key")
	}
	return result, nil
}
