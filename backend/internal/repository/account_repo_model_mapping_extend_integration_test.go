//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAddModelMappingEntriesKeepsCredentialsAndExistingAliases(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	repo := newAccountRepositoryWithSQL(tx.Client(), tx, &schedulerCacheRecorder{})
	account := mustCreateAccount(t, tx.Client(), &service.Account{
		Name:     "auto-extend-whitelist",
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":  "at",
			"refresh_token": "rt",
			"plan_type":     "pro",
			"model_mapping": map[string]any{"gpt-5.5": "gpt-5.5", "GPT-6-Astra": "gpt-6-astra"},
		},
	})

	applied, err := repo.AddModelMappingEntries(ctx, account.ID, map[string]string{
		"gpt-6.3-astra": "gpt-6.3-astra",
		"GPT-6-Astra":   "GPT-6-Astra", // existing alias must win
	})
	require.NoError(t, err)
	require.True(t, applied)

	got, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "at", got.Credentials["access_token"])
	require.Equal(t, "rt", got.Credentials["refresh_token"])
	require.Equal(t, "pro", got.Credentials["plan_type"])
	require.Equal(t, map[string]any{
		"gpt-5.5":       "gpt-5.5",
		"GPT-6-Astra":   "gpt-6-astra",
		"gpt-6.3-astra": "gpt-6.3-astra",
	}, got.Credentials["model_mapping"])
}

func TestAddModelMappingEntriesSkipsAccountsWithoutWhitelist(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	repo := newAccountRepositoryWithSQL(tx.Client(), tx, &schedulerCacheRecorder{})
	for _, creds := range []map[string]any{
		{"access_token": "at"},
		{"access_token": "at", "model_mapping": map[string]any{}},
	} {
		account := mustCreateAccount(t, tx.Client(), &service.Account{
			Name: "auto-extend-allow-all", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Credentials: creds,
		})

		applied, err := repo.AddModelMappingEntries(ctx, account.ID, map[string]string{"gpt-6.3-astra": "gpt-6.3-astra"})
		require.NoError(t, err)
		require.False(t, applied)

		got, err := repo.GetByID(ctx, account.ID)
		require.NoError(t, err)
		mapping, _ := got.Credentials["model_mapping"].(map[string]any)
		require.Empty(t, mapping, "an allow-all account must not become a whitelist")
	}
}
