package service

import (
	"context"
	"slices"
	"strings"
)

// CompositeModelCatalog shares the active accounts and routes between both
// catalogs. Ownership also considers temporarily unavailable accounts, just
// like Resolve. Never query per public ID.
type CompositeModelCatalog struct {
	Platforms   map[string]bool
	RouteModels []string
	claimants   []Account
	native      []*Account
	routes      []CompositeModelRoute
	channel     *channelLookup
	groupID     int64
}

func (s *GatewayService) CompositeModelCatalog(ctx context.Context, groupID *int64, endpoint string, includeSystemOne bool) CompositeModelCatalog {
	catalog := CompositeModelCatalog{Platforms: make(map[string]bool)}
	if s.accountRepo != nil {
		accounts, err := s.listModelCatalogAccounts(ctx, groupID)
		if err == nil {
			for i := range accounts {
				account := &accounts[i]
				catalog.Platforms[strings.TrimSpace(account.Platform)] = true
				if includeSystemOne && account.IsSystemOneCapable() {
					catalog.native = append(catalog.native, account)
				}
			}
		}
	}
	if groupID != nil {
		routes, err := s.compositeResolver.catalogRoutes(ctx, *groupID)
		if err != nil {
			// Keep the account-derived list, but do not guess route overrides.
			catalog.native = nil
			return catalog
		}
		catalog.routes = routes
		catalog.RouteModels = exactPublicModels(routes, endpoint, includeSystemOne)
		if len(catalog.native) > 0 {
			catalog.groupID = *groupID
			catalog.channel = s.channelService.lookupListingChannel(ctx, *groupID)
			claimants, err := s.accountRepo.ListModelAvailabilityCandidates(ctx, groupID, compositeOwnershipQueryPlatforms(), false)
			if err == nil {
				catalog.claimants = claimants
			}
		}
	}
	return catalog
}

// SupportsSystemOne mirrors the /systemone endpoint's "any" route resolution.
// Explicit routes take precedence; a pooled alias is usable only when every
// claimant at the winning tier can handle the native protocol.
func (c CompositeModelCatalog) SupportsSystemOne(model string) bool {
	if len(c.native) == 0 {
		return false
	}
	if route, ok := matchCompositeRoute(c.routes, model, CompositeRouteEndpointAny); ok {
		// An allowed Responses-specific route can make a blocked "any"
		// alias visible in data. Recheck its native target for models.
		if c.channel != nil && !allowsCompositeRouteTarget(c.channel, c.groupID, route, model) {
			return false
		}
		target := firstNonEmpty(strings.TrimSpace(route.UpstreamModel), model)
		for _, a := range c.native {
			if a.Platform == route.TargetPlatform && a.IsModelSupported(target) {
				return true
			}
		}
		return false
	}
	if !slices.ContainsFunc(c.native, func(a *Account) bool { return a.IsModelSupported(model) }) {
		return false
	}
	ownership := compositeModelOwnershipFromAccounts(c.claimants, model)
	if !ownership.Matched {
		return false
	}
	platforms := ownership.CandidatePlatforms
	if ownership.TargetPlatform != "" {
		platforms = []string{ownership.TargetPlatform}
	}
	for _, platform := range platforms {
		if !PlatformSupportsSystemOne(platform) {
			return false
		}
	}
	for _, a := range c.native {
		if slices.Contains(platforms, a.Platform) && CompositeAccountClaimStrength(a, model) >= ownership.RequiredClaimStrength &&
			a.IsModelSupported(model) && (c.channel == nil || allowsChannelListingModel(c.channel, c.groupID, a.Platform, model)) {
			return true
		}
	}
	return false
}

// SystemOneModelFilter checks the actual accounts behind a concrete group.
// Fallback model lists can contain names that no native account accepts.
func (s *GatewayService) SystemOneModelFilter(ctx context.Context, groupID *int64, platform string) func(string) bool {
	accounts, err := s.listModelCatalogAccounts(ctx, groupID)
	return func(model string) bool {
		if err != nil {
			return false
		}
		for i := range accounts {
			a := &accounts[i]
			if a.Platform == platform && a.IsSystemOneCapable() && a.IsModelSupported(model) {
				return true
			}
		}
		return false
	}
}
