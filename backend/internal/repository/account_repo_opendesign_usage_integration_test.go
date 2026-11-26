//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpenDesignUsagePreservedByOrdinaryEditAndClearedOnCredentialChange(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	repo := newAccountRepositoryWithSQL(tx.Client(), tx, nil)
	account := mustCreateAccount(t, tx.Client(), &service.Account{
		Name: "opendesign-usage", Platform: service.PlatformOpenDesign, Type: service.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "original"},
		Extra:       map[string]any{"unrelated": "kept"},
	})
	binding := json.RawMessage(`{"workspace_id":"fixture","ciphertext":"encrypted-fixture","status":"ok","snapshot":{"five_hour":{"remaining_percent":70},"balance_usd":"1.25"}}`)
	applied, err := repo.CompareAndSwapOpenDesignUsage(ctx, account, binding)
	require.NoError(t, err)
	require.True(t, applied)
	applied, err = repo.CompareAndSwapOpenDesignUsage(ctx, account, nil)
	require.NoError(t, err)
	require.False(t, applied, "基于绑定前版本的并发请求不能清掉当前绑定")

	account.Name = "renamed"
	account.Credentials["account_mode"] = "coding"
	account.Credentials["api_protocol"] = "adaptive"
	account.Credentials["base_url"] = "https://example.test/v1"
	account.Credentials["api_base_urls"] = map[string]any{"chat_completions": "https://example.test/v1"}
	require.NoError(t, repo.Update(ctx, account))
	loaded, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "renamed", loaded.Name)
	items, _, err := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 10},
		service.PlatformOpenDesign, service.AccountTypeAPIKey, "", "renamed", 0, "")
	require.NoError(t, err)
	require.Len(t, items, 1)
	listItem := dto.AccountListItemFromAccount(dto.AccountFromService(&items[0]))
	require.NotNil(t, listItem.OpenDesignUsage)
	require.Equal(t, "fixture", listItem.OpenDesignUsage.WorkspaceID)
	require.NotNil(t, listItem.OpenDesignUsage.Snapshot)
	require.NotNil(t, listItem.OpenDesignUsage.Snapshot.FiveHour)
	require.Equal(t, float64(70), listItem.OpenDesignUsage.Snapshot.FiveHour.RemainingPercent)

	require.NoError(t, repo.UpdateCredentials(ctx, account.ID, map[string]any{"api_key": "original", "api_protocol": "responses"}))
	_, err = repo.BulkUpdate(ctx, []int64{account.ID}, service.AccountBulkUpdate{Credentials: map[string]any{"api_protocol": "adaptive"}})
	require.NoError(t, err)
	loaded, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.NotNil(t, service.OpenDesignUsageStateFromAccount(loaded))

	_, err = repo.BulkUpdate(ctx, []int64{account.ID}, service.AccountBulkUpdate{Credentials: map[string]any{"api_key": "replacement"}})
	require.NoError(t, err)
	loaded, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Nil(t, service.OpenDesignUsageStateFromAccount(loaded))
	require.Equal(t, "kept", loaded.Extra["unrelated"])
}
