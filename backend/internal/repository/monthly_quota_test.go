//go:build unit

package repository

import (
	"context"
	"database/sql"
	"github.com/stretchr/testify/require"
	"os"
	"testing"
)

func TestMonthlyQuotaPostgres(t *testing.T) {
	dsn := os.Getenv("QUOTA_TEST_DSN")
	if dsn == "" {
		t.Skip("set QUOTA_TEST_DSN to test with PostgreSQL")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.Exec(`CREATE TEMP TABLE accounts(id bigint,extra jsonb,updated_at timestamptz,deleted_at timestamptz);
 CREATE TEMP TABLE scheduler_outbox(event_type text,account_id bigint,group_id bigint,payload jsonb,dedup_key text unique);
 INSERT INTO accounts VALUES(1,'{"quota_monthly_limit":40,"quota_monthly_used":40,"quota_monthly_start":"2001-01-01T00:00:00Z","quota_reset_timezone":"Asia/Shanghai"}');`)
	require.NoError(t, err)
	r := &accountRepository{sql: tx}
	require.NoError(t, r.IncrementQuotaUsed(ctx, 1, 35))
	state, err := incrementUsageBillingAccountQuota(ctx, tx, 1, 5, false, false)
	require.NoError(t, err)
	require.Equal(t, 40.0, state.MonthlyUsed)
	require.Equal(t, 40.0, state.MonthlyLimit)
	var events int
	require.NoError(t, tx.QueryRow("select count(*) from scheduler_outbox where account_id=1").Scan(&events))
	require.Equal(t, 1, events)
	var next bool
	require.NoError(t, tx.QueryRow(`select (extra->>'quota_monthly_reset_at')::timestamptz = (date_trunc('month',now() at time zone 'Asia/Shanghai') + interval '1 month') at time zone 'Asia/Shanghai' from accounts`).Scan(&next))
	require.True(t, next)
}
