//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCodexPoolModelAvailabilityDiagnosis(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(42)
	newService := func(withRegular bool) *OpenAIGatewayService {
		pool := codexRestrictedPoolAccount()
		pool.AccountGroups = []AccountGroup{{GroupID: groupID}}
		accounts := []Account{pool}
		if withRegular {
			accounts = append(accounts, Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Status: StatusActive, Schedulable: true, AccountGroups: []AccountGroup{{GroupID: groupID}}})
		}
		return &OpenAIGatewayService{cfg: testConfig(), accountRepo: &mockAccountRepoForPlatform{accounts: accounts, accountsByID: map[int64]*Account{}}}
	}
	clientContext := func(svc *OpenAIGatewayService, ua string) context.Context {
		c := newCodexDetectorTestContext(ua, "")
		c.Request.Header.Set("X-Codex-Turn-Metadata", "test")
		return svc.WithCodexClientRestriction(context.Background(), c, nil)
	}

	// One service instance: the cached verdict must never leak between clients.
	svc := newService(false)
	for range 2 {
		require.True(t, svc.DiagnoseModelAvailabilityForPlatform(clientContext(svc, "curl/8.0"), &groupID, "gpt-5.1", PlatformOpenAI).CodexClientRestricted)
		require.False(t, svc.DiagnoseModelAvailabilityForPlatform(clientContext(svc, "codex_cli_rs/0.99.0"), &groupID, "gpt-5.1", PlatformOpenAI).CodexClientRestricted)
		// Paths that never evaluated the client must not blame it.
		require.False(t, svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &groupID, "gpt-5.1", PlatformOpenAI).CodexClientRestricted)
	}

	mixed := newService(true)
	require.False(t, mixed.DiagnoseModelAvailabilityForPlatform(clientContext(mixed, "curl/8.0"), &groupID, "gpt-5.1", PlatformOpenAI).CodexClientRestricted,
		"an ordinary account that is only temporarily busy keeps the retryable 503")
}

func TestCodexPoolRejectionMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{}
	policy := CodexRestrictionPolicy{MinCodexVersion: "1.0.0"}
	ctx := svc.withCodexClientRestrictionPolicy(context.Background(), newCodexDetectorTestContext("codex_cli_rs/0.99.0", ""), nil, policy)
	require.Contains(t, CodexPoolRejectionMessage(ctx), "below the minimum required version (1.0.0)")
	ctx = svc.withCodexClientRestrictionPolicy(context.Background(), newCodexDetectorTestContext("curl/8.0", ""), nil, policy)
	require.Equal(t, CodexPoolClientsOnlyMessage, CodexPoolRejectionMessage(ctx))
}

func TestCodexPoolDiscoveryKeepsIdentityChecks(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{}
	pool := codexRestrictedPoolAccount()
	official := newCodexDetectorTestContext("codex_exec/0.180.0", "codex_exec")
	require.True(t, codexPoolAllowsRequest(svc.WithCodexClientDiscoveryRestriction(context.Background(), official), &pool))
	require.False(t, codexPoolAllowsRequest(svc.WithCodexClientRestriction(context.Background(), official, nil), &pool), "generation still needs a fingerprint")
	require.False(t, codexPoolAllowsRequest(svc.WithCodexClientDiscoveryRestriction(context.Background(), newCodexDetectorTestContext("curl/8.0", "")), &pool))
	require.NotEmpty(t, svc.codexPoolRestrictionPolicy(context.Background()).EngineFingerprintSignals, "discovery must not mutate the shared policy")
}
