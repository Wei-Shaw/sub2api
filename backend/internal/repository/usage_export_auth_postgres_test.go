//go:build unit || integration

package repository

import (
	"context"
	"database/sql"
	"net"
	"os"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestUsageExportAccessPostgres(t *testing.T) {
	dsn := os.Getenv("USAGE_EXPORT_TEST_DSN")
	if dsn == "" {
		t.Skip("set USAGE_EXPORT_TEST_DSN to an isolated PostgreSQL database")
	}
	testUsageExportAccessPostgres(t, dsn)
}

func testUsageExportAccessPostgres(t *testing.T, dsn string) {
	t.Helper()
	for _, op := range []string{"credential_cas", "compliance_read"} {
		t.Run(op, func(t *testing.T) {
			db, scopedDSN := usageExportPostgresFixture(t, dsn)
			ctx := t.Context()
			_, err := db.ExecContext(ctx, `
				CREATE TABLE scoped_admin_api_keys (
					id text PRIMARY KEY, name text, description text, key_prefix text, key_hash text,
					enabled boolean, expires_at timestamptz, allowed_ips jsonb, policy jsonb,
					created_by bigint, created_at timestamptz, updated_at timestamptz,
					last_used_at timestamptz, last_used_ip text NOT NULL DEFAULT '', revoked_at timestamptz
				);
				CREATE TABLE settings (id bigint PRIMARY KEY, key text, value text, updated_at timestamptz);
				CREATE TABLE auth_cas_events (ip text NOT NULL);
				CREATE FUNCTION record_auth_cas() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN
					PERFORM pg_advisory_xact_lock(hashtext(current_schema()));
					INSERT INTO auth_cas_events VALUES (NEW.last_used_ip);
					RETURN NULL;
				END;
				$$;
				CREATE CONSTRAINT TRIGGER record_auth_cas AFTER UPDATE ON scoped_admin_api_keys
					DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION record_auth_cas();
			`)
			require.NoError(t, err)
			keySettings := service.NewSettingService(nil, nil)
			keySettings.SetScopedAdminKeyRepository(NewScopedAdminKeyRepository(db))
			key, item, err := keySettings.CreateScopedAdminKey(ctx, service.ScopedAdminKeyInput{
				Name: "Test key", Enabled: true, Policy: adminaccess.Policy{GlobalPermissions: []string{"usage.read"}},
			}, 42)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `INSERT INTO settings VALUES (1, 'admin_compliance_acknowledgement:42', $1, now())`,
				`{"version":"`+service.AdminComplianceVersion+`"}`)
			require.NoError(t, err)

			address, blackhole := usageExportTestProxy(t, db, dsn)
			host, port, err := net.SplitHostPort(address)
			require.NoError(t, err)
			access, err := newUsageExportAuthDB(scopedDSN + " host=" + host + " port=" + port + " sslmode=disable")
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, access.Close()) })
			settings, _ := access.Services()
			ack, err := settings.IsAdminComplianceAcknowledged(ctx, 42)
			require.NoError(t, err)
			require.True(t, ack)
			_, err = settings.AuthenticateScopedAdminKey(ctx, key, "192.0.2.1")
			require.NoError(t, err)
			var touched string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT last_used_ip FROM scoped_admin_api_keys WHERE id=$1`, item.ID).Scan(&touched))
			require.Equal(t, "192.0.2.1", touched)

			tx, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = tx.Rollback() })
			blockedQuery := "SELECT%settings%"
			operation := func(ctx context.Context) error {
				_, err := settings.IsAdminComplianceAcknowledged(ctx, 42)
				return err
			}
			if op == "credential_cas" {
				_, err = tx.ExecContext(ctx, `SELECT id FROM scoped_admin_api_keys WHERE id=$1 FOR UPDATE`, item.ID)
				blockedQuery = "UPDATE scoped_admin_api_keys%"
				operation = func(ctx context.Context) error {
					_, err := settings.AuthenticateScopedAdminKey(ctx, key, "192.0.2.2")
					return err
				}
			} else {
				_, err = tx.ExecContext(ctx, `LOCK settings IN ACCESS EXCLUSIVE MODE`)
			}
			require.NoError(t, err)
			var app string
			require.NoError(t, db.QueryRowContext(ctx, `SHOW application_name`).Scan(&app))
			waitBlocked := func(ctx context.Context) int {
				t.Helper()
				var pid int
				require.Eventually(t, func() bool {
					pid = 0
					err := db.QueryRowContext(ctx, `SELECT pid FROM pg_stat_activity
						WHERE application_name = $1 AND query LIKE $2 AND wait_event_type = 'Lock'`, app, blockedQuery).Scan(&pid)
					return err == nil && pid != 0
				}, 750*time.Millisecond, 10*time.Millisecond)
				return pid
			}
			checkTimeout := func(result <-chan error) {
				t.Helper()
				select {
				case err := <-result:
					if op == "credential_cas" {
						require.ErrorIs(t, err, service.ErrScopedAdminKeyInvalid)
					} else {
						require.ErrorIs(t, err, context.DeadlineExceeded)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("access query did not return after its deadline")
				}
			}

			// Keep the conflicting lock held past operation timeout. An idle
			// backend with no xact_start proves PostgreSQL canceled the blocked
			// statement and the connection rolled back before the socket expired.
			lockedCtx, cancelLocked := context.WithTimeout(ctx, 2*time.Second)
			defer cancelLocked()
			lockedResult := make(chan error, 1)
			go func() { lockedResult <- operation(lockedCtx) }()
			pid := waitBlocked(lockedCtx)
			checkTimeout(lockedResult)
			var idle bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT state = 'idle' AND xact_start IS NULL
				FROM pg_stat_activity WHERE pid = $1`, pid).Scan(&idle))
			require.True(t, idle, "server kept waiting/holding a transaction while the blocker remained locked")

			// Repeat through the same connection with PostgreSQL replies
			// blackholed after the statement reaches its lock wait.
			queryCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- operation(queryCtx) }()
			require.Equal(t, pid, waitBlocked(queryCtx), "server timeout must leave the connection reusable")
			blackhole.Store(true)
			require.NoError(t, tx.Rollback())
			checkTimeout(result)
			deadline, _ := queryCtx.Deadline()
			require.False(t, time.Now().Before(deadline), "expected the hard socket deadline, not a server reply")
			require.Eventually(t, func() bool {
				return access.db.Stats().OpenConnections == 0
			}, time.Second, 10*time.Millisecond, "timed-out connection must not return to the pool")

			// A blackholed UPDATE reply must never cause COMMIT, or an
			// automatic retry. The first healthy CAS is still the only update.
			require.NoError(t, db.QueryRowContext(ctx, `SELECT last_used_ip FROM scoped_admin_api_keys WHERE id=$1`, item.ID).Scan(&touched))
			require.Equal(t, "192.0.2.1", touched)

			// A new pool with ordinary network I/O still sees the correct auth
			// and compliance records.
			good, err := newUsageExportAuthDB(scopedDSN)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, good.Close()) })
			goodSettings, _ := good.Services()
			ack, err = goodSettings.IsAdminComplianceAcknowledged(ctx, 42)
			require.NoError(t, err)
			require.True(t, ack)
			_, err = goodSettings.AuthenticateScopedAdminKey(ctx, key, "192.0.2.3")
			require.NoError(t, err)
			require.NoError(t, db.QueryRowContext(ctx, `SELECT last_used_ip FROM scoped_admin_api_keys WHERE id=$1`, item.ID).Scan(&touched))
			require.Equal(t, "192.0.2.3", touched)
			var commits pq.StringArray
			require.NoError(t, db.QueryRowContext(ctx, `SELECT array_agg(ip ORDER BY ip) FROM auth_cas_events`).Scan(&commits))
			require.Equal(t, pq.StringArray{"192.0.2.1", "192.0.2.3"}, commits)
			if op == "credential_cas" {
				t.Run("blackholed_commit_reply", func(t *testing.T) {
					testUsageExportAuthLostCommit(t, db, dsn, scopedDSN, key, app)
				})
			}
		})
	}
}

func testUsageExportAuthLostCommit(t *testing.T, db *sql.DB, dsn, scopedDSN, key, app string) {
	t.Helper()
	ctx := t.Context()
	address, blackhole := usageExportTestProxy(t, db, dsn)
	host, port, err := net.SplitHostPort(address)
	require.NoError(t, err)
	access, err := newUsageExportAuthDB(scopedDSN + " host=" + host + " port=" + port + " sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, access.Close()) })
	settings, _ := access.Services()

	// The deferred trigger can only run during COMMIT. Block it so we can
	// cut the reply after PostgreSQL has already received COMMIT itself.
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext(current_schema()))`)
	require.NoError(t, err)
	queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := settings.AuthenticateScopedAdminKey(queryCtx, key, "192.0.2.4")
		result <- err
	}()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.QueryRowContext(queryCtx, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE application_name = $1 AND query = 'COMMIT' AND wait_event_type = 'Lock')`, app).Scan(&blocked)
		return err == nil && blocked
	}, time.Second, 10*time.Millisecond)
	blackhole.Store(true)
	require.NoError(t, tx.Rollback())
	select {
	case err := <-result:
		require.ErrorIs(t, err, service.ErrScopedAdminKeyInvalid)
	case <-time.After(3 * time.Second):
		t.Fatal("lost COMMIT reply did not hit the socket deadline")
	}
	var committed int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM auth_cas_events WHERE ip = '192.0.2.4'`).Scan(&committed))
	require.Equal(t, 1, committed, "CAS must not be replayed after a lost COMMIT reply")
	require.Zero(t, access.db.Stats().OpenConnections)
}
