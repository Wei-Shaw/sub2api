package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/servertiming"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

func ProvideUsageLogRepository(client *ent.Client, db *sql.DB, exportDB *UsageExportDB) service.UsageLogRepository {
	repo := newUsageLogRepositoryWithSQL(client, db)
	repo.exportDB = exportDB
	return repo
}

func (r *usageLogRepository) ListUsageExportRows(ctx context.Context, q service.UsageExportQuery) ([]service.UsageExportRow, error) {
	if r.exportDB == nil {
		return nil, errors.New("usage export database unavailable")
	}
	pool, err := r.exportDB.pool()
	if err != nil {
		return nil, err
	}
	started := time.Now()
	defer func() { servertiming.Record(ctx, servertiming.MetricDatabase, started, time.Now(), 1) }()
	return listUsageExportRows(ctx, pool, q)
}

func listUsageExportRows(ctx context.Context, pool *sql.DB, q service.UsageExportQuery) (result []service.UsageExportRow, err error) {
	ctx, cancel := context.WithTimeout(ctx, service.UsageExportReadTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	defer func() {
		// The socket timer can fire before the context timer is observed, and
		// lib/pq may report a transport failure as driver.ErrBadConn.
		var netErr net.Error
		if err != nil && (!time.Now().Before(deadline) || (errors.As(err, &netErr) && netErr.Timeout())) {
			result, err = nil, context.DeadlineExceeded
		}
	}()
	conn, err := pool.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	if err := setUsageExportConnDeadline(conn, deadline); err != nil {
		return nil, err
	}
	defer func() { _ = setUsageExportConnDeadline(conn, time.Time{}) }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// No lib/pq cancel socket or detached query. Keep the caller (and its
	// admission slot) until PostgreSQL replies or our original socket expires.
	// Stop before sending the SELECT if the caller has already disconnected.
	ioCtx := context.WithoutCancel(ctx)
	if err := beginUsageExportRead(ioCtx, conn, deadline); err != nil {
		// If the server ran BEGIN before the error, this connection could
		// still be in a transaction. It must not return to the export pool.
		discardUsageExportConn(conn)
		return nil, err
	}
	defer func() {
		if _, rollbackErr := conn.ExecContext(ioCtx, "ROLLBACK"); rollbackErr != nil {
			discardUsageExportConn(conn)
			if err == nil {
				result, err = nil, rollbackErr
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result, err = queryUsageExportRows(ioCtx, conn, q)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "57014" { // query_canceled
		return nil, context.DeadlineExceeded
	}
	return result, err
}

func beginUsageExportRead(ctx context.Context, conn *sql.Conn, deadline time.Time) error {
	remaining := time.Until(deadline)
	// Leave time for PostgreSQL to report cancellation and for rollback.
	statementMS := (remaining - min(200*time.Millisecond, remaining/5)).Milliseconds()
	if statementMS < 1 {
		return context.DeadlineExceeded
	}
	// A single unparameterized lib/pq simple-query message starts the
	// transaction and installs the idle guard first: a lost BEGIN reply
	// cannot strand a transaction before a separate SET arrives. If setup
	// fails, the caller discards the session. Both settings are local to the
	// transaction so they work behind a transaction-mode pooler.
	_, err := conn.ExecContext(ctx, fmt.Sprintf(`BEGIN READ ONLY;
SET LOCAL idle_in_transaction_session_timeout = %d;
SET LOCAL statement_timeout = %d`, service.UsageExportReadTimeout.Milliseconds(), statementMS))
	return err
}

func discardUsageExportConn(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}

func queryUsageExportRows(ctx context.Context, conn *sql.Conn, q service.UsageExportQuery) ([]service.UsageExportRow, error) {
	query, args := usageExportSQL(q)
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	result := make([]service.UsageExportRow, 0)
	for rows.Next() {
		var row service.UsageExportRow
		if err := rows.Scan(&row.ID, &row.APIKeyID, &row.UserID, &row.CreatedAt, &row.ActualCost, &row.IPAddress, &row.APIKeyCreatedAt); err != nil {
			return nil, err
		}
		row.CreatedAt = row.CreatedAt.UTC()
		if row.APIKeyCreatedAt != nil {
			at := row.APIKeyCreatedAt.UTC()
			row.APIKeyCreatedAt = &at
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func usageExportSQL(q service.UsageExportQuery) (string, []any) {
	args := []any{q.EndTime}
	where := "created_at < $1"
	if q.StartTime != nil {
		args = append(args, *q.StartTime)
		where += fmt.Sprintf(" AND created_at >= $%d", len(args))
	}
	if q.APIKeyID > 0 {
		args = append(args, q.APIKeyID)
		where += fmt.Sprintf(" AND api_key_id = $%d", len(args))
	}

	direction, after := "ASC", ">"
	if q.Descending {
		direction, after = "DESC", "<"
	}
	if q.After != nil {
		where += fmt.Sprintf(" AND (created_at, id) %s ($%d, $%d)", after, len(args)+1, len(args)+2)
		args = append(args, q.After.CreatedAt, q.After.ID)
	}
	limit := q.Limit
	if q.StartTime != nil {
		limit++ // Look ahead one row to detect a next page, without COUNT.
	}
	args = append(args, limit)

	// Apply the order and limit before joining. Never select the key's secret or any full rows.
	query := fmt.Sprintf(`WITH page AS (
	SELECT id, api_key_id, user_id, created_at, actual_cost, ip_address
	FROM usage_logs WHERE %s
	ORDER BY created_at %s, id %s LIMIT $%d
)
SELECT p.id, p.api_key_id, p.user_id, p.created_at, COALESCE(p.actual_cost, 0)::text,
       NULLIF(p.ip_address, ''), k.created_at
FROM page p LEFT JOIN api_keys k ON k.id = p.api_key_id
ORDER BY p.created_at %s, p.id %s`, where, direction, direction, len(args), direction, direction)
	return query, args
}
