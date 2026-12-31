//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func captureRequestLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return &buf
}

func TestContentModerationDisabledLogLevel(t *testing.T) {
	settings := &contentModerationTestSettingRepo{values: map[string]string{SettingKeyRiskControlEnabled: "false"}}
	svc := NewContentModerationService(settings, &contentModerationTestRepo{}, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)
	logs := captureRequestLogs(t)
	decision, err := svc.Check(t.Context(), ContentModerationCheckInput{})
	require.NoError(t, err)
	require.True(t, decision.Allowed)
	require.Contains(t, logs.String(), "level=DEBUG msg=content_moderation.skip_feature_disabled")
}

func TestOpenAITokenCacheLogLevels(t *testing.T) {
	for _, tc := range []struct {
		err   error
		level string
	}{
		{context.Canceled, "DEBUG"},
		{fmt.Errorf("wrapped: %w", context.Canceled), "DEBUG"},
		{context.DeadlineExceeded, "WARN"},
		{errors.New("redis unavailable"), "WARN"},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			logs := captureRequestLogs(t)
			cache := newOpenAITokenCacheStub()
			cache.getErr, cache.setErr, cache.lockErr, cache.deleteErr = tc.err, tc.err, tc.err, tc.err
			provider := NewOpenAITokenProvider(nil, cache, nil)
			account := &Account{
				ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
				Credentials: map[string]any{"access_token": "test", "refresh_token": "test"},
			}
			token, err := provider.GetAccessToken(t.Context(), account)
			require.NoError(t, err)
			require.Equal(t, "test", token)
			provider.evictAccessToken(t.Context(), account)
			for _, event := range []string{
				"openai_token_cache_get_failed", "openai_token_lock_failed",
				"openai_token_cache_set_failed", "openai_token_provider.cache_delete_failed",
			} {
				assert.Contains(t, logs.String(), fmt.Sprintf("level=%s msg=%s account_id=42 error=%q", tc.level, event, tc.err.Error()))
			}
		})
	}
}

type lastUsedLogRepo struct {
	AccountRepository
	err   error
	calls int
}

func (r *lastUsedLogRepo) BatchUpdateLastUsed(_ context.Context, _ map[int64]time.Time) error {
	r.calls++
	return r.err
}

func TestDeferredLastUsedLogs(t *testing.T) {
	previous := log.Writer()
	t.Cleanup(func() { log.SetOutput(previous) })
	var logs bytes.Buffer
	log.SetOutput(&logs)
	repo := &lastUsedLogRepo{err: errors.New("write failed")}
	svc := NewDeferredService(repo, nil, time.Minute)
	svc.ScheduleLastUsedUpdate(42)
	svc.flushLastUsed()
	require.Contains(t, logs.String(), "BatchUpdateLastUsed failed (1 accounts): write failed")
	logs.Reset()
	repo.err = nil
	svc.flushLastUsed()
	require.Equal(t, 2, repo.calls)
	require.Empty(t, logs.String())
}
