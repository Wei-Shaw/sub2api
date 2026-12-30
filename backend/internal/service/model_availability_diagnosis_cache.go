package service

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"golang.org/x/sync/singleflight"
)

const (
	// defaultModelAvailabilityDiagnosisCacheTTL bounds how stale a cached
	// "no available accounts" diagnosis may be. The diagnosis is read-only and
	// only chooses between 404 and 503, so a short TTL is safe: it keeps a
	// client retry storm from issuing one accounts-table query per request
	// (#5010) while a configuration fix becomes visible again within seconds.
	defaultModelAvailabilityDiagnosisCacheTTL = 5 * time.Second
	// modelAvailabilityDiagnosisCacheMaxEntries bounds memory even when
	// arbitrary, attacker-controlled model names reach the diagnosis path.
	modelAvailabilityDiagnosisCacheMaxEntries = 1024
)

// modelAvailabilityDiagnosisCacheKey identifies one cached diagnosis. The
// platform, group and model are mandatory: results for different pools or
// models must never be served from the same entry. contextKey is empty for
// context-independent diagnoses; it carries the request-scoped inputs that
// the generic (Anthropic/Gemini) support check reads, so a cached result is
// never reused under a different composite-route or thinking configuration.
type modelAvailabilityDiagnosisCacheKey struct {
	platform   string
	model      string
	groupID    int64
	noGroup    bool
	grouped    bool
	contextKey string
}

func (k modelAvailabilityDiagnosisCacheKey) singleflightKey() string {
	return strings.Join([]string{
		strconv.Quote(k.platform),
		strconv.Quote(k.model),
		strconv.Quote(k.contextKey),
		strconv.FormatInt(k.groupID, 10),
		strconv.FormatBool(k.noGroup),
		strconv.FormatBool(k.grouped),
	}, "|")
}

type cachedModelAvailabilityAccountCooldown struct {
	accountID         int64
	persistedUntil    time.Time
	transientModelKey string
}

type modelAvailabilityDiagnosisSnapshot struct {
	diagnosis          ModelAvailabilityDiagnosis
	supportingAccounts []cachedModelAvailabilityAccountCooldown
	liveCooldowns      bool
}

func (s modelAvailabilityDiagnosisSnapshot) resolve(
	now time.Time,
	maxRetryAfterSeconds int,
	transientRemaining func(accountID int64, modelKey string, now time.Time) time.Duration,
) ModelAvailabilityDiagnosis {
	diag := s.diagnosis
	if !s.liveCooldowns {
		return diag
	}
	if !diag.HasModelSupport || len(s.supportingAccounts) == 0 {
		diag.RetryAfterSeconds = 0
		return diag
	}
	if now.IsZero() {
		now = time.Now()
	}
	var earliestRecovery time.Duration
	hasUncooledCandidate := false
	for _, acc := range s.supportingAccounts {
		var remaining time.Duration
		if !acc.persistedUntil.IsZero() && now.Before(acc.persistedUntil) {
			remaining = acc.persistedUntil.Sub(now)
		}
		if transientRemaining != nil && acc.transientModelKey != "" {
			if t := transientRemaining(acc.accountID, acc.transientModelKey, now); t > remaining {
				remaining = t
			}
		}
		if remaining > 0 {
			if earliestRecovery == 0 || remaining < earliestRecovery {
				earliestRecovery = remaining
			}
		} else {
			hasUncooledCandidate = true
		}
	}
	if hasUncooledCandidate {
		earliestRecovery = 0
	}
	diag.RetryAfterSeconds = ceilRetryAfterSeconds(earliestRecovery, maxRetryAfterSeconds)
	return diag
}

type modelAvailabilityDiagnosisCacheEntry struct {
	snapshot  modelAvailabilityDiagnosisSnapshot
	expiresAt time.Time
}

// modelAvailabilityDiagnosisCache is an in-process, TTL-bounded cache with
// singleflight de-duplication for the "no available accounts" diagnosis.
// Concurrent misses for the same key share one database query instead of each
// issuing its own. The zero value is ready to use.
type modelAvailabilityDiagnosisCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[modelAvailabilityDiagnosisCacheKey]modelAvailabilityDiagnosisCacheEntry
	sf      singleflight.Group
}

// getOrLoadSnapshot returns the cached snapshot for key, loading it through
// load() on a miss. load reports whether its result is cacheable: lookup
// failures must stay uncached so the caller keeps the conservative 503
// fallback and the next request retries the database.
func (c *modelAvailabilityDiagnosisCache) getOrLoadSnapshot(
	key modelAvailabilityDiagnosisCacheKey,
	load func() (modelAvailabilityDiagnosisSnapshot, bool),
) modelAvailabilityDiagnosisSnapshot {
	if load == nil {
		return modelAvailabilityDiagnosisSnapshot{
			diagnosis: ModelAvailabilityDiagnosis{HasAccountsInPool: true, HasModelSupport: true},
		}
	}
	if c == nil {
		snapshot, _ := load()
		return snapshot
	}
	if snapshot, ok := c.getSnapshot(key, time.Now()); ok {
		return snapshot
	}
	value, _, _ := c.sf.Do(key.singleflightKey(), func() (any, error) {
		now := time.Now()
		if snapshot, ok := c.getSnapshot(key, now); ok {
			return snapshot, nil
		}
		snapshot, cacheable := load()
		if cacheable {
			c.setSnapshot(key, snapshot, now)
		}
		return snapshot, nil
	})
	if snapshot, ok := value.(modelAvailabilityDiagnosisSnapshot); ok {
		return snapshot
	}
	snapshot, _ := load()
	return snapshot
}

func (c *modelAvailabilityDiagnosisCache) getSnapshot(key modelAvailabilityDiagnosisCacheKey, now time.Time) (modelAvailabilityDiagnosisSnapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return modelAvailabilityDiagnosisSnapshot{}, false
	}
	if !now.Before(entry.expiresAt) {
		delete(c.entries, key)
		return modelAvailabilityDiagnosisSnapshot{}, false
	}
	return entry.snapshot, true
}

func (c *modelAvailabilityDiagnosisCache) set(key modelAvailabilityDiagnosisCacheKey, diagnosis ModelAvailabilityDiagnosis, now time.Time) {
	c.setSnapshot(key, modelAvailabilityDiagnosisSnapshot{diagnosis: diagnosis}, now)
}

func (c *modelAvailabilityDiagnosisCache) setSnapshot(key modelAvailabilityDiagnosisCacheKey, snapshot modelAvailabilityDiagnosisSnapshot, now time.Time) {
	ttl := c.ttl
	if ttl <= 0 {
		ttl = defaultModelAvailabilityDiagnosisCacheTTL
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[modelAvailabilityDiagnosisCacheKey]modelAvailabilityDiagnosisCacheEntry)
	}
	if len(c.entries) >= modelAvailabilityDiagnosisCacheMaxEntries {
		for cachedKey, entry := range c.entries {
			if !now.Before(entry.expiresAt) {
				delete(c.entries, cachedKey)
			}
		}
	}
	if len(c.entries) >= modelAvailabilityDiagnosisCacheMaxEntries {
		var oldestKey modelAvailabilityDiagnosisCacheKey
		var oldest time.Time
		found := false
		for cachedKey, entry := range c.entries {
			if !found || entry.expiresAt.Before(oldest) {
				oldestKey = cachedKey
				oldest = entry.expiresAt
				found = true
			}
		}
		if found {
			delete(c.entries, oldestKey)
		}
	}
	c.entries[key] = modelAvailabilityDiagnosisCacheEntry{snapshot: snapshot, expiresAt: now.Add(ttl)}
}

// modelAvailabilityDiagnosisContextKey captures the request-scoped inputs that
// GatewayService's model-support check reads. Keeping them in the cache key
// prevents a result computed under one composite route or thinking flag from
// being reused under another.
func modelAvailabilityDiagnosisContextKey(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	var b strings.Builder
	if source, ok := CompositeRouteSourceFromContext(ctx); ok {
		_, _ = b.WriteString("source=")
		_, _ = b.WriteString(source)
	}
	if model, ok := RequestedPublicModelFromContext(ctx); ok {
		_, _ = b.WriteString(";public_model=")
		_, _ = b.WriteString(model)
	}
	if required, ok := ctx.Value(ctxkey.CompositeRequiredClaimStrength).(CompositeClaimStrength); ok {
		_, _ = b.WriteString(";claim_tier=")
		_, _ = b.WriteString(strconv.Itoa(int(required)))
	}
	if enabled, ok := ThinkingEnabledFromContext(ctx); ok {
		_, _ = b.WriteString(";thinking=")
		_, _ = b.WriteString(strconv.FormatBool(enabled))
	}
	return b.String()
}

func activeCompositePoolPlatformsForDiagnosis(ctx context.Context) []string {
	candidates := CompositeCandidatePlatformsFromContext(ctx)
	if len(candidates) == 0 {
		return nil
	}
	out := make([]string, 0, len(candidates))
	for _, platform := range candidates {
		if compositePoolPlatformDenied(ctx, platform) {
			continue
		}
		out = append(out, platform)
	}
	return out
}
