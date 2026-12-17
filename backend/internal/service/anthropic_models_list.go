package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/tidwall/gjson"
)

func (s *GatewayService) ExpandAnthropicLongContextModels(ctx context.Context, group *Group, models []string) []string {
	var groupID *int64
	if group != nil {
		groupID = &group.ID
	}
	accounts, err := s.listModelCatalogAccounts(ctx, groupID)
	if err != nil {
		return models
	}
	result := cloneStringSlice(models)
	seen := make(map[string]bool, len(models))
	for _, model := range models {
		seen[strings.ToLower(model)] = true
	}
	for _, model := range models {
		if strings.HasSuffix(strings.ToLower(model), claudeCodeLongContextModelSuffix) || strings.Contains(model, "*") {
			continue
		}
		var routedAccountIDs []int64
		if group != nil {
			routedAccountIDs = group.GetRoutingAccountIDs(model)
		}
		for _, account := range accounts {
			if !account.IsAnthropic() || !account.IsModelSupported(model) ||
				(len(routedAccountIDs) > 0 && !slices.Contains(routedAccountIDs, account.ID)) {
				continue
			}
			metadata, ok := account.GetUpstreamModelMetadata(account.GetMappedModel(model))
			variant := model + claudeCodeLongContextModelSuffix
			if ok && metadata.ContextWindow >= 900_000 && !seen[strings.ToLower(variant)] {
				result = append(result, variant)
				seen[strings.ToLower(variant)] = true
			}
		}
	}
	return result
}

const anthropicModelsMaxPages = 10

type anthropicModelCatalog struct {
	ids []string
	ok  bool
}

// Passthrough forwards the client model after mapping, so only an account without
// a mapping can serve the whole upstream catalog. Mapped accounts keep advertising
// their public aliases because scheduling still restricts them to the mapping keys.
func (s *GatewayService) discoverAnthropicPassthroughModels(ctx context.Context, accounts []Account) (local []Account, discovered []string, complete bool) {
	var candidates []int
	for i := range accounts {
		if accounts[i].IsAnthropicAPIKeyPassthroughEnabled() && len(accounts[i].GetModelMapping()) == 0 {
			candidates = append(candidates, i)
		}
	}
	catalogs, complete := discoverAccountCatalogs(ctx, accounts, candidates, s.fetchAnthropicPassthroughModelIDs)
	for i, ids := range catalogs {
		if ids == nil {
			local = append(local, accounts[i])
		} else if discovered == nil {
			discovered = ids
		} else {
			discovered = append(discovered, ids...)
		}
	}
	return local, discovered, complete
}

func (s *GatewayService) fetchAnthropicPassthroughModelIDs(ctx context.Context, account *Account) []string {
	baseURL := getAnthropicGatewayBaseURL(account)
	cacheKey := anthropicModelCatalogCacheKey(account, baseURL)
	if catalog, ok := s.cachedAnthropicModelCatalog(cacheKey); ok {
		if !catalog.ok {
			return nil
		}
		return slices.Clone(catalog.ids)
	}
	// A canceled caller must not cancel the shared probe for everyone else.
	resultCh := s.anthropicModelsSF.DoChan(cacheKey, func() (any, error) {
		if catalog, ok := s.cachedAnthropicModelCatalog(cacheKey); ok {
			return catalog, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), passthroughDiscoveryBudget)
		defer cancel()
		ids, err := s.fetchAnthropicModelIDs(fetchCtx, account, baseURL)
		catalog := anthropicModelCatalog{ids: ids, ok: err == nil}
		if s.anthropicModelsCache != nil {
			ttl := passthroughModelCacheTTL
			if !catalog.ok {
				ttl = passthroughModelFailureTTL
			}
			s.anthropicModelsCache.Set(cacheKey, catalog, ttl)
		}
		return catalog, nil
	})
	select {
	case result := <-resultCh:
		catalog, _ := result.Val.(anthropicModelCatalog)
		if !catalog.ok {
			return nil
		}
		return slices.Clone(catalog.ids)
	case <-ctx.Done():
		return nil
	}
}

func (s *GatewayService) cachedAnthropicModelCatalog(cacheKey string) (anthropicModelCatalog, bool) {
	if s.anthropicModelsCache == nil {
		return anthropicModelCatalog{}, false
	}
	value, ok := s.anthropicModelsCache.Get(cacheKey)
	if !ok {
		return anthropicModelCatalog{}, false
	}
	catalog, ok := value.(anthropicModelCatalog)
	return catalog, ok
}

// The key covers the credential, not the usage-driven updated_at, so active
// accounts keep their cached catalog.
func anthropicModelCatalogCacheKey(account *Account, baseURL string) string {
	overrides, _ := json.Marshal(account.GetHeaderOverrides())
	credential := account.GetCredential("api_key") + "|" + account.GetAnthropicAPIKeyAuthScheme() + "|" + string(overrides)
	return fmt.Sprintf("%d|%s|%x", account.ID, baseURL, sha256.Sum256([]byte(credential)))
}

func (s *GatewayService) fetchAnthropicModelIDs(ctx context.Context, account *Account, baseURL string) ([]string, error) {
	if s.httpUpstream == nil {
		return nil, fmt.Errorf("upstream client is not configured")
	}
	validatedBaseURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	var profile *tlsfingerprint.Profile
	if s.tlsFPProfileService != nil {
		profile = s.tlsFPProfileService.ResolveTLSProfile(account)
	}
	endpoint, err := url.Parse(buildV1ModelsURL(validatedBaseURL))
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0)
	afterID := ""
	for page := range anthropicModelsMaxPages {
		query := endpoint.Query()
		query.Set("limit", "1000")
		if afterID != "" {
			query.Set("after_id", afterID)
		}
		endpoint.RawQuery = query.Encode()
		// A redirect would copy x-api-key to the new host.
		req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return nil, err
		}
		applyAnthropicModelsHeaders(req, account, validatedBaseURL, strings.TrimSpace(account.GetCredential("api_key")), false, claude.APIKeyBetaHeader)
		resp, err := s.httpUpstream.DoWithTLS(req, upstreamModelsProxyURL(account), account.ID, account.Concurrency, profile)
		if err != nil {
			return nil, err
		}
		limit := resolveModelsListReadLimit(s.cfg)
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return nil, fmt.Errorf("anthropic model list returned HTTP %d", resp.StatusCode)
		}
		if int64(len(body)) > limit {
			return nil, fmt.Errorf("anthropic model list exceeds %d bytes", limit)
		}
		_, entries, err := modelCatalogEntries(body, "data")
		if err != nil {
			return nil, err
		}
		for _, raw := range entries {
			var entry struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(raw, &entry) != nil || strings.TrimSpace(entry.ID) == "" {
				return nil, fmt.Errorf("invalid anthropic model entry")
			}
			ids = append(ids, strings.TrimSpace(entry.ID))
		}
		if !gjson.GetBytes(body, "has_more").Bool() {
			break
		}
		afterID = strings.TrimSpace(gjson.GetBytes(body, "last_id").String())
		if afterID == "" {
			return nil, fmt.Errorf("anthropic model list has more pages without a cursor")
		}
		if page == anthropicModelsMaxPages-1 {
			return nil, fmt.Errorf("anthropic model list exceeds %d pages", anthropicModelsMaxPages)
		}
	}
	return dedupeAndSortModelIDs(ids), nil
}

// applyAnthropicModelsHeaders keeps the admin sync and gateway discovery probes identical.
func applyAnthropicModelsHeaders(req *http.Request, account *Account, baseURL, token string, bearer bool, betaHeader string) {
	for key, value := range claude.DefaultHeaders() {
		req.Header.Set(key, value)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", betaHeader)
	if bearer {
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		setAnthropicAPIKeyAuthHeader(req.Header, account, token, baseURL)
	}
	account.ApplyHeaderOverrides(withoutHeaderOverrideRequestScope(req.Context()), req.Header)
}
