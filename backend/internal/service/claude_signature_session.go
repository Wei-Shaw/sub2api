package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// ClaudeSignatureSessionCache stores the fingerprint of the last rejected thinking
// block for which the normal thinking-only retry was accepted.
type ClaudeSignatureSessionCache interface {
	GetRejectedThinkingBlock(ctx context.Context, key string) (string, error)
	SetRejectedThinkingBlock(ctx context.Context, key, fingerprint string, ttl time.Duration) error
}

var invalidThinkingSignaturePath = regexp.MustCompile("(?i)^(messages\\.[0-9]+\\.content\\.[0-9]+):\\s*invalid `?signature`? in `?thinking`? block\\b")

func claudeSignatureSessionKey(c *gin.Context, metadataUserID string, sc *SessionContext, account *Account, model string) string {
	if account.Platform != PlatformAnthropic || !ShouldRectifyThinkingSignatureError(model) ||
		sc == nil || sc.APIKeyID <= 0 {
		return ""
	}
	session := ClaudeCodeSessionIDFromHeader(c)
	if session == "" {
		if uid := ParseMetadataUserID(metadataUserID); uid != nil {
			session = sanitizeSessionID(uid.SessionID)
		}
	}
	if session == "" {
		return ""
	}
	return fmt.Sprintf("%d:%d:%x:%x", sc.APIKeyID, account.ID, sha256.Sum256([]byte(model)), sha256.Sum256([]byte(session)))
}

func rememberRejectedThinking(ctx context.Context, cache ClaudeSignatureSessionCache, key string, wireBody, errorBody []byte) {
	match := invalidThinkingSignaturePath.FindStringSubmatch(extractUpstreamErrorMessage(errorBody))
	if len(match) == 0 {
		return
	}
	fingerprint := thinkingBlockFingerprint(gjson.GetBytes(wireBody, match[1]))
	if fingerprint != "" {
		if err := cache.SetRejectedThinkingBlock(ctx, key, fingerprint, time.Hour); err != nil {
			slog.Debug("claude_signature_session_cache_write_failed", "error", err)
		}
	}
}

// Cache only the preflight decision. The 400 retry path and admin reads still
// load the full settings, including custom signature patterns.
type thinkingSessionPolicy struct {
	apiKey    bool
	oauth     bool
	expiresAt time.Time
}

func (s *SettingService) cacheThinkingSessionPolicy(settings *RectifierSettings) *thinkingSessionPolicy {
	policy := &thinkingSessionPolicy{expiresAt: time.Now().Add(time.Minute)}
	if settings.Enabled && settings.ThinkingSessionEnabled {
		policy.apiKey = settings.APIKeySignatureEnabled
		policy.oauth = settings.ThinkingSignatureEnabled
	}
	s.thinkingSessionPolicy.Store(policy)
	return policy
}

func (s *SettingService) getThinkingSessionPolicy(ctx context.Context) *thinkingSessionPolicy {
	if p := s.thinkingSessionPolicy.Load(); p != nil && time.Now().Before(p.expiresAt) {
		return p
	}
	s.thinkingSessionMu.Lock()
	defer s.thinkingSessionMu.Unlock()
	if p := s.thinkingSessionPolicy.Load(); p != nil && time.Now().Before(p.expiresAt) {
		return p
	}

	// A canceled request must not disable preflight for other sessions.
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	settings, err := s.GetRectifierSettings(dbCtx)
	if err != nil {
		// Skip optional rewrites on read failure and retry after a short backoff.
		policy := &thinkingSessionPolicy{expiresAt: time.Now().Add(5 * time.Second)}
		s.thinkingSessionPolicy.Store(policy)
		return policy
	}
	return s.cacheThinkingSessionPolicy(settings)
}

func (s *GatewayService) thinkingSessionEnabled(ctx context.Context, account *Account) bool {
	if s.settingService == nil {
		return false
	}
	policy := s.settingService.getThinkingSessionPolicy(ctx)
	if account.Type == AccountTypeAPIKey {
		return policy.apiKey
	}
	return policy.oauth
}

func thinkingBlockFingerprint(block gjson.Result) string {
	if block.Get("type").Str != "thinking" {
		return ""
	}
	signature := block.Get("signature")
	if signature.Type != gjson.String || signature.Str == "" {
		return ""
	}
	// Include the text so a client that restores the original signed content
	// can resume thinking even when the signature itself is unchanged.
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s%s", len(signature.Str), signature.Str, block.Get("thinking").Str)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func historyContainsRejectedThinking(body []byte, fingerprint string) bool {
	found := false
	gjson.GetBytes(body, "messages").ForEach(func(_, msg gjson.Result) bool {
		if msg.Get("role").Str == "assistant" {
			msg.Get("content").ForEach(func(_, block gjson.Result) bool {
				found = thinkingBlockFingerprint(block) == fingerprint
				return !found
			})
		}
		return !found
	})
	return found
}
