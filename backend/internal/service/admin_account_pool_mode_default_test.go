package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateAccount_APIKeyDefaultsToPoolMode(t *testing.T) {
	svc := &adminServiceImpl{accountRepo: &upstreamBillingProbeAccountRepo{}}
	create := func(accountType string, credentials map[string]any) *Account {
		t.Helper()
		created, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
			Name: "relay", Platform: PlatformGemini, Type: accountType,
			Credentials: credentials, SkipDefaultGroupBind: true,
		})
		require.NoError(t, err)
		return created
	}

	// 没传 pool_mode：API Key 号默认开，重试次数等走代码默认值。
	relay := create(AccountTypeAPIKey, map[string]any{"api_key": "k", "base_url": "https://relay.example.com"})
	require.Equal(t, true, relay.Credentials["pool_mode"])
	require.True(t, relay.IsPoolMode())
	require.Equal(t, defaultPoolModeRetryCount, relay.GetPoolModeRetryCount())

	// 显式关掉的照旧关。
	off := create(AccountTypeAPIKey, map[string]any{"api_key": "k", "pool_mode": false})
	require.Equal(t, false, off.Credentials["pool_mode"])
	require.False(t, off.IsPoolMode())

	// 显式配置原样保留。
	custom := create(AccountTypeAPIKey, map[string]any{"api_key": "k", "pool_mode": true, "pool_mode_retry_count": 0})
	require.True(t, custom.IsPoolMode())
	require.Equal(t, 0, custom.GetPoolModeRetryCount())

	// 非 API Key 号不补。
	oauth := create(AccountTypeOAuth, map[string]any{"access_token": "t"})
	_, has := oauth.Credentials["pool_mode"]
	require.False(t, has)
}
