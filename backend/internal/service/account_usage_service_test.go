package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type accountUsageCodexProbeRepo struct {
	stubOpenAIAccountRepo
	updateExtraCh chan map[string]any
	rateLimitCh   chan time.Time
}

func (r *accountUsageCodexProbeRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	if r.updateExtraCh != nil {
		copied := make(map[string]any, len(updates))
		for k, v := range updates {
			copied[k] = v
		}
		r.updateExtraCh <- copied
	}
	return nil
}

func (r *accountUsageCodexProbeRepo) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	if r.rateLimitCh != nil {
		r.rateLimitCh <- resetAt
	}
	return nil
}

func TestShouldRefreshOpenAICodexSnapshot(t *testing.T) {
	t.Parallel()

	rateLimitedUntil := time.Now().Add(5 * time.Minute)
	now := time.Now()
	usage := &UsageInfo{
		FiveHour: &UsageProgress{Utilization: 0},
		SevenDay: &UsageProgress{Utilization: 0},
	}

	if !shouldRefreshOpenAICodexSnapshot(&Account{RateLimitResetAt: &rateLimitedUntil}, usage, now) {
		t.Fatal("expected rate-limited account to force codex snapshot refresh")
	}

	if shouldRefreshOpenAICodexSnapshot(&Account{}, usage, now) {
		t.Fatal("expected complete non-rate-limited usage to skip codex snapshot refresh")
	}

	if !shouldRefreshOpenAICodexSnapshot(&Account{}, &UsageInfo{FiveHour: nil, SevenDay: &UsageProgress{}}, now) {
		t.Fatal("expected missing 5h snapshot to require refresh")
	}

	staleAt := now.Add(-(openAIProbeCacheTTL + time.Minute)).Format(time.RFC3339)
	if !shouldRefreshOpenAICodexSnapshot(&Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra: map[string]any{
			"openai_oauth_responses_websockets_v2_enabled": true,
			"codex_usage_updated_at":                       staleAt,
		},
	}, usage, now) {
		t.Fatal("expected stale ws snapshot to trigger refresh")
	}
}

// TestShouldRefreshOpenAICodexSnapshot_SparkShadowIgnoresWSv2 外审第9轮 P1:spark 影子用量走
// QueryUsage(/wham/usage,与 WSv2 无关),staleness 不得被 WSv2 门控,否则首刷后窗口永久冻结。
func TestShouldRefreshOpenAICodexSnapshot_SparkShadowIgnoresWSv2(t *testing.T) {
	t.Parallel()

	now := time.Now()
	usage := &UsageInfo{
		FiveHour: &UsageProgress{Utilization: 0},
		SevenDay: &UsageProgress{Utilization: 0},
	}
	staleAt := now.Add(-(openAIProbeCacheTTL + time.Minute)).Format(time.RFC3339)
	freshAt := now.Add(-time.Minute).Format(time.RFC3339)
	parentID := int64(7001)

	// 影子无 WSv2,但首刷后窗口已存在;过期 codex_usage_updated_at 必须触发再刷新。
	shadowStale := &Account{
		Platform:        PlatformOpenAI,
		Type:            AccountTypeOAuth,
		ParentAccountID: &parentID,
		QuotaDimension:  QuotaDimensionSpark,
		Extra:           map[string]any{"codex_usage_updated_at": staleAt},
	}
	if !shouldRefreshOpenAICodexSnapshot(shadowStale, usage, now) {
		t.Fatal("expected stale spark shadow (no WSv2) to trigger refresh")
	}

	// 影子时间戳仍新鲜→不刷(TTL 生效)。
	shadowFresh := &Account{
		Platform:        PlatformOpenAI,
		Type:            AccountTypeOAuth,
		ParentAccountID: &parentID,
		QuotaDimension:  QuotaDimensionSpark,
		Extra:           map[string]any{"codex_usage_updated_at": freshAt},
	}
	if shouldRefreshOpenAICodexSnapshot(shadowFresh, usage, now) {
		t.Fatal("expected fresh spark shadow to skip refresh (TTL not elapsed)")
	}

	// 反向对照:普通账号无 WSv2 + 过期时间戳→仍不刷(WSv2 门控普通账号的 probe 刷新)。
	normalNoWS := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{"codex_usage_updated_at": staleAt},
	}
	if shouldRefreshOpenAICodexSnapshot(normalNoWS, usage, now) {
		t.Fatal("expected non-WSv2 normal account to skip codex probe refresh")
	}
}

func TestShouldProbeOpenAICodexSnapshot_CooldownAndForceIsolation(t *testing.T) {
	t.Parallel()

	svc := &AccountUsageService{cache: NewUsageCache()}
	base := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)

	// 1. Initial passive probe is allowed, then throttled for openAIProbeCacheTTL.
	if !svc.shouldProbeOpenAICodexSnapshot(101, base, false) {
		t.Fatal("expected initial non-forced probe to be allowed")
	}
	if svc.shouldProbeOpenAICodexSnapshot(101, base.Add(openAIProbeCacheTTL-time.Second), false) {
		t.Fatal("expected non-forced probe within openAIProbeCacheTTL to be throttled")
	}

	// 2. An explicit manual force refresh right after a non-forced probe is still allowed.
	forceAt := base.Add(5 * time.Second)
	if !svc.shouldProbeOpenAICodexSnapshot(101, forceAt, true) {
		t.Fatal("expected manual force probe after non-forced probe to be allowed")
	}

	// 3. Rapid repeated force=true probes within openAIForceProbeCooldown are throttled
	//    (prevents stale/buggy clients from looping synthetic upstream probes every few seconds).
	if svc.shouldProbeOpenAICodexSnapshot(101, forceAt.Add(openAIForceProbeCooldown-time.Second), true) {
		t.Fatal("expected repeated force probe within cooldown to be throttled")
	}

	// 4. Non-forced probe stays throttled relative to the force probe timestamp.
	if svc.shouldProbeOpenAICodexSnapshot(101, forceAt.Add(openAIProbeCacheTTL-time.Second), false) {
		t.Fatal("expected non-forced probe within TTL after force probe to be throttled")
	}

	// 5. After openAIForceProbeCooldown elapses, another explicit force probe is allowed.
	if !svc.shouldProbeOpenAICodexSnapshot(101, forceAt.Add(openAIForceProbeCooldown), true) {
		t.Fatal("expected force probe after cooldown to be allowed")
	}

	// 6. After openAIProbeCacheTTL elapses from the last probe, non-forced probe is allowed again.
	if !svc.shouldProbeOpenAICodexSnapshot(101, forceAt.Add(openAIForceProbeCooldown+openAIProbeCacheTTL), false) {
		t.Fatal("expected non-forced probe after TTL to be allowed")
	}
}

func TestAccountUsageService_GetOpenAIUsage_FailedForceProbeDoesNotEnterCooldown(t *testing.T) {
	t.Parallel()

	observedAt := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	svc := &AccountUsageService{cache: NewUsageCache()}
	account := &Account{
		ID:       4041,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra: map[string]any{
			"codex_7d_used_percent":  88.0,
			"codex_usage_updated_at": observedAt.Format(time.RFC3339),
		},
	}

	// First forced refresh fails locally (no access token); it must NOT hold the 30s
	// force cooldown so an immediate retry still probes and still reports the error
	// instead of silently clearing the frontend refresh-failed warning.
	first, err := svc.getOpenAIUsage(context.Background(), account, true)
	if err != nil {
		t.Fatalf("first getOpenAIUsage() error = %v", err)
	}
	if first.ErrorCode != errorCodeQuotaRefreshFailed {
		t.Fatalf("first attempt ErrorCode = %q, want %q", first.ErrorCode, errorCodeQuotaRefreshFailed)
	}

	second, err := svc.getOpenAIUsage(context.Background(), account, true)
	if err != nil {
		t.Fatalf("second getOpenAIUsage() error = %v", err)
	}
	if second.ErrorCode != errorCodeQuotaRefreshFailed {
		t.Fatalf("immediate retry after failure must not be silenced by force cooldown: got ErrorCode = %q, want %q", second.ErrorCode, errorCodeQuotaRefreshFailed)
	}
}

func TestAccountUsageService_GetOpenAIUsage_SuccessfulForceProbeEnforcesCooldown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	parentID := int64(5001)
	shadow := &Account{
		ID:              5002,
		ParentAccountID: &parentID,
		Platform:        PlatformOpenAI,
		Type:            AccountTypeOAuth,
		Status:          StatusActive,
		QuotaDimension:  QuotaDimensionSpark,
	}
	parent := &Account{
		ID:       parentID,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Status:   StatusActive,
		Credentials: map[string]any{
			"chatgpt_account_id": "org-force-cooldown",
		},
	}
	repo := &sparkShadowUsageTestRepo{
		accounts:      map[int64]*Account{parentID: parent, shadow.ID: shadow},
		updateExtraCh: make(chan map[string]any, 4),
	}
	tokens := &stubQuotaTokenCache{tokens: map[string]string{
		OpenAITokenCacheKey(parent): "fake-access-token",
	}}
	tokenProvider := NewOpenAITokenProvider(repo, tokens, nil)

	var upstreamHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"additional_rate_limits":[{"metered_feature":"codex_bengalfox","rate_limit":{"primary_window":{"used_percent":25,"reset_after_seconds":3600,"limit_window_seconds":18000},"secondary_window":{"used_percent":12,"reset_after_seconds":86400,"limit_window_seconds":604800}}}]}`))
	}))
	defer srv.Close()

	svc := &AccountUsageService{
		accountRepo:        repo,
		openAIQuotaService: NewOpenAIQuotaService(repo, nil, tokenProvider, newQuotaRedirectingFactory(srv), nil),
		cache:              NewUsageCache(),
	}

	first, err := svc.getOpenAIUsage(ctx, shadow, true)
	if err != nil {
		t.Fatalf("first getOpenAIUsage() error = %v", err)
	}
	if first.Source != "active" || first.ErrorCode != "" {
		t.Fatalf("first forced probe should succeed actively, got %#v", first)
	}
	hitsAfterFirst := upstreamHits.Load()
	if hitsAfterFirst == 0 {
		t.Fatal("expected first force probe to hit upstream")
	}

	// Immediate repeated force=true after a successful probe must be throttled by cooldown
	// without hitting upstream again.
	second, err := svc.getOpenAIUsage(ctx, shadow, true)
	if err != nil {
		t.Fatalf("second getOpenAIUsage() error = %v", err)
	}
	if second.Source != "passive" || second.ErrorCode != "" {
		t.Fatalf("throttled follow-up should return passive snapshot cleanly, got %#v", second)
	}
	if got := upstreamHits.Load(); got != hitsAfterFirst {
		t.Fatalf("expected cooldown to skip second upstream probe, got upstreamHits = %d (was %d)", got, hitsAfterFirst)
	}
}

func TestExtractOpenAICodexProbeUpdatesAccepts429WithCodexHeaders(t *testing.T) {
	t.Parallel()

	headers := make(http.Header)
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "604800")
	headers.Set("x-codex-primary-window-minutes", "10080")
	headers.Set("x-codex-secondary-used-percent", "100")
	headers.Set("x-codex-secondary-reset-after-seconds", "18000")
	headers.Set("x-codex-secondary-window-minutes", "300")

	updates, err := extractOpenAICodexProbeUpdates(&http.Response{StatusCode: http.StatusTooManyRequests, Header: headers})
	if err != nil {
		t.Fatalf("extractOpenAICodexProbeUpdates() error = %v", err)
	}
	if len(updates) == 0 {
		t.Fatal("expected codex probe updates from 429 headers")
	}
	if got := updates["codex_5h_used_percent"]; got != 100.0 {
		t.Fatalf("codex_5h_used_percent = %v, want 100", got)
	}
	if got := updates["codex_7d_used_percent"]; got != 100.0 {
		t.Fatalf("codex_7d_used_percent = %v, want 100", got)
	}
}

func TestAccountUsageService_RecoverOpenAICodexRateLimit(t *testing.T) {
	t.Parallel()
	limited, reset := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	const completed = "data: {\"type\":\"response.created\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
	for _, tc := range []struct {
		name, primary, secondary, body string
		status                         int
		wantClear, rearmed             bool
	}{
		{"available", "0", "41", completed, 200, true, false},
		{"single window", "12", "", `data: {"type":"response.done"}`, 200, true, false},
		{"newer 429", "0", "41", completed, 200, false, true},
		{"429 with fresh headers", "0", "0", completed, 429, false, false},
		{"server busy", "0", "0", completed, 503, false, false},
		{"no quota", "", "", completed, 200, false, false},
		{"weekly exhausted", "100", "0", completed, 200, false, false},
		{"short window exhausted", "0", "100", completed, 200, false, false},
		{"invalid usage", "NaN", "1", completed, 200, false, false},
		{"incomplete", "0", "1", "data: [DONE]", 200, false, false},
		{"failed stream", "0", "1", `data: {"type":"response.failed"}`, 200, false, false},
		{"error in done", "0", "1", `data: {"type":"response.done","response":{"error":{"code":"rate_limit_exceeded"}}}`, 200, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{
				ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
				RateLimitedAt: &limited, RateLimitResetAt: &reset,
			}
			repo := &quotaRecoveryRepo{cleared: !tc.rearmed}
			svc := &AccountUsageService{accountRepo: repo}
			resp := &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}
			resp.Header.Set("x-codex-primary-used-percent", tc.primary)
			resp.Header.Set("x-codex-secondary-used-percent", tc.secondary)
			updates, err := extractOpenAICodexProbeUpdates(resp)
			require.NoError(t, err)
			got := svc.recoverOpenAICodexRateLimit(context.Background(), account, resp, updates)
			if tc.wantClear || tc.rearmed {
				require.Equal(t, &ObservedRateLimit{AccountID: 42, Platform: PlatformOpenAI, AccountType: AccountTypeOAuth, LimitedAt: limited, ResetAt: reset}, repo.observed)
			} else {
				require.Nil(t, repo.observed)
			}
			if tc.wantClear {
				require.Equal(t, repo.observed, got)
			} else {
				require.Nil(t, got)
			}
		})
	}
}

func TestAccountUsageService_PersistOpenAICodexProbeSnapshotOnlyUpdatesExtra(t *testing.T) {
	t.Parallel()

	repo := &accountUsageCodexProbeRepo{
		updateExtraCh: make(chan map[string]any, 1),
		rateLimitCh:   make(chan time.Time, 1),
	}
	svc := &AccountUsageService{accountRepo: repo}
	svc.persistOpenAICodexProbeSnapshot(321, map[string]any{
		"codex_7d_used_percent": 100.0,
		"codex_7d_reset_at":     time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339),
	})

	select {
	case updates := <-repo.updateExtraCh:
		if got := updates["codex_7d_used_percent"]; got != 100.0 {
			t.Fatalf("codex_7d_used_percent = %v, want 100", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待 codex 探测快照写入 extra 超时")
	}

	select {
	case got := <-repo.rateLimitCh:
		t.Fatalf("不应将探测快照写入运行时限流状态: %v", got)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestAccountUsageService_GetOpenAIUsage_DoesNotPromoteCodexExtraToRateLimit(t *testing.T) {
	t.Parallel()

	resetAt := time.Now().Add(6 * 24 * time.Hour).UTC().Truncate(time.Second)
	repo := &accountUsageCodexProbeRepo{
		rateLimitCh: make(chan time.Time, 1),
	}
	svc := &AccountUsageService{accountRepo: repo}
	account := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra: map[string]any{
			"codex_5h_used_percent": 1.0,
			"codex_5h_reset_at":     time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339),
			"codex_7d_used_percent": 100.0,
			"codex_7d_reset_at":     resetAt.Format(time.RFC3339),
		},
	}

	usage, err := svc.getOpenAIUsage(context.Background(), account, false)
	if err != nil {
		t.Fatalf("getOpenAIUsage() error = %v", err)
	}
	if usage.SevenDay == nil || usage.SevenDay.Utilization != 100.0 {
		t.Fatalf("预期 7 天用量仍然可见，实际为 %#v", usage.SevenDay)
	}
	if account.RateLimitResetAt != nil {
		t.Fatalf("不应让已耗尽的 codex extra 改写运行时限流状态: %v", account.RateLimitResetAt)
	}
	select {
	case got := <-repo.rateLimitCh:
		t.Fatalf("不应将已耗尽的 codex extra 持久化为运行时限流状态: %v", got)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestAccountUsageService_GetOpenAIUsage_PreservesSnapshotObservationTime(t *testing.T) {
	t.Parallel()
	observedAt := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	for _, stamp := range []string{observedAt.Format(time.RFC3339), "", "invalid"} {
		t.Run(stamp, func(t *testing.T) {
			account := &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeOAuth,
				Extra: map[string]any{
					"codex_5h_used_percent":  10.0,
					"codex_7d_used_percent":  100.0,
					"codex_usage_updated_at": stamp,
				},
			}
			usage, err := (&AccountUsageService{}).getOpenAIUsage(context.Background(), account, false)
			if err != nil {
				t.Fatal(err)
			}
			if stamp == observedAt.Format(time.RFC3339) {
				if usage.UpdatedAt == nil || !usage.UpdatedAt.Equal(observedAt) {
					t.Fatalf("cached snapshot must keep its observation time %v, got %v", observedAt, usage.UpdatedAt)
				}
			} else if usage.UpdatedAt != nil {
				t.Fatalf("unknown observation time must not become the request time: %v", usage.UpdatedAt)
			}
			if usage.Source != "passive" || usage.Error != "" {
				t.Fatalf("snapshot read should be passive, not a failed refresh: %#v", usage)
			}
		})
	}
}

func TestAccountUsageService_GetOpenAIUsage_RefreshFailureKeepsCachedDataAndReportsError(t *testing.T) {
	t.Parallel()
	observedAt := time.Now().Add(-24 * time.Hour).UTC().Truncate(time.Second)
	for _, shadow := range []bool{false, true} {
		account := &Account{
			Platform: PlatformOpenAI,
			Type:     AccountTypeOAuth,
			Extra: map[string]any{
				"codex_7d_used_percent":  100.0,
				"codex_usage_updated_at": observedAt.Format(time.RFC3339),
			},
		}
		if shadow {
			parentID := int64(10)
			account.ParentAccountID = &parentID
			account.QuotaDimension = QuotaDimensionSpark
		}
		// Ordinary accounts have no token; shadow accounts have no quota service.
		// Neither case may turn a failed query into a fresh, successful snapshot.
		usage, err := (&AccountUsageService{}).getOpenAIUsage(context.Background(), account, true)
		if err != nil {
			t.Fatal(err)
		}
		if usage.ErrorCode != "quota_refresh_failed" || usage.Error == "" {
			t.Fatalf("refresh failure was hidden (shadow=%v): %#v", shadow, usage)
		}
		if usage.SevenDay == nil || usage.SevenDay.Utilization != 100 {
			t.Fatalf("last known quota should remain available: %#v", usage.SevenDay)
		}
		if usage.UpdatedAt == nil || !usage.UpdatedAt.Equal(observedAt) || usage.Source != "passive" {
			t.Fatalf("failed refresh must not advance snapshot freshness: %#v", usage)
		}
		if account.RateLimitResetAt != nil || account.Extra["codex_usage_updated_at"] != observedAt.Format(time.RFC3339) {
			t.Fatal("failed refresh must not mutate the snapshot or scheduler state")
		}
	}
}

func TestAccountUsageService_GetOpenAIUsage_RefreshFailureWithoutSnapshot(t *testing.T) {
	t.Parallel()
	svc := &AccountUsageService{usageLogRepo: &usageBatchLogRepoStub{}}
	usage, err := svc.getOpenAIUsage(context.Background(), &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if usage.ErrorCode != "quota_refresh_failed" || usage.UpdatedAt != nil {
		t.Fatalf("missing upstream quota must remain unknown after failure: %#v", usage)
	}
	for name, window := range map[string]*UsageProgress{"5h": usage.FiveHour, "7d": usage.SevenDay} {
		if window == nil || window.WindowStats == nil || !window.UtilizationUnknown {
			t.Errorf("%s should keep local stats while marking quota unknown: %#v", name, window)
		}
	}
}

func TestBuildCodexUsageProgressFromExtra_ZerosExpiredWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 16, 12, 0, 0, 0, time.UTC)

	t.Run("expired 5h window zeroes utilization", func(t *testing.T) {
		extra := map[string]any{
			"codex_5h_used_percent": 42.0,
			"codex_5h_reset_at":     "2026-03-16T10:00:00Z", // 2h ago
		}
		progress := buildCodexUsageProgressFromExtra(extra, "5h", now)
		if progress == nil {
			t.Fatal("expected non-nil progress")
		}
		if progress.Utilization != 0 {
			t.Fatalf("expected Utilization=0 for expired window, got %v", progress.Utilization)
		}
		if progress.RemainingSeconds != 0 {
			t.Fatalf("expected RemainingSeconds=0, got %v", progress.RemainingSeconds)
		}
	})

	t.Run("active 5h window keeps utilization", func(t *testing.T) {
		resetAt := now.Add(2 * time.Hour).Format(time.RFC3339)
		extra := map[string]any{
			"codex_5h_used_percent": 42.0,
			"codex_5h_reset_at":     resetAt,
		}
		progress := buildCodexUsageProgressFromExtra(extra, "5h", now)
		if progress == nil {
			t.Fatal("expected non-nil progress")
		}
		if progress.Utilization != 42.0 {
			t.Fatalf("expected Utilization=42, got %v", progress.Utilization)
		}
	})

	t.Run("expired 7d window zeroes utilization", func(t *testing.T) {
		extra := map[string]any{
			"codex_7d_used_percent": 88.0,
			"codex_7d_reset_at":     "2026-03-15T00:00:00Z", // yesterday
		}
		progress := buildCodexUsageProgressFromExtra(extra, "7d", now)
		if progress == nil {
			t.Fatal("expected non-nil progress")
		}
		if progress.Utilization != 0 {
			t.Fatalf("expected Utilization=0 for expired 7d window, got %v", progress.Utilization)
		}
	})
}

type stubClaudeUsageFetcher struct {
	lastOpts *ClaudeUsageFetchOptions
}

func (s *stubClaudeUsageFetcher) FetchUsage(context.Context, string, string) (*ClaudeUsageResponse, error) {
	return &ClaudeUsageResponse{}, nil
}

func (s *stubClaudeUsageFetcher) FetchUsageWithOptions(_ context.Context, opts *ClaudeUsageFetchOptions) (*ClaudeUsageResponse, error) {
	s.lastOpts = opts
	return &ClaudeUsageResponse{}, nil
}

func TestFetchOAuthUsageRawSanitizesPoisonedThirdPartyFingerprint(t *testing.T) {
	const desktop3pUA = "claude-cli/2.1.330 (external, claude-desktop-3p, agent-sdk/0.3.330)"
	cache := &stubIdentityCache{fingerprint: &Fingerprint{
		UserAgent: desktop3pUA,
		ClientID:  "cid-1",
		UpdatedAt: time.Now().Unix(),
	}}
	fetcher := &stubClaudeUsageFetcher{}
	svc := &AccountUsageService{
		usageFetcher:  fetcher,
		identityCache: cache,
	}
	account := &Account{
		ID:          1,
		Platform:    PlatformAnthropic,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "tok"},
	}

	if _, err := svc.fetchOAuthUsageRaw(context.Background(), account); err != nil {
		t.Fatalf("fetchOAuthUsageRaw failed: %v", err)
	}
	if fetcher.lastOpts == nil || fetcher.lastOpts.Fingerprint == nil {
		t.Fatalf("expected fingerprint to be passed to usage fetcher")
	}
	const wantUA = "claude-cli/2.1.330 (external, cli)"
	if fetcher.lastOpts.Fingerprint.UserAgent != wantUA {
		t.Fatalf("got User-Agent %q, want %q", fetcher.lastOpts.Fingerprint.UserAgent, wantUA)
	}
	if cache.setCalls != 0 {
		t.Fatalf("expected usage fetch not to write cache, got %d writes", cache.setCalls)
	}
}
