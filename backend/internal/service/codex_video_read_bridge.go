package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/Wei-Shaw/sub2api/internal/config"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"golang.org/x/sync/singleflight"
)

const (
	// CodexVideoReadBridgeExtraKey is the canonical account.extra key for
	// per-account OpenAI server-side video_read bridge overrides (direct OAuth
	// tri-state override and explicit opt-in for OAuth-backed API key relays).
	CodexVideoReadBridgeExtraKey = "codex_video_read_bridge"
	CodexVideoReadAudioExtraKey  = "codex_video_read_audio"
	// CodexVideoReadBridgeLegacyExtraKey is the legacy alias for
	// CodexVideoReadBridgeExtraKey.
	CodexVideoReadBridgeLegacyExtraKey = "codex_video_read_bridge_enabled"
	featureKeyCodexVideoReadBridge     = CodexVideoReadBridgeExtraKey
	openAIVideoGroupOptInCacheTTL      = 5 * time.Second
	openAIVideoGroupOptInCacheMaxSize  = 1024
	openAIVideoToolPositiveCacheTTL    = 30 * time.Minute
	openAIVideoToolNegativeCacheTTL    = 15 * time.Minute
	openAIVideoToolSupportCacheMaxSize = 2048
	openAIVideoToolProbeTimeout        = 15 * time.Second
	// maxOpenAIVideoTurnResponseBytes bounds a single inference turn's buffered
	// SSE/JSON response (text, reasoning, and video_read tool call) so one turn
	// can never claim the general 128 MiB response ceiling.
	maxOpenAIVideoTurnResponseBytes int64 = 8 << 20
	videoTurnInitialBufferBytes           = 32 * 1024

	// OpenAIVideoReadToolUnsupportedReason marks pre-upload failover when an
	// upstream OAuth account's MCP runtime does not expose video_understanding.
	OpenAIVideoReadToolUnsupportedReason GatewayFailureReason = "openai_video_read_tool_unsupported"
	// OpenAIVideoReadToolUnsupportedMessage is returned when no eligible account
	// in the pool exposes the hosted video_understanding tool on its plan/workspace.
	OpenAIVideoReadToolUnsupportedMessage = "video_read is not available on the upstream ChatGPT account plan (video_understanding tool is not enabled for this workspace or subscription; use a ChatGPT Plus or Pro account)"
)

type openAIVideoOptInCacheKey struct {
	groupID    int64
	hasGroup   bool
	sharedPool bool
}

func (k openAIVideoOptInCacheKey) singleflightKey() string {
	return strconv.FormatInt(k.groupID, 10) + "|" + strconv.FormatBool(k.hasGroup) + "|" + strconv.FormatBool(k.sharedPool)
}

type openAIVideoOptInCacheEntry struct {
	enabled   bool
	expiresAt time.Time
}

type openAIVideoGroupOptInCache struct {
	mu      sync.Mutex
	gen     uint64
	entries map[openAIVideoOptInCacheKey]openAIVideoOptInCacheEntry
	sf      singleflight.Group
}

func (c *openAIVideoGroupOptInCache) get(key openAIVideoOptInCacheKey, now time.Time) (bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return false, false
	}
	if !now.Before(entry.expiresAt) {
		delete(c.entries, key)
		return false, false
	}
	return entry.enabled, true
}

func (c *openAIVideoGroupOptInCache) getOrLoad(key openAIVideoOptInCacheKey, loader func() (enabled bool, cacheable bool)) bool {
	if loader == nil {
		return false
	}
	if c == nil {
		enabled, _ := loader()
		return enabled
	}
	if enabled, ok := c.get(key, time.Now()); ok {
		return enabled
	}
	val, _, _ := c.sf.Do(key.singleflightKey(), func() (any, error) {
		now := time.Now()
		if enabled, ok := c.get(key, now); ok {
			return enabled, nil
		}
		c.mu.Lock()
		loadGen := c.gen
		c.mu.Unlock()

		enabled, cacheable := loader()
		if !cacheable {
			return enabled, nil
		}
		storeNow := time.Now()
		c.mu.Lock()
		if c.gen == loadGen {
			if c.entries == nil {
				c.entries = make(map[openAIVideoOptInCacheKey]openAIVideoOptInCacheEntry)
			} else if len(c.entries) >= openAIVideoGroupOptInCacheMaxSize {
				for k, v := range c.entries {
					if !storeNow.Before(v.expiresAt) {
						delete(c.entries, k)
					}
				}
				if len(c.entries) >= openAIVideoGroupOptInCacheMaxSize {
					clear(c.entries)
				}
			}
			c.entries[key] = openAIVideoOptInCacheEntry{
				enabled:   enabled,
				expiresAt: storeNow.Add(openAIVideoGroupOptInCacheTTL),
			}
		}
		c.mu.Unlock()
		return enabled, nil
	})
	if enabled, ok := val.(bool); ok {
		return enabled
	}
	enabled, _ := loader()
	return enabled
}

func (c *openAIVideoGroupOptInCache) clear() {
	c.mu.Lock()
	c.gen++
	clear(c.entries)
	c.mu.Unlock()
}

// InvalidateVideoOptInCache clears cached per-group persistent account opt-in
// and per-account upstream video_understanding tool availability results.
func (s *OpenAIGatewayService) InvalidateVideoOptInCache() {
	if s == nil {
		return
	}
	s.openaiVideoOptInCache.clear()
	s.openaiVideoToolSupportCache.clear()
}

type openAIVideoToolSupportCacheKey struct {
	accountID        int64
	chatgptAccountID string
	normalizedPlan   string
}

func (k openAIVideoToolSupportCacheKey) singleflightKey() string {
	return strconv.FormatInt(k.accountID, 10) + "|" + k.chatgptAccountID + "|" + k.normalizedPlan
}

type openAIVideoToolSupportCacheEntry struct {
	supported bool
	expiresAt time.Time
}

type openAIVideoToolSupportCache struct {
	mu      sync.Mutex
	gen     uint64
	entries map[openAIVideoToolSupportCacheKey]openAIVideoToolSupportCacheEntry
	sf      singleflight.Group
}

func (c *openAIVideoToolSupportCache) get(key openAIVideoToolSupportCacheKey, now time.Time) (supported bool, found bool) {
	if c == nil {
		return false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return false, false
	}
	if !now.Before(entry.expiresAt) {
		delete(c.entries, key)
		return false, false
	}
	return entry.supported, true
}

func (c *openAIVideoToolSupportCache) set(key openAIVideoToolSupportCacheKey, supported bool, now time.Time) {
	if c == nil {
		return
	}
	ttl := openAIVideoToolNegativeCacheTTL
	if supported {
		ttl = openAIVideoToolPositiveCacheTTL
	}
	c.mu.Lock()
	c.storeLocked(c.gen, key, supported, now.Add(ttl), now)
	c.mu.Unlock()
}

func (c *openAIVideoToolSupportCache) storeLocked(
	expectedGen uint64,
	key openAIVideoToolSupportCacheKey,
	supported bool,
	expiresAt time.Time,
	now time.Time,
) {
	if c.gen != expectedGen {
		return
	}
	if c.entries == nil {
		c.entries = make(map[openAIVideoToolSupportCacheKey]openAIVideoToolSupportCacheEntry)
	} else if len(c.entries) >= openAIVideoToolSupportCacheMaxSize {
		for k, v := range c.entries {
			if !now.Before(v.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= openAIVideoToolSupportCacheMaxSize {
			clear(c.entries)
		}
	}
	c.entries[key] = openAIVideoToolSupportCacheEntry{
		supported: supported,
		expiresAt: expiresAt,
	}
}

func (c *openAIVideoToolSupportCache) clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.gen++
	clear(c.entries)
	c.mu.Unlock()
}

func normalizeOpenAIOAuthPlanType(plan string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '-', '_':
			return -1
		}
		return r
	}, strings.ToLower(strings.TrimSpace(plan)))
}

func buildOpenAIVideoToolSupportCacheKey(account *Account) (openAIVideoToolSupportCacheKey, bool) {
	if account == nil || account.Type != AccountTypeOAuth {
		return openAIVideoToolSupportCacheKey{}, false
	}
	chatgptAccountID := strings.TrimSpace(account.GetChatGPTAccountID())
	if account.ID <= 0 && chatgptAccountID == "" {
		return openAIVideoToolSupportCacheKey{}, false
	}
	return openAIVideoToolSupportCacheKey{
		accountID:        account.ID,
		chatgptAccountID: chatgptAccountID,
		normalizedPlan:   normalizeOpenAIOAuthPlanType(account.GetCredential("plan_type")),
	}, true
}

// shouldPreProbeOpenAIVideoTool reports whether an OAuth account's plan_type
// should be preflight-checked via MCP tools/list before uploading media bytes.
// Personal Plus/Pro plans (and accounts without plan_type metadata) skip the
// preflight RTT on cache miss; workspace/Team/Business/Free plans probe first
// so mixed pools fail over cleanly without uploading media or burning tokens,
// while automatically picking up support if OpenAI enables it in the future.
func shouldPreProbeOpenAIVideoTool(account *Account) bool {
	if account == nil || account.Type != AccountTypeOAuth {
		return false
	}
	switch normalizeOpenAIOAuthPlanType(account.GetCredential("plan_type")) {
	case "", "plus", "chatgptplus", "pro", "chatgptpro", "promax":
		return false
	default:
		return true
	}
}

func (s *OpenAIGatewayService) isOpenAIVideoToolCachedUnsupported(account *Account) bool {
	if s == nil {
		return false
	}
	key, ok := buildOpenAIVideoToolSupportCacheKey(account)
	if !ok {
		return false
	}
	supported, found := s.openaiVideoToolSupportCache.get(key, time.Now())
	return found && !supported
}

func (s *OpenAIGatewayService) recordOpenAIVideoToolSupport(account *Account, supported bool) {
	if s == nil {
		return
	}
	key, ok := buildOpenAIVideoToolSupportCacheKey(account)
	if !ok {
		return
	}
	s.openaiVideoToolSupportCache.set(key, supported, time.Now())
}

func (s *OpenAIGatewayService) hasManagedOpenAIAccountSelector() bool {
	return s != nil && (s.accountRepo != nil || s.schedulerSnapshot != nil)
}

func newOpenAIVideoToolUnsupportedFailoverError() *UpstreamFailoverError {
	return &UpstreamFailoverError{
		StatusCode:        http.StatusUnprocessableEntity,
		Stage:             GatewayFailureStageRequestCompatibility,
		Scope:             GatewayFailureScopeRequest,
		Reason:            OpenAIVideoReadToolUnsupportedReason,
		NextAccountAction: NextAccountRetry,
		ClientStatusCode:  http.StatusUnprocessableEntity,
		ClientMessage:     OpenAIVideoReadToolUnsupportedMessage,
	}
}

func (s *OpenAIGatewayService) probeOpenAIVideoToolSupportBeforeUpload(
	ctx context.Context,
	account *Account,
	remote openaivideo.Remote,
) (bool, error) {
	key, ok := buildOpenAIVideoToolSupportCacheKey(account)
	if !ok {
		return true, nil
	}
	if supported, found := s.openaiVideoToolSupportCache.get(key, time.Now()); found {
		return supported, nil
	}
	if !shouldPreProbeOpenAIVideoTool(account) {
		return true, nil
	}

	type probeOutcome struct {
		supported bool
		err       error
	}
	val, _, _ := s.openaiVideoToolSupportCache.sf.Do(key.singleflightKey(), func() (any, error) {
		now := time.Now()
		if supported, found := s.openaiVideoToolSupportCache.get(key, now); found {
			return probeOutcome{supported: supported}, nil
		}
		s.openaiVideoToolSupportCache.mu.Lock()
		loadGen := s.openaiVideoToolSupportCache.gen
		s.openaiVideoToolSupportCache.mu.Unlock()

		// Start from a clean background context with its own working-memory lease
		// so a shared singleflight probe never inherits request-scoped Gin/trace
		// state or races against an early-disconnecting caller's lease release.
		probeLease := s.VideoStore().NewWorkingLease()
		defer probeLease.ReleaseAll()
		probeBaseCtx := openaivideo.WithWorkingLease(context.Background(), probeLease)
		probeCtx, cancel := context.WithTimeout(probeBaseCtx, openAIVideoToolProbeTimeout)
		defer cancel()

		supported, err := remote.ProbeVideoTool(probeCtx)
		if err != nil {
			if !errors.Is(err, openaivideo.ErrVideoToolUnsupported) {
				return probeOutcome{supported: false, err: err}, nil
			}
			supported = false
		}

		storeNow := time.Now()
		ttl := openAIVideoToolNegativeCacheTTL
		if supported {
			ttl = openAIVideoToolPositiveCacheTTL
		}
		s.openaiVideoToolSupportCache.mu.Lock()
		s.openaiVideoToolSupportCache.storeLocked(loadGen, key, supported, storeNow.Add(ttl), storeNow)
		s.openaiVideoToolSupportCache.mu.Unlock()
		return probeOutcome{supported: supported}, nil
	})
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	outcome, _ := val.(probeOutcome)
	return outcome.supported, outcome.err
}

type openAIVideoSchedulingChannelCtxKey struct{}

type openAIVideoSchedulingChannelScope struct {
	service        *OpenAIGatewayService
	channelService *ChannelService
	groupID        *int64
	groupGateOnce  *sync.Once
	groupGateVal   *bool
}

func sameOptionalInt64(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (s *OpenAIGatewayService) withOpenAIVideoSchedulingChannelContext(ctx context.Context, groupID *int64) context.Context {
	if s == nil || ctx == nil {
		return ctx
	}
	if existing, ok := openAIVideoSchedulingChannelFromContext(ctx); ok && existing.service == s && sameOptionalInt64(existing.groupID, groupID) {
		return ctx
	}
	var enabled bool
	return context.WithValue(ctx, openAIVideoSchedulingChannelCtxKey{}, openAIVideoSchedulingChannelScope{
		service:        s,
		channelService: s.channelService,
		groupID:        groupID,
		groupGateOnce:  &sync.Once{},
		groupGateVal:   &enabled,
	})
}

func openAIVideoSchedulingChannelFromContext(ctx context.Context) (openAIVideoSchedulingChannelScope, bool) {
	if ctx == nil {
		return openAIVideoSchedulingChannelScope{}, false
	}
	scope, ok := ctx.Value(openAIVideoSchedulingChannelCtxKey{}).(openAIVideoSchedulingChannelScope)
	return scope, ok
}

// CodexVideoReadBridgeOverride returns the channel-level override for OpenAI OAuth
// server-side video_read bridging. Nil means follow the global/account policy.
func (c *Channel) CodexVideoReadBridgeOverride(platform string) *bool {
	if c == nil {
		return nil
	}
	return platformBoolOverride(c.FeaturesConfig, featureKeyCodexVideoReadBridge, platform)
}

// CodexVideoReadBridgeOverride returns the account-level override for OpenAI OAuth
// server-side video_read bridging. Nil means follow the channel/global policy.
func (a *Account) CodexVideoReadBridgeOverride() *bool {
	if a == nil || a.Platform != PlatformOpenAI || a.Extra == nil {
		return nil
	}
	if raw, exists := a.Extra[featureKeyCodexVideoReadBridge]; exists {
		if v, ok := raw.(bool); ok {
			return boolOverridePtr(v)
		}
		if raw == nil {
			return nil
		}
	}
	if override := boolOverrideFromMap(a.Extra, CodexVideoReadBridgeLegacyExtraKey); override != nil {
		return override
	}
	openaiConfig, _ := a.Extra[PlatformOpenAI].(map[string]any)
	return boolOverrideFromMap(openaiConfig, featureKeyCodexVideoReadBridge, CodexVideoReadBridgeLegacyExtraKey)
}

// VideoStore returns the in-memory MP4 staging store for server-side video_read.
func (s *OpenAIGatewayService) VideoStore() *openaivideo.Store {
	if s == nil {
		return nil
	}
	s.openaiVideoStoreOnce.Do(func() {
		if s.openaiVideoStore == nil {
			s.openaiVideoStore = openaivideo.NewStore()
		}
	})
	return s.openaiVideoStore
}

// IsOpenAIOAuthRoutedToPlugin reports whether an account's OpenAI OAuth traffic
// is bound to an external transport plugin rather than direct upstream execution.
func (s *OpenAIGatewayService) IsOpenAIOAuthRoutedToPlugin(account *Account) bool {
	return s != nil && s.pluginManager != nil && s.pluginManager.ShouldRouteOpenAIOAuth(account)
}

func (s *OpenAIGatewayService) isCodexVideoReadBridgeEnabledForGroupID(ctx context.Context, groupID *int64) bool {
	if s != nil && s.channelService != nil && groupID != nil {
		ch, err := s.channelService.GetChannelForGroupStrict(ctx, *groupID)
		if err != nil {
			slog.Warn("failed to resolve codex video read bridge channel override", "group_id", *groupID, "error", err)
			return false
		}
		if override := ch.CodexVideoReadBridgeOverride(PlatformOpenAI); override != nil {
			return *override
		}
	}
	return s != nil && s.cfg != nil && s.cfg.Gateway.CodexVideoReadBridgeEnabled
}

// IsCodexVideoReadBridgeEnabled evaluates account -> channel -> global precedence
// for OpenAI server-side video_read bridging. Direct OAuth accounts inherit
// channel/global policy when unset; API key accounts require an explicit
// per-account opt-in (codex_video_read_bridge=true) and never inherit channel or
// global enablement. When account is nil, only channel and global settings are
// consulted.
func (s *OpenAIGatewayService) IsCodexVideoReadBridgeEnabled(ctx context.Context, account *Account, apiKey *APIKey) bool {
	if account != nil {
		if account.Platform != PlatformOpenAI {
			return false
		}
		if override := account.CodexVideoReadBridgeOverride(); override != nil {
			return *override
		}
		if account.Type == AccountTypeAPIKey {
			return false
		}
	}
	var groupID *int64
	if apiKey != nil {
		groupID = apiKey.GroupID
	}
	return s.isCodexVideoReadBridgeEnabledForGroupID(ctx, groupID)
}

func (s *OpenAIGatewayService) listPersistentOpenAIVideoCandidates(ctx context.Context, groupID *int64) ([]Account, error) {
	if s == nil {
		return nil, nil
	}
	if s.accountRepo != nil {
		queryGroupID := groupID
		includeGrouped := false
		if s.cfg != nil && s.cfg.UsesSharedSimpleModePool() {
			queryGroupID = nil
			includeGrouped = true
		}
		return s.accountRepo.ListModelAvailabilityCandidates(ctx, queryGroupID, []string{PlatformOpenAI}, includeGrouped)
	}
	if s.schedulerSnapshot != nil {
		return s.listSchedulableAccountsSinglePlatform(ctx, groupID, PlatformOpenAI)
	}
	return nil, nil
}

// IsCodexVideoReadBridgeEnabledForAPIKey reports whether video staging (/v1/files)
// and video_read bridging are enabled for the caller's group, accounting for
// global config, channel overrides, or explicit per-account opt-ins in the group.
func (s *OpenAIGatewayService) IsCodexVideoReadBridgeEnabledForAPIKey(ctx context.Context, apiKey *APIKey) bool {
	if s == nil || apiKey == nil {
		return false
	}
	if apiKey.Group != nil && apiKey.Group.Platform != PlatformOpenAI && apiKey.Group.Platform != PlatformComposite {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if s.IsCodexVideoReadBridgeEnabled(ctx, nil, apiKey) {
		return true
	}
	cacheKey := openAIVideoOptInCacheKey{
		sharedPool: s.cfg != nil && s.cfg.UsesSharedSimpleModePool(),
	}
	if apiKey.GroupID != nil && !cacheKey.sharedPool {
		cacheKey.groupID = *apiKey.GroupID
		cacheKey.hasGroup = true
	}
	return s.openaiVideoOptInCache.getOrLoad(cacheKey, func() (bool, bool) {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		loadCtx, cancel := context.WithTimeout(baseCtx, openAIVideoGroupOptInCacheTTL)
		defer cancel()
		accounts, err := s.listPersistentOpenAIVideoCandidates(loadCtx, apiKey.GroupID)
		if err != nil {
			return false, false
		}
		for i := range accounts {
			acc := &accounts[i]
			if !acc.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityCodexVideoRead) {
				continue
			}
			if s.IsOpenAIOAuthRoutedToPlugin(acc) {
				continue
			}
			if override := acc.CodexVideoReadBridgeOverride(); override != nil && *override {
				return true, true
			}
		}
		return false, true
	})
}

func resolveOpenAIVideoReadSchedulingModel(
	ctx context.Context,
	channelService *ChannelService,
	groupID *int64,
	account *Account,
	requestedModel string,
) string {
	requestedModel = strings.TrimSpace(requestedModel)
	if account == nil || requestedModel == "" {
		return requestedModel
	}
	if channelService == nil || groupID == nil {
		if scope, ok := openAIVideoSchedulingChannelFromContext(ctx); ok {
			if channelService == nil {
				channelService = scope.channelService
			}
			if groupID == nil {
				groupID = scope.groupID
			}
		}
	}
	if channelService != nil && groupID != nil && openAICompositePoolActive(ctx) && account.Platform != "" {
		scopedCtx := WithResolvedTargetPlatform(ctx, account.Platform)
		if mapping := channelService.ResolveChannelMapping(scopedCtx, *groupID, requestedModel); mapping.Mapped && strings.TrimSpace(mapping.MappedModel) != "" {
			requestedModel = strings.TrimSpace(mapping.MappedModel)
		}
	}
	return requestedModel
}

func openAIVideoReadAccountBridgeVetoReason(
	ctx context.Context,
	svc *OpenAIGatewayService,
	groupID *int64,
	account *Account,
) string {
	if account == nil {
		return "account_nil"
	}
	scope, hasScope := openAIVideoSchedulingChannelFromContext(ctx)
	if svc == nil && hasScope {
		svc = scope.service
	}
	if groupID == nil && hasScope {
		groupID = scope.groupID
	}
	if svc != nil && svc.IsOpenAIOAuthRoutedToPlugin(account) {
		return "video_read_plugin_routed"
	}
	if account.Type == AccountTypeOAuth && svc != nil && svc.isOpenAIVideoToolCachedUnsupported(account) {
		return "video_read_tool_unsupported"
	}
	if override := account.CodexVideoReadBridgeOverride(); override != nil {
		if !*override {
			return "video_read_bridge_disabled"
		}
		return ""
	}
	if account.Type == AccountTypeAPIKey {
		return "video_read_bridge_disabled"
	}
	if svc == nil {
		return ""
	}
	if hasScope && scope.service == svc && sameOptionalInt64(scope.groupID, groupID) && scope.groupGateOnce != nil && scope.groupGateVal != nil {
		scope.groupGateOnce.Do(func() {
			*scope.groupGateVal = svc.isCodexVideoReadBridgeEnabledForGroupID(ctx, groupID)
		})
		if !*scope.groupGateVal {
			return "video_read_bridge_disabled"
		}
		return ""
	}
	if !svc.isCodexVideoReadBridgeEnabledForGroupID(ctx, groupID) {
		return "video_read_bridge_disabled"
	}
	return ""
}

func isOpenAIVideoReadModelUnsupportedForAccount(
	ctx context.Context,
	channelService *ChannelService,
	groupID *int64,
	account *Account,
	requestedModel string,
) bool {
	effectiveModel := resolveOpenAIVideoReadSchedulingModel(ctx, channelService, groupID, account, requestedModel)
	if account == nil || effectiveModel == "" {
		return false
	}
	_, upstreamModel := resolveOpenAIForwardMappedModels(account, effectiveModel, false)
	return isCodexSparkModel(upstreamModel)
}

// OpenAIVideoReadLacksCompatibleCredential reports whether the caller's group
// has persistently configured OpenAI accounts, none of which is an enabled
// direct (non-plugin) OAuth or opted-in API key credential capable of executing
// video_read.
func (s *OpenAIGatewayService) OpenAIVideoReadLacksCompatibleCredential(ctx context.Context, apiKey *APIKey) bool {
	if s == nil || apiKey == nil {
		return false
	}
	accounts, err := s.listPersistentOpenAIVideoCandidates(ctx, apiKey.GroupID)
	if err != nil || len(accounts) == 0 {
		return false
	}
	for i := range accounts {
		acc := &accounts[i]
		if !acc.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityCodexVideoRead) {
			continue
		}
		if s.IsOpenAIOAuthRoutedToPlugin(acc) || !s.IsCodexVideoReadBridgeEnabled(ctx, acc, apiKey) {
			continue
		}
		return false
	}
	return true
}

// OpenAIVideoReadSparkModelUnsupported reports whether requestedModel failed
// video_read account selection solely because every persistently eligible
// video_read OAuth account in the group maps it to a Spark model (or the
// request explicitly targets a Spark model with no non-Spark video candidate).
func (s *OpenAIGatewayService) OpenAIVideoReadSparkModelUnsupported(ctx context.Context, apiKey *APIKey, requestedModel string) (string, bool) {
	requestedModel = strings.TrimSpace(requestedModel)
	if s == nil || apiKey == nil || requestedModel == "" {
		return "", false
	}
	accounts, err := s.listPersistentOpenAIVideoCandidates(ctx, apiKey.GroupID)
	if err != nil {
		return "", false
	}
	hasVideoAccount := false
	sparkModel := ""
	for i := range accounts {
		acc := &accounts[i]
		if !acc.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityCodexVideoRead) {
			continue
		}
		if s.IsOpenAIOAuthRoutedToPlugin(acc) || !s.IsCodexVideoReadBridgeEnabled(ctx, acc, apiKey) {
			continue
		}
		hasVideoAccount = true
		effectiveModel := resolveOpenAIVideoReadSchedulingModel(ctx, s.channelService, apiKey.GroupID, acc, requestedModel)
		if !openAISchedulingModelSupported(ctx, acc, effectiveModel, false) && !openAISchedulingModelSupported(ctx, acc, requestedModel, false) {
			continue
		}
		_, upstreamModel := resolveOpenAIForwardMappedModels(acc, effectiveModel, false)
		if !isCodexSparkModel(upstreamModel) {
			return "", false
		}
		if sparkModel == "" {
			sparkModel = upstreamModel
		}
	}
	if sparkModel != "" {
		return sparkModel, true
	}
	probeAcc := &Account{Platform: PlatformOpenAI}
	effectiveReqModel := resolveOpenAIVideoReadSchedulingModel(ctx, s.channelService, apiKey.GroupID, probeAcc, requestedModel)
	if hasVideoAccount && isCodexSparkModel(effectiveReqModel) {
		return effectiveReqModel, true
	}
	return "", false
}

// OpenAIVideoReadPlanToolUnsupported reports whether requestedModel failed
// video_read account selection solely because every eligible non-Spark video
// account in the group that supports requestedModel is currently cached as
// lacking the upstream MCP video_understanding tool.
func (s *OpenAIGatewayService) OpenAIVideoReadPlanToolUnsupported(ctx context.Context, apiKey *APIKey, requestedModel string) (string, bool) {
	requestedModel = strings.TrimSpace(requestedModel)
	if s == nil || apiKey == nil || requestedModel == "" {
		return "", false
	}
	accounts, err := s.listPersistentOpenAIVideoCandidates(ctx, apiKey.GroupID)
	if err != nil || len(accounts) == 0 {
		return "", false
	}
	sawUnsupportedToolAccount := false
	for i := range accounts {
		acc := &accounts[i]
		if !acc.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityCodexVideoRead) {
			continue
		}
		if s.IsOpenAIOAuthRoutedToPlugin(acc) || !s.IsCodexVideoReadBridgeEnabled(ctx, acc, apiKey) {
			continue
		}
		effectiveModel := resolveOpenAIVideoReadSchedulingModel(ctx, s.channelService, apiKey.GroupID, acc, requestedModel)
		if !openAISchedulingModelSupported(ctx, acc, effectiveModel, false) && !openAISchedulingModelSupported(ctx, acc, requestedModel, false) {
			continue
		}
		if apiKey.GroupID != nil && s.needsUpstreamChannelRestrictionCheck(ctx, apiKey.GroupID) &&
			s.isUpstreamModelRestrictedByChannel(ctx, *apiKey.GroupID, acc, requestedModel, false) {
			continue
		}
		_, upstreamModel := resolveOpenAIForwardMappedModels(acc, effectiveModel, false)
		if isCodexSparkModel(upstreamModel) {
			continue
		}
		if acc.Type == AccountTypeOAuth && s.isOpenAIVideoToolCachedUnsupported(acc) {
			sawUnsupportedToolAccount = true
			continue
		}
		return "", false
	}
	if sawUnsupportedToolAccount {
		return OpenAIVideoReadToolUnsupportedMessage, true
	}
	return "", false
}

func resolveOpenAIVideoClientModel(ctx context.Context, forwardInputModel string) string {
	if m := strings.TrimSpace(openaivideo.ClientModel(ctx)); m != "" {
		return m
	}
	if m, ok := RequestedPublicModelFromContext(ctx); ok && strings.TrimSpace(m) != "" {
		return strings.TrimSpace(m)
	}
	return forwardInputModel
}

func (s *OpenAIGatewayService) forwardOpenAICodexVideoRead(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
) (*OpenAIForwardResult, error) {
	beginUpstreamResponseModelObservation(c)
	ClearActualOpenAIUpstreamEndpoint(c)
	SetActualOpenAIUpstreamEndpoint(c, openAIResponsesUpstreamEndpoint)

	clearGrokResponsesClientToolMapping(c)
	clearOpenAIResponsesClientToolMapping(c)
	clearOpenAIResponsesNamespaceNames(c)
	setCodexToolNameReverse(c, nil)
	rememberOpenAIResponsesClientInstructions(c, body)

	startTime := time.Now()
	apiKey := getAPIKeyFromContext(c)
	if account == nil ||
		!account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityCodexVideoRead) ||
		s.IsOpenAIOAuthRoutedToPlugin(account) ||
		!s.IsCodexVideoReadBridgeEnabled(ctx, account, apiKey) {
		return nil, s.writeOpenAIVideoLocalError(c, http.StatusUnprocessableEntity, "invalid_request_error", openaivideo.ErrUnsupported.Error(), openaivideo.ErrUnsupported)
	}
	if s.httpUpstream == nil {
		return nil, s.writeOpenAIVideoLocalError(c, http.StatusBadGateway, "upstream_error", "Video upstream client is not configured", errors.New("httpUpstream is nil"))
	}
	if account.Type == AccountTypeAPIKey {
		return s.forwardOpenAIAPIKeyVideoRead(ctx, c, account, body, startTime)
	}

	if _, err := s.prepareCodexAccountIdentitySource(ctx, c, account); err != nil {
		return nil, err
	}
	restrictionResult := s.detectCodexClientRestriction(c, account, body)
	logCodexCLIOnlyDetection(ctx, c, account, getAPIKeyIDFromContext(c), restrictionResult, body)
	if restrictionResult.Enabled && !restrictionResult.Matched {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		return nil, s.writeOpenAIVideoLocalError(
			c,
			http.StatusForbidden,
			"forbidden_error",
			CodexClientRestrictionMessage(restrictionResult),
			errors.New("codex_cli_only restriction: only codex official clients are allowed"),
		)
	}

	forwardInputModel := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	clientModel := resolveOpenAIVideoClientModel(ctx, forwardInputModel)
	billingModel, upstreamModel := resolveOpenAIForwardMappedModels(account, forwardInputModel, false)
	if isCodexSparkModel(upstreamModel) {
		msg := fmt.Sprintf("model %s does not support video_read", upstreamModel)
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		return nil, s.writeOpenAIVideoLocalError(
			c,
			http.StatusBadRequest,
			"invalid_request_error",
			msg,
			openaivideo.NewTurnError(msg),
		)
	}
	SetOpsUpstreamModel(c, upstreamModel)

	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, err
	}
	token = strings.TrimSpace(token)
	accountID := strings.TrimSpace(account.GetChatGPTAccountID())
	if token == "" || accountID == "" {
		return nil, s.writeOpenAIVideoLocalError(c, http.StatusUnprocessableEntity, "invalid_request_error", openaivideo.ErrUnsupported.Error(), openaivideo.ErrUnsupported)
	}

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	isCodexCLI := false
	if c != nil {
		isCodexCLI = openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator"))
	}
	if s.cfg != nil && s.cfg.Gateway.ForceCodexCLI {
		isCodexCLI = true
	}

	idleTimeout := resolveOpenAIVideoStreamIdleTimeout(s.cfg)
	drainTimeout := resolveOpenAIVideoDrainTimeout(s.cfg)
	remote := openaivideo.Remote{
		Token:                  token,
		AccountID:              accountID,
		UserAgent:              CodexCanonicalUserAgent(),
		FedRAMP:                account.IsChatGPTAccountFedRAMP(),
		HeaderTimeout:          idleTimeout,
		IdleReadTimeout:        idleTimeout,
		DisableIdleReadTimeout: s.cfg != nil && idleTimeout == 0,
		Do: func(req *http.Request) (*http.Response, error) {
			return s.doOpenAIVideoDirectHTTP(req, proxyURL, account, false)
		},
	}

	var (
		lastRespHeader      http.Header
		lastRequestID       string
		lastResponseID      string
		lastServiceTier     *string
		lastReasoningEffort *string
		consumedUsage       OpenAIUsage
		turnUsages          []OpenAIUsage
		fastBlockedErr      *OpenAIFastBlockedError
		validationInputErr  error
		preUploadFailover   *UpstreamFailoverError
	)

	resultModel := forwardInputModel
	if resultModel == "" {
		resultModel = clientModel
	}
	buildForwardResult := func(usage OpenAIUsage, responseID string, clientDisconnect bool) *OpenAIForwardResult {
		var copiedTurns []OpenAIUsage
		if len(turnUsages) > 0 {
			copiedTurns = append([]OpenAIUsage(nil), turnUsages...)
		}
		res := &OpenAIForwardResult{
			RequestID:                     lastRequestID,
			UpstreamHeaders:               lastRespHeader,
			ResponseHeaders:               lastRespHeader,
			ResponseID:                    responseID,
			Usage:                         usage,
			TurnUsages:                    copiedTurns,
			Model:                         resultModel,
			BillingModel:                  billingModel,
			UpstreamModel:                 upstreamModel,
			UpstreamResponseModel:         observedUpstreamResponseModel(c),
			UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
			UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
			ServiceTier:                   resolvedOpenAIUpstreamServiceTier(c, lastServiceTier),
			ReasoningEffort:               lastReasoningEffort,
			Stream:                        false,
			OpenAIWSMode:                  false,
			Duration:                      time.Since(startTime),
			ClientDisconnect:              clientDisconnect,
		}
		stampOpenAIResponsesUpstreamEndpoint(c, res)
		return res
	}
	partialResultOrNil := func(clientDisconnect bool) *OpenAIForwardResult {
		if !openAIUsageHasBillableTokens(consumedUsage) {
			return nil
		}
		return buildForwardResult(consumedUsage, lastResponseID, clientDisconnect)
	}
	workingLease := openaivideo.WorkingLeaseFromContext(ctx)
	if workingLease != nil {
		defer func() {
			_ = workingLease.SetTransformBytes(0)
			_ = workingLease.SetInferResponseBytes(0)
			_ = workingLease.SetTurnPayloadBytes(0)
		}()
	}
	recordTurnUsage := func(tu OpenAIUsage, requestedTier *string, observedTier string) {
		tu.RequestedServiceTier = optionalStringValue(requestedTier)
		tu.ObservedServiceTier = observedTier
		tu.HasTurnServiceTier = true
		accumulateOpenAIUsage(&consumedUsage, tu)
		turnUsages = append(turnUsages, tu)
	}

	var viewer openaivideo.Viewer = remote
	if enabled, _ := account.Extra[CodexVideoReadAudioExtraKey].(bool); enabled {
		viewer = openaivideo.SoundtrackViewer{Remote: remote}
	}
	finalPayload, runErr := openaivideo.Run(ctx, body, viewer, func(turnBody []byte, videoTurn *openaivideo.Turn) ([]byte, error) {
		if workingLease != nil {
			_ = workingLease.SetInferResponseBytes(0)
			// Reserve overlapping JSON decode + marshal scratch capacity before
			// prepareOpenAIVideoTurnPayload duplicates turnBody into a map and back.
			transformPeak := 2*int64(len(turnBody)) + 64<<10
			if err := workingLease.SetTransformBytes(transformPeak); err != nil {
				return nil, err
			}
			defer func() { _ = workingLease.SetTransformBytes(0) }()
		}
		preparedBody, promptCacheKey, serviceTier, reasoningEffort, prepErr := s.prepareOpenAIVideoTurnPayload(
			ctx, c, account, turnBody, forwardInputModel, billingModel, upstreamModel, isCodexCLI,
		)
		if prepErr != nil {
			if errors.As(prepErr, &fastBlockedErr) {
				return nil, prepErr
			}
			if !videoTurn.Uploaded() {
				validationInputErr = prepErr
			}
			return nil, prepErr
		}
		if workingLease != nil {
			// Retain the exact preparedBody charge while the outbound HTTP request runs.
			if err := workingLease.SetTransformBytes(int64(len(preparedBody))); err != nil {
				return nil, err
			}
		}
		if len(turnUsages) == 0 {
			lastServiceTier = serviceTier
			lastReasoningEffort = reasoningEffort
		}

		turnView := newOpenAIRequestView(preparedBody)
		syncOpenAIResponsesInstructionsEchoRaw(c, turnView.HasInstructions, turnView.InstructionsRaw)
		upstreamReq, buildErr := s.buildUpstreamRequest(ctx, c, account, preparedBody, token, false, promptCacheKey, isCodexCLI)
		if buildErr != nil {
			return nil, buildErr
		}
		// Internal video_read turns are stateless non-Lite Codex requests; never
		// forward inbound Lite or turn-state headers across synthesized rounds.
		upstreamReq.Header.Del(responsesLiteHeaderKey)
		upstreamReq.Header.Del("X-Codex-Turn-State")

		// Verify final outbound URL and identity before uploading or sending frames:
		// path suffixes, header overrides, or URL rewrites must never redirect media
		// to another endpoint, account, or host.
		if upstreamReq.URL == nil ||
			upstreamReq.URL.String() != chatgptCodexURL ||
			!strings.EqualFold(upstreamReq.Host, "chatgpt.com") ||
			upstreamReq.Header.Get("Authorization") != "Bearer "+token ||
			upstreamReq.Header.Get("ChatGPT-Account-ID") != accountID ||
			(upstreamReq.Header.Get("X-OpenAI-FedRAMP") == "true") != remote.FedRAMP {
			return nil, openaivideo.ErrUnsupported
		}

		if !videoTurn.Uploaded() {
			supported, probeErr := s.probeOpenAIVideoToolSupportBeforeUpload(ctx, account, remote)
			if probeErr != nil {
				if _, isStatus := errors.AsType[openaivideo.UpstreamStatusError](probeErr); isStatus {
					return nil, probeErr
				}
				if ctx.Err() == nil && s.hasManagedOpenAIAccountSelector() {
					appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
						ProxyID:            opsUpstreamProxyID(account),
						ProxyName:          opsUpstreamProxyName(account),
						Platform:           account.Platform,
						AccountID:          account.ID,
						AccountName:        account.Name,
						UpstreamStatusCode: http.StatusBadGateway,
						Kind:               "failover",
						Message:            "Video MCP preflight check failed",
					})
					preUploadFailover = newOpenAIUpstreamFailoverError(
						http.StatusBadGateway,
						nil,
						nil,
						"Video MCP preflight check failed",
						false,
					)
				}
				return nil, probeErr
			}
			if !supported {
				appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
					ProxyID:            opsUpstreamProxyID(account),
					ProxyName:          opsUpstreamProxyName(account),
					Platform:           account.Platform,
					AccountID:          account.ID,
					AccountName:        account.Name,
					UpstreamStatusCode: http.StatusUnprocessableEntity,
					Kind:               "failover",
					Message:            OpenAIVideoReadToolUnsupportedMessage,
				})
				if s.hasManagedOpenAIAccountSelector() {
					preUploadFailover = newOpenAIVideoToolUnsupportedFailoverError()
				}
				return nil, openaivideo.ErrVideoToolUnsupported
			}
		}

		if prepareErr := videoTurn.Prepare(ctx, preparedBody); prepareErr != nil {
			return nil, prepareErr
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Detach the already-prepared inference turn onto a bounded billing-drain
		// context so mid-turn client disconnects still collect that turn's usage,
		// while uploads/frame reads stay bound to ctx and subsequent rounds stop.
		detachedTurnCtx, releaseDetachedTurnCtx := detachUpstreamContext(ctx, drainTimeout)
		defer releaseDetachedTurnCtx()
		turnReqCtx, cancelTurnReq := pkghttputil.NewUpstreamAttemptContext(detachedTurnCtx, drainTimeout)
		defer cancelTurnReq()
		upstreamReq = upstreamReq.WithContext(turnReqCtx)

		var turnHeaderTimedOut bool
		var turnHeaderMu sync.Mutex
		var turnHeaderTimer *time.Timer
		if idleTimeout > 0 {
			turnHeaderTimer = time.AfterFunc(idleTimeout, func() {
				turnHeaderMu.Lock()
				turnHeaderTimedOut = true
				turnHeaderMu.Unlock()
				cancelTurnReq()
			})
		}

		upstreamStart := time.Now()
		resp, doErr := s.doOpenAIVideoDirectHTTP(upstreamReq, proxyURL, account, true)
		if turnHeaderTimer != nil {
			turnHeaderTimer.Stop()
		}
		SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
		if doErr != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			turnHeaderMu.Lock()
			timedOut := turnHeaderTimedOut
			turnHeaderMu.Unlock()
			if timedOut && ctx.Err() == nil {
				return nil, openaivideo.ErrIdleTimeout
			}
			return nil, doErr
		}
		idleRespBody := openaivideo.NewIdleTimeoutReader(resp.Body, idleTimeout, cancelTurnReq)
		defer func() { _ = idleRespBody.Close() }()
		resp.Body = idleRespBody

		finalTurnModel := strings.TrimSpace(gjson.GetBytes(preparedBody, "model").String())
		if finalTurnModel == "" {
			finalTurnModel = upstreamModel
		}
		if resp.StatusCode >= http.StatusBadRequest {
			errBody := s.readUpstreamErrorBody(resp)
			errBody = s.redactAgentIdentitySensitiveBody(turnReqCtx, account, errBody)
			if hit, code, cyberMsg := detectOpenAICyberPolicy(errBody); hit {
				MarkOpsCyberPolicy(c, CyberPolicyMark{
					Code:           code,
					Message:        cyberMsg,
					Body:           truncateString(string(errBody), 4096),
					UpstreamStatus: resp.StatusCode,
					UpstreamInTok:  consumedUsage.InputTokens,
					UpstreamOutTok: consumedUsage.OutputTokens,
				})
				setOpsUpstreamError(c, resp.StatusCode, cyberMsg, truncateString(string(errBody), 2048))
				lastRespHeader = resp.Header.Clone()
				lastRequestID = resp.Header.Get("x-request-id")
				if ctx.Err() == nil && c != nil && c.Writer != nil && !c.Writer.Written() {
					writeOpenAIPassthroughResponseHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
					contentType := resp.Header.Get("Content-Type")
					if contentType == "" {
						contentType = "application/json"
					}
					MarkResponseCommitted(c)
					c.Writer.Header().Set("Content-Type", contentType)
					c.Data(resp.StatusCode, contentType, errBody)
				}
				return nil, openaivideo.NewPostUploadStatusError(resp.StatusCode)
			}
			upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(errBody)))
			setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				Kind:               "error",
				Message:            upstreamMsg,
			})
			_ = s.handleFailoverSideEffects(turnReqCtx, resp, account, errBody, finalTurnModel)
			return nil, openaivideo.NewPostUploadStatusError(resp.StatusCode)
		}

		rawRespBody, readErr := readOpenAIVideoTurnResponseBody(
			resp.Body,
			isEventStreamResponse(resp.Header),
			resolveOpenAIVideoTurnResponseReadLimit(s.cfg),
			workingLease,
		)
		if readErr != nil {
			if partialUsage, observedTier, ok := s.extractPartialOpenAIVideoTurnUsage(c, rawRespBody, len(turnUsages) == 0); ok {
				lastServiceTier = serviceTier
				lastReasoningEffort = reasoningEffort
				recordTurnUsage(partialUsage, serviceTier, observedTier)
			}
			return nil, readErr
		}

		if account.UsesOpenAICodexProtocol() && !account.IsShadow() {
			if snapshot := ParseCodexRateLimitHeaders(resp.Header); snapshot != nil {
				s.updateCodexUsageSnapshot(turnReqCtx, account.ID, snapshot)
			}
		}

		if workingLease != nil && len(rawRespBody) > 0 {
			// Reserve scratch capacity for extracted terminal JSON while rawRespBody remains live.
			if err := workingLease.SetInferResponseBytes(int64(cap(rawRespBody) + len(rawRespBody))); err != nil {
				if partialUsage, observedTier, ok := s.extractPartialOpenAIVideoTurnUsage(c, rawRespBody, len(turnUsages) == 0); ok {
					lastServiceTier = serviceTier
					lastReasoningEffort = reasoningEffort
					recordTurnUsage(partialUsage, serviceTier, observedTier)
				}
				return nil, err
			}
		}
		turnJSON, turnUsage, hasTurnUsage, observedTurnTier, parseErr := s.extractOpenAIVideoTurnResponseJSON(c, resp, account, rawRespBody, finalTurnModel, &consumedUsage, len(turnUsages) == 0)
		billableTurnUsage := hasTurnUsage && openAIUsageHasBillableTokens(turnUsage)
		if billableTurnUsage {
			lastServiceTier = serviceTier
			lastReasoningEffort = reasoningEffort
			recordTurnUsage(turnUsage, serviceTier, observedTurnTier)
		}
		if parseErr != nil {
			lastRespHeader = resp.Header.Clone()
			lastRequestID = resp.Header.Get("x-request-id")
			return nil, parseErr
		}
		if billableTurnUsage || openAIVideoTurnPayloadIsUsable(turnJSON) {
			lastServiceTier = serviceTier
			lastReasoningEffort = reasoningEffort
		}
		if workingLease != nil {
			// Retain the extracted turnJSON reservation across Run()'s parsing and synthesis.
			if err := workingLease.SetInferResponseBytes(int64(len(turnJSON))); err != nil {
				return nil, err
			}
		}
		lastRespHeader = resp.Header.Clone()
		lastRequestID = resp.Header.Get("x-request-id")
		if turnRespID := strings.TrimSpace(extractOpenAIResponseIDFromJSONBytes(turnJSON)); turnRespID != "" {
			lastResponseID = turnRespID
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return turnJSON, nil
	})

	if runErr != nil {
		if ctx.Err() != nil {
			return partialResultOrNil(true), ctx.Err()
		}
		if fastBlockedErr != nil {
			writeOpenAIFastPolicyBlockedResponse(c, fastBlockedErr)
			MarkResponseCommitted(c)
			return partialResultOrNil(false), fastBlockedErr
		}
		if validationInputErr != nil {
			if IsReasoningEffortPolicyDenied(validationInputErr) {
				writeOpenAIReasoningEffortPolicyDeniedResponse(c, validationInputErr)
				MarkResponseCommitted(c)
				return partialResultOrNil(false), validationInputErr
			}
			return partialResultOrNil(false), s.writeOpenAIVideoLocalError(c, http.StatusBadRequest, "invalid_request_error", validationInputErr.Error(), openaivideo.NewTurnError(validationInputErr.Error()))
		}
		if preUploadFailover != nil {
			return nil, preUploadFailover
		}
		if errors.Is(runErr, openaivideo.ErrVideoToolUnsupported) {
			s.recordOpenAIVideoToolSupport(account, false)
			MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalModelConfiguration)
			setOpsUpstreamError(c, http.StatusUnprocessableEntity, OpenAIVideoReadToolUnsupportedMessage, "")
			return partialResultOrNil(false), s.writeOpenAIVideoLocalError(
				c,
				http.StatusUnprocessableEntity,
				"invalid_request_error",
				OpenAIVideoReadToolUnsupportedMessage,
				openaivideo.ErrVideoToolUnsupported,
			)
		}
		if statusErr, ok := errors.AsType[openaivideo.UpstreamStatusError](runErr); ok && statusErr.BeforeUpload() {
			respHeaders := statusErr.ResponseHeaders()
			respBody := statusErr.ResponseBody()
			upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
			setOpsUpstreamError(c, statusErr.StatusCode(), upstreamMsg, "")
			synthResp := &http.Response{
				StatusCode: statusErr.StatusCode(),
				Header:     respHeaders,
				Body:       io.NopCloser(bytes.NewReader(respBody)),
			}
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: statusErr.StatusCode(),
				UpstreamRequestID:  respHeaders.Get("x-request-id"),
				Kind:               "failover",
				Message:            upstreamMsg,
			})
			_ = s.handleFailoverSideEffects(ctx, synthResp, account, respBody, upstreamModel)
			return nil, newOpenAIUpstreamFailoverError(
				statusErr.StatusCode(),
				respHeaders,
				respBody,
				upstreamMsg,
				false,
			)
		}
		return partialResultOrNil(false), s.writeOpenAIVideoPostUploadFailure(c, runErr)
	}

	if workingLease != nil {
		_ = workingLease.SetInferResponseBytes(0)
	}
	if clientModel != "" {
		fromModel := strings.TrimSpace(gjson.GetBytes(finalPayload, "model").String())
		if fromModel == "" {
			fromModel = firstNonEmpty(upstreamModel, forwardInputModel)
		}
		if fromModel != "" && fromModel != clientModel {
			finalPayload = s.replaceModelInResponseBody(finalPayload, fromModel, clientModel)
		}
	}
	finalPayload = restoreOpenAIResponsesInstructionsEchoInResponse(c, finalPayload)
	finalPayload = ensureOpenAIResponseObjectCreatedAt(finalPayload)
	if workingLease != nil {
		if err := workingLease.SetTurnPayloadBytes(int64(len(finalPayload))); err != nil {
			return partialResultOrNil(false), s.writeOpenAIVideoPostUploadFailure(c, err)
		}
	}

	usageValue, hasFinalUsage := extractOpenAIUsageFromJSONBytes(finalPayload)
	if !hasFinalUsage && openAIUsageHasBillableTokens(consumedUsage) {
		usageValue = consumedUsage
	}
	if c != nil && c.Writer != nil {
		if lastRespHeader != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), lastRespHeader, s.responseHeaderFilter)
		}
		// Ensure Content-Type is explicitly application/json after copying filtered
		// upstream headers (which may carry text/event-stream from Codex SSE).
		c.Writer.Header().Set("Content-Type", "application/json")
		c.Data(http.StatusOK, "application/json", finalPayload)
	}

	return buildForwardResult(usageValue, strings.TrimSpace(extractOpenAIResponseIDFromJSONBytes(finalPayload)), false), nil
}

func (s *OpenAIGatewayService) prepareOpenAIVideoTurnPayload(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	turnBody []byte,
	originalModel string,
	billingModel string,
	upstreamModel string,
	isCodexCLI bool,
) ([]byte, string, *string, *string, error) {
	working := turnBody
	if upstreamModel != "" && strings.TrimSpace(gjson.GetBytes(working, "model").String()) != upstreamModel {
		patched, err := sjson.SetBytes(working, "model", upstreamModel)
		if err != nil {
			return nil, "", nil, nil, fmt.Errorf("set video turn model: %w", err)
		}
		working = patched
	}

	normalizedGPT63, err := normalizeGPT63ResponsesRequest(working, upstreamModel)
	if err != nil {
		return nil, "", nil, nil, err
	}
	working = normalizedGPT63

	filteredNone, err := filterOpenAIResponsesNoneReasoningEffortForAccount(account, working)
	if err != nil {
		return nil, "", nil, nil, err
	}
	working = filteredNone

	normalizedReasoningMode, changedReasoningMode, err := normalizeOpenAIResponsesReasoningMode(working, upstreamModel)
	if err != nil {
		return nil, "", nil, nil, err
	}
	if changedReasoningMode {
		working = normalizedReasoningMode
	}

	var decoded map[string]any
	if err := decodeOpenAIJSONUseNumber(working, &decoded); err != nil {
		return nil, "", nil, nil, fmt.Errorf("decode video turn payload: %w", err)
	}

	if reasoning, ok := decoded["reasoning"].(map[string]any); ok {
		if effort, _ := reasoning["effort"].(string); strings.TrimSpace(effort) == "minimal" {
			reasoning["effort"] = "none"
		}
	}
	textFormatType := strings.TrimSpace(gjson.GetBytes(working, "text.format.type").String())
	respFormatType := strings.TrimSpace(gjson.GetBytes(working, "response_format.type").String())
	if textFormatType == "json_schema" || respFormatType == "json_schema" {
		_ = normalizeOpenAIResponseFormatSchemas(decoded)
	}

	omitPromotedSystem := !strings.EqualFold(textFormatType, "json_object")
	codexResult := applyCodexOAuthTransformWithOptions(decoded, codexOAuthTransformOptions{
		IsCodexCLI:                          isCodexCLI,
		IsCompact:                           false,
		SkipDefaultInstructions:             false,
		PreserveToolCallIDs:                 true,
		OmitPromotedSystemMessagesFromInput: omitPromotedSystem,
		ResponsesLite:                       false,
	})
	if codexResult.Error != nil {
		return nil, "", nil, nil, codexResult.Error
	}
	ensureOpenAIVideoReasoningInclude(decoded)

	clientPromptCacheKey, _ := decoded["prompt_cache_key"].(string)
	_ = applyCodexClientMetadata(decoded, account)
	_ = applyCodexAccountIdentityClientMetadataMap(
		decoded,
		codexAccountIdentitySource(c, account),
		getAPIKeyIDFromContext(c),
		codexClientSessionID(c),
	)
	stageCodexFingerprintIDs(c, nil)
	var clientHeaders http.Header
	if c != nil && c.Request != nil {
		clientHeaders = c.Request.Header
	}
	fpIDs := resolveCodexFingerprintIDsFromRequest(account, clientHeaders)
	if fpIDs != nil {
		_ = applyCodexFingerprintClientMetadata(decoded, fpIDs)
	}
	stageCodexFingerprintIDs(c, fpIDs)

	finalModel := upstreamModel
	if codexResult.NormalizedModel != "" {
		finalModel = codexResult.NormalizedModel
	}
	if !SupportsVerbosity(finalModel) {
		if textMap, ok := decoded["text"].(map[string]any); ok {
			delete(textMap, "verbosity")
		}
	}
	delete(decoded, "previous_response_id")

	rawTier, _ := decoded["service_tier"].(string)
	rawTier = strings.TrimSpace(rawTier)
	if forcedTier := openAIGroupForcedServiceTier(ctx, account, finalModel); forcedTier != "" {
		rawTier = forcedTier
		decoded["service_tier"] = forcedTier
	}
	if rawTier != "" {
		if normTier := normalizedOpenAIServiceTierValue(rawTier); normTier != "" {
			action, errMsg := s.evaluateOpenAIFastPolicy(ctx, account, finalModel, normTier)
			switch action {
			case BetaPolicyActionBlock:
				msg := errMsg
				if msg == "" {
					msg = fmt.Sprintf("openai service_tier=%s is not allowed for model %s", normTier, finalModel)
				}
				return nil, "", nil, nil, &OpenAIFastBlockedError{Message: msg}
			case BetaPolicyActionFilter:
				delete(decoded, "service_tier")
			case OpenAIFastPolicyActionForcePriority:
				decoded["service_tier"] = OpenAIFastTierPriority
			default:
				decoded["service_tier"] = normTier
			}
		}
	} else if s.shouldForceOpenAIFastPriorityForMissingTier(ctx, account, finalModel) {
		decoded["service_tier"] = OpenAIFastTierPriority
	}

	if input, ok := decoded["input"].([]any); ok {
		_ = sanitizeOpenAIResponsesOrphanToolOutputs(decoded, input, false)
	}

	preparedBody, err := marshalOpenAIUpstreamJSON(decoded)
	if err != nil {
		return nil, "", nil, nil, fmt.Errorf("serialize video turn payload: %w", err)
	}
	if cappedBody, changed, policyErr := enforceOpenAIGPT63PersistentCeilingFromContext(ctx, account, finalModel, preparedBody); policyErr != nil {
		return nil, "", nil, nil, policyErr
	} else if changed {
		preparedBody = cappedBody
	}

	promptCacheKey := strings.TrimSpace(clientPromptCacheKey)
	if promptCacheKey == "" {
		if currentKey, ok := decoded["prompt_cache_key"].(string); ok && currentKey != "" {
			promptCacheKey = currentKey
		} else if codexResult.PromptCacheKey != "" {
			promptCacheKey = codexResult.PromptCacheKey
		}
	}

	view := newOpenAIRequestView(preparedBody)
	serviceTier := normalizeOpenAIServiceTier(view.ServiceTier)
	reasoningEffort := extractOpenAIReasoningEffortFromView(view, finalModel, billingModel, originalModel)
	return preparedBody, promptCacheKey, serviceTier, reasoningEffort, nil
}

func (s *OpenAIGatewayService) doOpenAIVideoDirectHTTP(
	req *http.Request,
	proxyURL string,
	account *Account,
	allowCodexCompression bool,
) (*http.Response, error) {
	reqCtx := WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI)
	reqCtx = WithHTTPUpstreamRedirectsDisabled(reqCtx)
	req = req.WithContext(reqCtx)
	if allowCodexCompression && account.IsCodexRequestCompressionEnabled() && isCodexResponsesUpstreamRequest(req) {
		lease := openaivideo.WorkingLeaseFromContext(reqCtx)
		origLen := req.ContentLength
		if origLen < 0 {
			origLen = 0
		}
		if lease != nil && origLen > 0 {
			// Reserve transient io.ReadAll + zstd output buffers while preparedBody remains live.
			if err := lease.SetTransformBytes(origLen*3 + origLen/4 + int64(64<<10)); err != nil {
				return nil, err
			}
		}
		if err := applyCodexRequestCompression(req, account); err != nil {
			return nil, err
		}
		if lease != nil && origLen > 0 {
			compressedLen := req.ContentLength
			if compressedLen < 0 {
				compressedLen = 0
			}
			if err := lease.SetTransformBytes(origLen + compressedLen); err != nil {
				return nil, err
			}
		}
	}
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusMultipleChoices && resp.StatusCode < http.StatusBadRequest {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("unexpected redirect status %d", resp.StatusCode)
	}
	return resp, nil
}

func ensureOpenAIVideoReasoningInclude(reqBody map[string]any) {
	if reqBody == nil {
		return
	}
	const encrypted = "reasoning.encrypted_content"
	switch existing := reqBody["include"].(type) {
	case nil:
		reqBody["include"] = []any{encrypted}
	case []any:
		for _, v := range existing {
			if s, ok := v.(string); ok && s == encrypted {
				return
			}
		}
		reqBody["include"] = append(existing, encrypted)
	case []string:
		for _, s := range existing {
			if s == encrypted {
				return
			}
		}
		out := make([]any, 0, len(existing)+1)
		for _, s := range existing {
			out = append(out, s)
		}
		out = append(out, encrypted)
		reqBody["include"] = out
	}
}

func resolveOpenAIVideoStreamIdleTimeout(cfg *config.Config) time.Duration {
	if cfg == nil {
		return openaivideo.DefaultIdleReadTimeout
	}
	if cfg.Gateway.StreamDataIntervalTimeout <= 0 {
		return 0
	}
	return time.Duration(cfg.Gateway.StreamDataIntervalTimeout) * time.Second
}

func resolveOpenAIVideoDrainTimeout(cfg *config.Config) time.Duration {
	idle := resolveOpenAIVideoStreamIdleTimeout(cfg)
	if idle > 0 && idle < pkghttputil.DefaultUpstreamDrainTimeout {
		return idle
	}
	return pkghttputil.DefaultUpstreamDrainTimeout
}

func resolveOpenAIVideoTurnResponseReadLimit(cfg *config.Config) int64 {
	limit := resolveUpstreamResponseReadLimit(cfg)
	if limit <= 0 || limit > maxOpenAIVideoTurnResponseBytes {
		return maxOpenAIVideoTurnResponseBytes
	}
	return limit
}

func isOpenAIVideoTerminalSSEEvent(eventType string) bool {
	switch eventType {
	case "response.completed", "response.done", "response.failed", "response.incomplete", "response.cancelled", "response.canceled", "error":
		return true
	default:
		return false
	}
}

func readOpenAIVideoTurnResponseBody(reader io.Reader, isSSEHeader bool, maxBytes int64, lease *openaivideo.WorkingLease) ([]byte, error) {
	if reader == nil {
		return nil, errors.New("response body is nil")
	}
	if maxBytes <= 0 || maxBytes > maxOpenAIVideoTurnResponseBytes {
		maxBytes = maxOpenAIVideoTurnResponseBytes
	}

	initialCap := int(min(int64(videoTurnInitialBufferBytes), maxBytes))
	if lease != nil {
		if err := lease.SetInferResponseBytes(int64(initialCap)); err != nil {
			return nil, err
		}
	}

	var (
		raw              = make([]byte, 0, initialCap)
		chunk            = make([]byte, 16*1024)
		scanOffset       int
		searchOffset     int
		currentEvent     string
		currentDataSpans [][2]int
		sawSSE           = isSSEHeader
		sawTerminal      bool
	)

	inspectTerminalPayload := func(payload []byte, evType string) {
		trimmed := bytes.TrimSpace(payload)
		if bytes.Equal(trimmed, []byte("[DONE]")) {
			sawTerminal = true
			return
		}
		if evType == "" && len(trimmed) > 0 {
			evType = strings.TrimSpace(gjson.GetBytes(trimmed, "type").String())
		}
		if isOpenAIVideoTerminalSSEEvent(evType) {
			sawTerminal = true
		}
	}

	processLine := func(lineStart, lineEnd int) error {
		for lineEnd > lineStart && raw[lineEnd-1] == '\r' {
			lineEnd--
		}
		line := raw[lineStart:lineEnd]
		if len(line) == 0 {
			if !sawSSE || (currentEvent == "" && len(currentDataSpans) == 0) {
				currentEvent = ""
				currentDataSpans = currentDataSpans[:0]
				return nil
			}
			evType := currentEvent
			spans := currentDataSpans
			currentEvent = ""
			currentDataSpans = currentDataSpans[:0]
			switch len(spans) {
			case 0:
				if isOpenAIVideoTerminalSSEEvent(evType) {
					sawTerminal = true
				}
			case 1:
				inspectTerminalPayload(raw[spans[0][0]:spans[0][1]], evType)
			default:
				joinLen := len(spans) - 1
				for _, sp := range spans {
					joinLen += sp[1] - sp[0]
				}
				if lease != nil && joinLen > 0 {
					if err := lease.SetInferResponseBytes(int64(cap(raw) + joinLen)); err != nil {
						return err
					}
				}
				joined := make([]byte, 0, joinLen)
				for i, sp := range spans {
					if i > 0 {
						joined = append(joined, '\n')
					}
					joined = append(joined, raw[sp[0]:sp[1]]...)
				}
				inspectTerminalPayload(joined, evType)
				if lease != nil && joinLen > 0 {
					_ = lease.SetInferResponseBytes(int64(cap(raw)))
				}
			}
			return nil
		}
		if line[0] == ':' {
			return nil
		}
		if after, ok := bytes.CutPrefix(line, []byte("event:")); ok {
			sawSSE = true
			currentEvent = strings.TrimSpace(string(after))
			return nil
		}
		if _, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			sawSSE = true
			dataStart := lineStart + len("data:")
			if dataStart < lineEnd && raw[dataStart] == ' ' {
				dataStart++
			}
			currentDataSpans = append(currentDataSpans, [2]int{dataStart, lineEnd})
		}
		return nil
	}

	for {
		n, readErr := reader.Read(chunk)
		if n > 0 {
			prevLen := len(raw)
			need := prevLen + n
			if int64(need) > maxBytes {
				return raw, fmt.Errorf("%w: limit=%d", ErrUpstreamResponseBodyTooLarge, maxBytes)
			}
			if need > cap(raw) {
				nextCap := max(cap(raw)*2, videoTurnInitialBufferBytes)
				if nextCap < need {
					nextCap = need
				}
				if int64(nextCap) > maxBytes {
					nextCap = int(maxBytes)
				}
				if lease != nil {
					// Account for both the old slice and the new slice briefly overlapping during copy.
					if err := lease.SetInferResponseBytes(int64(cap(raw) + nextCap)); err != nil {
						return raw, err
					}
				}
				grown := make([]byte, len(raw), nextCap)
				copy(grown, raw)
				raw = grown
				if lease != nil {
					_ = lease.SetInferResponseBytes(int64(nextCap))
				}
			}
			raw = append(raw, chunk[:n]...)
			if searchOffset < scanOffset {
				searchOffset = scanOffset
			}
			if searchOffset < prevLen {
				searchOffset = prevLen
			}
			for {
				nl := bytes.IndexByte(raw[searchOffset:], '\n')
				if nl < 0 {
					searchOffset = len(raw)
					break
				}
				lineEnd := searchOffset + nl
				lineStart := scanOffset
				scanOffset = lineEnd + 1
				searchOffset = scanOffset
				if err := processLine(lineStart, lineEnd); err != nil {
					return raw, err
				}
			}
			if sawTerminal {
				return raw, nil
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return raw, nil
			}
			return raw, readErr
		}
	}
}

func (s *OpenAIGatewayService) extractPartialOpenAIVideoTurnUsage(c *gin.Context, rawBody []byte, observeWhenUnbilled bool) (OpenAIUsage, string, bool) {
	if len(rawBody) == 0 {
		return OpenAIUsage{}, "", false
	}
	turnObserver := &upstreamResponseModelObserver{}
	if bodyHasSSEFraming(rawBody) {
		bodyText := unsafe.String(unsafe.SliceData(rawBody), len(rawBody))
		observeOpenAISSEBody(turnObserver, bodyText)
		_, usage, ok := s.extractAuthoritativeOpenAIVideoSSEUsage(bodyText)
		billable := ok && openAIUsageHasBillableTokens(usage)
		if billable || observeWhenUnbilled {
			if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
				observeOpenAISSEBody(observer, bodyText)
			}
		}
		if billable {
			return usage, turnObserver.ServiceTier(), true
		}
		return OpenAIUsage{}, turnObserver.ServiceTier(), false
	}
	if usage, ok := extractOpenAIUsageFromJSONBytes(rawBody); ok && openAIUsageHasBillableTokens(usage) {
		evType := strings.TrimSpace(gjson.GetBytes(rawBody, "type").String())
		turnObserver.ObserveOpenAI(rawBody, evType)
		if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
			observer.ObserveOpenAI(rawBody, evType)
		}
		return usage, turnObserver.ServiceTier(), true
	}
	if observeWhenUnbilled && gjson.ValidBytes(rawBody) {
		evType := strings.TrimSpace(gjson.GetBytes(rawBody, "type").String())
		if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
			observer.ObserveOpenAI(rawBody, evType)
		}
	}
	return OpenAIUsage{}, "", false
}

func (s *OpenAIGatewayService) extractAuthoritativeOpenAIVideoSSEUsage(bodyText string) ([]byte, OpenAIUsage, bool) {
	var usage OpenAIUsage
	var mergedRaw []byte
	forEachOpenAISSEFrame(bodyText, func(eventType string, data []byte) {
		s.parseSSEUsageBytesWithType(data, eventType, &usage)
		rawObj, hasObj := extractRawOpenAIUsageJSONObject(data)
		if !hasObj {
			return
		}
		if openAIStreamEventTypeIsTerminal(effectiveOpenAISSEEventType(data, eventType)) {
			if parsed, ok := extractOpenAIUsageFromJSONBytes(data); ok && openAIUsageHasTokens(&parsed) {
				mergedRaw = append(mergedRaw[:0], rawObj...)
				return
			}
			if len(mergedRaw) == 0 {
				mergedRaw = append(mergedRaw[:0], rawObj...)
			}
			return
		}
		mergedRaw = mergeRawOpenAIUsageJSONNonZero(mergedRaw, rawObj, 0)
	})
	if !openAIUsageHasBillableTokens(usage) {
		return nil, OpenAIUsage{}, false
	}
	return mergedRaw, usage, true
}

func extractRawOpenAIUsageJSONObject(data []byte) ([]byte, bool) {
	if len(data) == 0 || !bytes.Contains(data, []byte(`"usage"`)) || !gjson.ValidBytes(data) {
		return nil, false
	}
	for _, path := range []string{"usage", "response.usage", "data.usage", "data.response.usage"} {
		res := gjson.GetBytes(data, path)
		if res.IsObject() {
			return []byte(res.Raw), true
		}
	}
	return nil, false
}

func mergeRawOpenAIUsageJSONNonZero(dst []byte, srcObj []byte, depth int) []byte {
	if len(dst) == 0 {
		return append([]byte(nil), srcObj...)
	}
	if depth >= 8 {
		return dst
	}
	parsed := gjson.ParseBytes(srcObj)
	if !parsed.IsObject() {
		return dst
	}
	out := dst
	parsed.ForEach(func(key, val gjson.Result) bool {
		name := strings.TrimSpace(key.String())
		if name == "" || strings.ContainsAny(name, ".\\") {
			return true
		}
		switch {
		case val.Type == gjson.Number && val.Float() > 0:
			if patched, err := sjson.SetRawBytes(out, name, []byte(val.Raw)); err == nil {
				out = patched
			}
		case val.IsObject():
			existing := gjson.GetBytes(out, name)
			var sub []byte
			if existing.IsObject() {
				sub = mergeRawOpenAIUsageJSONNonZero([]byte(existing.Raw), []byte(val.Raw), depth+1)
			} else {
				sub = []byte(val.Raw)
			}
			if patched, err := sjson.SetRawBytes(out, name, sub); err == nil {
				out = patched
			}
		}
		return true
	})
	return out
}

func (s *OpenAIGatewayService) extractOpenAIVideoTurnResponseJSON(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	rawBody []byte,
	mappedModel string,
	priorUsage *OpenAIUsage,
	observeWhenUnbilled bool,
) ([]byte, OpenAIUsage, bool, string, error) {
	turnObserver := &upstreamResponseModelObserver{}
	looksSSE := bodyHasSSEFraming(rawBody)
	if isEventStreamResponse(resp.Header) || looksSSE {
		if !looksSSE {
			if usage, usageOK := extractOpenAIUsageFromJSONBytes(rawBody); usageOK {
				evType := strings.TrimSpace(gjson.GetBytes(rawBody, "type").String())
				turnObserver.ObserveOpenAI(rawBody, evType)
				corrected := s.correctToolCallsInResponseBody(rawBody)
				if openAIUsageHasBillableTokens(usage) || openAIVideoTurnPayloadIsUsable(corrected) || observeWhenUnbilled {
					if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
						observer.ObserveOpenAI(rawBody, evType)
					}
				}
				return corrected, usage, true, turnObserver.ServiceTier(), nil
			}
		}
		bodyText := unsafe.String(unsafe.SliceData(rawBody), len(rawBody))
		observeOpenAISSEBody(turnObserver, bodyText)
		observedTier := turnObserver.ServiceTier()
		rawSSEUsageJSON, sseUsage, hasSSEUsage := s.extractAuthoritativeOpenAIVideoSSEUsage(bodyText)
		commitSSEObservation := func(hasBillable bool) {
			if hasBillable || observeWhenUnbilled {
				if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
					observeOpenAISSEBody(observer, bodyText)
				}
			}
		}
		terminalType, terminalPayload, terminalOK := extractOpenAISSETerminalEvent(bodyText)
		if terminalOK && (terminalType == "response.failed" || terminalType == "error") {
			failedUsage, hasFailedUsage := extractOpenAIUsageFromJSONBytes(terminalPayload)
			if (!hasFailedUsage || !openAIUsageHasBillableTokens(failedUsage)) && hasSSEUsage {
				failedUsage = sseUsage
				hasFailedUsage = true
			}
			commitSSEObservation(hasFailedUsage && openAIUsageHasBillableTokens(failedUsage))
			if hit, code, cyberMsg := detectOpenAICyberPolicy(terminalPayload); hit {
				inTok := failedUsage.InputTokens
				outTok := failedUsage.OutputTokens
				if priorUsage != nil {
					inTok += priorUsage.InputTokens
					outTok += priorUsage.OutputTokens
				}
				MarkOpsCyberPolicy(c, CyberPolicyMark{
					Code:           code,
					Message:        cyberMsg,
					Body:           truncateString(string(terminalPayload), 4096),
					UpstreamStatus: resp.StatusCode,
					UpstreamInTok:  inTok,
					UpstreamOutTok: outTok,
				})
				setOpsUpstreamError(c, http.StatusBadRequest, cyberMsg, truncateString(string(terminalPayload), 2048))
				if c != nil && (c.Request == nil || c.Request.Context().Err() == nil) && c.Writer != nil && !c.Writer.Written() {
					responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
					c.Writer.Header().Set("Content-Type", "application/json")
					msg := cyberMsg
					if msg == "" {
						msg = "Request blocked by content policy"
					}
					MarkResponseCommitted(c)
					c.JSON(http.StatusBadRequest, gin.H{
						"error": gin.H{
							"type":    "invalid_request_error",
							"code":    code,
							"message": msg,
						},
					})
				}
				return nil, failedUsage, hasFailedUsage, observedTier, openaivideo.NewPostUploadStatusError(http.StatusBadRequest)
			}
			msg := extractOpenAISSEErrorMessage(terminalPayload)
			if failoverErr := s.nonStreamingTerminalFailureFailover(c, resp, account, false, terminalType, terminalPayload, msg, mappedModel); failoverErr != nil {
				return nil, failedUsage, hasFailedUsage, observedTier, openaivideo.NewPostUploadStatusError(failoverErr.StatusCode)
			}
			return nil, failedUsage, hasFailedUsage, observedTier, openaivideo.NewPostUploadStatusError(http.StatusBadGateway)
		}
		finalResponse, ok := extractCodexFinalResponse(bodyText)
		if !ok && terminalOK {
			finalResponse, ok = extractOpenAINonCompletedTerminalResponse(terminalType, terminalPayload)
		}
		if !ok {
			commitSSEObservation(hasSSEUsage && openAIUsageHasBillableTokens(sseUsage))
			return nil, sseUsage, hasSSEUsage, observedTier, openaivideo.NewPostUploadStatusError(http.StatusBadGateway)
		}
		termUsage, hasTermUsage := extractOpenAIUsageFromJSONBytes(finalResponse)
		if (!hasTermUsage || !openAIUsageHasBillableTokens(termUsage)) && hasSSEUsage {
			if len(rawSSEUsageJSON) > 0 {
				if patched, err := sjson.SetRawBytes(finalResponse, "usage", rawSSEUsageJSON); err == nil {
					finalResponse = patched
				}
			}
		}
		if len(gjson.GetBytes(finalResponse, "output").Array()) == 0 {
			if outputJSON, reconstructed := reconstructResponseOutputFromSSE(bodyText); reconstructed {
				if patched, err := sjson.SetRawBytes(finalResponse, "output", outputJSON); err == nil {
					finalResponse = patched
				}
			}
		}
		corrected := s.correctToolCallsInResponseBody(finalResponse)
		turnUsage, hasTurnUsage := extractOpenAIUsageFromJSONBytes(corrected)
		if (!hasTurnUsage || !openAIUsageHasBillableTokens(turnUsage)) && hasSSEUsage {
			turnUsage = sseUsage
			hasTurnUsage = true
		}
		commitSSEObservation((hasTurnUsage && openAIUsageHasBillableTokens(turnUsage)) || openAIVideoTurnPayloadIsUsable(corrected))
		return corrected, turnUsage, hasTurnUsage, observedTier, nil
	}

	if !gjson.ValidBytes(rawBody) {
		return nil, OpenAIUsage{}, false, "", openaivideo.NewPostUploadStatusError(http.StatusBadGateway)
	}
	evType := strings.TrimSpace(gjson.GetBytes(rawBody, "type").String())
	turnObserver.ObserveOpenAI(rawBody, evType)
	corrected := s.correctToolCallsInResponseBody(rawBody)
	turnUsage, hasTurnUsage := extractOpenAIUsageFromJSONBytes(corrected)
	if (hasTurnUsage && openAIUsageHasBillableTokens(turnUsage)) || openAIVideoTurnPayloadIsUsable(corrected) || observeWhenUnbilled {
		if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
			observer.ObserveOpenAI(rawBody, evType)
		}
	}
	return corrected, turnUsage, hasTurnUsage, turnObserver.ServiceTier(), nil
}

func openAIVideoTurnPayloadIsUsable(payload []byte) bool {
	if len(payload) == 0 || gjson.GetBytes(payload, "error").IsObject() {
		return false
	}
	status := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "status").String()))
	switch status {
	case "failed", "cancelled", "canceled":
		return false
	case "incomplete":
		return len(gjson.GetBytes(payload, "output").Array()) > 0 || gjson.GetBytes(payload, "incomplete_details").IsObject()
	default:
		return openAIResponsesOutputHasVisibleProduct(gjson.GetBytes(payload, "output"))
	}
}

func (s *OpenAIGatewayService) writeOpenAIVideoLocalError(
	c *gin.Context,
	status int,
	errType string,
	message string,
	cause error,
) error {
	if c != nil && c.Writer != nil && !c.Writer.Written() {
		MarkResponseCommitted(c)
		c.JSON(status, gin.H{
			"error": gin.H{
				"type":    errType,
				"message": message,
			},
		})
	}
	if cause != nil {
		return cause
	}
	return errors.New(message)
}

func (s *OpenAIGatewayService) writeOpenAIVideoPostUploadFailure(c *gin.Context, err error) error {
	if errors.Is(err, openaivideo.ErrVideoToolUnsupported) {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalModelConfiguration)
		setOpsUpstreamError(c, http.StatusUnprocessableEntity, OpenAIVideoReadToolUnsupportedMessage, "")
		return s.writeOpenAIVideoLocalError(c, http.StatusUnprocessableEntity, "invalid_request_error", OpenAIVideoReadToolUnsupportedMessage, openaivideo.ErrVideoToolUnsupported)
	}
	if modErr, ok := errors.AsType[openaivideo.ModerationError](err); ok {
		return s.writeOpenAIVideoLocalError(c, modErr.StatusCode(), "content_policy_violation", modErr.Error(), modErr)
	}
	if memErr, ok := errors.AsType[openaivideo.MemoryLimitError](err); ok {
		return s.writeOpenAIVideoLocalError(c, memErr.StatusCode(), "server_error", memErr.Error(), memErr)
	}
	if turnErr, ok := errors.AsType[openaivideo.TurnError](err); ok {
		return s.writeOpenAIVideoLocalError(c, turnErr.StatusCode(), "invalid_request_error", turnErr.Error(), turnErr)
	}
	if statusErr, ok := errors.AsType[openaivideo.UpstreamStatusError](err); ok {
		setOpsUpstreamError(c, statusErr.StatusCode(), statusErr.Error(), "")
		switch statusErr.StatusCode() {
		case http.StatusBadRequest:
			return s.writeOpenAIVideoLocalError(c, http.StatusBadRequest, "invalid_request_error", "Video upstream rejected the request", statusErr)
		case http.StatusTooManyRequests:
			return s.writeOpenAIVideoLocalError(c, http.StatusTooManyRequests, "rate_limit_error", "Upstream rate limit exceeded, please retry later", statusErr)
		case http.StatusUnprocessableEntity:
			return s.writeOpenAIVideoLocalError(c, http.StatusUnprocessableEntity, "invalid_request_error", statusErr.Error(), statusErr)
		default:
			return s.writeOpenAIVideoLocalError(c, http.StatusBadGateway, "upstream_error", "Video upstream request failed", statusErr)
		}
	}
	return s.writeOpenAIVideoLocalError(c, http.StatusBadGateway, "upstream_error", "Video upstream request failed", err)
}

func openAIUsageHasBillableTokens(u OpenAIUsage) bool {
	return u.InputTokens > 0 ||
		u.OutputTokens > 0 ||
		u.CacheReadInputTokens > 0 ||
		u.CacheCreationInputTokens > 0 ||
		u.ImageInputTokens > 0 ||
		u.ImageOutputTokens > 0
}

func accumulateOpenAIUsage(dst *OpenAIUsage, add OpenAIUsage) {
	if dst == nil {
		return
	}
	dst.InputTokens += add.InputTokens
	dst.ImageInputTokens += add.ImageInputTokens
	dst.ImageCacheReadTokens += add.ImageCacheReadTokens
	dst.OutputTokens += add.OutputTokens
	dst.CacheCreationInputTokens += add.CacheCreationInputTokens
	dst.CacheCreation5mTokens += add.CacheCreation5mTokens
	dst.CacheCreation1hTokens += add.CacheCreation1hTokens
	dst.CacheCreation30mInputTokens += add.CacheCreation30mInputTokens
	dst.CacheCreation12hInputTokens += add.CacheCreation12hInputTokens
	dst.CacheReadInputTokens += add.CacheReadInputTokens
	dst.ImageOutputTokens += add.ImageOutputTokens
	if add.cacheCreationInputTokensPresent {
		dst.cacheCreationInputTokensPresent = true
	}
}
