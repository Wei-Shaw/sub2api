package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type pinnedTestAccountRepo struct {
	schedulerGroupAwareOpenAIAccountRepo
	listGroupCalls int
}

func (r *pinnedTestAccountRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			acc := r.accounts[i]
			return &acc, nil
		}
	}
	return nil, ErrAccountNotFound
}

func (r *pinnedTestAccountRepo) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]Account, error) {
	r.listGroupCalls++
	return r.schedulerGroupAwareOpenAIAccountRepo.ListSchedulableByGroupIDAndPlatform(ctx, groupID, platform)
}

type pinnedTestGatewayCache struct {
	GatewayCache
	sessions map[string]int64
	setCalls int
	refCalls int
}

func (c *pinnedTestGatewayCache) GetSessionAccountID(_ context.Context, groupID int64, sessionHash string) (int64, error) {
	if c.sessions == nil {
		return 0, nil
	}
	return c.sessions[sessionHash], nil
}

func (c *pinnedTestGatewayCache) SetSessionAccountID(_ context.Context, groupID int64, sessionHash string, accountID int64, _ time.Duration) error {
	c.setCalls++
	if c.sessions == nil {
		c.sessions = map[string]int64{}
	}
	c.sessions[sessionHash] = accountID
	return nil
}

func (c *pinnedTestGatewayCache) RefreshSessionTTL(_ context.Context, _ int64, _ string, _ time.Duration) error {
	c.refCalls++
	return nil
}

func (c *pinnedTestGatewayCache) DeleteSessionAccountID(_ context.Context, _ int64, sessionHash string) error {
	delete(c.sessions, sessionHash)
	return nil
}

type pinnedTestWSStore struct {
	OpenAIWSStateStore
	responseAccounts map[string]int64
}

func (s *pinnedTestWSStore) GetResponseAccount(_ context.Context, _ int64, responseID string) (int64, error) {
	return s.responseAccounts[responseID], nil
}

func (s *pinnedTestWSStore) BindResponseAccount(_ context.Context, _ int64, responseID string, accountID int64, _ time.Duration) error {
	if s.responseAccounts == nil {
		s.responseAccounts = map[string]int64{}
	}
	s.responseAccounts[responseID] = accountID
	return nil
}

type pinnedTestSnapshotCache struct {
	SchedulerCache
	accountsByID map[int64]*Account
}

func (c *pinnedTestSnapshotCache) GetSnapshot(_ context.Context, _ SchedulerBucket) ([]*Account, bool, error) {
	// Return an empty group snapshot to verify pinned lookups never depend on the probe group cache.
	return []*Account{}, true, nil
}

func (c *pinnedTestSnapshotCache) GetAccount(_ context.Context, accountID int64) (*Account, error) {
	return c.accountsByID[accountID], nil
}

func TestPinnedAccountRoutingCoversAllSchedulingPaths(t *testing.T) {
	probeGroupID := int64(99)
	businessGroupID := int64(2)
	quarantineGroupID := int64(30)
	futureReset := time.Now().Add(time.Hour)

	accBusiness := Account{
		ID:          101,
		Name:        "business-acc",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 5,
		Priority:    1,
		GroupIDs:    []int64{businessGroupID},
		Extra: map[string]any{
			"openai_passthrough":                      true,
			"openai_oauth_responses_websockets_v2_mode": "ctx_pool",
		},
	}
	accQuarantine := Account{
		ID:          202,
		Name:        "quarantine-acc",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 5,
		Priority:    10,
		GroupIDs:    []int64{quarantineGroupID},
		Extra: map[string]any{
			"openai_passthrough":                      true,
			"openai_oauth_responses_websockets_v2_mode": "ctx_pool",
		},
	}
	accDisabled := Account{
		ID:          303,
		Name:        "disabled-acc",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: false,
		Concurrency: 5,
		GroupIDs:    []int64{businessGroupID},
	}
	accRateLimited := Account{
		ID:               404,
		Name:             "limited-acc",
		Platform:         PlatformOpenAI,
		Type:             AccountTypeOAuth,
		Status:           StatusActive,
		Schedulable:      true,
		Concurrency:      5,
		RateLimitResetAt: &futureReset,
		GroupIDs:         []int64{businessGroupID},
	}
	accGrok := Account{
		ID:          505,
		Name:        "grok-acc",
		Platform:    PlatformGrok,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 5,
		GroupIDs:    []int64{businessGroupID},
	}

	makeService := func(loadBatch bool, withSnapshot bool) (*OpenAIGatewayService, *pinnedTestAccountRepo, *pinnedTestGatewayCache) {
		repo := &pinnedTestAccountRepo{
			schedulerGroupAwareOpenAIAccountRepo: schedulerGroupAwareOpenAIAccountRepo{
				schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{
					accounts: []Account{accBusiness, accQuarantine, accDisabled, accRateLimited, accGrok},
				},
			},
		}
		gwCache := &pinnedTestGatewayCache{
			sessions: map[string]int64{
				"sess-1":        accBusiness.ID,
				"openai:sess-1": accBusiness.ID,
			},
		}
		wsStore := &pinnedTestWSStore{
			responseAccounts: map[string]int64{
				"resp_123": accBusiness.ID,
			},
		}
		cfg := &config.Config{
			RunMode: config.RunModeStandard,
			Gateway: config.GatewayConfig{
				ProbeGroupID: probeGroupID,
				OpenAIWS: config.GatewayOpenAIWSConfig{
					Enabled:             true,
					ModeRouterV2Enabled: true,
					IngressModeDefault:  OpenAIWSIngressModeCtxPool,
				},
				Scheduling: config.GatewaySchedulingConfig{
					LoadBatchEnabled:         loadBatch,
					StickySessionMaxWaiting:  1,
					StickySessionWaitTimeout: time.Second,
					FallbackWaitTimeout:      time.Second,
					FallbackMaxWaiting:       1,
					DbFallbackEnabled:        true,
					DbFallbackMaxQPS:         100,
				},
			},
		}
		concCache := &schedulerTestConcurrencyCache{
			loadMap: map[int64]*AccountLoadInfo{
				accBusiness.ID:   {AccountID: accBusiness.ID, LoadRate: 0},
				accQuarantine.ID: {AccountID: accQuarantine.ID, LoadRate: 0},
			},
			acquireResults: map[int64]bool{
				accBusiness.ID:   true,
				accQuarantine.ID: true,
			},
		}
		svc := &OpenAIGatewayService{
			accountRepo:        repo,
			cache:              gwCache,
			concurrencyService: NewConcurrencyService(concCache),
			cfg:                cfg,
			openaiWSStateStore: wsStore,
		}
		if withSnapshot {
			snapCache := &pinnedTestSnapshotCache{
				accountsByID: map[int64]*Account{
					accBusiness.ID:    &accBusiness,
					accQuarantine.ID:  &accQuarantine,
					accDisabled.ID:    &accDisabled,
					accRateLimited.ID: &accRateLimited,
					accGrok.ID:        &accGrok,
				},
			}
			svc.schedulerSnapshot = NewSchedulerSnapshotService(snapCache, nil, repo, nil, cfg)
		}
		return svc, repo, gwCache
	}

	t.Run("legacy load-batch HTTP and WS pin single account ignoring empty group cache and sticky", func(t *testing.T) {
		svc, repo, gwCache := makeService(true, true)
		ctx := WithPinnedAccountID(context.Background(), accQuarantine.ID)

		for _, transport := range []OpenAIUpstreamTransport{
			OpenAIUpstreamTransportAny,
			OpenAIUpstreamTransportResponsesWebsocketV2Ingress,
		} {
			sel, _, err := svc.SelectAccountWithSchedulerForCapability(
				ctx,
				&probeGroupID,
				"resp_123",
				"sess-1",
				"gpt-6.3-astra",
				nil,
				transport,
				"",
				false,
				false,
				true,
				PlatformOpenAI,
			)
			require.NoError(t, err)
			require.NotNil(t, sel)
			require.NotNil(t, sel.Account)
			require.Equal(t, accQuarantine.ID, sel.Account.ID)
			if sel.ReleaseFunc != nil {
				sel.ReleaseFunc()
			}
		}
		require.Equal(t, 0, repo.listGroupCalls, "pinned selection must not scan group bucket")
		require.Equal(t, 0, gwCache.setCalls, "pinned selection must not write sticky session")
		require.Equal(t, 0, gwCache.refCalls, "pinned selection must not refresh sticky session")
		require.Equal(t, accBusiness.ID, gwCache.sessions["sess-1"], "existing sticky session untouched")
	})

	t.Run("legacy non-load-batch path pins single account", func(t *testing.T) {
		svc, _, gwCache := makeService(false, false)
		ctx := WithPinnedAccountID(context.Background(), accQuarantine.ID)

		sel, _, err := svc.SelectAccountWithSchedulerForCapability(
			ctx,
			&probeGroupID,
			"resp_123",
			"sess-1",
			"gpt-6.3-astra",
			nil,
			OpenAIUpstreamTransportAny,
			"",
			false,
			false,
			true,
			PlatformOpenAI,
		)
		require.NoError(t, err)
		require.Equal(t, accQuarantine.ID, sel.Account.ID)
		require.Equal(t, 0, gwCache.setCalls)
	})

	t.Run("advanced scheduler pins single account and ignores sticky", func(t *testing.T) {
		svc, _, gwCache := makeService(true, true)
		scheduler := newDefaultOpenAIAccountScheduler(svc, newOpenAIAccountRuntimeStats())
		ctx := WithPinnedAccountID(context.Background(), accQuarantine.ID)

		sel, decision, err := scheduler.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:                 &probeGroupID,
			Platform:                PlatformOpenAI,
			SessionHash:             "sess-1",
			StickyAccountID:         accBusiness.ID,
			StickyPreviousAccountID: accBusiness.ID,
			PreviousResponseID:      "resp_123",
			RequestedModel:          "gpt-6.3-astra",
			RequiredTransport:       OpenAIUpstreamTransportAny,
		})
		require.NoError(t, err)
		require.NotNil(t, sel)
		require.Equal(t, accQuarantine.ID, sel.Account.ID)
		require.False(t, decision.StickySessionHit)
		require.False(t, decision.StickyPreviousHit)
		require.Equal(t, 0, gwCache.setCalls)
	})

	t.Run("excluded pinned account never fails over to another account", func(t *testing.T) {
		svc, _, _ := makeService(true, true)
		ctx := WithPinnedAccountID(context.Background(), accQuarantine.ID)
		excluded := map[int64]struct{}{accQuarantine.ID: {}}

		sel, _, err := svc.SelectAccountWithSchedulerForCapability(
			ctx,
			&probeGroupID,
			"",
			"",
			"gpt-6.3-astra",
			excluded,
			OpenAIUpstreamTransportAny,
			"",
			false,
			false,
			true,
			PlatformOpenAI,
		)
		require.ErrorIs(t, err, ErrNoAvailableAccounts)
		require.Nil(t, sel)
	})

	t.Run("disabled, rate-limited, missing, and wrong-platform pinned accounts return ErrNoAvailableAccounts", func(t *testing.T) {
		svc, _, _ := makeService(true, true)

		for _, targetID := range []int64{accDisabled.ID, accRateLimited.ID, 999999, accGrok.ID} {
			ctx := WithPinnedAccountID(context.Background(), targetID)
			sel, _, err := svc.SelectAccountWithSchedulerForCapability(
				ctx,
				&probeGroupID,
				"",
				"",
				"gpt-6.3-astra",
				nil,
				OpenAIUpstreamTransportAny,
				"",
				false,
				false,
				true,
				PlatformOpenAI,
			)
			require.ErrorIs(t, err, ErrNoAvailableAccounts, "targetID=%d", targetID)
			require.Nil(t, sel, "targetID=%d", targetID)
		}
	})

	t.Run("ordinary non-pinned request keeps exact group and sticky behavior", func(t *testing.T) {
		svc, repo, gwCache := makeService(true, false)

		// Empty probe group without pinned header finds no accounts.
		sel, _, err := svc.SelectAccountWithSchedulerForCapability(
			context.Background(),
			&probeGroupID,
			"",
			"",
			"gpt-6.3-astra",
			nil,
			OpenAIUpstreamTransportAny,
			"",
			false,
			false,
			true,
			PlatformOpenAI,
		)
		require.ErrorIs(t, err, ErrNoAvailableAccounts)
		require.Nil(t, sel)

		// Business group uses its own group and sticky session normally.
		sel, _, err = svc.SelectAccountWithSchedulerForCapability(
			context.Background(),
			&businessGroupID,
			"",
			"sess-1",
			"gpt-6.3-astra",
			nil,
			OpenAIUpstreamTransportAny,
			"",
			false,
			false,
			true,
			PlatformOpenAI,
		)
		require.NoError(t, err)
		require.Equal(t, accBusiness.ID, sel.Account.ID)
		require.Greater(t, repo.listGroupCalls, 0)
		require.Greater(t, gwCache.refCalls, 0)

		// Ordinary non-sticky request writes sticky binding normally.
		sel, _, err = svc.SelectAccountWithSchedulerForCapability(
			context.Background(),
			&businessGroupID,
			"",
			"sess-new",
			"gpt-6.3-astra",
			nil,
			OpenAIUpstreamTransportAny,
			"",
			false,
			false,
			true,
			PlatformOpenAI,
		)
		require.NoError(t, err)
		require.Equal(t, accBusiness.ID, sel.Account.ID)
		require.Greater(t, gwCache.setCalls, 0)
	})

	t.Run("BindStickySession and response affinity writes are no-ops under pinned context", func(t *testing.T) {
		svc, _, gwCache := makeService(true, false)
		pinnedCtx := WithPinnedAccountID(context.Background(), accQuarantine.ID)
		require.NoError(t, svc.BindStickySession(pinnedCtx, &probeGroupID, "sess-2", accQuarantine.ID))
		require.NoError(t, svc.deleteStickySessionAccountID(pinnedCtx, &probeGroupID, "sess-1"))
		require.Equal(t, 0, gwCache.setCalls)
		_, exists := gwCache.sessions["sess-2"]
		require.False(t, exists)
		// Pre-existing sticky session must not be deleted by a pinned probe.
		require.Equal(t, accBusiness.ID, gwCache.sessions["sess-1"])

		// WS state store accessor returns nil under pinned context.
		require.Nil(t, svc.getOpenAIWSStateStoreForContext(pinnedCtx))
		require.NotNil(t, svc.getOpenAIWSStateStoreForContext(context.Background()))

		// Direct calls to real defaultOpenAIWSStateStore under pinned context must not write Redis or memory.
		store := NewOpenAIWSStateStore(gwCache)
		svc.openaiWSStateStore = store
		require.NoError(t, store.BindResponseAccount(pinnedCtx, probeGroupID, "resp_pinned_1", accQuarantine.ID, time.Minute))
		require.NoError(t, store.BindHTTPResponseOwner(pinnedCtx, probeGroupID, "resp_pinned_1", 10, 20, time.Minute))
		require.Equal(t, 0, gwCache.setCalls)

		gotAcct, err := store.GetResponseAccount(context.Background(), probeGroupID, "resp_pinned_1")
		require.NoError(t, err)
		require.Equal(t, int64(0), gotAcct)
		_, _, foundOwner, err := store.GetHTTPResponseOwner(context.Background(), probeGroupID, "resp_pinned_1")
		require.NoError(t, err)
		require.False(t, foundOwner)
		require.False(t, svc.HasPreviousResponseBinding(pinnedCtx, &probeGroupID, "resp_prev_1"))

		// bindHTTPResponseAccount must not write response->account or owner when ctx is pinned.
		svc.bindHTTPResponseAccount(pinnedCtx, nil, &accQuarantine, "resp_pinned_http")
		require.Equal(t, 0, gwCache.setCalls)
		gotAcct, err = store.GetResponseAccount(context.Background(), probeGroupID, "resp_pinned_http")
		require.NoError(t, err)
		require.Equal(t, int64(0), gotAcct)

		// Unpinned context still writes response affinity normally.
		require.NoError(t, store.BindResponseAccount(context.Background(), businessGroupID, "resp_norm_1", accBusiness.ID, time.Minute))
		require.Greater(t, gwCache.setCalls, 0)
		gotAcct, err = store.GetResponseAccount(context.Background(), businessGroupID, "resp_norm_1")
		require.NoError(t, err)
		require.Equal(t, accBusiness.ID, gotAcct)
		// Pinned context cannot read or delete the unpinned binding.
		gotPinnedRead, err := store.GetResponseAccount(pinnedCtx, businessGroupID, "resp_norm_1")
		require.NoError(t, err)
		require.Equal(t, int64(0), gotPinnedRead)
		require.NoError(t, store.DeleteResponseAccount(pinnedCtx, businessGroupID, "resp_norm_1"))
		gotAfterPinnedDel, err := store.GetResponseAccount(context.Background(), businessGroupID, "resp_norm_1")
		require.NoError(t, err)
		require.Equal(t, accBusiness.ID, gotAfterPinnedDel)
	})

	t.Run("WS session preemption is completely bypassed under pinned context", func(t *testing.T) {
		svc, _, gwCache := makeService(true, false)
		svc.openaiWSStateStore = NewOpenAIWSStateStore(gwCache)
		pinnedCtxA := WithPinnedAccountID(context.Background(), accBusiness.ID)
		pinnedCtxB := WithPinnedAccountID(context.Background(), accQuarantine.ID)

		preemptedB := false
		ctxB, cleanupB, armedB, prevB := svc.beginOpenAIWSSessionPreemptContext(
			pinnedCtxB,
			&accQuarantine,
			probeGroupID,
			42,
			"review-a",
			false,
			func() { preemptedB = true },
		)
		defer cleanupB()
		require.False(t, armedB)
		require.False(t, prevB)
		require.NoError(t, ctxB.Err())

		_, cleanupA, armedA, prevA := svc.beginOpenAIWSSessionPreemptContext(
			pinnedCtxA,
			&accBusiness,
			probeGroupID,
			42,
			"review-a",
			false,
			nil,
		)
		defer cleanupA()
		require.False(t, armedA)
		require.False(t, prevA)
		require.False(t, preemptedB)
		require.NoError(t, ctxB.Err())

		// Ordinary non-pinned WS ctx_pool connections still arm preemption normally.
		preemptedNormCh := make(chan struct{})
		normCtx1, normCleanup1, normArmed1, normPrev1 := svc.beginOpenAIWSSessionPreemptContext(
			context.Background(),
			&accBusiness,
			businessGroupID,
			42,
			"review-a",
			false,
			func() { close(preemptedNormCh) },
		)
		defer normCleanup1()
		require.True(t, normArmed1)
		require.False(t, normPrev1)

		_, normCleanup2, normArmed2, normPrev2 := svc.beginOpenAIWSSessionPreemptContext(
			context.Background(),
			&accBusiness,
			businessGroupID,
			42,
			"review-a",
			false,
			nil,
		)
		defer normCleanup2()
		require.True(t, normArmed2)
		require.True(t, normPrev2)
		select {
		case <-preemptedNormCh:
		case <-time.After(2 * time.Second):
			t.Fatal("expected ordinary non-pinned WS session to be preempted")
		}
		select {
		case <-normCtx1.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("expected ordinary non-pinned WS session context to be canceled")
		}
		require.Error(t, normCtx1.Err())
	})

	t.Run("pinned account header is never in upstream allowed header whitelists", func(t *testing.T) {
		lower := strings.ToLower(PinnedAccountHeader)
		require.False(t, openaiAllowedHeaders[lower])
		require.False(t, openaiPassthroughAllowedHeaders[lower])
		require.False(t, openaiCCRawAllowedHeaders[lower])
	})
}
