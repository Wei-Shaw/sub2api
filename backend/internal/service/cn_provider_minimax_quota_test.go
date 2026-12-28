//go:build unit

package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMiniMaxMainlandQuotaProbe(t *testing.T) {
	for _, base := range []string{"https://api.minimax.cn/v1", "https://api.minimax.cn/anthropic/", "https://API.MINIMAX.CN:443/v1"} {
		t.Run(base, func(t *testing.T) {
			account := &Account{ID: 12, Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{
				"account_mode": AccountModeCoding, "api_key": "test-plan-key", "base_url": base,
			}}
			repo := &zhipuQuotaMockRepo{account: account}
			upstream := &zhipuQuotaMockUpstream{status: http.StatusOK, body: `{
				"base_resp":{"status_code":0},
				"model_remains":[{
					"model_name":"general",
					"current_interval_status":1,
					"current_interval_used_percent":"12.5%",
					"end_time":1810000000000,
					"current_weekly_status":1,
					"current_weekly_used_percent":"67%",
					"weekly_end_time":1810500000000
				}]
			}`}
			probe := NewCNProviderQuotaService(repo, nil, upstream, nil)
			result, err := probe.QueryUsage(t.Context(), account.ID)
			require.NoError(t, err)
			require.True(t, result.Success)
			require.True(t, result.Persisted)
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, http.MethodGet, upstream.lastReq.Method)
			require.Equal(t, "https://api.minimax.cn/backend/account/token_plan/remains_percent", upstream.lastReq.URL.String())
			require.Equal(t, "Bearer test-plan-key", upstream.lastReq.Header.Get("Authorization"))
			require.Len(t, result.Tiers, 2)
			require.Equal(t, "5h", result.Tiers[0].Window)
			require.Equal(t, 12.5, result.Tiers[0].UsedPercent)
			require.Equal(t, time.UnixMilli(1810000000000).UTC().Format(time.RFC3339), result.Tiers[0].ResetAt)
			require.Equal(t, "weekly", result.Tiers[1].Window)
			require.Equal(t, 67.0, result.Tiers[1].UsedPercent)
			require.Equal(t, time.UnixMilli(1810500000000).UTC().Format(time.RFC3339), result.Tiers[1].ResetAt)
			require.NotEmpty(t, repo.updates)
		})
	}
}

func TestMiniMaxMainlandPlanHostRequiresOfficialAddress(t *testing.T) {
	for _, base := range []string{"https://custom.example/api.minimax.cn", "https://api.minimax.cn.example/v1", "http://api.minimax.cn/v1", "https://relay.example/?target=api.minimax.cn"} {
		account := &Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModeCoding, "base_url": base}}
		require.Empty(t, account.GetCodingPlanProvider(), base)
	}
}

func TestParseMiniMaxUsageTiersWindowStatus(t *testing.T) {
	weekly := parseMiniMaxUsageTiers([]byte(`{"model_remains":[{
		"model_name":"general",
		"current_interval_status":3,"current_interval_used_percent":"0%",
		"current_weekly_status":2,"current_weekly_used_percent":"100%"
	}]}`))
	require.Len(t, weekly, 1)
	require.Equal(t, "weekly", weekly[0].Window)
	require.Equal(t, 100.0, weekly[0].UsedPercent)
	five := parseMiniMaxUsageTiers([]byte(`{"model_remains":[{
		"model_name":"general",
		"current_interval_status":2,
		"current_weekly_status":3,"current_weekly_used_percent":"15%"
	}]}`))
	require.Len(t, five, 1)
	require.Equal(t, "5h", five[0].Window)
	require.Equal(t, 100.0, five[0].UsedPercent)
	invalid := parseMiniMaxUsageTiers([]byte(`{"model_remains":[{
		"model_name":"general",
		"current_interval_status":1,"current_interval_used_percent":"NaN%",
		"current_weekly_status":1,"current_weekly_used_percent":"N/A"
	}]}`))
	require.Empty(t, invalid)
}
