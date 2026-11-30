//go:build unit

package service

import (
	"encoding/json"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func modelOverrideTestAccount(id int64, priority int, cost, sell float64, groupID int64, overrides map[string]any) Account {
	acc := sellRangeTestAccount(id, priority, f64(sell), groupID)
	acc.RateMultiplier = f64(cost)
	if overrides != nil {
		acc.Extra = map[string]any{AccountModelOverridesExtraKey: overrides}
	}
	return acc
}

func TestAccountModelOverrideMatching(t *testing.T) {
	acc := Account{
		Platform: PlatformGemini,
		Extra: map[string]any{AccountModelOverridesExtraKey: map[string]any{
			"gemini-4-neon":          map[string]any{"priority": float64(5)},
			"gemini-3.*":             map[string]any{"priority": float64(3)},
			"gemini-3.8-*":           map[string]any{"priority": float64(2)},
			"gemini-3.1-pro-preview": map[string]any{"rate_multiplier": 2.5},
			"gemini-4-argon":         map[string]any{"priority": "bad", "sell_rate_multiplier": -1.0, "rate_multiplier": 1.8},
		}},
	}

	o, ok := acc.ModelOverride("gemini-4-neon")
	require.True(t, ok)
	require.Equal(t, 5, *o.Priority)
	require.Nil(t, o.RateMultiplier)

	o, ok = acc.ModelOverride("gemini-3.8-flash")
	require.True(t, ok)
	require.Equal(t, 2, *o.Priority, "the longest matching pattern wins")

	o, ok = acc.ModelOverride("gemini-3.6-flash")
	require.True(t, ok)
	require.Equal(t, 3, *o.Priority)

	// Same order as model_mapping: raw exact, raw wildcard, then the normalized name.
	o, ok = acc.ModelOverride("gemini-3.1-pro-preview-customtools")
	require.True(t, ok)
	require.Equal(t, 3, *o.Priority, "a raw wildcard match wins over the normalized name")
	normalizedOnly := Account{Platform: PlatformGemini, Extra: map[string]any{AccountModelOverridesExtraKey: map[string]any{
		"gemini-3.1-pro-preview": map[string]any{"rate_multiplier": 2.5},
	}}}
	o, ok = normalizedOnly.ModelOverride("gemini-3.1-pro-preview-customtools")
	require.True(t, ok, "Gemini lookup normalization applies like model_mapping")
	require.InDelta(t, 2.5, *o.RateMultiplier, 1e-9)

	o, ok = acc.ModelOverride("gemini-4-argon")
	require.True(t, ok)
	require.Nil(t, o.Priority, "invalid fields fall back to the account value")
	require.Nil(t, o.SellRateMultiplier)
	require.InDelta(t, 1.8, *o.RateMultiplier, 1e-9)

	_, ok = acc.ModelOverride("gemini-4-carbon")
	require.False(t, ok)
	_, ok = acc.ModelOverride("")
	require.False(t, ok)
	_, ok = (*Account)(nil).ModelOverride("gemini-4-neon")
	require.False(t, ok)
}

func TestAccountForModelCopiesWithoutMutating(t *testing.T) {
	acc := modelOverrideTestAccount(1133, 2, 1.378, 2.756, 82, map[string]any{
		"gemini-4-neon":  map[string]any{"priority": float64(5)},
		"gemini-4-argon": map[string]any{"rate_multiplier": 1.8, "sell_rate_multiplier": 3.6},
	})

	require.Same(t, &acc, acc.ForModel("gemini-3.8-flash"), "no override returns the account itself")
	require.Nil(t, (*Account)(nil).ForModel("gemini-4-neon"))

	neon := acc.ForModel("gemini-4-neon")
	require.NotSame(t, &acc, neon)
	require.Equal(t, 5, neon.Priority)
	require.InDelta(t, 1.378, neon.BillingRateMultiplier(), 1e-9)

	argon := acc.ForModel("gemini-4-argon")
	require.Equal(t, 2, argon.Priority)
	require.InDelta(t, 1.8, argon.BillingRateMultiplier(), 1e-9)
	require.InDelta(t, 3.6, argon.ResolveSellRateMultiplier(9), 1e-9)

	*argon.RateMultiplier = 99
	require.Equal(t, 2, acc.Priority)
	require.InDelta(t, 1.378, *acc.RateMultiplier, 1e-9, "the view owns its multiplier pointers")
	require.InDelta(t, 2.756, *acc.SellRateMultiplier, 1e-9)
}

func TestApplyAccountModelOverridesCopiesOnlyWhenNeeded(t *testing.T) {
	plain := modelOverrideTestAccount(1, 1, 1, 2, 82, nil)
	withOverride := modelOverrideTestAccount(2, 1, 1, 2, 82, map[string]any{
		"gemini-4-neon": map[string]any{"priority": float64(9)},
	})
	shared := []Account{plain, withOverride}

	out := applyAccountModelOverrides(shared, "gemini-3.8-flash")
	require.Same(t, &shared[0], &out[0], "no override keeps the snapshot slice")

	out = applyAccountModelOverrides(shared, "gemini-4-neon")
	require.NotSame(t, &shared[0], &out[0])
	require.Equal(t, 9, out[1].Priority)
	require.Equal(t, 1, shared[1].Priority, "the shared snapshot slice is never written")

	require.Same(t, &shared[0], &applyAccountModelOverrides(shared, "")[0])
}

func TestSelectionUsesPerModelPriority(t *testing.T) {
	// 11-27 split case: 1133 must rank ahead of 1136 on 3.8-flash but behind it on neon.
	group := sellRangeTestGroup(82, 4.727)
	mixapis := modelOverrideTestAccount(1133, 2, 1.378, 2.756, group.ID, map[string]any{
		"gemini-4-neon": map[string]any{"priority": float64(5)},
	})
	anyroute := modelOverrideTestAccount(1136, 4, 1.0, 2.0, group.ID, nil)
	svc := sellRangeTestService(mixapis, anyroute)
	ctx := sellRangeTestContext(group, nil)

	result, err := svc.SelectAccountWithLoadAwareness(ctx, &group.ID, "", "gemini-3.8-flash", nil, "", 0)
	require.NoError(t, err)
	require.Equal(t, mixapis.ID, result.Account.ID)
	require.Equal(t, 2, result.Account.Priority)
	result.ReleaseFunc()

	result, err = svc.SelectAccountWithLoadAwareness(ctx, &group.ID, "", "gemini-4-neon", nil, "", 0)
	require.NoError(t, err)
	require.Equal(t, anyroute.ID, result.Account.ID)
	result.ReleaseFunc()

	// Once 1136 is excluded (failover), 1133 still serves neon.
	result, err = svc.SelectAccountWithLoadAwareness(ctx, &group.ID, "", "gemini-4-neon", map[int64]struct{}{anyroute.ID: {}}, "", 0)
	require.NoError(t, err)
	require.Equal(t, mixapis.ID, result.Account.ID)
	require.Equal(t, 5, result.Account.Priority)
	result.ReleaseFunc()
}

func TestSelectionCarriesPerModelPrices(t *testing.T) {
	// hoyo case: one key, argon/carbon billed at 1.8, the rest at 0.6.
	group := sellRangeTestGroup(91, 4.727)
	hoyo := modelOverrideTestAccount(1142, 1, 0.6, 1.2, group.ID, map[string]any{
		"gemini-4-*": map[string]any{"rate_multiplier": 1.8, "sell_rate_multiplier": 3.6},
	})
	svc := sellRangeTestService(hoyo)
	ctx := sellRangeTestContext(group, nil)

	result, err := svc.SelectAccountWithLoadAwareness(ctx, &group.ID, "", "gemini-4-argon", nil, "", 0)
	require.NoError(t, err)
	require.InDelta(t, 1.8, result.Account.BillingRateMultiplier(), 1e-9)
	sell, ok := result.Account.SellRateOverride()
	require.True(t, ok)
	require.InDelta(t, 3.6, sell, 1e-9)
	result.ReleaseFunc()

	result, err = svc.SelectAccountWithLoadAwareness(ctx, &group.ID, "", "gemini-3.8-flash", nil, "", 0)
	require.NoError(t, err)
	require.InDelta(t, 0.6, result.Account.BillingRateMultiplier(), 1e-9)
	result.ReleaseFunc()

	// The sell-rate cap filter sees the per-model price: a 2.0 cap admits 3.8-flash (1.2) but not argon (3.6).
	r := ParseSellRateRange("", "2.0")
	capped := sellRangeTestContext(group, r)
	result, err = svc.SelectAccountWithLoadAwareness(capped, &group.ID, "", "gemini-3.8-flash", nil, "", 0)
	require.NoError(t, err)
	require.Equal(t, hoyo.ID, result.Account.ID)
	result.ReleaseFunc()

	r = ParseSellRateRange("", "2.0")
	capped = sellRangeTestContext(group, r)
	result, err = svc.SelectAccountWithLoadAwareness(capped, &group.ID, "", "gemini-4-argon", nil, "", 0)
	require.Nil(t, result)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.True(t, r.Rejected())

	lowest, found, covered := svc.SellRateRangeCoverage(capped, &group.ID, "gemini-4-argon", r)
	require.True(t, found)
	require.False(t, covered)
	require.InDelta(t, 3.6, lowest, 1e-9)
}

func TestValidateAccountModelOverridesExtra(t *testing.T) {
	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{"model_overrides":{"gemini-4-neon":{"priority":5},"gemini-4-*":{"rate_multiplier":1.8,"sell_rate_multiplier":0}}}`), &decoded))
	require.NoError(t, validateAccountModelOverridesExtra(decoded))
	require.NoError(t, validateAccountModelOverridesExtra(nil))
	require.NoError(t, validateAccountModelOverridesExtra(map[string]any{"other": 1}))
	require.NoError(t, validateAccountModelOverridesExtra(map[string]any{AccountModelOverridesExtraKey: nil}))

	bad := []string{
		`{"model_overrides":[]}`,
		`{"model_overrides":{"gemini-4-neon":5}}`,
		`{"model_overrides":{"gemini-4-neon":{}}}`,
		`{"model_overrides":{"gemini-4-neon":{"priorty":5}}}`,
		`{"model_overrides":{"gemini-4-neon":{"priority":-1}}}`,
		`{"model_overrides":{"gemini-4-neon":{"priority":1.5}}}`,
		`{"model_overrides":{"gemini-4-neon":{"priority":"5"}}}`,
		`{"model_overrides":{"gemini-4-neon":{"rate_multiplier":-0.1}}}`,
		`{"model_overrides":{"gemini-4-neon":{"sell_rate_multiplier":"3"}}}`,
		`{"model_overrides":{" gemini-4-neon":{"priority":5}}}`,
		`{"model_overrides":{"":{"priority":5}}}`,
	}
	for _, raw := range bad {
		var extra map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &extra))
		err := validateAccountModelOverridesExtra(extra)
		require.Error(t, err, raw)
		require.Equal(t, "INVALID_MODEL_OVERRIDES", infraerrors.Reason(err), raw)
	}
}

func TestWithoutModelOverrideRestoresAccountValues(t *testing.T) {
	acc := modelOverrideTestAccount(1150, 1, 0.6, 1.2, 91, map[string]any{
		"gemini-4-argon": map[string]any{"priority": float64(3), "rate_multiplier": 1.8, "sell_rate_multiplier": 3.6},
	})
	require.Same(t, &acc, acc.WithoutModelOverride(), "a plain account is returned as is")

	view := acc.ForModel("gemini-4-argon")
	again := view.ForModel("gemini-4-argon")
	base := again.WithoutModelOverride()
	require.Equal(t, 1, base.Priority, "re-applying a view keeps the original account values")
	require.InDelta(t, 0.6, *base.RateMultiplier, 1e-9)
	require.InDelta(t, 1.2, *base.SellRateMultiplier, 1e-9)
	require.Same(t, base, base.WithoutModelOverride())
}

func TestUpdateAccountInCacheStoresAccountLevelValues(t *testing.T) {
	cache := &stubSchedulerCache{}
	snapshot := &SchedulerSnapshotService{cache: cache}
	acc := modelOverrideTestAccount(1150, 1, 0.6, 1.2, 91, map[string]any{
		"gemini-4-argon": map[string]any{"priority": float64(3), "rate_multiplier": 1.8},
	})

	require.NoError(t, snapshot.UpdateAccountInCache(t.Context(), acc.ForModel("gemini-4-argon")))
	require.Len(t, cache.setAccountCalls, 1)
	stored := cache.setAccountCalls[0]
	require.Equal(t, 1, stored.Priority)
	require.InDelta(t, 0.6, *stored.RateMultiplier, 1e-9)
}
