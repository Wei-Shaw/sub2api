package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// UsageExportAuthDB isolates credential and compliance queries from the main
// pool, with socket deadlines that cover rows as well as query initiation.
// It holds only the dependencies used by the existing admin auth code.
type UsageExportAuthDB struct {
	connector usageExportAuthConnector
	mu        sync.Mutex
	db        *sql.DB
	settings  *service.SettingService
	users     *service.UserService
	closed    bool
}

func ProvideUsageExportAuthDB(cfg *config.Config) (*UsageExportAuthDB, error) {
	return newUsageExportAuthDB(cfg.Database.DSNWithTimezone(cfg.Timezone))
}

func newUsageExportAuthDB(dsn string) (*UsageExportAuthDB, error) {
	connector, err := newUsageExportPoolConnector(dsn)
	if err != nil {
		return nil, err
	}
	return &UsageExportAuthDB{connector: usageExportAuthConnector{connector}}, nil
}

func (p *UsageExportAuthDB) Services() (*service.SettingService, *service.UserService) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, nil
	}
	if p.db == nil {
		p.db = sql.OpenDB(&p.connector)
		p.db.SetMaxOpenConns(4)
		p.db.SetMaxIdleConns(4)
		p.db.SetConnMaxIdleTime(time.Minute)
		client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, p.db)))
		repo := NewSettingRepository(client)
		p.settings = service.NewSettingService(repo, nil)
		p.settings.SetScopedAdminKeyRepository(NewScopedAdminKeyRepository(p.db))
		p.users = service.NewUserService(NewUserRepository(client, p.db), repo, nil, nil)
	}
	return p.settings, p.users
}

func (p *UsageExportAuthDB) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	if p.db != nil {
		return p.db.Close()
	}
	return nil
}

type usageExportAuthConnector struct{ *usageExportPoolConnector }

func (c *usageExportAuthConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	return &usageExportAuthConn{conn: conn}, nil
}

// Each auth/compliance read or CAS owns a server-bounded transaction. The
// repositories issue individual statements; caller-managed transactions and
// explicit prepares must not bypass this wrapper.
type usageExportAuthConn struct {
	conn *usageExportPoolConn
	bad  bool
}

func (c *usageExportAuthConn) Close() error {
	if c.bad {
		return nil
	}
	c.bad = true
	return c.conn.Close()
}
func (c *usageExportAuthConn) ResetSession(ctx context.Context) error {
	return c.conn.ResetSession(ctx)
}
func (c *usageExportAuthConn) IsValid() bool                       { return !c.bad && c.conn.IsValid() }
func (c *usageExportAuthConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (c *usageExportAuthConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }

func (c *usageExportAuthConn) start(ctx context.Context, readOnly bool) (context.Context, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline, ok := ctx.Deadline()
	if fallback := time.Now().Add(service.UsageExportReadTimeout); !ok || fallback.Before(deadline) {
		deadline = fallback
	}
	remaining := time.Until(deadline)
	statementMS := (remaining - min(200*time.Millisecond, remaining/5)).Milliseconds()
	if statementMS < 1 {
		return nil, context.DeadlineExceeded
	}
	if err := c.conn.socket.arm(deadline); err != nil {
		c.discard()
		return nil, driver.ErrBadConn // No statement, including BEGIN, has been sent.
	}
	// Bound the original socket; do not rely on pq's separate cancel socket.
	ioCtx := context.WithoutCancel(ctx)
	begin := "BEGIN READ WRITE"
	if readOnly {
		begin = "BEGIN READ ONLY"
	}
	// One simple-protocol message installs both local limits without waiting
	// for a BEGIN reply. The idle guard also covers a lost command/rollback.
	setup := fmt.Sprintf(`%s;
SET LOCAL idle_in_transaction_session_timeout = %d;
SET LOCAL statement_timeout = %d`, begin, service.UsageExportReadTimeout.Milliseconds(), statementMS)
	if _, err := c.conn.ExecContext(ioCtx, setup, nil); err != nil {
		if transportErr := c.transportFailure(err); transportErr != nil {
			return nil, transportErr
		}
		c.discard() // The server may have run BEGIN even if setup failed.
		return nil, usageExportAuthSQLError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, c.finish(ioCtx, "ROLLBACK", err)
	}
	return ioCtx, nil
}

func (c *usageExportAuthConn) discard() {
	_ = c.Close()
}

func (c *usageExportAuthConn) transportFailure(err error) error {
	if errors.Is(err, os.ErrDeadlineExceeded) || !time.Now().Before(c.conn.socket.deadline) {
		c.discard()
		return context.DeadlineExceeded
	}
	if errors.Is(err, driver.ErrBadConn) || !c.conn.IsValid() {
		c.discard()
		if err == nil || errors.Is(err, driver.ErrBadConn) {
			// Even a lost COMMIT reply does not prove the CAS did not happen.
			// Do not return ErrBadConn, which would ask database/sql to retry.
			return errors.New("usage export access database connection lost")
		}
		return err
	}
	return nil
}

func usageExportAuthSQLError(err error) error {
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "57014" { // query_canceled
		return context.DeadlineExceeded
	}
	return err
}

func (c *usageExportAuthConn) finish(ioCtx context.Context, end string, opErr error) error {
	if err := c.transportFailure(opErr); err != nil {
		return err
	}
	if _, err := c.conn.ExecContext(ioCtx, end, nil); err != nil {
		transportErr := c.transportFailure(err)
		c.discard()
		if transportErr != nil {
			return transportErr
		}
		if opErr == nil {
			return usageExportAuthSQLError(err)
		}
		return usageExportAuthSQLError(opErr)
	}
	if err := c.conn.socket.arm(time.Time{}); err != nil {
		c.discard()
		if opErr == nil {
			return err
		}
	}
	return usageExportAuthSQLError(opErr)
}

func (c *usageExportAuthConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	ioCtx, err := c.start(ctx, false)
	if err != nil {
		return nil, err
	}
	result, err := c.conn.ExecContext(ioCtx, query, args)
	end := "ROLLBACK"
	if err == nil {
		err = ctx.Err()
		if err == nil {
			end = "COMMIT"
		}
	}
	if err = c.finish(ioCtx, end, err); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *usageExportAuthConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	ioCtx, err := c.start(ctx, true)
	if err != nil {
		return nil, err
	}
	rows, err := c.conn.QueryContext(ioCtx, query, args)
	if err != nil {
		return nil, c.finish(ioCtx, "ROLLBACK", err)
	}
	return &usageExportAuthRows{Rows: rows, conn: c, ctx: ioCtx}, nil
}

type usageExportAuthRows struct {
	driver.Rows
	conn *usageExportAuthConn
	ctx  context.Context
}

func (r *usageExportAuthRows) Next(dest []driver.Value) error {
	return usageExportAuthSQLError(r.Rows.Next(dest))
}

func (r *usageExportAuthRows) Close() error {
	return r.conn.finish(r.ctx, "ROLLBACK", r.Rows.Close())
}
