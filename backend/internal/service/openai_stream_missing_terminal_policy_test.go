//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestApplyOpenAIStreamMissingTerminalPolicy_CustomErrorCodeMatches(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{
		ID:       7,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(502)},
		},
	}

	svc.applyOpenAIStreamMissingTerminalPolicy(context.Background(), account, "gpt-5.4", openAIStreamMissingTerminalMessage)

	require.Equal(t, 1, repo.setErrCalls)
	require.Contains(t, repo.lastErrorMsg, openAIStreamMissingTerminalMessage)
}

func TestApplyOpenAIStreamMissingTerminalPolicy_NoPolicyLeavesAccountSchedulable(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{ID: 8, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

	svc.applyOpenAIStreamMissingTerminalPolicy(context.Background(), account, "gpt-5.4", openAIStreamMissingTerminalMessage)

	require.Zero(t, repo.setErrCalls)
}
