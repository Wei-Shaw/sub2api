//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func BenchmarkSchedulingRecheck(b *testing.B) {
	ctx := b.Context()
	tx, err := integrationEntClient.Tx(ctx)
	require.NoError(b, err)
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	account, err := client.Account.Create().SetName("recheck-bench").
		SetPlatform(service.PlatformOpenAI).SetType(service.AccountTypeAPIKey).
		SetCredentials(map[string]any{"api_key": "fixture"}).Save(ctx)
	require.NoError(b, err)
	group, err := client.Group.Create().SetName("recheck-bench").SetPlatform(service.PlatformOpenAI).Save(ctx)
	require.NoError(b, err)
	_, err = client.AccountGroup.Create().SetAccountID(account.ID).SetGroupID(group.ID).SetPriority(1).Save(ctx)
	require.NoError(b, err)
	repo := newAccountRepositoryWithSQL(client, tx, nil)
	for _, tc := range []struct {
		name string
		read func(context.Context, int64) (*service.Account, error)
	}{
		{"full", repo.GetByID},
		{"bindings", repo.GetByIDForSchedulingRecheck},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				got, err := tc.read(ctx, account.ID)
				if err != nil || len(got.GroupIDs) != 1 || got.GroupIDs[0] != group.ID {
					b.Fatalf("missing scheduling binding: %v", err)
				}
			}
		})
	}
}
