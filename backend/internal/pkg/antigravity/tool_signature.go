package antigravity

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
)

const (
	toolSignatureMarker     = "__ts_"
	toolSignatureKeyHexLen  = 16
	toolSignatureStoreLimit = 65536
)

type toolSignatureStore struct {
	mu      sync.RWMutex
	limit   int
	entries map[string]string
	order   []string
}

func newToolSignatureStore(limit int) *toolSignatureStore {
	return &toolSignatureStore{
		limit:   limit,
		entries: make(map[string]string),
	}
}

func (s *toolSignatureStore) put(sig string) string {
	sum := sha256.Sum256([]byte(sig))
	key := hex.EncodeToString(sum[:toolSignatureKeyHexLen/2])

	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.entries[key]; ok && existing == sig {
		return key
	}
	if len(s.entries) >= s.limit && len(s.order) > 0 {
		evict := max(1, s.limit/4)
		if evict > len(s.order) {
			evict = len(s.order)
		}
		for _, oldKey := range s.order[:evict] {
			delete(s.entries, oldKey)
		}
		s.order = append([]string(nil), s.order[evict:]...)
	}
	if _, existed := s.entries[key]; !existed {
		s.order = append(s.order, key)
	}
	s.entries[key] = sig
	return key
}

func (s *toolSignatureStore) get(key string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.entries[key]
}

var defaultToolSignatureStore = newToolSignatureStore(toolSignatureStoreLimit)

// EncodeToolUseIDWithSignature carries a Gemini thoughtSignature as a short
// reference on the Anthropic tool_use.id so the emitted tool_use block stays
// strictly compliant with Anthropic's schema (which rejects tool_use.signature
// with 400 "Extra inputs are not permitted"). The encoded ID contains only
// [A-Za-z0-9_-] and adds 21 bytes regardless of signature size.
func EncodeToolUseIDWithSignature(toolID, signature string) string {
	origID, _ := splitToolSignatureID(toolID)
	if origID == "" {
		origID = toolID
	}
	if signature == "" || signature == DummyThoughtSignature {
		return origID
	}
	key := defaultToolSignatureStore.put(signature)
	return origID + toolSignatureMarker + key
}

// DecodeToolUseIDSignature strips any __ts_<key> reference from a tool_use or
// tool_result ID and looks up the corresponding thoughtSignature. When the ID
// carries no reference or the cache entry was evicted, signature is empty.
func DecodeToolUseIDSignature(toolID string) (origID, signature string) {
	base, key := splitToolSignatureID(toolID)
	if key == "" {
		return toolID, ""
	}
	return base, defaultToolSignatureStore.get(key)
}

func splitToolSignatureID(toolID string) (base, key string) {
	idx := strings.LastIndex(toolID, toolSignatureMarker)
	if idx <= 0 {
		return toolID, ""
	}
	suffix := toolID[idx+len(toolSignatureMarker):]
	if len(suffix) != toolSignatureKeyHexLen {
		return toolID, ""
	}
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return toolID, ""
		}
	}
	return toolID[:idx], suffix
}
