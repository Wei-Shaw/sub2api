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

func (s *GatewayService) thinkingSessionEnabled(ctx context.Context, account *Account) bool {
	if s.settingService == nil {
		return false
	}
	settings, err := s.settingService.GetRectifierSettings(ctx)
	if err != nil || !settings.Enabled || !settings.ThinkingSessionEnabled {
		return false
	}
	if account.Type == AccountTypeAPIKey {
		return settings.APIKeySignatureEnabled
	}
	return settings.ThinkingSignatureEnabled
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
