package service

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	antigravityCompactionToolsMaxEntries   = 512
	antigravityCompactionToolsMaxTotalByte = 64 << 20 // 64 MiB total across cached tool schemas
	antigravityCompactionToolsMaxEntryByte = 2 << 20  // 2 MiB single tool schema cap
	antigravityCompactionToolsTTL          = 30 * time.Minute
	antigravityCompactionToolConfigNone    = `{"functionCallingConfig":{"mode":"NONE"}}`
)

type antigravityCompactionToolsKey struct {
	projectID string
	apiKeyID  int64
	model     string
	sessionID string
}

type antigravityCompactionToolsEntry struct {
	key       antigravityCompactionToolsKey
	toolsRaw  []byte
	expiresAt time.Time
}

// antigravityCompactionToolsCache remembers the last cleaned Gemini tools array
// per (project, apiKey, model, session) so local compaction turns that omit
// tools can restore the exact tool prefix with functionCallingConfig.mode=NONE
// and preserve Gemini implicit prompt caching without allowing tool calls.
type antigravityCompactionToolsCache struct {
	mu            sync.Mutex
	maxEntries    int
	maxTotalBytes int
	maxEntryBytes int
	ttl           time.Duration
	now           func() time.Time
	totalBytes    int
	entries       map[antigravityCompactionToolsKey]*list.Element
	lru           *list.List
}

func newAntigravityCompactionToolsCache(maxEntries, maxTotalBytes, maxEntryBytes int, ttl time.Duration) *antigravityCompactionToolsCache {
	return &antigravityCompactionToolsCache{
		maxEntries:    maxEntries,
		maxTotalBytes: maxTotalBytes,
		maxEntryBytes: maxEntryBytes,
		ttl:           ttl,
		now:           time.Now,
		entries:       make(map[antigravityCompactionToolsKey]*list.Element),
		lru:           list.New(),
	}
}

var defaultAntigravityCompactionToolsCache = newAntigravityCompactionToolsCache(
	antigravityCompactionToolsMaxEntries,
	antigravityCompactionToolsMaxTotalByte,
	antigravityCompactionToolsMaxEntryByte,
	antigravityCompactionToolsTTL,
)

func (c *antigravityCompactionToolsCache) Store(key antigravityCompactionToolsKey, toolsRaw []byte) {
	if c == nil || key.sessionID == "" || len(toolsRaw) == 0 || len(toolsRaw) > c.maxEntryBytes {
		return
	}
	copied := make([]byte, len(toolsRaw))
	copy(copied, toolsRaw)

	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	c.evictExpiredLocked(now)

	if elem, ok := c.entries[key]; ok {
		entry, ok := elem.Value.(*antigravityCompactionToolsEntry)
		if !ok {
			c.removeElementLocked(elem)
			return
		}
		c.totalBytes -= len(entry.toolsRaw)
		entry.toolsRaw = copied
		entry.expiresAt = now.Add(c.ttl)
		c.totalBytes += len(copied)
		c.lru.MoveToFront(elem)
	} else {
		entry := &antigravityCompactionToolsEntry{
			key:       key,
			toolsRaw:  copied,
			expiresAt: now.Add(c.ttl),
		}
		elem := c.lru.PushFront(entry)
		c.entries[key] = elem
		c.totalBytes += len(copied)
	}

	for len(c.entries) > c.maxEntries || c.totalBytes > c.maxTotalBytes {
		tail := c.lru.Back()
		if tail == nil {
			break
		}
		c.removeElementLocked(tail)
	}
}

func (c *antigravityCompactionToolsCache) Load(key antigravityCompactionToolsKey) ([]byte, bool) {
	if c == nil || key.sessionID == "" {
		return nil, false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	entry, ok := elem.Value.(*antigravityCompactionToolsEntry)
	if !ok {
		c.removeElementLocked(elem)
		return nil, false
	}
	now := c.now()
	if !now.Before(entry.expiresAt) {
		c.removeElementLocked(elem)
		return nil, false
	}
	entry.expiresAt = now.Add(c.ttl)
	c.lru.MoveToFront(elem)

	copied := make([]byte, len(entry.toolsRaw))
	copy(copied, entry.toolsRaw)
	return copied, true
}

func (c *antigravityCompactionToolsCache) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[antigravityCompactionToolsKey]*list.Element)
	c.lru = list.New()
	c.totalBytes = 0
}

func (c *antigravityCompactionToolsCache) evictExpiredLocked(now time.Time) {
	for elem := c.lru.Back(); elem != nil; {
		prev := elem.Prev()
		entry, ok := elem.Value.(*antigravityCompactionToolsEntry)
		if !ok {
			c.removeElementLocked(elem)
			elem = prev
			continue
		}
		if !now.Before(entry.expiresAt) {
			c.removeElementLocked(elem)
		}
		elem = prev
	}
}

func (c *antigravityCompactionToolsCache) removeElementLocked(elem *list.Element) {
	entry, ok := elem.Value.(*antigravityCompactionToolsEntry)
	if !ok {
		for key, mappedElem := range c.entries {
			if mappedElem == elem {
				delete(c.entries, key)
				break
			}
		}
		c.lru.Remove(elem)
		return
	}
	delete(c.entries, entry.key)
	c.totalBytes -= len(entry.toolsRaw)
	if c.totalBytes < 0 {
		c.totalBytes = 0
	}
	c.lru.Remove(elem)
}

func resolveAntigravityGeminiToolsSessionID(body []byte, sessionSeed string) string {
	if sid := strings.TrimSpace(sessionSeed); sid != "" {
		return sid
	}
	if sid := strings.TrimSpace(gjson.GetBytes(body, "sessionId").String()); sid != "" {
		return sid
	}
	contents := gjson.GetBytes(body, "contents")
	if !contents.Exists() || !contents.IsArray() {
		return ""
	}
	for _, item := range contents.Array() {
		if !strings.EqualFold(strings.TrimSpace(item.Get("role").String()), "user") {
			continue
		}
		parts := item.Get("parts")
		if !parts.Exists() || !parts.IsArray() {
			continue
		}
		var sb strings.Builder
		for _, part := range parts.Array() {
			if txt := part.Get("text").String(); txt != "" {
				if sb.Len() > 0 {
					_ = sb.WriteByte('\n')
				}
				_, _ = sb.WriteString(txt)
			}
		}
		if sb.Len() > 0 {
			h := sha256.Sum256([]byte(sb.String()))
			n := int64(binary.BigEndian.Uint64(h[:8])) & 0x7FFFFFFFFFFFFFFF
			return "-" + strconv.FormatInt(n, 10)
		}
	}
	return ""
}

func antigravityGeminiBodyHasPriorModelTurn(body []byte) bool {
	contents := gjson.GetBytes(body, "contents")
	if !contents.Exists() || !contents.IsArray() {
		return false
	}
	for _, item := range contents.Array() {
		if strings.EqualFold(strings.TrimSpace(item.Get("role").String()), "model") {
			return true
		}
	}
	return false
}

// preserveAntigravityGeminiCompactionTools caches cleaned Gemini tools for
// multi-turn sessions and restores them with toolConfig.mode=NONE when a
// continuation turn (such as Codex local context compaction) drops tools,
// avoiding full Gemini prefix-cache invalidation while guaranteeing text-only output.
func preserveAntigravityGeminiCompactionTools(
	cache *antigravityCompactionToolsCache,
	body []byte,
	projectID string,
	apiKeyID int64,
	mappedModel string,
	sessionSeed string,
) []byte {
	if cache == nil || len(body) == 0 {
		return body
	}
	sessionID := resolveAntigravityGeminiToolsSessionID(body, sessionSeed)
	if sessionID == "" {
		return body
	}
	key := antigravityCompactionToolsKey{
		projectID: strings.TrimSpace(projectID),
		apiKeyID:  apiKeyID,
		model:     strings.ToLower(strings.TrimSpace(mappedModel)),
		sessionID: sessionID,
	}

	toolsRes := gjson.GetBytes(body, "tools")
	if toolsRes.Exists() && toolsRes.IsArray() && len(toolsRes.Array()) > 0 {
		cache.Store(key, []byte(toolsRes.Raw))
		return body
	}

	if gjson.GetBytes(body, "toolConfig").Exists() || gjson.GetBytes(body, "tool_config").Exists() {
		return body
	}
	if !antigravityGeminiBodyHasPriorModelTurn(body) {
		return body
	}
	cachedTools, ok := cache.Load(key)
	if !ok || len(cachedTools) == 0 {
		return body
	}

	updated, err := sjson.SetRawBytes(body, "tools", cachedTools)
	if err != nil {
		return body
	}
	updated, err = sjson.SetRawBytes(updated, "toolConfig", []byte(antigravityCompactionToolConfigNone))
	if err != nil {
		return body
	}
	return updated
}
