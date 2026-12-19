//go:build unit || integration

package repository

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestUsageExportDoesNotDisableDashboardAggregation(t *testing.T) {
	for _, enableServerTiming := range []bool{false, true} {
		t.Run(strconv.FormatBool(enableServerTiming), func(t *testing.T) {
			// Opening the same Ent driver as production does not connect yet.
			driver, err := openEntDriver("host=127.0.0.1 port=1 dbname=unused user=unused sslmode=disable", enableServerTiming)
			require.NoError(t, err)
			t.Cleanup(func() { _ = driver.Close() })
			require.IsType(t, (*pq.Driver)(nil), driver.DB().Driver())
			require.NotNil(t, NewDashboardAggregationRepository(driver.DB()))
		})
	}
}

// Run against an isolated PostgreSQL. Each case uses a private schema.
func TestUsageExportPostgres(t *testing.T) {
	dsn := os.Getenv("USAGE_EXPORT_TEST_DSN")
	if dsn == "" {
		t.Skip("set USAGE_EXPORT_TEST_DSN to an isolated PostgreSQL database")
	}
	testUsageExportPostgres(t, dsn)
}

func testUsageExportPostgres(t *testing.T, dsn string) {
	t.Helper()
	t.Run("pagination", func(t *testing.T) {
		db, scopedDSN := usageExportPostgresFixture(t, dsn)
		svc, _ := usageExportPostgresService(t, scopedDSN)
		testUsageExportPagination(t, db, svc)
	})
	t.Run("server_statement_timeout", func(t *testing.T) {
		db, scopedDSN := usageExportPostgresFixture(t, dsn)
		svc, pool := usageExportPostgresService(t, scopedDSN)
		q := usageExportTestQuery()
		releaseLock := usageExportLock(t, db)
		// Only the server can return a timeout before the request/socket
		// deadline: the driver does not send a CancelRequest.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		rows, _, err := svc.ExportUsage(ctx, q)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		deadline, _ := ctx.Deadline()
		require.True(t, time.Now().Before(deadline), "must get PostgreSQL's error before the socket deadline")
		require.Nil(t, rows)
		require.Equal(t, 1, pool.Stats().Idle, "timed-out SELECT was rolled back and returned to the pool")
		releaseLock()
		rows, _, err = svc.ExportUsage(context.Background(), q)
		require.NoError(t, err)
		require.Len(t, rows, 2)
	})
	t.Run("idle_transaction_timeout", func(t *testing.T) {
		db, scopedDSN := usageExportPostgresFixture(t, dsn)
		_, pool := usageExportPostgresService(t, scopedDSN)
		conn, err := pool.Conn(context.Background())
		require.NoError(t, err)
		defer discardUsageExportConn(conn)
		deadline := time.Now().Add(6 * time.Second)
		require.NoError(t, setUsageExportConnDeadline(conn, deadline))
		var backendPID int
		require.NoError(t, conn.QueryRowContext(context.Background(), `SELECT pg_backend_pid()`).Scan(&backendPID))
		require.NoError(t, beginUsageExportRead(context.Background(), conn, deadline))
		// Simulate a client that stops delivering commands immediately after
		// setup. Leave its socket open, and verify the backend itself exits.
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		defer cancel()
		var state, lastQuery string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT state, query FROM pg_stat_activity WHERE pid = $1`, backendPID).Scan(&state, &lastQuery))
		require.Equal(t, "idle in transaction", state)
		require.Contains(t, lastQuery, "BEGIN READ ONLY;")
		require.Contains(t, lastQuery, "SET LOCAL idle_in_transaction_session_timeout")
		// The observer polls without touching the idle export connection.
		require.Eventually(t, func() bool {
			var alive bool
			err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE pid = $1)`, backendPID).Scan(&alive)
			return err == nil && !alive
		}, 5*time.Second, 25*time.Millisecond, "server did not retire the idle transaction")
	})
	t.Run("blackholed_query_socket", func(t *testing.T) {
		db, scopedDSN := usageExportPostgresFixture(t, dsn)
		address, blackhole := usageExportTestProxy(t, db, dsn)
		var application string
		require.NoError(t, db.QueryRow(`SHOW application_name`).Scan(&application))
		host, port, err := net.SplitHostPort(address)
		require.NoError(t, err)
		svc, pool := usageExportPostgresService(t, scopedDSN+" host="+host+" port="+port+" sslmode=disable")
		releaseLock := usageExportLock(t, db)
		defer releaseLock()

		// Only blackhole the response after the real SELECT is blocked in
		// PostgreSQL, not during startup or while SET LOCAL is in flight.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, _, err := svc.ExportUsage(ctx, usageExportTestQuery())
			done <- err
		}()
		require.Eventually(t, func() bool {
			var waiting bool
			err := db.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT FROM pg_stat_activity WHERE application_name = $1
				AND wait_event_type = 'Lock' AND query LIKE 'WITH page AS%')`, application).Scan(&waiting)
			return err == nil && waiting
		}, time.Second, 10*time.Millisecond)
		blackhole.Store(true)
		select {
		case err := <-done:
			require.ErrorIs(t, err, context.DeadlineExceeded)
			deadline, _ := ctx.Deadline()
			require.False(t, time.Now().Before(deadline), "expected the socket deadline, not a server reply")
		case <-time.After(3 * time.Second):
			t.Fatal("usage export did not return after the socket deadline")
		}
		require.Zero(t, pool.Stats().OpenConnections, "discard the dead socket")
	})
}

func usageExportTestQuery() service.UsageExportQuery {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return service.UsageExportQuery{StartTime: &start, EndTime: start.Add(24 * time.Hour), Limit: 2}
}

func usageExportPostgresFixture(t *testing.T, dsn string) (*sql.DB, string) {
	t.Helper()
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		parsed, err := pq.ParseURL(dsn)
		require.NoError(t, err)
		dsn = parsed
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	schema := "usage_export_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	_, err = db.ExecContext(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := db.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")
		require.NoError(t, err)
	})
	scopedDSN := dsn + " search_path=" + schema + " application_name=" + schema
	scoped, err := sql.Open("postgres", scopedDSN)
	require.NoError(t, err)
	t.Cleanup(func() { _ = scoped.Close() })
	_, err = scoped.ExecContext(ctx, `
		CREATE TABLE api_keys (id bigint PRIMARY KEY, created_at timestamptz, key text, deleted_at timestamptz);
		CREATE TABLE usage_logs (id bigint PRIMARY KEY, api_key_id bigint, user_id bigint,
		    created_at timestamptz, actual_cost numeric(20,10), ip_address varchar(45));
		CREATE INDEX ON usage_logs (created_at);
		CREATE INDEX ON usage_logs (api_key_id, created_at);
		INSERT INTO api_keys VALUES (7, '2025-01-01T00:00:00Z', 'sentinel-not-exported', '2026-01-03T00:00:00Z');
		INSERT INTO usage_logs VALUES
		  (1,7,9,'2025-12-01T00:00:00Z',1,NULL),
		  (4,7,9,'2026-01-01T00:00:00Z',1234567890.1234567890,'192.0.2.9'),
		  (6,7,9,'2026-01-01T00:00:00Z',2,''),
		  (7,8,9,'2026-01-01T00:00:00Z',NULL,NULL),
		  (8,7,9,'2026-01-01T00:00:00.000001Z',2,'2001:db8::1'),
		  (9,7,9,'2026-01-02T00:00:00Z',2,NULL);`)
	require.NoError(t, err)
	return scoped, scopedDSN
}

func usageExportPostgresService(t *testing.T, dsn string) (*service.UsageService, *sql.DB) {
	t.Helper()
	exportDB, err := newUsageExportDB(dsn)
	require.NoError(t, err)
	pool, err := exportDB.pool()
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, exportDB.Close())
		require.ErrorContains(t, pool.PingContext(context.Background()), "database is closed")
	})
	return service.NewUsageService(ProvideUsageLogRepository(nil, nil, exportDB), nil, nil, nil), pool
}

func usageExportLock(t *testing.T, db *sql.DB) func() {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	release := func() {
		err := tx.Rollback()
		if !errors.Is(err, sql.ErrTxDone) {
			require.NoError(t, err)
		}
	}
	t.Cleanup(release)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err = tx.ExecContext(ctx, `LOCK usage_logs IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	return release
}

func usageExportTestProxy(t *testing.T, db *sql.DB, dsn string) (string, *atomic.Bool) {
	t.Helper()
	var host, port string
	if u, err := url.Parse(dsn); err == nil && u.Host != "" {
		host, port = u.Hostname(), u.Port()
		if host == "localhost" {
			host = "127.0.0.1"
		}
		if port == "" {
			port = "5432"
		}
	} else {
		require.NoError(t, db.QueryRow(`SELECT host(inet_server_addr()), inet_server_port()::text`).Scan(&host, &port))
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		t.Skip("proxy test requires a localhost PostgreSQL TCP connection")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	blackhole := new(atomic.Bool)
	done := make(chan struct{})
	go func() {
		defer close(done)
		client, err := listener.Accept()
		if err != nil {
			return
		}
		defer client.Close()
		server, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), time.Second)
		if err != nil {
			return
		}
		defer server.Close()
		_ = client.SetDeadline(time.Now().Add(5 * time.Second))
		_ = server.SetDeadline(time.Now().Add(5 * time.Second))
		forwarded := make(chan struct{})
		go func() {
			defer close(forwarded)
			_, _ = io.Copy(server, client)
			_ = server.Close()
		}()
		_, _ = io.Copy(usageExportProxyWriter{client, blackhole}, server)
		_ = client.Close()
		<-forwarded
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	return listener.Addr().String(), blackhole
}

type usageExportProxyWriter struct {
	io.Writer
	blackhole *atomic.Bool
}

func (w usageExportProxyWriter) Write(p []byte) (int, error) {
	if w.blackhole.Load() {
		return len(p), nil
	}
	return w.Writer.Write(p)
}

func testUsageExportPagination(t *testing.T, db *sql.DB, svc *service.UsageService) {
	t.Helper()
	ctx := context.Background()
	q := usageExportTestQuery()
	start := *q.StartTime
	read := func(q service.UsageExportQuery, ids ...int64) ([]service.UsageExportRow, *service.UsageExportPosition) {
		t.Helper()
		rows, next, err := svc.ExportUsage(ctx, q)
		require.NoError(t, err)
		got := make([]int64, 0, len(rows))
		for _, row := range rows {
			got = append(got, row.ID)
		}
		require.Equal(t, ids, got)
		return rows, next
	}
	rows, next := read(q, 4, 6)
	require.Equal(t, "1234567890.1234567890", rows[0].ActualCost.String())
	require.Equal(t, "192.0.2.9", *rows[0].IPAddress)
	require.Nil(t, rows[1].IPAddress)
	require.Equal(t, "2025-01-01T00:00:00Z", rows[0].APIKeyCreatedAt.Format(time.RFC3339))
	require.Equal(t, &service.UsageExportPosition{CreatedAt: start, ID: 6}, next)
	// Insert records on both sides of the cursor after page one is finished.
	_, err := db.ExecContext(ctx, `INSERT INTO usage_logs VALUES
		(5,7,9,'2026-01-01T00:00:00Z',3,NULL), (10,7,9,'2026-01-01T00:00:00Z',4,NULL)`)
	require.NoError(t, err)
	q.After = next
	rows, q.After = read(q, 7, 10)
	require.Equal(t, "0", rows[0].ActualCost.String())
	require.Nil(t, rows[0].APIKeyCreatedAt)
	_, next = read(q, 8)
	require.Nil(t, next)
	// A fresh replay sees the late row that was behind the old cursor.
	q.After, q.Limit = nil, 1000
	_, next = read(q, 4, 5, 6, 7, 10, 8)
	require.Nil(t, next)
	q.Descending, q.APIKeyID, q.Limit = true, 7, 2
	_, q.After = read(q, 8, 10)
	_, q.After = read(q, 6, 5)
	_, next = read(q, 4)
	require.Nil(t, next)
	_, next = read(service.UsageExportQuery{EndTime: start, Descending: true, APIKeyID: 7, Limit: 1}, 1)
	require.Nil(t, next)
}
