package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func stickyModelCreds(models ...string) map[string]any {
	mm := make(map[string]any, len(models))
	for _, m := range models {
		mm[m] = m
	}
	return map[string]any{"model_mapping": mm}
}

func stickyTestAccount(id int64, priority int, groupID int64, creds map[string]any) Account {
	return Account{
		ID:          id,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 6,
		Priority:    priority,
		GroupIDs:    []int64{groupID},
		Credentials: creds,
	}
}

type failingLoadBatchConcurrencyCache struct {
	stubConcurrencyCache
}

func (failingLoadBatchConcurrencyCache) GetAccountsLoadBatch(context.Context, []AccountWithConcurrency) (map[int64]*AccountLoadInfo, error) {
	return nil, errors.New("load batch unavailable")
}

func TestOpenAISticky_UnsupportedModelKeepsBinding(t *testing.T) {
	groupID := int64(1)
	newAccounts := func() []Account {
		return []Account{
			stickyTestAccount(1, 1, groupID, stickyModelCreds("big-model")),
			stickyTestAccount(2, 9, groupID, stickyModelCreds("big-model", "small-model")),
		}
	}

	for _, tc := range []struct {
		name      string
		loadBatch bool
	}{
		{"load batch", true},
		{"non batch", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &stubGatewayCache{sessionBindings: map[string]int64{}}
			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Gateway.Scheduling.LoadBatchEnabled = tc.loadBatch
			svc := &OpenAIGatewayService{
				accountRepo:        stubOpenAIAccountRepo{accounts: newAccounts()},
				cache:              cache,
				cfg:                cfg,
				concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
			}

			for i, want := range []struct {
				model    string
				accID    int64
				preserve bool
				hit      bool
			}{
				{"big-model", 1, false, false},
				{"small-model", 2, true, false},
				{"big-model", 1, false, true},
			} {
				sel, err := svc.SelectAccountWithLoadAwareness(context.Background(), &groupID, "s", want.model, nil)
				require.NoError(t, err, "step %d", i)
				require.Equal(t, want.accID, sel.Account.ID, "step %d", i)
				require.Equal(t, want.preserve, sel.PreserveStickyBinding(), "step %d", i)
				require.Equal(t, want.hit, sel.stickySessionHit, "step %d", i)
				require.Equal(t, int64(1), cache.sessionBindings["openai:s"], "step %d", i)
				if sel.ReleaseFunc != nil {
					sel.ReleaseFunc()
				}
			}
		})
	}

	t.Run("load batch error fallback", func(t *testing.T) {
		cache := &stubGatewayCache{sessionBindings: map[string]int64{"openai:s": 1}}
		cfg := &config.Config{RunMode: config.RunModeStandard}
		cfg.Gateway.Scheduling.LoadBatchEnabled = true
		svc := &OpenAIGatewayService{
			accountRepo:        stubOpenAIAccountRepo{accounts: newAccounts()},
			cache:              cache,
			cfg:                cfg,
			concurrencyService: NewConcurrencyService(failingLoadBatchConcurrencyCache{}),
		}

		sel, err := svc.SelectAccountWithLoadAwareness(context.Background(), &groupID, "s", "small-model", nil)
		require.NoError(t, err)
		require.Equal(t, int64(2), sel.Account.ID)
		require.True(t, sel.PreserveStickyBinding())
		require.Equal(t, int64(1), cache.sessionBindings["openai:s"])
		if sel.ReleaseFunc != nil {
			sel.ReleaseFunc()
		}
	})

	t.Run("load batch wait plan", func(t *testing.T) {
		cache := &stubGatewayCache{sessionBindings: map[string]int64{"openai:s": 1}}
		cfg := &config.Config{RunMode: config.RunModeStandard}
		cfg.Gateway.Scheduling.LoadBatchEnabled = true
		concCache := stubConcurrencyCache{
			acquireResults: map[int64]bool{2: false},
			loadMap:        map[int64]*AccountLoadInfo{2: {AccountID: 2, LoadRate: 100}},
		}
		svc := &OpenAIGatewayService{
			accountRepo:        stubOpenAIAccountRepo{accounts: newAccounts()},
			cache:              cache,
			cfg:                cfg,
			concurrencyService: NewConcurrencyService(concCache),
		}

		sel, err := svc.SelectAccountWithLoadAwareness(context.Background(), &groupID, "s", "small-model", nil)
		require.NoError(t, err)
		require.Equal(t, int64(2), sel.Account.ID)
		require.False(t, sel.Acquired)
		require.NotNil(t, sel.WaitPlan)
		require.True(t, sel.PreserveStickyBinding())
		require.Equal(t, int64(1), cache.sessionBindings["openai:s"])
	})

	t.Run("direct select and token count", func(t *testing.T) {
		cache := &stubGatewayCache{sessionBindings: map[string]int64{"openai:s": 1}}
		svc := &OpenAIGatewayService{
			accountRepo: stubOpenAIAccountRepo{accounts: newAccounts()},
			cache:       cache,
			cfg:         &config.Config{RunMode: config.RunModeStandard},
		}

		acc, err := svc.SelectAccountForModelWithExclusions(context.Background(), &groupID, "s", "small-model", nil)
		require.NoError(t, err)
		require.Equal(t, int64(2), acc.ID)
		require.Equal(t, int64(1), cache.sessionBindings["openai:s"])

		countAcc, err := svc.SelectAccountForTokenCount(context.Background(), &groupID, "s", "small-model", "", PlatformOpenAI)
		require.NoError(t, err)
		require.Equal(t, int64(2), countAcc.ID)
		require.Equal(t, int64(1), cache.sessionBindings["openai:s"])

		mainAcc, err := svc.SelectAccountForModelWithExclusions(context.Background(), &groupID, "s", "big-model", nil)
		require.NoError(t, err)
		require.Equal(t, int64(1), mainAcc.ID)
	})
}

func TestOpenAISticky_AdvancedSchedulerUnsupportedModelKeepsBinding(t *testing.T) {
	groupID := int64(1)
	accounts := []Account{
		stickyTestAccount(1, 1, groupID, stickyModelCreds("big-model")),
		stickyTestAccount(2, 9, groupID, stickyModelCreds("big-model", "small-model")),
	}

	for _, tc := range []struct {
		name     string
		weighted string
	}{
		{"strict", "false"},
		{"weighted", "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()

			cache := &stubGatewayCache{sessionBindings: map[string]int64{"openai:s": 1}}
			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Gateway.Scheduling.LoadBatchEnabled = true
			svc := &OpenAIGatewayService{
				accountRepo:        stubOpenAIAccountRepo{accounts: accounts},
				cache:              cache,
				cfg:                cfg,
				rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("true", tc.weighted),
				concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
			}

			sel, dec, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", "s", "small-model", nil, OpenAIUpstreamTransportAny, false)
			require.NoError(t, err)
			require.Equal(t, int64(2), sel.Account.ID)
			require.False(t, dec.StickySessionHit)
			require.True(t, sel.PreserveStickyBinding())
			require.Equal(t, int64(1), cache.sessionBindings["openai:s"])
			if sel.ReleaseFunc != nil {
				sel.ReleaseFunc()
			}

			selMain, decMain, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", "s", "big-model", nil, OpenAIUpstreamTransportAny, false)
			require.NoError(t, err)
			require.Equal(t, int64(1), selMain.Account.ID)
			require.True(t, decMain.StickySessionHit)
			require.Equal(t, int64(1), cache.sessionBindings["openai:s"])
			if selMain.ReleaseFunc != nil {
				selMain.ReleaseFunc()
			}
		})
	}
}

func TestOpenAISticky_StaleSnapshotUnsupportedModelKeepsBinding(t *testing.T) {
	groupID := int64(1)
	staleAcc1 := stickyTestAccount(1, 1, groupID, stickyModelCreds("big-model", "small-model"))
	freshAcc1 := stickyTestAccount(1, 1, groupID, stickyModelCreds("big-model"))
	acc2 := stickyTestAccount(2, 9, groupID, stickyModelCreds("big-model", "small-model"))

	for _, tc := range []struct {
		name      string
		loadBatch bool
		advanced  bool
		weighted  string
		concCache ConcurrencyCache
		wantWait  bool
	}{
		{name: "legacy load batch", loadBatch: true},
		{name: "legacy non batch", loadBatch: false},
		{name: "advanced strict", loadBatch: true, advanced: true, weighted: "false"},
		{name: "advanced weighted acquire", loadBatch: true, advanced: true, weighted: "true"},
		{
			name: "advanced weighted busy fallback", loadBatch: true, advanced: true, weighted: "true", wantWait: true,
			concCache: stubConcurrencyCache{
				acquireResults: map[int64]bool{1: true, 2: false},
				loadMap:        map[int64]*AccountLoadInfo{1: {AccountID: 1, LoadRate: 0}, 2: {AccountID: 2, LoadRate: 100}},
			},
		},
		{
			name: "advanced weighted sticky full", loadBatch: true, advanced: true, weighted: "true",
			concCache: stubConcurrencyCache{
				acquireResults: map[int64]bool{1: false, 2: true},
				loadMap:        map[int64]*AccountLoadInfo{1: {AccountID: 1, CurrentConcurrency: 6, LoadRate: 100}, 2: {AccountID: 2, LoadRate: 0}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()

			cache := &stubGatewayCache{sessionBindings: map[string]int64{"openai:s": 1}}
			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Gateway.Scheduling.LoadBatchEnabled = tc.loadBatch
			concCache := tc.concCache
			if concCache == nil {
				concCache = stubConcurrencyCache{}
			}
			svc := &OpenAIGatewayService{
				accountRepo:        stubOpenAIAccountRepo{accounts: []Account{freshAcc1, acc2}},
				cache:              cache,
				cfg:                cfg,
				concurrencyService: NewConcurrencyService(concCache),
				schedulerSnapshot: &SchedulerSnapshotService{cache: &openAISnapshotCacheStub{
					snapshotAccounts: []*Account{&staleAcc1, &acc2},
					accountsByID:     map[int64]*Account{1: &staleAcc1, 2: &acc2},
				}},
			}
			if tc.advanced {
				svc.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true", tc.weighted)
			}

			var (
				sel *AccountSelectionResult
				err error
			)
			if tc.advanced {
				sel, _, err = svc.SelectAccountWithScheduler(context.Background(), &groupID, "", "s", "small-model", nil, OpenAIUpstreamTransportAny, false)
			} else {
				sel, err = svc.SelectAccountWithLoadAwareness(context.Background(), &groupID, "s", "small-model", nil)
			}
			require.NoError(t, err)
			require.Equal(t, int64(2), sel.Account.ID)
			require.True(t, sel.PreserveStickyBinding())
			if tc.wantWait {
				require.False(t, sel.Acquired)
				require.NotNil(t, sel.WaitPlan)
			}
			require.Equal(t, int64(1), cache.sessionBindings["openai:s"])
			require.Zero(t, cache.deletedSessions["openai:s"])
			if sel.ReleaseFunc != nil {
				sel.ReleaseFunc()
			}
		})
	}
}

func TestOpenAISticky_UnsupportedModelRebindsWhenStickyInvalid(t *testing.T) {
	groupID := int64(1)
	resetAt := time.Now().Add(10 * time.Minute)

	for _, tc := range []struct {
		name           string
		model          string
		excluded       map[int64]struct{}
		requireCompact bool
		reqCap         OpenAIEndpointCapability
		reqImgCap      OpenAIImagesCapability
		mutate         func(acc1, acc2 *Account)
	}{
		{
			name:   "removed from group",
			model:  "small-model",
			mutate: func(acc1, _ *Account) { acc1.GroupIDs = []int64{99} },
		},
		{
			name:   "unschedulable",
			model:  "small-model",
			mutate: func(acc1, _ *Account) { acc1.Schedulable = false },
		},
		{
			name:   "rate limited",
			model:  "small-model",
			mutate: func(acc1, _ *Account) { acc1.RateLimitResetAt = &resetAt },
		},
		{
			name:     "excluded on failover",
			model:    "small-model",
			excluded: map[int64]struct{}{1: {}},
		},
		{
			name:   "capability mismatch",
			model:  "text-embedding-3-small",
			reqCap: OpenAIEndpointCapabilityEmbeddings,
			mutate: func(acc1, acc2 *Account) {
				acc1.Credentials["openai_capabilities"] = []any{"chat_completions"}
				acc2.Credentials = stickyModelCreds("big-model", "text-embedding-3-small")
				acc2.Credentials["openai_capabilities"] = []any{"chat_completions", "embeddings"}
			},
		},
		{
			name:           "compact unsupported",
			model:          "small-model",
			requireCompact: true,
			mutate: func(acc1, acc2 *Account) {
				acc1.Extra = map[string]any{"openai_compact_supported": false}
				acc2.Extra = map[string]any{"openai_compact_supported": true}
			},
		},
		{
			name:      "image capability mismatch",
			model:     "gpt-image-1",
			reqImgCap: OpenAIImagesCapabilityAPIKey,
			mutate: func(acc1, acc2 *Account) {
				acc1.Type = AccountTypeOAuth
				acc2.Credentials = stickyModelCreds("big-model", "gpt-image-1")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acc1 := stickyTestAccount(1, 1, groupID, stickyModelCreds("big-model"))
			acc2 := stickyTestAccount(2, 9, groupID, stickyModelCreds("big-model", "small-model"))
			if tc.mutate != nil {
				tc.mutate(&acc1, &acc2)
			}

			cache := &stubGatewayCache{sessionBindings: map[string]int64{"openai:s": 1}}
			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Gateway.Scheduling.LoadBatchEnabled = true
			svc := &OpenAIGatewayService{
				accountRepo:        stubOpenAIAccountRepo{accounts: []Account{acc1, acc2}},
				cache:              cache,
				cfg:                cfg,
				concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
			}

			sel, err := svc.selectAccountWithLoadAwareness(
				context.Background(),
				&groupID,
				PlatformOpenAI,
				"s",
				tc.model,
				tc.excluded,
				tc.requireCompact,
				tc.reqCap,
				tc.reqImgCap,
				true,
				OpenAIUpstreamTransportAny,
			)
			require.NoError(t, err)
			require.Equal(t, int64(2), sel.Account.ID)
			require.False(t, sel.PreserveStickyBinding())
			require.Equal(t, int64(2), cache.sessionBindings["openai:s"])
			if sel.ReleaseFunc != nil {
				sel.ReleaseFunc()
			}
		})
	}
}
