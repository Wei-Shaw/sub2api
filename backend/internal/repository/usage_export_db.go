package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// UsageExportDB owns a dedicated, bounded pool. It is not the primary Ent DB.
// Parse the configuration at startup, but defer starting database/sql's opener
// goroutine until the first export; failed application startup owns no pool.
type UsageExportDB struct {
	connector *usageExportPoolConnector
	mu        sync.Mutex
	db        *sql.DB
	closed    bool
}

func ProvideUsageExportDB(cfg *config.Config) (*UsageExportDB, error) {
	return newUsageExportDB(cfg.Database.DSNWithTimezone(cfg.Timezone))
}

func newUsageExportDB(dsn string) (*UsageExportDB, error) {
	connector, err := newUsageExportPoolConnector(dsn)
	if err != nil {
		return nil, err
	}
	return &UsageExportDB{connector: connector}, nil
}

func newUsageExportPoolConnector(dsn string) (*usageExportPoolConnector, error) {
	pqConnector, err := pq.NewConnector(dsn)
	if err != nil {
		return nil, errors.New("invalid usage export database configuration")
	}
	pqConnector.Dialer(&usageExportDialer{})
	return &usageExportPoolConnector{pqConnector}, nil
}

func (p *UsageExportDB) pool() (*sql.DB, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errors.New("usage export database is closed")
	}
	if p.db == nil {
		p.db = sql.OpenDB(p.connector)
		p.db.SetMaxOpenConns(2)
		p.db.SetMaxIdleConns(2)
		p.db.SetConnMaxIdleTime(time.Minute)
	}
	return p.db, nil
}

func (p *UsageExportDB) Close() error {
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

type usageExportPoolConnector struct{ *pq.Connector }

type usageExportSocketKey struct{}

func (c *usageExportPoolConnector) Connect(ctx context.Context) (driver.Conn, error) {
	return c.connect(ctx)
}

func (c *usageExportPoolConnector) connect(ctx context.Context) (*usageExportPoolConn, error) {
	// Bound startup even when database/sql's background opener is doing the dial.
	ctx, cancel := context.WithTimeout(ctx, service.UsageExportReadTimeout)
	defer cancel()
	var socket *usageExportSocket
	conn, err := c.Connector.Connect(context.WithValue(ctx, usageExportSocketKey{}, &socket))
	if err != nil {
		if socket != nil {
			_ = socket.Close()
		}
		return nil, err
	}
	base, ok := conn.(usageExportPQConn)
	if !ok || socket == nil {
		if socket != nil {
			_ = socket.Close()
		}
		return nil, errors.New("usage export database requires a direct lib/pq socket")
	}
	if err := socket.arm(time.Time{}); err != nil {
		_ = socket.Close()
		return nil, err
	}
	return &usageExportPoolConn{base, socket}, nil
}

// Preserve pq's fast paths and bad-connection checks when wrapping a physical
// connection. This connector only constructs lib/pq connections.
type usageExportPQConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ExecerContext
	driver.QueryerContext
	driver.SessionResetter
	driver.Validator
}

type usageExportPoolConn struct {
	usageExportPQConn
	socket *usageExportSocket
}

func (c *usageExportPoolConn) Close() error {
	// Close the transport directly. pq.Close writes Terminate (and TLS may
	// write close_notify); neither should hold a slot on a failed network.
	return c.socket.Close()
}

type usageExportDialer struct{ net.Dialer }

// lib/pq uses DialContext when available, but its Dialer interface also
// requires the older DialTimeout method.
func (d *usageExportDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	return (&net.Dialer{Timeout: timeout}).Dial(network, address)
}

func (d *usageExportDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := d.Dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	socket := &usageExportSocket{Conn: conn}
	deadline, _ := ctx.Deadline()
	if err := socket.arm(deadline); err != nil {
		_ = socket.Close()
		return nil, err
	}
	if slot, ok := ctx.Value(usageExportSocketKey{}).(**usageExportSocket); ok {
		*slot = socket
	}
	return socket, nil
}

type usageExportSocket struct {
	net.Conn
	deadline time.Time // Logically owned by the current checkout (or startup).
}

func (s *usageExportSocket) arm(deadline time.Time) error {
	s.deadline = deadline
	return s.Conn.SetDeadline(deadline)
}

func (s *usageExportSocket) clamp(deadline time.Time) time.Time {
	if !s.deadline.IsZero() && (deadline.IsZero() || deadline.After(s.deadline)) {
		return s.deadline
	}
	return deadline
}

// lib/pq may clear connect_timeout after startup; TLS may extend its write
// deadline during Close. Do not let either override the export's own bound.
func (s *usageExportSocket) SetDeadline(deadline time.Time) error {
	return s.Conn.SetDeadline(s.clamp(deadline))
}

func (s *usageExportSocket) SetWriteDeadline(deadline time.Time) error {
	return s.Conn.SetWriteDeadline(s.clamp(deadline))
}

func setUsageExportConnDeadline(conn *sql.Conn, deadline time.Time) error {
	return conn.Raw(func(raw any) error {
		physical, ok := raw.(*usageExportPoolConn)
		if !ok {
			return errors.New("unexpected usage export database connection")
		}
		if err := physical.socket.arm(deadline); err != nil {
			return driver.ErrBadConn
		}
		return nil
	})
}
