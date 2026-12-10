package service

import (
	"bytes"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Codex keeps the catalog returned by GET /models together with its ETag. On
// every Responses WebSocket turn it compares that ETag with the x-models-etag
// header carried by the codex.response.metadata event, and downloads the whole
// catalog again whenever the two differ.
//
// Upstream reports the ETag of its own catalog, while the gateway serves a
// group-specific manifest: once group policy adjusts the manifest, its ETag no
// longer matches the upstream value and every turn triggers a full catalog
// download. The registry remembers, per group, which served ETag corresponds
// to each upstream catalog ETag so the metadata event can be translated. When
// no mapping is known (for example after a restart, or on another instance)
// the header is removed instead, and Codex falls back to its regular catalog
// cache TTL.

const (
	codexResponseMetadataEventType = "codex.response.metadata"
	codexModelsETagHeader          = "x-models-etag"

	codexModelsETagRegistryMaxEntries = 4096
	// The Codex client caches the catalog for 300s and only renews that cache
	// when the ETag is unchanged. The served manifest also depends on group
	// configuration and schedulable accounts, none of which change the upstream
	// ETag, so a recorded mapping can go stale. Ten minutes keeps the per-turn
	// full download away (at most one refresh per window) while bounding how
	// long a stale mapping can hide a changed catalog.
	codexModelsETagRegistryTTL = 10 * time.Minute
)

type codexModelsETagKey struct {
	groupID  int64
	upstream string
}

type codexModelsETagEntry struct {
	served     string
	recordedAt time.Time
}

// codexModelsETagRegistry maps (group, upstream catalog ETag) to the ETag of the
// manifest the gateway served for that group. It is bounded and entries expire,
// so a stale mapping can only ever cause a fallback to the client's cache TTL.
type codexModelsETagRegistry struct {
	mu         sync.Mutex
	entries    map[codexModelsETagKey]codexModelsETagEntry
	maxEntries int
	ttl        time.Duration
}

func newCodexModelsETagRegistry(maxEntries int, ttl time.Duration) *codexModelsETagRegistry {
	return &codexModelsETagRegistry{
		entries:    make(map[codexModelsETagKey]codexModelsETagEntry),
		maxEntries: maxEntries,
		ttl:        ttl,
	}
}

var codexModelsETags = newCodexModelsETagRegistry(codexModelsETagRegistryMaxEntries, codexModelsETagRegistryTTL)

// normalizeCodexModelsETag returns the opaque part of an entity tag so weak and
// strong forms, with or without quotes, compare equal.
func normalizeCodexModelsETag(etag string) string {
	etag = strings.TrimSpace(etag)
	if len(etag) >= 2 && strings.EqualFold(etag[:2], "W/") {
		etag = strings.TrimSpace(etag[2:])
	}
	if len(etag) >= 2 && etag[0] == '"' && etag[len(etag)-1] == '"' {
		etag = etag[1 : len(etag)-1]
	}
	return etag
}

func (r *codexModelsETagRegistry) record(groupID int64, upstreamETags []string, served string, now time.Time) {
	served = strings.TrimSpace(served)
	if r == nil || groupID <= 0 || served == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, upstream := range upstreamETags {
		upstream = normalizeCodexModelsETag(upstream)
		if upstream == "" {
			continue
		}
		r.entries[codexModelsETagKey{groupID: groupID, upstream: upstream}] = codexModelsETagEntry{served: served, recordedAt: now}
	}
	r.evictLocked(now)
}

// clearGroup drops every mapping of a group.
func (r *codexModelsETagRegistry) clearGroup(groupID int64) {
	if r == nil || groupID <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.entries {
		if key.groupID == groupID {
			delete(r.entries, key)
		}
	}
}

func (r *codexModelsETagRegistry) lookup(groupID int64, upstream string, now time.Time) (string, bool) {
	upstream = normalizeCodexModelsETag(upstream)
	if r == nil || groupID <= 0 || upstream == "" {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := codexModelsETagKey{groupID: groupID, upstream: upstream}
	entry, ok := r.entries[key]
	if !ok {
		return "", false
	}
	if r.ttl > 0 && now.Sub(entry.recordedAt) > r.ttl {
		delete(r.entries, key)
		return "", false
	}
	return entry.served, true
}

func (r *codexModelsETagRegistry) evictLocked(now time.Time) {
	if r.maxEntries <= 0 || len(r.entries) <= r.maxEntries {
		return
	}
	if r.ttl > 0 {
		for key, entry := range r.entries {
			if now.Sub(entry.recordedAt) > r.ttl {
				delete(r.entries, key)
			}
		}
	}
	for len(r.entries) > r.maxEntries {
		var oldestKey codexModelsETagKey
		var oldest time.Time
		first := true
		for key, entry := range r.entries {
			if first || entry.recordedAt.Before(oldest) {
				oldestKey, oldest, first = key, entry.recordedAt, false
			}
		}
		delete(r.entries, oldestKey)
	}
}

// upstreamCatalogETags lists the upstream catalog ETags a manifest was built
// from. Manifests generated locally have none.
func (r *OpenAIModelsResponse) upstreamCatalogETags() []string {
	if r == nil {
		return nil
	}
	if len(r.sourceETags) > 0 {
		return r.sourceETags
	}
	if strings.TrimSpace(r.upstreamETag) != "" {
		return []string{r.upstreamETag}
	}
	return nil
}

// RecordCodexModelsManifestETag remembers which ETag a group's Codex manifest
// was served with for every upstream catalog ETag it was derived from. The
// mapping lets codex.response.metadata events carry an ETag the client
// recognizes. Verbatim manifests are recorded too, so their ETag is kept.
// A manifest without any upstream ETag (for example one built from group
// configuration alone) invalidates the group's earlier mappings: they describe
// a catalog the group no longer serves, so later metadata events lose the
// header instead of reporting a stale ETag.
func (s *OpenAIGatewayService) RecordCodexModelsManifestETag(groupID int64, manifest *OpenAIModelsResponse) {
	if manifest == nil {
		return
	}
	upstreamETags := manifest.upstreamCatalogETags()
	if len(upstreamETags) == 0 {
		codexModelsETags.clearGroup(groupID)
		return
	}
	codexModelsETags.record(groupID, upstreamETags, manifest.ETag, time.Now())
}

// rewriteCodexResponseMetadataModelsETag translates the x-models-etag header of
// a codex.response.metadata event into the ETag the gateway served for the
// group, or removes it when no mapping is known. Other messages are returned
// unchanged.
func rewriteCodexResponseMetadataModelsETag(groupID int64, message []byte) []byte {
	return rewriteCodexResponseMetadataModelsETagWith(codexModelsETags, groupID, message, time.Now())
}

func rewriteCodexResponseMetadataModelsETagWith(registry *codexModelsETagRegistry, groupID int64, message []byte, now time.Time) []byte {
	if len(message) == 0 || !bytes.Contains(message, []byte(codexResponseMetadataEventType)) {
		return message
	}
	if gjson.GetBytes(message, "type").String() != codexResponseMetadataEventType {
		return message
	}
	headers := gjson.GetBytes(message, "headers")
	if !headers.IsObject() {
		return message
	}
	var headerKey string
	var upstream gjson.Result
	headers.ForEach(func(key, value gjson.Result) bool {
		if strings.EqualFold(strings.TrimSpace(key.String()), codexModelsETagHeader) {
			headerKey, upstream = key.String(), value
			return false
		}
		return true
	})
	if headerKey == "" {
		return message
	}
	path := "headers." + escapeCodexMetadataHeaderPath(headerKey)
	upstreamValue := upstream.String()
	if upstream.IsArray() {
		upstreamValue = upstream.Get("0").String()
	}
	if served, ok := registry.lookup(groupID, upstreamValue, now); ok {
		if upstream.Type == gjson.String && upstreamValue == served {
			return message
		}
		if updated, err := sjson.SetBytes(message, path, served); err == nil {
			return updated
		}
		return message
	}
	if updated, err := sjson.DeleteBytes(message, path); err == nil {
		return updated
	}
	return message
}

var codexMetadataHeaderPathEscaper = strings.NewReplacer(
	`\`, `\\`, `.`, `\.`, `*`, `\*`, `?`, `\?`, `|`, `\|`,
	`#`, `\#`, `@`, `\@`, `!`, `\!`, `:`, `\:`,
)

// escapeCodexMetadataHeaderPath escapes gjson/sjson path syntax in a header name.
func escapeCodexMetadataHeaderPath(key string) string {
	return codexMetadataHeaderPathEscaper.Replace(key)
}
