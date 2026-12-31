//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

// loadAwareRestrictionFixture 构造走负载感知路径（load_batch 开启 + 并发服务存在）的
// GatewayService：分组 10 绑定 upstream 计费基准的渠道，定价列表只允许 claude-sonnet-4-6。
// 账号 1 把 claude-fable-5-1 映射为自身（不在定价列表），账号 2 映射为 claude-sonnet-4-6（在列表）。
type loadAwareRestrictionFixture struct {
	svc              *GatewayService
	ctx              context.Context
	groupID          int64
	cache            *mockGatewayCacheForPlatform
	concurrencyCache *mockConcurrencyCache
}

func newLoadAwareRestrictionFixture(t *testing.T, restrict bool, sessionBindings map[string]int64, routing map[string][]int64) *loadAwareRestrictionFixture {
	t.Helper()

	groupID := int64(10)
	ch := Channel{
		ID:                 1,
		Status:             StatusActive,
		GroupIDs:           []int64{groupID},
		RestrictModels:     restrict,
		BillingModelSource: BillingModelSourceUpstream,
		ModelPricing: []ChannelModelPricing{
			{Platform: PlatformAnthropic, Models: []string{"claude-sonnet-4-6"}},
		},
	}
	channelSvc := newTestChannelService(makeStandardRepo(ch, map[int64]string{groupID: PlatformAnthropic}))

	accountRepo := &mockAccountRepoForPlatform{
		accounts: []Account{
			{
				ID: 1, Platform: PlatformAnthropic, Priority: 1, Status: StatusActive, Schedulable: true, Concurrency: 5,
				AccountGroups: []AccountGroup{{GroupID: groupID}},
				Credentials: map[string]any{
					"model_mapping": map[string]any{"claude-fable-5-1": "claude-fable-5-1"},
				},
			},
			{
				ID: 2, Platform: PlatformAnthropic, Priority: 2, Status: StatusActive, Schedulable: true, Concurrency: 5,
				AccountGroups: []AccountGroup{{GroupID: groupID}},
				Credentials: map[string]any{
					"model_mapping": map[string]any{"claude-fable-5-1": "claude-sonnet-4-6"},
				},
			},
		},
		accountsByID: map[int64]*Account{},
	}
	for i := range accountRepo.accounts {
		accountRepo.accountsByID[accountRepo.accounts[i].ID] = &accountRepo.accounts[i]
	}

	group := &Group{
		ID:                  groupID,
		Platform:            PlatformAnthropic,
		Status:              StatusActive,
		Hydrated:            true,
		ModelRoutingEnabled: len(routing) > 0,
		ModelRouting:        routing,
	}
	groupRepo := &mockGroupRepoForGateway{groups: map[int64]*Group{groupID: group}}

	cfg := testConfig()
	cfg.Gateway.Scheduling.LoadBatchEnabled = true
	cache := &mockGatewayCacheForPlatform{sessionBindings: sessionBindings}
	concurrencyCache := &mockConcurrencyCache{}

	svc := &GatewayService{
		accountRepo:        accountRepo,
		groupRepo:          groupRepo,
		channelService:     channelSvc,
		cache:              cache,
		cfg:                cfg,
		concurrencyService: NewConcurrencyService(concurrencyCache),
	}

	return &loadAwareRestrictionFixture{
		svc:              svc,
		ctx:              context.WithValue(context.Background(), ctxkey.Group, group),
		groupID:          groupID,
		cache:            cache,
		concurrencyCache: concurrencyCache,
	}
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionSkipsDisallowedAccount(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, nil, nil)
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "", "claude-fable-5-1", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Account)
	require.Equal(t, int64(2), result.Account.ID, "上游模型不在渠道定价列表的高优先级账号必须被跳过")
	require.Equal(t, 1, f.concurrencyCache.loadBatchCalls, "应经过 Layer 2 负载感知选择")
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionRejectsWhenAllAccountsDisallowed(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, nil, nil)
	// 账号 2 也改为映射到不在定价列表的模型
	f.svc.accountRepo.(*mockAccountRepoForPlatform).accounts[1].Credentials = map[string]any{
		"model_mapping": map[string]any{"claude-fable-5-1": "claude-fable-5-1"},
	}

	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "", "claude-fable-5-1", nil, "", 0)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.ErrorIs(t, err, ErrChannelModelRestricted)
	require.ErrorContains(t, err, "channel pricing restriction")
	require.Nil(t, result)
	require.Equal(t, 0, f.concurrencyCache.acquireAccountCalls, "没有合规候选时不应尝试占用任何账号槽位")
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionDoesNotMisreportWhenUnrestrictedAccountIsExcluded(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, nil, nil)
	// 账号 1 被渠道限制，账号 2 合规但本轮已被排除（模拟临时失败/限流场景）。
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "", "claude-fable-5-1", map[int64]struct{}{2: {}}, "", 0)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.NotErrorIs(t, err, ErrChannelModelRestricted, "池中仍存在不受渠道限制的模型候选时，不得误判为确定性渠道限制")
	require.Nil(t, result)
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionIgnoresStickyAccount(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, map[string]int64{"sticky": 1}, nil)
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "sticky", "claude-fable-5-1", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Account)
	require.Equal(t, int64(2), result.Account.ID, "粘性账号的上游模型不在定价列表时不得沿用粘性会话")
	require.Equal(t, int64(2), f.cache.sessionBindings["sticky"], "粘性会话应重新绑定到合规账号")
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionFiltersRoutedAccounts(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, nil, map[string][]int64{"claude-fable-5-1": {1}})
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "", "claude-fable-5-1", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Account)
	require.Equal(t, int64(2), result.Account.ID, "模型路由指向的账号被渠道限制时应回退到合规账号")
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionRoutedStickyAccountNotHonored(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, map[string]int64{"sticky": 1}, map[string][]int64{"claude-fable-5-1": {1, 2}})
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "sticky", "claude-fable-5-1", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Account)
	require.Equal(t, int64(2), result.Account.ID, "路由列表内的粘性账号被渠道限制时不得沿用")
}

func TestSelectAccountWithLoadAwareness_RestrictModelsDisabledKeepsPriorityOrder(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, false, nil, nil)
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "", "claude-fable-5-1", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Account)
	require.Equal(t, int64(1), result.Account.ID, "未开启限制时不应因定价列表过滤账号")
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionDoesNotMisreportWhenUnrestrictedAccountIsRateLimited(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, nil, nil)
	resetAt := time.Now().Add(5 * time.Minute)
	// 账号 2 合规但正处于限流冷却，ListSchedulable* 不会返回它；持久化候选查询仍能看到它。
	f.svc.accountRepo.(*mockAccountRepoForPlatform).accounts[1].RateLimitResetAt = &resetAt

	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "", "claude-fable-5-1", nil, "", 0)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.NotErrorIs(t, err, ErrChannelModelRestricted, "合规账号处于临时限流时，不得误判为确定性渠道限制 404")
	require.Nil(t, result)
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionReturnsSentinelWhenUnrestrictedAccountIsDisabled(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, nil, nil)
	// 账号 2 被持久禁用/不可调度，池中只剩被渠道限制的账号 1。
	f.svc.accountRepo.(*mockAccountRepoForPlatform).accounts[1].Schedulable = false

	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "", "claude-fable-5-1", nil, "", 0)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.ErrorIs(t, err, ErrChannelModelRestricted, "仅剩被渠道限制的启用账号时应返回确定性渠道限制错误")
	require.Nil(t, result)
}

func TestSelectAccountForModelWithExclusions_UpstreamRestrictionSentinelSemantics(t *testing.T) {
	t.Parallel()

	t.Run("single_platform_all_persistent_accounts_restricted", func(t *testing.T) {
		f := newLoadAwareRestrictionFixture(t, true, nil, nil)
		f.svc.accountRepo.(*mockAccountRepoForPlatform).accounts[1].Credentials = map[string]any{
			"model_mapping": map[string]any{"claude-fable-5-1": "claude-fable-5-1"},
		}
		acc, err := f.svc.SelectAccountForModelWithExclusions(f.ctx, &f.groupID, "", "claude-fable-5-1", nil)
		require.Nil(t, acc)
		require.ErrorIs(t, err, ErrNoAvailableAccounts)
		require.ErrorIs(t, err, ErrChannelModelRestricted)
	})

	t.Run("single_platform_unrestricted_peer_rate_limited_does_not_return_sentinel", func(t *testing.T) {
		f := newLoadAwareRestrictionFixture(t, true, nil, nil)
		resetAt := time.Now().Add(5 * time.Minute)
		f.svc.accountRepo.(*mockAccountRepoForPlatform).accounts[1].RateLimitResetAt = &resetAt

		acc, err := f.svc.SelectAccountForModelWithExclusions(f.ctx, &f.groupID, "", "claude-fable-5-1", nil)
		require.Nil(t, acc)
		require.ErrorIs(t, err, ErrNoAvailableAccounts)
		require.NotErrorIs(t, err, ErrChannelModelRestricted)
	})

	t.Run("mixed_scheduling_all_persistent_accounts_restricted", func(t *testing.T) {
		f := newLoadAwareRestrictionFixture(t, true, nil, nil)
		repo := f.svc.accountRepo.(*mockAccountRepoForPlatform)
		repo.accounts = []Account{
			{
				ID: 1, Platform: PlatformAnthropic, Priority: 1, Status: StatusActive, Schedulable: true, Concurrency: 5,
				AccountGroups: []AccountGroup{{GroupID: f.groupID}},
				Credentials:   map[string]any{"model_mapping": map[string]any{"claude-fable-5-1": "claude-fable-5-1"}},
			},
			{
				ID: 3, Platform: PlatformAntigravity, Priority: 2, Status: StatusActive, Schedulable: true, Concurrency: 5,
				AccountGroups: []AccountGroup{{GroupID: f.groupID}},
				Extra:         map[string]any{"mixed_scheduling": true},
				Credentials:   map[string]any{"model_mapping": map[string]any{"claude-fable-5-1": "claude-fable-5-1"}},
			},
		}
		acc, err := f.svc.selectAccountWithMixedScheduling(f.ctx, &f.groupID, "", "claude-fable-5-1", nil, PlatformAnthropic)
		require.Nil(t, acc)
		require.ErrorIs(t, err, ErrNoAvailableAccounts)
		require.ErrorIs(t, err, ErrChannelModelRestricted)
	})
}

func TestHasPersistentUnrestrictedModelCapableAccount_CompositePoolIgnoresTransientQuotaAutoPause(t *testing.T) {
	t.Parallel()

	groupID := int64(20)
	repo := &mockAccountRepoForPlatform{
		accounts: []Account{
			{
				ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
				AccountGroups: []AccountGroup{{GroupID: groupID}},
				Credentials:   map[string]any{"model_mapping": map[string]any{"gpt-5.4": "blocked-upstream"}},
			},
			{
				// Persistently active/schedulable OpenAI OAuth peer with transient 5h quota auto-pause.
				ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
				AccountGroups: []AccountGroup{{GroupID: groupID}},
				Credentials:   map[string]any{"model_mapping": map[string]any{"gpt-5.4": "gpt-5.4"}},
				Extra: map[string]any{
					"codex_5h_used_percent":  100.0,
					"codex_5h_reset_after":   3600,
					"codex_usage_updated_at": time.Now().UTC().Format(time.RFC3339),
				},
			},
		},
		accountsByID: map[int64]*Account{},
	}
	svc := &GatewayService{accountRepo: repo, cfg: testConfig()}
	ctx := WithCompositeCandidatePlatforms(context.Background(), []string{PlatformAnthropic, PlatformOpenAI})

	hasUnrestricted := svc.hasPersistentUnrestrictedModelCapableAccount(
		ctx, &groupID, PlatformComposite, false, "gpt-5.4",
		func(acc *Account) bool { return acc.ID == 1 },
	)
	require.True(t, hasUnrestricted, "transient quota auto-pause on a composite pool peer must not cause false 404")
}
