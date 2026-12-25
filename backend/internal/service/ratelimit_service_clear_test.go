//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type rateLimitClearRepoStub struct {
	mockAccountRepoForGemini
	getByIDAccount            *Account
	getByIDErr                error
	getByIDCalls              int
	clearErrorCalls           int
	clearRateLimitCalls       int
	quotaClearTimes           []time.Time
	clearAntigravityCalls     int
	clearModelRateLimitCalls  int
	clearTempUnschedCalls     int
	clearErrorErr             error
	clearRateLimitErr         error
	clearAntigravityErr       error
	clearModelRateLimitErr    error
	clearTempUnschedulableErr error
}

func (r *rateLimitClearRepoStub) GetByID(ctx context.Context, id int64) (*Account, error) {
	r.getByIDCalls++
	if r.getByIDErr != nil {
		return nil, r.getByIDErr
	}
	return r.getByIDAccount, nil
}

func (r *rateLimitClearRepoStub) ClearError(ctx context.Context, id int64) error {
	r.clearErrorCalls++
	return r.clearErrorErr
}

func (r *rateLimitClearRepoStub) ClearRateLimit(ctx context.Context, id int64) error {
	r.clearRateLimitCalls++
	return r.clearRateLimitErr
}

func (r *rateLimitClearRepoStub) ClearOpenAIQuotaRateLimit(_ context.Context, _ int64, confirmedAt time.Time) (bool, error) {
	r.quotaClearTimes = append(r.quotaClearTimes, confirmedAt)
	return r.clearRateLimitErr == nil, r.clearRateLimitErr
}

func (r *rateLimitClearRepoStub) ClearAntigravityQuotaScopes(ctx context.Context, id int64) error {
	r.clearAntigravityCalls++
	return r.clearAntigravityErr
}

func (r *rateLimitClearRepoStub) ClearModelRateLimits(ctx context.Context, id int64) error {
	r.clearModelRateLimitCalls++
	return r.clearModelRateLimitErr
}

func (r *rateLimitClearRepoStub) ClearModelRateLimit(ctx context.Context, id int64, scope string) error {
	return nil
}

func (r *rateLimitClearRepoStub) ClearTempUnschedulable(ctx context.Context, id int64) error {
	r.clearTempUnschedCalls++
	return r.clearTempUnschedulableErr
}

type tempUnschedCacheRecorder struct {
	deletedIDs []int64
	deleteErr  error
}

type recoverTokenInvalidatorStub struct {
	accounts []*Account
	err      error
}

func (c *tempUnschedCacheRecorder) SetTempUnsched(ctx context.Context, accountID int64, state *TempUnschedState) error {
	return nil
}

func (c *tempUnschedCacheRecorder) GetTempUnsched(ctx context.Context, accountID int64) (*TempUnschedState, error) {
	return nil, nil
}

func (c *tempUnschedCacheRecorder) DeleteTempUnsched(ctx context.Context, accountID int64) error {
	c.deletedIDs = append(c.deletedIDs, accountID)
	return c.deleteErr
}

func (s *recoverTokenInvalidatorStub) InvalidateToken(ctx context.Context, account *Account) error {
	s.accounts = append(s.accounts, account)
	return s.err
}

func TestRateLimitService_ClearRateLimit_AlsoClearsTempUnschedulable(t *testing.T) {
	repo := &rateLimitClearRepoStub{}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)

	err := svc.ClearRateLimit(context.Background(), 42)
	require.NoError(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Equal(t, 1, repo.clearTempUnschedCalls)
	require.Equal(t, []int64{42}, cache.deletedIDs)
}

func TestOpenAIQuotaAutoResetClears429OnlyOnConfirmedReset(t *testing.T) {
	for _, tc := range []struct {
		code    string
		windows int
		clear   bool
	}{
		{"ok", 1, true},
		{"ok", 0, false},
		{"nothing_to_reset", 0, false},
		{"no_credit", 0, false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			auto, repo, quota := newResetExpiryTestFixture(t)
			quota.resetResult = &OpenAIQuotaResetResult{Code: tc.code, WindowsReset: tc.windows}
			until := time.Now().Add(time.Hour)
			repo.account.RateLimitResetAt = &until
			clearRepo := &rateLimitClearRepoStub{getByIDAccount: repo.account}
			limits := NewRateLimitService(clearRepo, nil, &config.Config{}, nil, nil)
			gateway := &OpenAIGatewayService{}
			limits.SetAccountRuntimeBlocker(gateway)
			auto.recoverer = limits
			gateway.BlockAccountScheduling(repo.account, until, "429")
			require.True(t, gateway.isOpenAIAccountRuntimeBlocked(repo.account))

			require.NoError(t, auto.evaluateAccount(t.Context(), repo.account.ID))
			require.Equal(t, tc.clear, len(clearRepo.quotaClearTimes) == 1)
			require.Zero(t, clearRepo.clearRateLimitCalls)
			require.Zero(t, clearRepo.clearModelRateLimitCalls)
			require.Zero(t, clearRepo.clearTempUnschedCalls)
			require.Equal(t, !tc.clear, gateway.isOpenAIAccountRuntimeBlocked(repo.account))
			// A stale snapshot still lists this credit. A new 429 must survive replay.
			gateway.BlockAccountScheduling(repo.account, until, "429")
			calls := len(clearRepo.quotaClearTimes)
			repo.setExtraForTest(OpenAIAutoResetCreditStateExtraKey, nil)
			require.NoError(t, auto.evaluateAccount(t.Context(), repo.account.ID))
			require.Len(t, clearRepo.quotaClearTimes, calls)
			require.True(t, gateway.isOpenAIAccountRuntimeBlocked(repo.account))
			require.EqualValues(t, 1, quota.resetCalls.Load())
		})
	}
}

func TestOpenAIQuotaAutoResetRetriesLocalRecoveryAfterLastCredit(t *testing.T) {
	for _, newer := range []string{"none", "persisted", "runtime"} {
		t.Run(newer, func(t *testing.T) {
			auto, repo, quota := newResetExpiryTestFixture(t)
			until := time.Now().Add(time.Hour)
			repo.account.RateLimitResetAt = &until
			clearRepo := &rateLimitClearRepoStub{getByIDAccount: repo.account, clearRateLimitErr: errors.New("write failed")}
			limits := NewRateLimitService(clearRepo, nil, &config.Config{}, nil, nil)
			gateway := &OpenAIGatewayService{}
			limits.SetAccountRuntimeBlocker(gateway)
			auto.recoverer = limits
			gateway.BlockAccountScheduling(repo.account, until, "429")
			require.Error(t, auto.evaluateAccount(t.Context(), repo.account.ID))
			require.Equal(t, OpenAIQuotaResetWarningAccountRecoveryFailed, repo.stateForTest().ErrorCode)
			require.True(t, gateway.isOpenAIAccountRuntimeBlocked(repo.account))

			// No remaining card and no usage threshold to trigger another attempt.
			quota.usage.RateLimitResetCredits = &OpenAIRateLimitResetCredits{}
			quota.usage.autoResetCandidates = nil
			repo.setExtraForTest(openaiQuotaResetCreditsKey, quota.usage.RateLimitResetCredits)
			repo.setExtraForTest("codex_7d_used_percent", 0.0)
			clearRepo.clearRateLimitErr = nil
			switch newer {
			case "persisted":
				limitedAt := time.Now()
				repo.account.RateLimitedAt = &limitedAt
			case "runtime":
				gateway.BlockAccountScheduling(repo.account, until, "429")
			}
			require.NoError(t, auto.evaluateAccount(t.Context(), repo.account.ID))
			require.Equal(t, OpenAIAutoResetStatusSuccess, repo.stateForTest().Status)
			require.Zero(t, repo.stateForTest().AvailableCount)
			require.EqualValues(t, 1, quota.resetCalls.Load())
			require.Equal(t, newer != "none", gateway.isOpenAIAccountRuntimeBlocked(repo.account))
			if newer == "persisted" {
				require.Len(t, clearRepo.quotaClearTimes, 1)
			} else {
				require.Len(t, clearRepo.quotaClearTimes, 2)
				require.False(t, clearRepo.quotaClearTimes[0].IsZero())
				require.True(t, clearRepo.quotaClearTimes[0].Equal(clearRepo.quotaClearTimes[1]))
			}
		})
	}
}

func TestOpenAIQuotaAutoResetRecoveryOnlyClearsQuotaBlocks(t *testing.T) {
	for _, auth := range []bool{false, true} {
		auto, repo, _ := newResetExpiryTestFixture(t)
		clearRepo := &rateLimitClearRepoStub{getByIDAccount: repo.account}
		limits := NewRateLimitService(clearRepo, nil, &config.Config{}, nil, nil)
		gateway := &OpenAIGatewayService{}
		limits.SetAccountRuntimeBlocker(gateway)
		auto.recoverer = limits
		gateway.BlockAccountScheduling(repo.account, time.Now().Add(time.Hour), "429")
		if auth {
			gateway.BlockAccountScheduling(repo.account, time.Now().Add(time.Minute), "oauth_401")
		}
		require.NoError(t, auto.evaluateAccount(t.Context(), repo.account.ID))
		require.Equal(t, auth, gateway.isOpenAIAccountRuntimeBlocked(repo.account))
		require.Zero(t, clearRepo.clearErrorCalls)
	}
}

func TestRateLimitService_ClearRateLimit_ClearTempUnschedulableFailed(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		clearTempUnschedulableErr: errors.New("clear temp unsched failed"),
	}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)

	err := svc.ClearRateLimit(context.Background(), 7)
	require.Error(t, err)

	require.Equal(t, 1, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

func TestRateLimitService_ClearRateLimit_ClearRateLimitFailed(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		clearRateLimitErr: errors.New("clear rate limit failed"),
	}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)

	err := svc.ClearRateLimit(context.Background(), 11)
	require.Error(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 0, repo.clearAntigravityCalls)
	require.Equal(t, 0, repo.clearModelRateLimitCalls)
	require.Equal(t, 0, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

func TestRateLimitService_ClearRateLimit_ClearAntigravityFailed(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		clearAntigravityErr: errors.New("clear antigravity failed"),
	}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)

	err := svc.ClearRateLimit(context.Background(), 12)
	require.Error(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 0, repo.clearModelRateLimitCalls)
	require.Equal(t, 0, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

func TestRateLimitService_ClearRateLimit_ClearModelRateLimitsFailed(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		clearModelRateLimitErr: errors.New("clear model rate limits failed"),
	}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)

	err := svc.ClearRateLimit(context.Background(), 13)
	require.Error(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Equal(t, 0, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

func TestRateLimitService_ClearRateLimit_CacheDeleteFailedShouldNotFail(t *testing.T) {
	repo := &rateLimitClearRepoStub{}
	cache := &tempUnschedCacheRecorder{
		deleteErr: errors.New("cache delete failed"),
	}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)

	err := svc.ClearRateLimit(context.Background(), 14)
	require.NoError(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Equal(t, 1, repo.clearTempUnschedCalls)
	require.Equal(t, []int64{14}, cache.deletedIDs)
}

func TestRateLimitService_ClearRateLimit_WithoutTempUnschedCache(t *testing.T) {
	repo := &rateLimitClearRepoStub{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)

	err := svc.ClearRateLimit(context.Background(), 15)
	require.NoError(t, err)

	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Equal(t, 1, repo.clearTempUnschedCalls)
}

func TestRateLimitService_RecoverAccountAfterSuccessfulTest_ClearsErrorAndRateLimitRelatedState(t *testing.T) {
	now := time.Now()
	repo := &rateLimitClearRepoStub{
		getByIDAccount: &Account{
			ID:                     42,
			Status:                 StatusError,
			RateLimitedAt:          &now,
			TempUnschedulableUntil: &now,
			Extra: map[string]any{
				"model_rate_limits": map[string]any{
					"claude-sonnet-4-5": map[string]any{
						"rate_limit_reset_at": now.Format(time.RFC3339),
					},
				},
				"antigravity_quota_scopes": map[string]any{"gemini": true},
			},
		},
	}
	cache := &tempUnschedCacheRecorder{}
	blocker := &runtimeBlockRecorder{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)
	svc.SetAccountRuntimeBlocker(blocker)

	result, err := svc.RecoverAccountAfterSuccessfulTest(context.Background(), 42)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.ClearedError)
	require.True(t, result.ClearedRateLimit)

	require.Equal(t, 1, repo.getByIDCalls)
	require.Equal(t, 1, repo.clearErrorCalls)
	require.Equal(t, 1, repo.clearRateLimitCalls)
	require.Equal(t, 1, repo.clearAntigravityCalls)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Equal(t, 1, repo.clearTempUnschedCalls)
	require.Equal(t, []int64{42}, cache.deletedIDs)
	require.Equal(t, []int64{42}, blocker.clearedIDs)
}

func TestRateLimitService_RecoverAccountAfterSuccessfulTest_NoRecoverableStateIsNoop(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		getByIDAccount: &Account{
			ID:          7,
			Status:      StatusActive,
			Schedulable: true,
			Extra:       map[string]any{},
		},
	}
	cache := &tempUnschedCacheRecorder{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)

	result, err := svc.RecoverAccountAfterSuccessfulTest(context.Background(), 7)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.ClearedError)
	require.False(t, result.ClearedRateLimit)

	require.Equal(t, 1, repo.getByIDCalls)
	require.Equal(t, 0, repo.clearErrorCalls)
	require.Equal(t, 0, repo.clearRateLimitCalls)
	require.Equal(t, 0, repo.clearAntigravityCalls)
	require.Equal(t, 0, repo.clearModelRateLimitCalls)
	require.Equal(t, 0, repo.clearTempUnschedCalls)
	require.Empty(t, cache.deletedIDs)
}

func TestRateLimitService_RecoverAccountAfterSuccessfulTest_ClearErrorFailed(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		getByIDAccount: &Account{
			ID:     9,
			Status: StatusError,
		},
		clearErrorErr: errors.New("clear error failed"),
	}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)

	result, err := svc.RecoverAccountAfterSuccessfulTest(context.Background(), 9)
	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, 1, repo.getByIDCalls)
	require.Equal(t, 1, repo.clearErrorCalls)
	require.Equal(t, 0, repo.clearRateLimitCalls)
}

func TestRateLimitService_RecoverAccountState_InvalidatesOAuthTokenOnErrorRecovery(t *testing.T) {
	repo := &rateLimitClearRepoStub{
		getByIDAccount: &Account{
			ID:     21,
			Type:   AccountTypeOAuth,
			Status: StatusError,
		},
	}
	invalidator := &recoverTokenInvalidatorStub{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	svc.SetTokenCacheInvalidator(invalidator)

	result, err := svc.RecoverAccountState(context.Background(), 21, AccountRecoveryOptions{
		InvalidateToken: true,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.ClearedError)
	require.False(t, result.ClearedRateLimit)
	require.Equal(t, 1, repo.clearErrorCalls)
	require.Len(t, invalidator.accounts, 1)
	require.Equal(t, int64(21), invalidator.accounts[0].ID)
}
