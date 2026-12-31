//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newLegacySchedulerDecisionTestAccounts(groupID int64, secondWSEnabled bool) []Account {
	return []Account{
		{
			ID: 38101, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0,
			GroupIDs: []int64{groupID},
			Extra:    map[string]any{"openai_apikey_responses_websockets_v2_enabled": true},
		},
		{
			ID: 38102, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 5,
			GroupIDs: []int64{groupID},
			Extra:    map[string]any{"openai_apikey_responses_websockets_v2_enabled": secondWSEnabled},
		},
	}
}

func newLegacySchedulerDecisionTestService(accounts []Account, loadBatch bool, concurrency ConcurrencyCache) *OpenAIGatewayService {
	cfg := newSchedulerTestOpenAIWSV2Config()
	cfg.Gateway.Scheduling.LoadBatchEnabled = loadBatch
	return &OpenAIGatewayService{
		accountRepo:        schedulerTestOpenAIAccountRepo{accounts: accounts},
		cache:              &schedulerTestGatewayCache{},
		cfg:                cfg,
		concurrencyService: NewConcurrencyService(concurrency),
	}
}

func releaseLegacySchedulerDecisionSelection(selection *AccountSelectionResult) {
	if selection != nil && selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

func TestLegacySchedulerDecision_StickySessionLayer(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	ctx := context.Background()
	groupID := int64(38100)
	for _, loadBatch := range []bool{true, false} {
		name := "load_batch"
		if !loadBatch {
			name = "priority_lru"
		}
		t.Run(name, func(t *testing.T) {
			svc := newLegacySchedulerDecisionTestService(newLegacySchedulerDecisionTestAccounts(groupID, true), loadBatch, schedulerTestConcurrencyCache{})
			sessionHash := "legacy-sticky-session"
			require.NoError(t, svc.setStickySessionAccountID(ctx, &groupID, sessionHash, 38102, time.Hour))

			selection, decision, err := svc.SelectAccountWithSchedulerForCapability(
				ctx, &groupID, "", sessionHash, "gpt-5.1", nil,
				OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityChatCompletions, false, false, true,
			)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.NotNil(t, selection.Account)
			releaseLegacySchedulerDecisionSelection(selection)
			require.Equal(t, int64(38102), selection.Account.ID, "sticky binding must win over priority order")
			require.Equal(t, openAIAccountScheduleLayerSessionSticky, decision.Layer)
			require.True(t, decision.StickySessionHit)
			require.False(t, decision.StickyPreviousHit)
			require.Equal(t, int64(38102), decision.SelectedAccountID)
			require.Equal(t, AccountTypeAPIKey, decision.SelectedAccountType)

			selection, decision, err = svc.SelectAccountWithSchedulerForCapability(
				ctx, &groupID, "", "", "gpt-5.1", nil,
				OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityChatCompletions, false, false, true,
			)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.NotNil(t, selection.Account)
			releaseLegacySchedulerDecisionSelection(selection)
			require.Equal(t, int64(38101), selection.Account.ID)
			require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
			require.False(t, decision.StickySessionHit)
			require.Equal(t, int64(38101), decision.SelectedAccountID)
		})
	}
}

func TestLegacySchedulerDecision_WebSocketProbePreservesHTTPBinding(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	ctx := context.Background()
	groupID := int64(38100)
	const session = "codex-session"
	const mode = "openai_oauth_responses_websockets_v2_mode"
	for _, tc := range []struct {
		name    string
		batch   bool
		loadErr error
	}{
		{"load_batch", true, nil},
		{"load_fallback", true, errors.New("load unavailable")},
		{"priority_lru", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := newLegacySchedulerDecisionTestAccounts(groupID, false)
			for i := range accounts {
				accounts[i].Type = AccountTypeOAuth
				accounts[i].Extra = map[string]any{mode: OpenAIWSIngressModeOff}
			}
			svc := newLegacySchedulerDecisionTestService(accounts, tc.batch, schedulerTestConcurrencyCache{loadBatchErr: tc.loadErr})
			svc.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
			selectFor := func(transport OpenAIUpstreamTransport) (*AccountSelectionResult, error) {
				selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", session, "gpt-6.3-astra", nil, transport, false)
				releaseLegacySchedulerDecisionSelection(selection)
				return selection, err
			}
			_, err := selectFor(OpenAIUpstreamTransportResponsesWebsocketV2Ingress)
			require.Error(t, err)
			require.Empty(t, svc.cache.(*schedulerTestGatewayCache).sessionBindings)

			require.NoError(t, svc.BindStickySession(ctx, &groupID, session, accounts[1].ID))
			for range 3 {
				_, err = selectFor(OpenAIUpstreamTransportResponsesWebsocketV2Ingress)
				require.Error(t, err)
				http, err := selectFor(OpenAIUpstreamTransportHTTPSSE)
				require.NoError(t, err)
				require.Equal(t, accounts[1].ID, http.Account.ID)
			}

			// A successful WS selection must still establish a new binding.
			accounts[0].Extra[mode] = OpenAIWSIngressModeHTTPBridge
			ws, err := selectFor(OpenAIUpstreamTransportResponsesWebsocketV2Ingress)
			require.NoError(t, err)
			require.Equal(t, accounts[0].ID, ws.Account.ID)
			bound, err := svc.getStickySessionAccountID(ctx, &groupID, session)
			require.NoError(t, err)
			require.Equal(t, accounts[0].ID, bound)
		})
	}
}

type legacySnapshotUpdateOnAcquire struct {
	schedulerTestConcurrencyCache
	snapshot *openAISnapshotCacheStub
	updated  *Account
}

func (c legacySnapshotUpdateOnAcquire) AcquireAccountSlot(ctx context.Context, id int64, maxConcurrency int, requestID string) (bool, error) {
	if id == c.updated.ID {
		c.snapshot.accountsByID[id] = c.updated
	}
	return c.schedulerTestConcurrencyCache.AcquireAccountSlot(ctx, id, maxConcurrency, requestID)
}

func TestLegacySchedulerDecision_WebSocketDisabledDuringSlotAcquisition(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	ctx := context.Background()
	groupID := int64(38100)
	const session = "ws-snapshot-update"
	for _, tc := range []struct {
		name     string
		acquired bool
	}{
		{"acquired", true},
		{"wait_plan", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := newLegacySchedulerDecisionTestAccounts(groupID, false)
			candidate, sticky := &accounts[0], &accounts[1]
			snapshot := &openAISnapshotCacheStub{
				snapshotAccounts: []*Account{candidate, sticky},
				accountsByID:     map[int64]*Account{candidate.ID: candidate, sticky.ID: sticky},
			}
			updated := *candidate
			updated.Extra = map[string]any{"openai_apikey_responses_websockets_v2_enabled": false}
			var released []int64
			svc := newLegacySchedulerDecisionTestService(accounts, false, legacySnapshotUpdateOnAcquire{
				schedulerTestConcurrencyCache: schedulerTestConcurrencyCache{
					acquireResults: map[int64]bool{candidate.ID: tc.acquired},
					releasedIDs:    &released,
				},
				snapshot: snapshot,
				updated:  &updated,
			})
			svc.schedulerSnapshot = &SchedulerSnapshotService{cache: snapshot, cfg: svc.cfg}
			require.NoError(t, svc.BindStickySession(ctx, &groupID, session, sticky.ID))

			_, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", session, "gpt-5.1", nil, OpenAIUpstreamTransportResponsesWebsocketV2Ingress, false)
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
			require.Same(t, &updated, snapshot.accountsByID[candidate.ID])
			if tc.acquired {
				require.Contains(t, released, candidate.ID)
			}
			bound, err := svc.getStickySessionAccountID(ctx, &groupID, session)
			require.NoError(t, err)
			require.Equal(t, sticky.ID, bound)
		})
	}
}

func TestLegacySchedulerDecision_PreviousResponseRouting(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	ctx := context.Background()
	groupID := int64(38110)
	responseID := "resp_legacy_route"

	t.Run("routes to the account owning the response", func(t *testing.T) {
		svc := newLegacySchedulerDecisionTestService(newLegacySchedulerDecisionTestAccounts(groupID, true), true, schedulerTestConcurrencyCache{})
		require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, groupID, responseID, 38102, time.Hour))

		selection, decision, err := svc.SelectAccountWithSchedulerForCapability(
			ctx, &groupID, responseID, "legacy-prev-session", "gpt-5.1", nil,
			OpenAIUpstreamTransportResponsesWebsocketV2Ingress, OpenAIEndpointCapabilityChatCompletions, false, true, true,
		)
		require.NoError(t, err)
		require.NotNil(t, selection)
		require.NotNil(t, selection.Account)
		releaseLegacySchedulerDecisionSelection(selection)
		require.Equal(t, int64(38102), selection.Account.ID, "previous_response_id must route to the owning account")
		require.Equal(t, openAIAccountScheduleLayerPreviousResponse, decision.Layer)
		require.True(t, decision.StickyPreviousHit)
		require.False(t, decision.StickySessionHit)
		require.Equal(t, int64(38102), decision.SelectedAccountID)
	})

	t.Run("excluded owner falls back to load balance", func(t *testing.T) {
		svc := newLegacySchedulerDecisionTestService(newLegacySchedulerDecisionTestAccounts(groupID, true), true, schedulerTestConcurrencyCache{})
		require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, groupID, responseID, 38102, time.Hour))

		selection, decision, err := svc.SelectAccountWithSchedulerForCapability(
			ctx, &groupID, responseID, "", "gpt-5.1", map[int64]struct{}{38102: {}},
			OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityChatCompletions, false, true, true,
		)
		require.NoError(t, err)
		require.NotNil(t, selection)
		require.NotNil(t, selection.Account)
		releaseLegacySchedulerDecisionSelection(selection)
		require.Equal(t, int64(38101), selection.Account.ID)
		require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
		require.False(t, decision.StickyPreviousHit)
	})

	t.Run("transport-incompatible owner releases its slot and falls back", func(t *testing.T) {
		released := make([]int64, 0)
		svc := newLegacySchedulerDecisionTestService(newLegacySchedulerDecisionTestAccounts(groupID, false), true, schedulerTestConcurrencyCache{releasedIDs: &released})
		require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, groupID, responseID, 38102, time.Hour))

		selection, decision, err := svc.SelectAccountWithSchedulerForCapability(
			ctx, &groupID, responseID, "", "gpt-5.1", nil,
			OpenAIUpstreamTransportResponsesWebsocketV2Ingress, OpenAIEndpointCapabilityChatCompletions, false, true, true,
		)
		require.NoError(t, err)
		require.NotNil(t, selection)
		require.NotNil(t, selection.Account)
		releaseLegacySchedulerDecisionSelection(selection)
		require.Equal(t, int64(38101), selection.Account.ID)
		require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
		require.False(t, decision.StickyPreviousHit)
		require.Contains(t, released, int64(38102), "the owning account's slot must be released after the transport check fails")
	})

	t.Run("channel-restricted request model fails before routing", func(t *testing.T) {
		released := make([]int64, 0)
		svc := newLegacySchedulerDecisionTestService(newLegacySchedulerDecisionTestAccounts(groupID, true), true, schedulerTestConcurrencyCache{releasedIDs: &released})
		svc.channelService = newTestChannelService(makeStandardRepo(Channel{
			ID:                 38111,
			Status:             StatusActive,
			GroupIDs:           []int64{groupID},
			RestrictModels:     true,
			BillingModelSource: BillingModelSourceChannelMapped,
			ModelPricing:       []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"gpt-4o"}}},
			ModelMapping:       map[string]map[string]string{PlatformOpenAI: {"gpt-5.1": "o3-mini"}},
		}, map[int64]string{groupID: PlatformOpenAI}))
		require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, groupID, responseID, 38102, time.Hour))

		selection, _, err := svc.SelectAccountWithSchedulerForCapability(
			ctx, &groupID, responseID, "", "gpt-5.1", nil,
			OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityChatCompletions, false, true, true,
		)
		require.ErrorIs(t, err, ErrNoAvailableAccounts)
		require.Contains(t, err.Error(), "channel pricing restriction")
		require.Nil(t, selection)
		require.Empty(t, released, "the owning account's slot must not be touched for a channel-restricted model")
	})

	t.Run("channel-restricted upstream model of the owner releases its slot and falls back", func(t *testing.T) {
		released := make([]int64, 0)
		accounts := newLegacySchedulerDecisionTestAccounts(groupID, true)
		accounts[1].Credentials = map[string]any{"model_mapping": map[string]any{"gpt-5.1": "o3-mini"}}
		svc := newLegacySchedulerDecisionTestService(accounts, true, schedulerTestConcurrencyCache{releasedIDs: &released})
		svc.channelService = newTestChannelService(makeStandardRepo(Channel{
			ID:                 38112,
			Status:             StatusActive,
			GroupIDs:           []int64{groupID},
			RestrictModels:     true,
			BillingModelSource: BillingModelSourceUpstream,
			ModelPricing:       []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"gpt-5.1"}}},
		}, map[int64]string{groupID: PlatformOpenAI}))
		require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, groupID, responseID, 38102, time.Hour))

		selection, decision, err := svc.SelectAccountWithSchedulerForCapability(
			ctx, &groupID, responseID, "", "gpt-5.1", nil,
			OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityChatCompletions, false, true, true,
		)
		require.NoError(t, err)
		require.NotNil(t, selection)
		require.NotNil(t, selection.Account)
		releaseLegacySchedulerDecisionSelection(selection)
		require.Equal(t, int64(38101), selection.Account.ID)
		require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
		require.False(t, decision.StickyPreviousHit)
		require.Contains(t, released, int64(38102), "the owning account's slot must be released after the upstream model restriction check fails")
	})

	t.Run("quarantined owner proxy releases its slot and falls back", func(t *testing.T) {
		released := make([]int64, 0)
		healthyProxy, quarantinedProxy := int64(38113), int64(38114)
		accounts := newLegacySchedulerDecisionTestAccounts(groupID, true)
		accounts[0].ProxyID = &healthyProxy
		accounts[1].ProxyID = &quarantinedProxy
		svc := newLegacySchedulerDecisionTestService(accounts, false, schedulerTestConcurrencyCache{releasedIDs: &released})
		svc.openaiProxyStreamCircuit = newOpenAIProxyStreamCircuit(openAIProxyStreamCircuitSettings{
			failureThreshold: 1,
			failureWindow:    time.Minute,
			quarantineTTL:    10 * time.Minute,
			maxEntries:       16,
		})
		tripped, _ := svc.openaiProxyStreamCircuit.recordFailure(circuitTestKey(38102, quarantinedProxy), time.Now())
		require.True(t, tripped)
		require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, groupID, responseID, 38102, time.Hour))

		selection, decision, err := svc.SelectAccountWithSchedulerForCapability(
			ctx, &groupID, responseID, "", "gpt-5.1", nil,
			OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityChatCompletions, false, true, true,
		)
		require.NoError(t, err)
		require.NotNil(t, selection)
		require.NotNil(t, selection.Account)
		releaseLegacySchedulerDecisionSelection(selection)
		require.Equal(t, int64(38101), selection.Account.ID)
		require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
		require.False(t, decision.StickyPreviousHit)
		require.Contains(t, released, int64(38102), "the owning account's slot must be released after the proxy quarantine check fails")
	})

	t.Run("all proxies quarantined fails open to the owner", func(t *testing.T) {
		proxy := int64(38115)
		accounts := newLegacySchedulerDecisionTestAccounts(groupID, true)
		accounts[0].ProxyID = &proxy
		accounts[1].ProxyID = &proxy
		svc := newLegacySchedulerDecisionTestService(accounts, false, schedulerTestConcurrencyCache{})
		svc.openaiProxyStreamCircuit = newOpenAIProxyStreamCircuit(openAIProxyStreamCircuitSettings{
			failureThreshold: 1,
			failureWindow:    time.Minute,
			quarantineTTL:    10 * time.Minute,
			maxEntries:       16,
		})
		tripped, _ := svc.openaiProxyStreamCircuit.recordFailure(circuitTestKey(38101, proxy), time.Now())
		require.True(t, tripped)
		tripped, _ = svc.openaiProxyStreamCircuit.recordFailure(circuitTestKey(38102, proxy), time.Now())
		require.True(t, tripped)
		require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, groupID, responseID, 38102, time.Hour))

		selection, decision, err := svc.SelectAccountWithSchedulerForCapability(
			ctx, &groupID, responseID, "", "gpt-5.1", nil,
			OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityChatCompletions, false, true, true,
		)
		require.NoError(t, err, "quarantine must fail open instead of returning no available accounts")
		require.NotNil(t, selection)
		require.NotNil(t, selection.Account)
		releaseLegacySchedulerDecisionSelection(selection)
		require.Equal(t, int64(38102), selection.Account.ID)
		require.Equal(t, openAIAccountScheduleLayerPreviousResponse, decision.Layer)
		require.True(t, decision.StickyPreviousHit)
	})
}

func TestLegacySchedulerDecision_FiltersTransportAndImageCapabilityBeforeSlotAcquisition(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	ctx := context.Background()
	groupID := int64(38120)

	for _, loadBatch := range []bool{true, false} {
		name := "load_batch"
		if !loadBatch {
			name = "priority_lru"
		}
		t.Run(name+"/all_transport_incompatible_reports_transport_incompatible_with_zero_slot_acquires", func(t *testing.T) {
			accounts := newLegacySchedulerDecisionTestAccounts(groupID, false)
			accounts[0].Extra = map[string]any{"openai_apikey_responses_websockets_v2_enabled": false}
			accounts[1].Extra = map[string]any{"openai_apikey_responses_websockets_v2_enabled": false}
			var acquired []int64
			svc := newLegacySchedulerDecisionTestService(accounts, loadBatch, schedulerTestConcurrencyCache{
				acquiredIDs: &acquired,
			})

			selection, _, err := svc.SelectAccountWithScheduler(
				ctx, &groupID, "", "", "gpt-5.1", nil,
				OpenAIUpstreamTransportResponsesWebsocketV2Ingress, false,
			)
			require.Nil(t, selection)
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
			require.Contains(t, err.Error(), "transport_incompatible=2")
			require.NotContains(t, err.Error(), "excluded=2")
			require.Empty(t, acquired, "transport-incompatible accounts must be filtered before acquiring any slot")
		})

		t.Run(name+"/mixed_transport_skips_incompatible_without_wasted_slot_acquire", func(t *testing.T) {
			accounts := newLegacySchedulerDecisionTestAccounts(groupID, true)
			// Higher priority account (38101) has WS disabled; lower priority (38102) supports WS.
			accounts[0].Extra = map[string]any{"openai_apikey_responses_websockets_v2_enabled": false}
			var acquired []int64
			svc := newLegacySchedulerDecisionTestService(accounts, loadBatch, schedulerTestConcurrencyCache{
				acquiredIDs: &acquired,
			})

			selection, _, err := svc.SelectAccountWithScheduler(
				ctx, &groupID, "", "", "gpt-5.1", nil,
				OpenAIUpstreamTransportResponsesWebsocketV2Ingress, false,
			)
			require.NoError(t, err)
			require.NotNil(t, selection)
			releaseLegacySchedulerDecisionSelection(selection)
			require.Equal(t, int64(38102), selection.Account.ID)
			require.Equal(t, []int64{38102}, acquired, "incompatible high-priority account must not have a slot acquired")
		})

		t.Run(name+"/image_capability_incompatible_reports_capability_mismatch_with_zero_slot_acquires", func(t *testing.T) {
			accounts := newLegacySchedulerDecisionTestAccounts(groupID, true)
			accounts[0].Type = AccountTypeOAuth
			accounts[1].Type = AccountTypeOAuth
			var acquired []int64
			svc := newLegacySchedulerDecisionTestService(accounts, loadBatch, schedulerTestConcurrencyCache{
				acquiredIDs: &acquired,
			})

			selection, _, err := svc.SelectAccountWithSchedulerForImages(
				ctx, &groupID, "", "gpt-image-1", nil, OpenAIImagesCapabilityAPIKey,
			)
			require.Nil(t, selection)
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
			require.Contains(t, err.Error(), "capability_mismatch=2")
			require.NotContains(t, err.Error(), "excluded=2")
			require.Empty(t, acquired, "image-capability-incompatible accounts must be filtered before acquiring any slot")
		})
	}
}

func TestIsOpenAIAccountTransportCompatible_ModeRouterV2ParityWithResolver(t *testing.T) {
	baseCfg := func() *OpenAIGatewayService {
		cfg := newSchedulerTestOpenAIWSV2Config()
		cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
		return &OpenAIGatewayService{cfg: cfg}
	}
	baseAccount := func(mode string) *Account {
		return &Account{
			ID:          38130,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Concurrency: 2,
			Extra: map[string]any{
				"openai_oauth_responses_websockets_v2_mode": mode,
			},
		}
	}

	t.Run("ctx_pool and passthrough reject force_http, disabled flags, and non-positive concurrency", func(t *testing.T) {
		for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModePassthrough} {
			svc := baseCfg()
			acc := baseAccount(mode)
			require.True(t, svc.isOpenAIAccountTransportCompatible(acc, OpenAIUpstreamTransportResponsesWebsocketV2Ingress))

			accForceHTTP := baseAccount(mode)
			accForceHTTP.Extra["openai_ws_force_http"] = true
			require.False(t, svc.isOpenAIAccountTransportCompatible(accForceHTTP, OpenAIUpstreamTransportResponsesWebsocketV2Ingress))

			accZeroConc := baseAccount(mode)
			accZeroConc.Concurrency = 0
			require.False(t, svc.isOpenAIAccountTransportCompatible(accZeroConc, OpenAIUpstreamTransportResponsesWebsocketV2Ingress))

			svcGlobalForce := baseCfg()
			svcGlobalForce.cfg.Gateway.OpenAIWS.ForceHTTP = true
			require.False(t, svcGlobalForce.isOpenAIAccountTransportCompatible(acc, OpenAIUpstreamTransportResponsesWebsocketV2Ingress))

			svcGlobalOff := baseCfg()
			svcGlobalOff.cfg.Gateway.OpenAIWS.Enabled = false
			require.False(t, svcGlobalOff.isOpenAIAccountTransportCompatible(acc, OpenAIUpstreamTransportResponsesWebsocketV2Ingress))

			svcOAuthOff := baseCfg()
			svcOAuthOff.cfg.Gateway.OpenAIWS.OAuthEnabled = false
			require.False(t, svcOAuthOff.isOpenAIAccountTransportCompatible(acc, OpenAIUpstreamTransportResponsesWebsocketV2Ingress))

			svcV2Off := baseCfg()
			svcV2Off.cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = false
			require.False(t, svcV2Off.isOpenAIAccountTransportCompatible(acc, OpenAIUpstreamTransportResponsesWebsocketV2Ingress))
		}
	})

	t.Run("http_bridge remains compatible even when upstream ws_v2 is forced to HTTP", func(t *testing.T) {
		svc := baseCfg()
		svc.cfg.Gateway.OpenAIWS.ForceHTTP = true
		acc := baseAccount(OpenAIWSIngressModeHTTPBridge)
		acc.Extra["openai_ws_force_http"] = true
		require.True(t, svc.isOpenAIAccountTransportCompatible(acc, OpenAIUpstreamTransportResponsesWebsocketV2Ingress))
	})

	t.Run("off mode is always rejected", func(t *testing.T) {
		svc := baseCfg()
		acc := baseAccount(OpenAIWSIngressModeOff)
		require.False(t, svc.isOpenAIAccountTransportCompatible(acc, OpenAIUpstreamTransportResponsesWebsocketV2Ingress))
	})
}

func TestAdvancedSchedulerDecision_WebSocketProbePreservesHTTPBinding(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()

	ctx := context.Background()
	groupID := int64(38140)
	const session = "codex-advanced-session"
	const mode = "openai_oauth_responses_websockets_v2_mode"

	accounts := newLegacySchedulerDecisionTestAccounts(groupID, false)
	for i := range accounts {
		accounts[i].Type = AccountTypeOAuth
		accounts[i].Extra = map[string]any{mode: OpenAIWSIngressModeOff}
	}
	svc := newLegacySchedulerDecisionTestService(accounts, true, schedulerTestConcurrencyCache{})
	svc.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	svc.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true")

	selectFor := func(transport OpenAIUpstreamTransport) (*AccountSelectionResult, error) {
		selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", session, "gpt-6.3-astra", nil, transport, false)
		releaseLegacySchedulerDecisionSelection(selection)
		return selection, err
	}

	_, err := selectFor(OpenAIUpstreamTransportResponsesWebsocketV2Ingress)
	require.Error(t, err)
	require.Empty(t, svc.cache.(*schedulerTestGatewayCache).sessionBindings)

	require.NoError(t, svc.BindStickySession(ctx, &groupID, session, accounts[1].ID))
	for range 3 {
		_, err = selectFor(OpenAIUpstreamTransportResponsesWebsocketV2Ingress)
		require.Error(t, err)
		httpSel, err := selectFor(OpenAIUpstreamTransportHTTPSSE)
		require.NoError(t, err)
		require.Equal(t, accounts[1].ID, httpSel.Account.ID, "failed WS probe must not wipe active HTTP sticky session in advanced scheduler")
	}

	// A successful WS selection must still establish a new binding.
	accounts[0].Extra[mode] = OpenAIWSIngressModeHTTPBridge
	wsSel, err := selectFor(OpenAIUpstreamTransportResponsesWebsocketV2Ingress)
	require.NoError(t, err)
	require.Equal(t, accounts[0].ID, wsSel.Account.ID)
	bound, err := svc.getStickySessionAccountID(ctx, &groupID, session)
	require.NoError(t, err)
	require.Equal(t, accounts[0].ID, bound)
}
