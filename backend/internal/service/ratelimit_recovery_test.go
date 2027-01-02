package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/stretchr/testify/require"
)

type quotaRecoveryRepo struct {
	sessionWindowMockRepo
	observed *ObservedRateLimit
	cleared  bool
}

func (r *quotaRecoveryRepo) ClearRateLimitIfObserved(_ context.Context, observed ObservedRateLimit) (bool, error) {
	r.observed = &observed
	return r.cleared, nil
}

func TestClearObservedRateLimitGuards(t *testing.T) {
	limited, reset := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth, RateLimitedAt: &limited, RateLimitResetAt: &reset}
	repo := &quotaRecoveryRepo{cleared: true}
	ctx := context.Background()
	require.Nil(t, clearObservedRateLimit(adminaccess.WithPrincipal(ctx, &adminaccess.Principal{}), repo, account))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.Nil(t, clearObservedRateLimit(canceled, repo, account))
	parent := int64(1)
	account.ParentAccountID = &parent
	require.Nil(t, clearObservedRateLimit(ctx, repo, account))
	require.Nil(t, repo.observed)
	require.Empty(t, repo.clearRateLimitIDs)
}

func TestUpdateSessionWindowRecoversOnlyAccountCooldown(t *testing.T) {
	limited, reset := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	account := &Account{ID: 42, Platform: PlatformAnthropic, Type: AccountTypeSetupToken, RateLimitedAt: &limited, RateLimitResetAt: &reset}
	repo := &quotaRecoveryRepo{cleared: true}
	svc := newRateLimitServiceForTest(repo)
	headers := http.Header{}
	headers.Set("anthropic-ratelimit-unified-5h-status", "allowed")
	headers.Set("anthropic-ratelimit-unified-7d-status", "rejected")
	svc.UpdateSessionWindow(context.Background(), account, headers)
	require.Nil(t, repo.observed)
	headers.Set("anthropic-ratelimit-unified-7d-status", "allowed")
	headers.Set("anthropic-ratelimit-unified-7d-utilization", "1.0")
	svc.UpdateSessionWindow(context.Background(), account, headers)
	require.Nil(t, repo.observed)
	headers.Set("anthropic-ratelimit-unified-7d-utilization", "0.3")
	svc.UpdateSessionWindow(context.Background(), account, headers)
	require.Equal(t, &ObservedRateLimit{AccountID: 42, Platform: PlatformAnthropic, AccountType: AccountTypeSetupToken, LimitedAt: limited, ResetAt: reset}, repo.observed)
	require.Empty(t, repo.clearRateLimitIDs)
}

func TestAnthropicQuotaRecovered(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour).Truncate(time.Second)
	account := &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth, RateLimitResetAt: &reset}
	var resp ClaudeUsageResponse
	decode := func(five, seven string) {
		require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{
			"five_hour":{"utilization":%s,"resets_at":%q},
			"seven_day":{"utilization":%s,"resets_at":%q}
		}`, five, reset.Format(time.RFC3339), seven, now.Add(24*time.Hour).Format(time.RFC3339))), &resp))
	}
	decode("0", "20")
	require.False(t, anthropicQuotaRecovered(account, &resp, now), "unknown 429, e.g. requests per minute")
	account.Extra = map[string]any{"passive_usage_7d_reset": reset.Unix(), "passive_usage_7d_utilization": 1.0}
	require.True(t, anthropicQuotaRecovered(account, &resp, now))
	decode("100", "0")
	require.False(t, anthropicQuotaRecovered(account, &resp, now))
	decode("0", "100")
	require.False(t, anthropicQuotaRecovered(account, &resp, now))
	decode("0", "null")
	require.False(t, anthropicQuotaRecovered(account, &resp, now))
	decode("null", "0")
	require.False(t, anthropicQuotaRecovered(account, &resp, now))
	for name, raw := range map[string]string{
		"missing five hour": fmt.Sprintf(`{"seven_day":{"utilization":0,"resets_at":%q}}`, now.Add(24*time.Hour).Format(time.RFC3339)),
		"missing seven day": fmt.Sprintf(`{"five_hour":{"utilization":0,"resets_at":%q}}`, reset.Format(time.RFC3339)),
		"null five hour":    fmt.Sprintf(`{"five_hour":null,"seven_day":{"utilization":0,"resets_at":%q}}`, now.Add(24*time.Hour).Format(time.RFC3339)),
		"null seven day":    fmt.Sprintf(`{"five_hour":{"utilization":0,"resets_at":%q},"seven_day":null}`, reset.Format(time.RFC3339)),
	} {
		t.Run(name, func(t *testing.T) {
			var partial ClaudeUsageResponse
			require.NoError(t, json.Unmarshal([]byte(raw), &partial))
			require.False(t, anthropicQuotaRecovered(account, &partial, now))
		})
	}
	decode("0", "0")
	resp.SevenDay.ResetsAt = now.Add(-time.Hour).Format(time.RFC3339)
	require.False(t, anthropicQuotaRecovered(account, &resp, now))
}

type recoveryUsageFetcher struct {
	ClaudeUsageFetcher
	resp  *ClaudeUsageResponse
	calls int
}

func TestAntigravityQuotaRecovered(t *testing.T) {
	now := time.Now()
	limited, reset := now.Add(-time.Hour), now.Add(time.Hour)
	account := &Account{Platform: PlatformAntigravity, Type: AccountTypeOAuth, RateLimitedAt: &limited, RateLimitResetAt: &reset}
	snapshot := func(key string, used float64) *UsageInfo {
		return &UsageInfo{AntigravityQuotaGroups: []*AntigravityQuotaGroup{
			{Key: key, Windows: []*AntigravityQuotaWindow{
				{Window: "5h", Utilization: 20, ResetsAt: &reset},
				{Window: "weekly", Utilization: used, ResetsAt: &reset},
			}},
		}}
	}
	old := &antigravityUsageCache{timestamp: now, usageInfo: snapshot("3p", 100)}
	fresh := snapshot("3p", 0)
	require.True(t, antigravityQuotaRecovered(account, old, fresh, now))
	require.False(t, antigravityQuotaRecovered(account, old, snapshot("gemini", 0), now))
	require.False(t, antigravityQuotaRecovered(account, old, snapshot("3p", 100), now))
	partial := snapshot("3p", 0)
	partial.AntigravityQuotaGroups[0].Windows = partial.AntigravityQuotaGroups[0].Windows[:1]
	require.False(t, antigravityQuotaRecovered(account, old, partial, now))
	old.timestamp = limited.Add(-time.Second)
	require.False(t, antigravityQuotaRecovered(account, old, fresh, now))
	old.timestamp = now
	otherDeadline := reset.Add(time.Minute)
	account.RateLimitResetAt = &otherDeadline
	require.False(t, antigravityQuotaRecovered(account, old, fresh, now))
}

func (f *recoveryUsageFetcher) FetchUsageWithOptions(context.Context, *ClaudeUsageFetchOptions) (*ClaudeUsageResponse, error) {
	f.calls++
	return f.resp, nil
}

func TestAccountUsageService_ClaudeRecoveryRequiresLiveObservation(t *testing.T) {
	t.Parallel()
	limited, reset := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	account := &Account{
		ID: 42, Platform: PlatformAnthropic, Type: AccountTypeOAuth,
		Credentials:   map[string]any{"access_token": "test"},
		RateLimitedAt: &limited, RateLimitResetAt: &reset, SessionWindowEnd: &reset, SessionWindowStatus: "rejected",
	}
	repo := &quotaRecoveryRepo{cleared: true}
	var resp ClaudeUsageResponse
	require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{
		"five_hour":{"utilization":0,"resets_at":%q},
		"seven_day":{"utilization":25,"resets_at":%q}
	}`, reset.Format(time.RFC3339), reset.Add(24*time.Hour).Format(time.RFC3339))), &resp))
	fetcher := &recoveryUsageFetcher{resp: &resp}
	svc := &AccountUsageService{accountRepo: repo, usageFetcher: fetcher, cache: NewUsageCache()}
	svc.cache.apiCache.Store(account.ID, &apiUsageCache{response: &resp, timestamp: time.Now()})
	cached, err := svc.GetUsageForAccount(context.Background(), account)
	require.NoError(t, err)
	require.Nil(t, cached.ClearedRateLimit)
	require.Nil(t, repo.observed)
	require.Zero(t, fetcher.calls)

	fresh, err := svc.GetUsageForAccount(context.Background(), account, true)
	require.NoError(t, err)
	require.Equal(t, 1, fetcher.calls)
	require.NotNil(t, fresh.ClearedRateLimit)
	require.Equal(t, repo.observed, fresh.ClearedRateLimit)
	require.Empty(t, repo.clearRateLimitIDs)
}
