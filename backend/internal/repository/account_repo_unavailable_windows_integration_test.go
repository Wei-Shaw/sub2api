//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAccountUnavailableWindowsPreserveAndClear(t *testing.T) {
	ctx := context.Background()
	repo := newAccountRepositoryWithSQL(testEntClient(t), integrationDB, nil)
	windows := []service.AccountUnavailableWindow{{Days: []int{1, 7}, Start: "23:00", End: "02:00"}}
	account := &service.Account{Name: "weekly-pause", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, UnavailableWindows: windows}
	require.NoError(t, repo.Create(ctx, account))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(ctx, "DELETE FROM scheduler_outbox WHERE account_id = $1", account.ID)
		_, _ = integrationDB.ExecContext(ctx, "DELETE FROM accounts WHERE id = $1", account.ID)
	})
	stored, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, windows, stored.UnavailableWindows)

	// A stale unrelated update must not clear the schedule.
	stored.UnavailableWindows = nil
	stored.Priority++
	require.NoError(t, repo.Update(ctx, stored))
	require.Equal(t, windows, stored.UnavailableWindows)

	stored.UnavailableWindows = []service.AccountUnavailableWindow{}
	require.NoError(t, repo.UpdateWithAccountBillingSettings(ctx, stored, service.AccountBillingSettingsUpdate{SetUnavailableWindows: true}))
	refreshed, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, []service.AccountUnavailableWindow{}, refreshed.UnavailableWindows)
	require.True(t, refreshed.Schedulable)
}
