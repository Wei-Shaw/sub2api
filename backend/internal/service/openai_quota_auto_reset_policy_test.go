package service

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
)

func TestNormalizeOpenAIAutoResetIndependentPolicies(t *testing.T) {
	extra := map[string]any{
		OpenAIAutoResetCreditEnabledExtraKey:       true,
		OpenAIAutoResetCredit5hDisabledExtraKey:    true,
		OpenAIAutoResetCredit7dDisabledExtraKey:    true,
		OpenAIAutoResetCreditExpiryEnabledExtraKey: true,
	}
	normalized, err := normalizeOpenAIAutoResetCreditExtra(PlatformOpenAI, AccountTypeOAuth, false, extra)
	require.NoError(t, err)
	config := ResolveOpenAIAutoResetCreditConfig(&Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: normalized})
	require.True(t, config.Disabled5h)
	require.True(t, config.Disabled7d)
	require.True(t, config.ExpiryEnabled)
	require.Equal(t, 60, config.ExpiryMinutes)
	for _, minutes := range []float64{1, 60, 1440, 525600} {
		extra[OpenAIAutoResetCreditExpiryMinutesExtraKey] = minutes
		_, err := normalizeOpenAIAutoResetCreditExtra(PlatformOpenAI, AccountTypeOAuth, false, extra)
		require.NoError(t, err)
	}
	for _, minutes := range []float64{0, -1, 1.5, 525601, math.Inf(1), math.NaN()} {
		extra[OpenAIAutoResetCreditExpiryMinutesExtraKey] = minutes
		_, err := normalizeOpenAIAutoResetCreditExtra(PlatformOpenAI, AccountTypeOAuth, false, extra)
		require.Error(t, err)
	}
	delete(extra, OpenAIAutoResetCreditExpiryMinutesExtraKey)
	for _, key := range []string{OpenAIAutoResetCredit5hDisabledExtraKey, OpenAIAutoResetCredit7dDisabledExtraKey, OpenAIAutoResetCreditExpiryEnabledExtraKey} {
		invalid := cloneOpenAIAutoResetExtra(extra)
		invalid[key] = "true"
		_, err := normalizeOpenAIAutoResetCreditExtra(PlatformOpenAI, AccountTypeOAuth, false, invalid)
		require.Error(t, err)
	}
	stripped := stripOpenAIAutoResetCreditManagedExtra(normalized, true)
	require.Empty(t, stripped)
	extra[OpenAIAutoResetCreditExpiryMinutesExtraKey] = 60
	extra[OpenAIAutoResetCreditExpiryEnabledExtraKey] = false
	_, err = normalizeOpenAIAutoResetCreditExtra(PlatformOpenAI, AccountTypeOAuth, false, extra)
	require.Error(t, err, "a saved lead time alone does not enable expiry")
	extra[OpenAIAutoResetCreditExpiryEnabledExtraKey] = "true"
	require.False(t, ResolveOpenAIAutoResetCreditConfig(&Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: extra}).ExpiryEnabled)
}

func TestOpenAIQuotaAutoResetDisabledWindowsPreservePause(t *testing.T) {
	now := time.Now()
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{
		OpenAIAutoResetCreditEnabledExtraKey:    true,
		OpenAIAutoResetCredit5hDisabledExtraKey: true,
		"auto_pause_5h_threshold":               0.8,
		"auto_pause_7d_disabled":                true,
		"codex_5h_used_percent":                 99.0,
		"codex_5h_reset_at":                     now.Add(time.Hour).Format(time.RFC3339),
		"codex_usage_updated_at":                now.Format(time.RFC3339),
		OpenAIAutoResetCreditStateExtraKey:      OpenAIAutoResetCreditState{Status: OpenAIAutoResetStatusAvailable, AvailableCount: 1, CheckedAt: now.Format(time.RFC3339)},
	}}
	svc := &OpenAIQuotaAutoResetService{}
	config := ResolveOpenAIAutoResetCreditConfig(account)
	require.False(t, svc.buildAssessment(account, config, 1, 0).resetReached)
	require.Equal(t, "7d", svc.buildAssessment(account, config, 1, 1).triggerWindow)
	paused, decision := shouldAutoPauseOpenAIAccountByQuota(context.Background(), account)
	require.True(t, paused, "disabled 5h reset must not bypass ordinary 5h pause")
	require.Equal(t, "5h", decision.window)
	require.Empty(t, decision.reason)
	config.Disabled5h, config.Disabled7d = false, true
	require.False(t, svc.buildAssessment(account, config, 0, 1).resetReached)
	require.Equal(t, "5h", svc.buildAssessment(account, config, 1, 1).triggerWindow)
}

func TestOpenAIQuotaAutoResetExpiryBoundaries(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	config := OpenAIAutoResetCreditConfig{ExpiryEnabled: true, ExpiryMinutes: 60}
	for _, tc := range []struct {
		name   string
		expiry string
		want   bool
	}{
		{"boundary", now.Add(time.Hour).Format(time.RFC3339), true},
		{"before", now.Add(time.Hour + time.Second).Format(time.RFC3339), false},
		{"inside", now.Add(time.Second).Format(time.RFC3339), true},
		{"expired", now.Format(time.RFC3339), false},
		{"invalid", "invalid", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credits := &OpenAIRateLimitResetCredits{AvailableCount: 1, Credits: []OpenAIRateLimitResetCreditDetail{{ExpiresAt: tc.expiry}}}
			require.Equal(t, tc.want, openAIAutoResetExpiryReached(credits, config, now))
			credits.AvailableCount = 0
			require.False(t, openAIAutoResetExpiryReached(credits, config, now))
		})
	}
}

func newResetExpiryTestFixture(t *testing.T) (*OpenAIQuotaAutoResetService, *autoResetTestAccountRepo, *autoResetTestQuota) {
	t.Helper()
	svc, repo, quota := newResetThresholdTestFixture(t, nil, 1)
	repo.setExtraForTest(OpenAIAutoResetCredit5hDisabledExtraKey, true)
	repo.setExtraForTest(OpenAIAutoResetCredit7dDisabledExtraKey, true)
	repo.setExtraForTest(OpenAIAutoResetCreditExpiryEnabledExtraKey, true)
	repo.setExtraForTest(OpenAIAutoResetCreditExpiryMinutesExtraKey, 60)
	quota.usage.RateLimit.SecondaryWindow.UsedPercent = 0
	expiry := time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339)
	quota.usage.RateLimitResetCredits.Credits = []OpenAIRateLimitResetCreditDetail{{ExpiresAt: expiry}}
	quota.usage.autoResetCandidates = []openAIAutoResetCreditCandidate{{ID: "expiry-card", ExpiresAt: expiry}}
	repo.setExtraForTest(openaiQuotaResetCreditsKey, quota.usage.RateLimitResetCredits)
	return svc, repo, quota
}

type resetScanRepo struct {
	*autoResetTestAccountRepo
}

func (r *resetScanRepo) ListWithFilters(_ context.Context, _ pagination.PaginationParams, platform, accountType, status, _ string, _ int64, _ string) ([]Account, *pagination.PaginationResult, error) {
	if platform != PlatformOpenAI || accountType != AccountTypeOAuth || status != "rate_limited" {
		return nil, nil, nil
	}
	disabled, optedOut := *r.account, *r.account
	disabled.ID++
	disabled.Schedulable = false
	optedOut.ID += 2
	optedOut.Extra = nil
	return []Account{*r.account, disabled, optedOut}, nil, nil
}

func TestOpenAIQuotaAutoResetScanIncludesRateLimitedAccounts(t *testing.T) {
	auto, repo, quota := newResetExpiryTestFixture(t)
	until := time.Now().Add(time.Hour)
	repo.account.RateLimitResetAt = &until
	auto.accountRepo = &resetScanRepo{repo}
	auto.scanEnabledAccounts(t.Context())
	require.Len(t, auto.queue, 1)
	id := <-auto.queue
	require.Equal(t, repo.account.ID, id)
	require.NoError(t, auto.evaluateAccount(t.Context(), id))
	require.EqualValues(t, 1, quota.resetCalls.Load())
}

func TestOpenAIQuotaAutoResetExpiryUsesCardWithoutUsageAndAcrossCycles(t *testing.T) {
	svc, repo, quota := newResetExpiryTestFixture(t)
	require.NoError(t, svc.evaluateAccount(context.Background(), 501))
	require.Equal(t, int32(1), quota.resetCalls.Load())
	require.Equal(t, "expiry", repo.stateForTest().TriggerWindow)
	// The upstream may briefly keep returning the same card after resetting both windows.
	quota.usage.RateLimit.SecondaryWindow.ResetAt += 86400
	repo.setExtraForTest(OpenAIAutoResetCreditStateExtraKey, nil)
	require.NoError(t, svc.evaluateAccount(context.Background(), 501))
	require.Equal(t, int32(1), quota.resetCalls.Load(), "quota cycle changes cannot redeem the same card again")
}

type resetRecoveryCounter struct{ calls int }

func (r *resetRecoveryCounter) RecoverAccountState(context.Context, int64, AccountRecoveryOptions) (*SuccessfulTestRecoveryResult, error) {
	r.calls++
	return &SuccessfulTestRecoveryResult{}, nil
}

func TestOpenAIQuotaAutoResetRequiresConfirmedReset(t *testing.T) {
	for _, tc := range []struct {
		code    string
		windows int
		want    string
	}{
		{"nothing_to_reset", 0, "OPENAI_AUTO_RESET_NOTHING_TO_RESET"},
		{" NOTHING_TO_RESET ", 1, "OPENAI_AUTO_RESET_NOTHING_TO_RESET"},
		{"ok", 0, "OPENAI_AUTO_RESET_UNCONFIRMED"},
		{"", 0, "OPENAI_AUTO_RESET_UNCONFIRMED"},
		{"no_credit", 0, "NO_RESET_CREDIT"},
		{"ok", 1, ""},
	} {
		t.Run(tc.code, func(t *testing.T) {
			svc, repo, quota := newResetExpiryTestFixture(t)
			recovery := &resetRecoveryCounter{}
			svc.recoverer = recovery
			quota.resetResult = &OpenAIQuotaResetResult{Code: tc.code, WindowsReset: tc.windows}
			require.NoError(t, svc.evaluateAccount(t.Context(), 501))
			state := repo.stateForTest()
			require.Equal(t, tc.want, state.ErrorCode)
			require.Equal(t, "expiry", state.TriggerWindow)
			if tc.want == "" {
				require.Equal(t, OpenAIAutoResetStatusSuccess, state.Status)
				require.Equal(t, 1, recovery.calls)
				return
			}
			if tc.code == "no_credit" {
				require.Equal(t, OpenAIAutoResetStatusNoCredit, state.Status)
				require.Zero(t, state.AvailableCount)
			} else {
				require.Equal(t, OpenAIAutoResetStatusFailed, state.Status)
				require.Equal(t, 1, state.AvailableCount)
			}
			require.EqualValues(t, 1, quota.queryCalls.Load(), "no post-reset refresh")
			require.NoError(t, svc.evaluateAccount(t.Context(), 501))
			require.EqualValues(t, 1, quota.resetCalls.Load(), "do not resubmit a completed request")
			require.Equal(t, tc.want, repo.stateForTest().ErrorCode)
			require.Zero(t, recovery.calls)
		})
	}
}

type autoResetClaimHook struct {
	*inMemoryIdempotencyRepo
	onClaim func()
}

func (r *autoResetClaimHook) CreateProcessing(ctx context.Context, record *IdempotencyRecord) (bool, error) {
	created, err := r.inMemoryIdempotencyRepo.CreateProcessing(ctx, record)
	if created {
		r.onClaim()
	}
	return created, err
}

func TestOpenAIQuotaAutoResetRechecksExpiryAfterClaim(t *testing.T) {
	for _, mode := range []string{"disabled", "shortened", "unschedulable", "switched to api key"} {
		t.Run(mode, func(t *testing.T) {
			svc, repo, quota := newResetExpiryTestFixture(t)
			claims := &autoResetClaimHook{newInMemoryIdempotencyRepo(), func() {
				switch mode {
				case "disabled":
					repo.setExtraForTest(OpenAIAutoResetCreditExpiryEnabledExtraKey, false)
				case "shortened":
					repo.setExtraForTest(OpenAIAutoResetCreditExpiryMinutesExtraKey, 1)
				case "unschedulable":
					repo.account.Schedulable = false
				case "switched to api key":
					repo.account.Type = AccountTypeAPIKey
					stripOpenAIAutoResetCreditManagedExtra(repo.account.Extra, true)
				}
			}}
			svc.idempotency = NewIdempotencyCoordinator(claims, DefaultIdempotencyConfig())
			require.NoError(t, svc.evaluateAccount(t.Context(), 501))
			require.Zero(t, quota.resetCalls.Load())
			if mode == "switched to api key" {
				require.Nil(t, repo.stateForTest())
				return
			}
			require.Equal(t, OpenAIAutoResetStatusAvailable, repo.stateForTest().Status)
			require.Empty(t, repo.stateForTest().AttemptCreditHash)
		})
	}
}

func TestOpenAIQuotaAutoResetLegacyAndExpiredPins(t *testing.T) {
	for _, status := range []string{OpenAIAutoResetStatusAvailable, OpenAIAutoResetStatusNoCredit, OpenAIAutoResetStatusFailed} {
		t.Run(status, func(t *testing.T) {
			svc, repo, quota := newResetExpiryTestFixture(t)
			old := &OpenAIAutoResetCreditState{
				Status: status, AttemptCreditHash: shortOpenAIAutoResetHash("old-card"),
				AttemptCycleHash: "legacy-cycle", CheckedAt: time.Now().Add(-time.Hour).Format(time.RFC3339),
			}
			if status == OpenAIAutoResetStatusFailed {
				old.AttemptUntil = time.Now().Add(-time.Minute).Format(time.RFC3339)
			}
			repo.setExtraForTest(OpenAIAutoResetCreditStateExtraKey, old)
			require.NoError(t, svc.evaluateAccount(t.Context(), 501))
			require.EqualValues(t, 1, quota.resetCalls.Load())
			require.Equal(t, "expiry-card", quota.resetArgs[0][0])
		})
	}
}

func TestOpenAIQuotaAutoResetCacheFailureDoesNotRepeatRecovery(t *testing.T) {
	svc, repo, quota := newResetExpiryTestFixture(t)
	recovery := &resetRecoveryCounter{}
	svc.recoverer = recovery
	quota.onQueryUsage = func() {
		if quota.queryCalls.Load() == 2 {
			quota.queryErr = errors.New("post-reset refresh failed")
		}
	}
	require.Error(t, svc.evaluateAccount(t.Context(), 501))
	require.Equal(t, OpenAIQuotaResetWarningCacheRefreshFailed, repo.stateForTest().ErrorCode)
	quota.queryErr = nil
	require.NoError(t, svc.evaluateAccount(t.Context(), 501))
	require.Equal(t, 1, recovery.calls)
	require.EqualValues(t, 1, quota.resetCalls.Load())
}

func TestOpenAIQuotaAutoResetRechecksExpiryBeforePOST(t *testing.T) {
	account := &Account{
		ID: 501, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"chatgpt_account_id": "account-targeted"},
		Extra: map[string]any{
			OpenAIAutoResetCreditEnabledExtraKey:       true,
			OpenAIAutoResetCreditExpiryEnabledExtraKey: true,
			OpenAIAutoResetCreditExpiryMinutesExtraKey: 60,
		},
	}
	repo := &stubQuotaAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	tokens := &stubQuotaTokenCache{tokens: map[string]string{OpenAITokenCacheKey(account): "fake-token"}}
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
	}))
	defer srv.Close()
	svc := NewOpenAIQuotaService(repo, nil, NewOpenAITokenProvider(repo, tokens, nil), newQuotaRedirectingFactory(srv), nil)
	guard := openAIAutoResetGuard{expiresAt: time.Now().Add(30 * time.Minute), expiryOnly: true}
	require.True(t, guard.allows(account, time.Now()))
	require.False(t, guard.allows(account, guard.expiresAt))
	ctx := context.WithValue(t.Context(), openAIAutoResetGuardKey{}, guard)
	account.Extra[OpenAIAutoResetCreditExpiryMinutesExtraKey] = 1
	_, err := svc.ResetCreditTargeted(ctx, account.ID, "target-credit", "redeem-1")
	require.ErrorIs(t, err, errOpenAIAutoResetCanceled)
	require.Zero(t, posts.Load())
}

func TestOpenAIQuotaAutoResetCandidateOrderAndAmbiguity(t *testing.T) {
	now := time.Now()
	due := now.Add(time.Minute).Format(time.RFC3339)
	a := openAIAutoResetCreditCandidate{ID: "a", ExpiresAt: due}
	b := openAIAutoResetCreditCandidate{ID: "b", ExpiresAt: due}
	expired := openAIAutoResetCreditCandidate{ID: "expired", ExpiresAt: now.Add(-time.Minute).Format(time.RFC3339)}
	for _, cards := range [][]openAIAutoResetCreditCandidate{{b, a}, {a, b}, {expired, b, a}} {
		got, err := selectOpenAIAutoResetCandidate(cards, 2, nil, now)
		require.NoError(t, err)
		require.Equal(t, "a", got.ID)
	}
	_, err := selectOpenAIAutoResetCandidate([]openAIAutoResetCreditCandidate{a, a}, 2, nil, now)
	require.Error(t, err)
}

func TestOpenAIQuotaAutoResetExpiryRechecksCurrentPolicyAndFreshDetails(t *testing.T) {
	for _, mode := range []string{"disabled", "lead shortened", "expired", "no credit"} {
		t.Run(mode, func(t *testing.T) {
			svc, repo, quota := newResetExpiryTestFixture(t)
			quota.onQueryUsage = func() {
				switch mode {
				case "disabled":
					repo.setExtraForTest(OpenAIAutoResetCreditExpiryEnabledExtraKey, false)
				case "lead shortened":
					repo.setExtraForTest(OpenAIAutoResetCreditExpiryMinutesExtraKey, 1)
				case "expired":
					quota.usage.RateLimitResetCredits.Credits[0].ExpiresAt = time.Now().Add(-time.Minute).Format(time.RFC3339)
				case "no credit":
					quota.usage.RateLimitResetCredits.AvailableCount = 0
				}
			}
			require.NoError(t, svc.evaluateAccount(context.Background(), 501))
			require.Zero(t, quota.resetCalls.Load())
		})
	}
}

func TestOpenAIQuotaAutoResetCandidateSkipsExpiredButPreservesUncertainCard(t *testing.T) {
	now := time.Now()
	candidates := []openAIAutoResetCreditCandidate{{ID: "expired", ExpiresAt: now.Add(-time.Minute).Format(time.RFC3339)}, {ID: "valid", ExpiresAt: now.Add(time.Hour).Format(time.RFC3339)}}
	got, err := selectOpenAIAutoResetCandidate(candidates, 2, nil, now)
	require.NoError(t, err)
	require.Equal(t, "valid", got.ID)
	_, err = selectOpenAIAutoResetCandidate(candidates, 2, &OpenAIAutoResetCreditState{Status: OpenAIAutoResetStatusFailed, AttemptCreditHash: shortOpenAIAutoResetHash("missing"), AttemptCycleHash: "old-cycle"}, now)
	require.Error(t, err)
}

func TestOpenAIQuotaAutoResetPreservesPendingAttemptAcrossScans(t *testing.T) {
	for _, mode := range []string{"cached", "fresh below threshold", "fresh no credit"} {
		t.Run(mode, func(t *testing.T) {
			svc, repo, quota := newResetExpiryTestFixture(t)
			pending := &OpenAIAutoResetCreditState{
				Status: OpenAIAutoResetStatusFailed, TriggerWindow: "expiry", AvailableCount: 1,
				CheckedAt:         time.Now().Format(time.RFC3339),
				AttemptCreditHash: shortOpenAIAutoResetHash("uncertain-card"), AttemptCycleHash: "legacy-cycle",
			}
			repo.setExtraForTest(OpenAIAutoResetCreditStateExtraKey, pending)
			repo.setExtraForTest(OpenAIAutoResetCreditExpiryEnabledExtraKey, false)
			if mode != "cached" {
				repo.setExtraForTest("codex_usage_updated_at", time.Now().Add(-time.Hour).Format(time.RFC3339))
			}
			if mode == "fresh no credit" {
				repo.setExtraForTest(OpenAIAutoResetCredit7dDisabledExtraKey, false)
				quota.usage.RateLimit.SecondaryWindow.UsedPercent = 100
				quota.usage.RateLimitResetCredits.AvailableCount = 0
			}
			require.NoError(t, svc.evaluateAccount(context.Background(), 501))
			state := repo.stateForTest()
			require.True(t, openAIAutoResetAttemptPending(state))
			require.Equal(t, pending.AttemptCreditHash, state.AttemptCreditHash)
			require.Equal(t, pending.AttemptCycleHash, state.AttemptCycleHash)
			if mode == "cached" {
				require.Zero(t, quota.queryCalls.Load())
			} else {
				require.Equal(t, int32(1), quota.queryCalls.Load())
			}
			repo.setExtraForTest(OpenAIAutoResetCreditExpiryEnabledExtraKey, true)
			quota.usage.RateLimitResetCredits.AvailableCount = 1
			require.Error(t, svc.evaluateAccount(context.Background(), 501), "a different card must not replace an unresolved attempt")
			require.Zero(t, quota.resetCalls.Load())
			require.Equal(t, pending.AttemptCycleHash, repo.stateForTest().AttemptCycleHash)
		})
	}
}

func TestOpenAIQuotaAutoResetCompletedCardDoesNotBlockNextCard(t *testing.T) {
	for _, mode := range []string{"cached scan", "query failure"} {
		t.Run(mode, func(t *testing.T) {
			svc, repo, quota := newResetExpiryTestFixture(t)
			require.NoError(t, svc.evaluateAccount(context.Background(), 501))
			require.Equal(t, int32(1), quota.resetCalls.Load())
			expiry := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
			quota.usage.RateLimitResetCredits.Credits = []OpenAIRateLimitResetCreditDetail{{ExpiresAt: expiry}}
			quota.usage.autoResetCandidates = []openAIAutoResetCreditCandidate{{ID: "second-card", ExpiresAt: expiry}}
			repo.setExtraForTest(openaiQuotaResetCreditsKey, quota.usage.RateLimitResetCredits)
			if mode == "query failure" {
				repo.setExtraForTest("codex_usage_updated_at", time.Now().Add(-time.Hour).Format(time.RFC3339))
				quota.queryErr = errors.New("upstream unavailable")
				require.Error(t, svc.evaluateAccount(context.Background(), 501))
				state := repo.stateForTest()
				require.False(t, openAIAutoResetAttemptPending(state))
				state.LastResultAt = time.Now().Add(-2 * time.Minute).Format(time.RFC3339)
				repo.setExtraForTest(OpenAIAutoResetCreditStateExtraKey, state)
				quota.queryErr = nil
			} else {
				require.NoError(t, svc.evaluateAccount(context.Background(), 501))
				require.False(t, openAIAutoResetAttemptPending(repo.stateForTest()))
			}
			repo.setExtraForTest(OpenAIAutoResetCreditExpiryMinutesExtraKey, 180)
			require.NoError(t, svc.evaluateAccount(context.Background(), 501))
			require.Equal(t, int32(2), quota.resetCalls.Load())
			require.Equal(t, "second-card", quota.resetArgs[1][0])
		})
	}
}
