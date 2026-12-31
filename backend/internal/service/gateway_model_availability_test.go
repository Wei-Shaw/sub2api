//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDiagnoseModelAvailabilityForPlatform_NoModel_AlwaysAvailable(t *testing.T) {
	repo := &mockAccountRepoForPlatform{accounts: nil, accountsByID: map[int64]*Account{}}
	svc := &GatewayService{accountRepo: repo, cfg: testConfig()}

	diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), nil, "", PlatformOpenAI)

	require.True(t, diag.HasAccountsInPool, "empty model must return HasAccountsInPool=true so caller stays on 503")
	require.True(t, diag.HasModelSupport, "empty model must return HasModelSupport=true so caller stays on 503")
}

func TestDiagnoseModelAvailabilityForPlatform_EmptyPlatform_AlwaysAvailable(t *testing.T) {
	repo := &mockAccountRepoForPlatform{accounts: nil, accountsByID: map[int64]*Account{}}
	svc := &GatewayService{accountRepo: repo, cfg: testConfig()}

	diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), nil, "gpt-5", "")

	require.True(t, diag.HasAccountsInPool)
	require.True(t, diag.HasModelSupport, "empty platform must fall back to {true,true} so caller stays on 503")
}

func TestDiagnoseModelAvailabilityForPlatform_NilReceiver(t *testing.T) {
	var svc *GatewayService

	diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), nil, "gpt-5", PlatformOpenAI)

	require.True(t, diag.HasAccountsInPool)
	require.True(t, diag.HasModelSupport)
}

func TestDiagnoseModelAvailabilityForPlatform_NoAccountsInPool(t *testing.T) {
	repo := &mockAccountRepoForPlatform{accounts: nil, accountsByID: map[int64]*Account{}}
	svc := &GatewayService{accountRepo: repo, cfg: testConfig()}

	diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), nil, "gpt-5", PlatformOpenAI)

	require.False(t, diag.HasAccountsInPool)
	require.False(t, diag.HasModelSupport, "no accounts means no support; caller stays on 503 (empty-pool branch)")
}

func TestDiagnoseModelAvailabilityForPlatform_ExplicitMappingMatches(t *testing.T) {
	repo := &mockAccountRepoForPlatform{
		accounts: []Account{
			{
				ID:          1,
				Platform:    PlatformOpenAI,
				Status:      StatusActive,
				Schedulable: true,
				Credentials: map[string]any{
					"model_mapping": map[string]any{"gpt-5.1-codex-mini": "gpt-5.1-codex-mini"},
				},
			},
		},
		accountsByID: map[int64]*Account{},
	}
	for i := range repo.accounts {
		repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
	}
	svc := &GatewayService{accountRepo: repo, cfg: testConfig()}

	diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), nil, "gpt-5.1-codex-mini", PlatformOpenAI)

	require.True(t, diag.HasAccountsInPool)
	require.True(t, diag.HasModelSupport)
}

func TestDiagnoseModelAvailabilityForPlatform_EmptyMappingAllowsAll(t *testing.T) {
	repo := &mockAccountRepoForPlatform{
		accounts: []Account{
			{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true /* no ModelMapping = allow all */},
		},
		accountsByID: map[int64]*Account{},
	}
	for i := range repo.accounts {
		repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
	}
	svc := &GatewayService{accountRepo: repo, cfg: testConfig()}

	diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), nil, "gpt-5.1-codex-mini", PlatformOpenAI)

	require.True(t, diag.HasModelSupport, "empty model_mapping must be treated as 'allow all' (Account.IsModelSupported semantics)")
}

func TestDiagnoseModelAvailabilityForPlatform_WildcardMappingMatches(t *testing.T) {
	repo := &mockAccountRepoForPlatform{
		accounts: []Account{
			{
				ID:          1,
				Platform:    PlatformOpenAI,
				Status:      StatusActive,
				Schedulable: true,
				Credentials: map[string]any{
					"model_mapping": map[string]any{"*": "gpt-5"},
				},
			},
		},
		accountsByID: map[int64]*Account{},
	}
	for i := range repo.accounts {
		repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
	}
	svc := &GatewayService{accountRepo: repo, cfg: testConfig()}

	diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), nil, "gpt-5.1-codex-mini", PlatformOpenAI)

	require.True(t, diag.HasModelSupport, "wildcard mapping must classify the request as 'serviceable'")
}

func TestDiagnoseModelAvailabilityForPlatform_NoMatchingModel_ReturnsNotFoundSignal(t *testing.T) {
	groupID := int64(42)
	repo := &mockAccountRepoForPlatform{
		accounts: []Account{
			{
				ID:          1,
				Platform:    PlatformOpenAI,
				Status:      StatusActive,
				Schedulable: true,
				AccountGroups: []AccountGroup{
					{GroupID: groupID},
				},
				Credentials: map[string]any{"model_mapping": map[string]any{"gpt-5": "gpt-5"}},
			},
			{
				ID:          2,
				Platform:    PlatformOpenAI,
				Status:      StatusActive,
				Schedulable: true,
				AccountGroups: []AccountGroup{
					{GroupID: groupID},
				},
				Credentials: map[string]any{"model_mapping": map[string]any{"gpt-5-mini": "gpt-5-mini"}},
			},
		},
		accountsByID: map[int64]*Account{},
	}
	for i := range repo.accounts {
		repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
	}
	svc := &GatewayService{accountRepo: repo, cfg: testConfig()}

	diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)

	require.True(t, diag.HasAccountsInPool, "group has OpenAI accounts")
	require.False(t, diag.HasModelSupport, "no account mapping admits the requested model — handler should return 404")
}

func TestDiagnoseModelAvailabilityForPlatform_RateLimitedSupportingAccountRemainsConfigured(t *testing.T) {
	groupID := int64(42)
	cooldownUntil := time.Now().Add(time.Hour)
	repo := &mockAccountRepoForPlatform{
		accounts: []Account{
			{
				ID:                     1,
				Platform:               PlatformAnthropic,
				Status:                 StatusActive,
				Schedulable:            true,
				RateLimitResetAt:       &cooldownUntil,
				OverloadUntil:          &cooldownUntil,
				TempUnschedulableUntil: &cooldownUntil,
				AccountGroups:          []AccountGroup{{GroupID: groupID}},
				Credentials: map[string]any{
					"model_mapping": map[string]any{"claude-opus-4-8": "claude-opus-4-8"},
				},
			},
		},
		accountsByID: map[int64]*Account{},
	}
	require.False(t, repo.accounts[0].IsSchedulable(), "test account must be excluded from normal scheduling while cooling down")
	svc := &GatewayService{
		accountRepo:       repo,
		cfg:               testConfig(),
		schedulerSnapshot: &SchedulerSnapshotService{}, // diagnosis must bypass the transient-only snapshot
	}

	diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &groupID, "claude-opus-4-8", PlatformAnthropic)

	require.True(t, diag.HasAccountsInPool)
	require.True(t, diag.HasModelSupport, "a configured model remains supported while every matching account is temporarily cooling down")
}

func TestOpenAIDiagnoseModelAvailabilityForPlatform_RateLimitedSupportingAccountRemainsConfigured(t *testing.T) {
	groupID := int64(43)
	cooldownUntil := time.Now().Add(time.Hour)
	repo := &mockAccountRepoForPlatform{
		accounts: []Account{
			{
				ID:                     2,
				Platform:               PlatformOpenAI,
				Status:                 StatusActive,
				Schedulable:            true,
				RateLimitResetAt:       &cooldownUntil,
				OverloadUntil:          &cooldownUntil,
				TempUnschedulableUntil: &cooldownUntil,
				AccountGroups:          []AccountGroup{{GroupID: groupID}},
				Credentials: map[string]any{
					"model_mapping": map[string]any{"claude-opus-4-8": "claude-opus-4-8"},
				},
			},
		},
		accountsByID: map[int64]*Account{},
	}
	require.False(t, repo.accounts[0].IsSchedulable(), "test account must be excluded from normal scheduling while cooling down")
	svc := &OpenAIGatewayService{
		accountRepo:       repo,
		cfg:               testConfig(),
		schedulerSnapshot: &SchedulerSnapshotService{}, // diagnosis must bypass the transient-only snapshot
	}

	diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &groupID, "claude-opus-4-8", PlatformOpenAI)

	require.True(t, diag.HasAccountsInPool)
	require.True(t, diag.HasModelSupport, "OpenAI-compatible diagnosis must keep transiently limited supporting accounts in the configured pool")
}

func TestDiagnoseModelAvailabilityForPlatform_WrongPlatformFiltersOut(t *testing.T) {
	// Group has only Anthropic accounts; user routes to OpenAI gateway.
	// Diagnosis must NOT see Anthropic accounts (listSchedulableAccounts filters
	// by platform), so HasAccountsInPool is false and the caller stays on 503.
	repo := &mockAccountRepoForPlatform{
		accounts: []Account{
			{
				ID:          1,
				Platform:    PlatformAnthropic,
				Status:      StatusActive,
				Schedulable: true,
				Credentials: map[string]any{"model_mapping": map[string]any{"claude-sonnet-4-5": "claude-sonnet-4-5"}},
			},
		},
		accountsByID: map[int64]*Account{},
	}
	for i := range repo.accounts {
		repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
	}
	svc := &GatewayService{accountRepo: repo, cfg: testConfig()}

	diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), nil, "gpt-5", PlatformOpenAI)

	require.False(t, diag.HasAccountsInPool, "OpenAI route must not see Anthropic accounts in pool")
	require.False(t, diag.HasModelSupport)
}

func retryAfterTestAccount(id int64, platform string, groupID int64, cooldown time.Duration) Account {
	acc := Account{
		ID:            id,
		Platform:      platform,
		Status:        StatusActive,
		Schedulable:   true,
		AccountGroups: []AccountGroup{{GroupID: groupID}},
		Credentials: map[string]any{
			"model_mapping": map[string]any{"claude-opus-4-8": "claude-opus-4-8"},
		},
	}
	if cooldown > 0 {
		until := time.Now().Add(cooldown)
		acc.RateLimitResetAt = &until
	}
	return acc
}

func TestDiagnoseModelAvailability_RetryAfterHint(t *testing.T) {
	groupID := int64(44)
	tests := []struct {
		name      string
		cooldowns []time.Duration
		want      func(t *testing.T, seconds int)
	}{
		{
			name:      "mixed pool with runtime-filtered account omits hint",
			cooldowns: []time.Duration{0, 2 * time.Hour},
			want:      func(t *testing.T, s int) { require.Equal(t, 0, s) },
		},
		{
			name:      "all cooling picks earliest",
			cooldowns: []time.Duration{90 * time.Second, 2 * time.Hour},
			want:      func(t *testing.T, s int) { require.InDelta(t, 90, s, 2) },
		},
		{
			name:      "all cooling is capped at the default maximum",
			cooldowns: []time.Duration{2 * time.Hour, 3 * time.Hour},
			want:      func(t *testing.T, s int) { require.Equal(t, DownstreamRetryAfterMaxSeconds(nil), s) },
		},
	}
	for _, tt := range tests {
		t.Run("anthropic/"+tt.name, func(t *testing.T) {
			repo := &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{}}
			for i, c := range tt.cooldowns {
				repo.accounts = append(repo.accounts, retryAfterTestAccount(int64(i+1), PlatformAnthropic, groupID, c))
			}
			svc := &GatewayService{accountRepo: repo, cfg: testConfig(), schedulerSnapshot: &SchedulerSnapshotService{}}
			diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &groupID, "claude-opus-4-8", PlatformAnthropic)
			require.True(t, diag.HasModelSupport)
			tt.want(t, diag.RetryAfterSeconds)
		})
		t.Run("openai/"+tt.name, func(t *testing.T) {
			repo := &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{}}
			for i, c := range tt.cooldowns {
				repo.accounts = append(repo.accounts, retryAfterTestAccount(int64(i+1), PlatformOpenAI, groupID, c))
			}
			svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig(), schedulerSnapshot: &SchedulerSnapshotService{}}
			diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &groupID, "claude-opus-4-8", PlatformOpenAI)
			require.True(t, diag.HasModelSupport)
			tt.want(t, diag.RetryAfterSeconds)
		})
	}
}

func TestDiagnoseModelAvailability_OpenAITransientCooldownContributesRetryAfter(t *testing.T) {
	groupID := int64(45)
	now := time.Now()

	t.Run("all supporting accounts transiently cooled reports shortest cooldown", func(t *testing.T) {
		acc1 := retryAfterTestAccount(1, PlatformOpenAI, groupID, 0)
		acc2 := retryAfterTestAccount(2, PlatformOpenAI, groupID, 0)
		repo := &mockAccountRepoForPlatform{
			accounts:     []Account{acc1, acc2},
			accountsByID: map[int64]*Account{1: &acc1, 2: &acc2},
		}
		svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig(), schedulerSnapshot: &SchedulerSnapshotService{}}
		// Account 1: streak 2 -> 10s cooldown
		svc.recordOpenAIAccountModelTransientFailure(&acc1, "claude-opus-4-8", now)
		svc.recordOpenAIAccountModelTransientFailure(&acc1, "claude-opus-4-8", now)
		// Account 2: streak 3 -> 45s cooldown
		svc.recordOpenAIAccountModelTransientFailure(&acc2, "claude-opus-4-8", now)
		svc.recordOpenAIAccountModelTransientFailure(&acc2, "claude-opus-4-8", now)
		svc.recordOpenAIAccountModelTransientFailure(&acc2, "claude-opus-4-8", now)

		diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &groupID, "claude-opus-4-8", PlatformOpenAI)
		require.True(t, diag.HasAccountsInPool)
		require.True(t, diag.HasModelSupport)
		require.InDelta(t, 10, diag.RetryAfterSeconds, 2)
	})

	t.Run("mixed pool with an uncooled supporting account omits retry-after", func(t *testing.T) {
		acc1 := retryAfterTestAccount(1, PlatformOpenAI, groupID, 0)
		acc2 := retryAfterTestAccount(2, PlatformOpenAI, groupID, 0)
		repo := &mockAccountRepoForPlatform{
			accounts:     []Account{acc1, acc2},
			accountsByID: map[int64]*Account{1: &acc1, 2: &acc2},
		}
		svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig(), schedulerSnapshot: &SchedulerSnapshotService{}}
		svc.recordOpenAIAccountModelTransientFailure(&acc1, "claude-opus-4-8", now)
		svc.recordOpenAIAccountModelTransientFailure(&acc1, "claude-opus-4-8", now)

		diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &groupID, "claude-opus-4-8", PlatformOpenAI)
		require.True(t, diag.HasModelSupport)
		require.Zero(t, diag.RetryAfterSeconds)
	})

	t.Run("cached snapshot recomputes transient retry-after live without extra DB queries", func(t *testing.T) {
		acc1 := retryAfterTestAccount(1, PlatformOpenAI, groupID, 0)
		countingRepo := &countingModelAvailabilityRepo{
			mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
				accounts:     []Account{acc1},
				accountsByID: map[int64]*Account{1: &acc1},
			},
		}
		svc := &OpenAIGatewayService{accountRepo: countingRepo, cfg: testConfig(), schedulerSnapshot: &SchedulerSnapshotService{}}
		ctx := context.Background()

		// Streak 1: not cooled yet -> caches snapshot with 1 DB query.
		svc.recordOpenAIAccountModelTransientFailure(&acc1, "claude-opus-4-8", time.Now())
		diag1 := svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "claude-opus-4-8", PlatformOpenAI)
		require.True(t, diag1.HasModelSupport)
		require.Zero(t, diag1.RetryAfterSeconds)
		require.Equal(t, int64(1), countingRepo.calls.Load())

		// Streak 2 within cache TTL: live transient cooldown immediately reflects ~10s without another DB query.
		svc.recordOpenAIAccountModelTransientFailure(&acc1, "claude-opus-4-8", time.Now())
		diag2 := svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "claude-opus-4-8", PlatformOpenAI)
		require.True(t, diag2.HasModelSupport)
		require.InDelta(t, 10, diag2.RetryAfterSeconds, 2)
		require.Equal(t, int64(1), countingRepo.calls.Load())

		// Success clears transient cooldown within cache TTL: RetryAfter immediately drops to 0 without another DB query.
		svc.clearOpenAIAccountModelTransientState(acc1.ID, "claude-opus-4-8")
		diag3 := svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "claude-opus-4-8", PlatformOpenAI)
		require.True(t, diag3.HasModelSupport)
		require.Zero(t, diag3.RetryAfterSeconds)
		require.Equal(t, int64(1), countingRepo.calls.Load())
	})
}
