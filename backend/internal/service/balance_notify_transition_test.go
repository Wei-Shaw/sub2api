//go:build unit

package service

import (
	"strconv"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

// balanceNotifyTestParams builds billing params for a plain balance deduction.
func balanceNotifyTestParams(balance, cost float64) *postUsageBillingParams {
	return &postUsageBillingParams{
		Cost:    &CostBreakdown{ActualCost: cost, TotalCost: cost},
		User:    &User{ID: 7, Balance: balance},
		APIKey:  &APIKey{ID: 3},
		Account: &Account{ID: 5},
	}
}

// deductLikeRepository mirrors deductUsageBillingBalance: it subtracts the
// command's (quantized) BalanceCost from a NUMERIC(20,8) balance and scans the
// RETURNING value into a float64 the way the driver does.
func deductLikeRepository(t *testing.T, balance decimal.Decimal, p *postUsageBillingParams) (decimal.Decimal, *UsageBillingApplyResult) {
	t.Helper()
	cmd := buildUsageBillingCommand("req", nil, p)
	require.NotNil(t, cmd)
	require.Greater(t, cmd.BalanceCost, 0.0)
	next := balance.Sub(decimal.NewFromFloat(cmd.BalanceCost)).Round(UsageBillingMonetaryScale)
	scanned, err := strconv.ParseFloat(next.StringFixed(UsageBillingMonetaryScale), 64)
	require.NoError(t, err)
	return next, &UsageBillingApplyResult{NewBalance: &scanned}
}

func TestResolveBalanceTransition_CrossingUsesCommittedDeduction(t *testing.T) {
	cases := []struct {
		name      string
		threshold float64
		before    string
		cost      float64
		wantCross bool
	}{
		{"issue 9355: sub-scale cost rounds up and crosses 10", 10, "10", 0.000078125, true},
		{"cost of 0.01 crosses threshold 9.89999", 9.89999, "9.89999", 0.01, true},
		{"landing exactly on threshold does not fire", 9.89999, "10.60999", 0.71, false},
		{"12 to exactly 10 does not fire", 10, "12", 2, false},
		{"already below stays below", 10, "9.5", 0.1, false},
		{"large deduction from far above crosses", 10, "300", 295, true},
		{"both above", 10, "50", 1, false},
		{"overdraft from threshold crosses", 0.5, "0.5", 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := decimal.RequireFromString(tc.before)
			p := balanceNotifyTestParams(0, tc.cost)
			after, result := deductLikeRepository(t, before, p)

			oldBalance, newBalance := resolveBalanceTransition(p, result)
			require.Equal(t, before.InexactFloat64(), oldBalance, "old balance must equal the pre-deduction DB balance")
			require.Equal(t, after.InexactFloat64(), newBalance, "new balance must equal the committed DB balance")
			require.Equal(t, tc.wantCross, crossedDownward(oldBalance, newBalance, tc.threshold))
		})
	}
}

func TestResolveBalanceTransition_FallsBackToSnapshot(t *testing.T) {
	p := balanceNotifyTestParams(12, 3)
	oldBalance, newBalance := resolveBalanceTransition(p, nil)
	require.Equal(t, 12.0, oldBalance)
	require.Equal(t, 9.0, newBalance)
	require.True(t, crossedDownward(oldBalance, newBalance, 10))

	oldBalance, newBalance = resolveBalanceTransition(p, &UsageBillingApplyResult{})
	require.Equal(t, 12.0, oldBalance)
	require.Equal(t, 9.0, newBalance)
}

// Each deduction is replayed through resolveBalanceTransition; a recharge back
// above the threshold must allow the next downward crossing to alert again.
func TestResolveBalanceTransition_RechargeThenDropAlertsAgain(t *testing.T) {
	type step struct {
		recharge string // added to the balance before the deduction, if set
		cost     float64
	}
	cases := []struct {
		name       string
		threshold  float64
		start      string
		steps      []step
		wantAlerts int
	}{
		{
			name: "issue 9355 reproduction: 12 to 10 to 9.99992187", threshold: 10, start: "12",
			steps:      []step{{cost: 2}, {cost: 0.000078125}},
			wantAlerts: 1,
		},
		{
			name: "300 to 12.89999 to 9.89999 to 9.88999", threshold: 9.89999, start: "300",
			steps:      []step{{cost: 287.10001}, {cost: 3}, {cost: 0.01}},
			wantAlerts: 1,
		},
		{
			name: "cross, stay below, recharge, cross again", threshold: 10, start: "12",
			steps: []step{
				{cost: 2}, {cost: 0.000078125}, {cost: 1}, {cost: 0.5},
				{recharge: "4", cost: 2}, {cost: 0.01}, {cost: 3},
			},
			wantAlerts: 2,
		},
		{
			name: "staying below never alerts", threshold: 10, start: "9.99",
			steps:      []step{{cost: 0.01}, {cost: 1}, {cost: 0.000078125}},
			wantAlerts: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			balance := decimal.RequireFromString(tc.start)
			alerts := 0
			for _, s := range tc.steps {
				if s.recharge != "" {
					balance = balance.Add(decimal.RequireFromString(s.recharge))
				}
				p := balanceNotifyTestParams(balance.InexactFloat64(), s.cost)
				var result *UsageBillingApplyResult
				balance, result = deductLikeRepository(t, balance, p)
				oldBalance, newBalance := resolveBalanceTransition(p, result)
				if crossedDownward(oldBalance, newBalance, tc.threshold) {
					alerts++
				}
			}
			require.Equal(t, tc.wantAlerts, alerts)
		})
	}
}
