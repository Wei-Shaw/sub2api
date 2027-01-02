//go:build unit

package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lib/pq"
	gocache "github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// usageLogStubDB calls write for every INSERT. Create sends its INSERT as a query and never gets a row back,
// so only the best-effort batch and a retry, which use Exec, can store one.
type usageLogStubDB struct {
	write   func(ctx context.Context, id string) error
	healthy atomic.Bool // every INSERT succeeds without calling write

	mu      sync.Mutex
	stored  map[string]bool
	retries map[string]int
}

func (s *usageLogStubDB) isStored(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stored[id]
}

func (s *usageLogStubDB) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.stored, id)
}

func (s *usageLogStubDB) retriesOf(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retries[id]
}

func (s *usageLogStubDB) insert(ctx context.Context, args []driver.NamedValue) (string, error) {
	id := ""
	for _, arg := range args {
		if text, ok := arg.Value.(string); ok {
			id = text // request_id is the first text column
			break
		}
	}
	if s.healthy.Load() {
		return id, nil
	}
	return id, s.write(ctx, id)
}

func (s *usageLogStubDB) Connect(context.Context) (driver.Conn, error) {
	return usageLogStubConn{s}, nil
}
func (s *usageLogStubDB) Driver() driver.Driver { return nil }

type usageLogStubConn struct{ *usageLogStubDB }

func (usageLogStubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.ErrUnsupported }
func (usageLogStubConn) Begin() (driver.Tx, error)           { return nil, errors.ErrUnsupported }
func (usageLogStubConn) Close() error                        { return nil }

func (c usageLogStubConn) QueryContext(ctx context.Context, _ string, args []driver.NamedValue) (driver.Rows, error) {
	if _, err := c.insert(ctx, args); err != nil {
		return nil, err
	}
	return nil, sql.ErrNoRows
}

func (c usageLogStubConn) ExecContext(ctx context.Context, _ string, args []driver.NamedValue) (driver.Result, error) {
	id, err := c.insert(ctx, args)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retries[id]++
	if err == nil {
		c.stored[id] = true
	}
	return driver.RowsAffected(1), err
}

func runUsageLogRetryTest(t *testing.T, write func(ctx context.Context, id string) error, f func(t *testing.T, stub *usageLogStubDB, repo *usageLogRepository)) {
	synctest.Test(t, func(t *testing.T) {
		stub := &usageLogStubDB{write: write, stored: map[string]bool{}, retries: map[string]int{}}
		db := sql.OpenDB(stub)
		repo := &usageLogRepository{sql: db, db: db, bestEffortRecent: gocache.New(usageLogBestEffortRecentTTL, 0)}
		repo.ensureCreateBatcher()
		repo.ensureBestEffortBatcher()
		defer func() {
			// A row that is still retried would be sent on the closed channel.
			stub.healthy.Store(true)
			time.Sleep(time.Minute)
			synctest.Wait()
			close(repo.createBatchCh)
			close(repo.createRetryCh)
			close(repo.bestEffortBatchCh)
			synctest.Wait()
			require.NoError(t, db.Close())
		}()
		f(t, stub, repo)
	})
}

func usageLogRetryRow(id string) *service.UsageLog {
	return &service.UsageLog{UserID: 1, APIKeyID: 1, AccountID: 1, RequestID: id, Model: "m"}
}

func createUsageLogs(t *testing.T, repo *usageLogRepository, ids ...string) {
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			_, err := repo.Create(ctx, usageLogRetryRow(id))
			assert.Error(t, err)
		})
		// Longer than the batch window, so every row is a batch of its own.
		time.Sleep(2 * usageLogCreateBatchWindow)
	}
	wg.Wait()
}

func TestUsageLogCreateRetry_TransientErrorIsRetriedUntilStored(t *testing.T) {
	for name, transient := range map[string]error{
		"statement canceled": &pq.Error{Code: "57014"},
		"lock timeout":       &pq.Error{Code: "55P03"},
		"deadlock":           &pq.Error{Code: "40P01"},
		"restarting":         &pq.Error{Code: "57P01"},
		"starting up":        &pq.Error{Code: "57P03"},
		"refused":            &net.OpError{Op: "dial", Err: errors.New("connection refused")},
		"connection closed":  io.EOF,
	} {
		t.Run(name, func(t *testing.T) {
			var recovered time.Time
			runUsageLogRetryTest(t, func(context.Context, string) error {
				if time.Now().Before(recovered) {
					return transient
				}
				return nil
			}, func(t *testing.T, stub *usageLogStubDB, repo *usageLogRepository) {
				recovered = time.Now().Add(90 * time.Second)
				createUsageLogs(t, repo, "a", "b", "c")
				time.Sleep(100 * time.Second)
				for _, id := range []string{"a", "b", "c"} {
					require.True(t, stub.isStored(id), id)
				}
			})
		})
	}
}

// a and b are still queued behind the locked row when their callers give up.
func TestUsageLogCreateRetry_LockedRowDoesNotHoldUpOthers(t *testing.T) {
	var unlocked time.Time
	runUsageLogRetryTest(t, func(ctx context.Context, id string) error {
		if id == "locked" && time.Now().Before(unlocked) {
			<-ctx.Done()
			return &pq.Error{Code: "57014"}
		}
		return nil
	}, func(t *testing.T, stub *usageLogStubDB, repo *usageLogRepository) {
		unlocked = time.Now().Add(100 * time.Second)
		createUsageLogs(t, repo, "locked", "a", "b")
		time.Sleep(30 * time.Second)
		require.True(t, stub.isStored("a"))
		require.True(t, stub.isStored("b"))
		require.False(t, stub.isStored("locked"))

		time.Sleep(time.Minute)
		require.True(t, stub.isStored("locked"))
	})
}

// Locked rows keep both batchers busy, and the retry queue as well from second 20 on. The best-effort batcher is free
// again after 10 seconds and writes "late".
func TestUsageLogCreateRetry_SkipsRowWrittenLateByBatch(t *testing.T) {
	for name, patience := range map[string]time.Duration{
		"before Create gives up": 8 * time.Second,
		"while the retry waits":  3 * time.Second,
	} {
		t.Run(name, func(t *testing.T) {
			runUsageLogRetryTest(t, func(ctx context.Context, id string) error {
				if strings.HasPrefix(id, "locked") {
					<-ctx.Done()
					return &pq.Error{Code: "57014"}
				}
				return nil
			}, func(t *testing.T, stub *usageLogStubDB, repo *usageLogRepository) {
				var wg sync.WaitGroup
				defer wg.Wait()
				wg.Go(func() { assert.Error(t, repo.CreateBestEffort(t.Context(), usageLogRetryRow("locked1"))) })
				wg.Go(func() { createUsageLogs(t, repo, "locked2", "locked3", "locked4", "locked5") })
				time.Sleep(100 * time.Millisecond)
				wg.Go(func() {
					row := usageLogRetryRow("late")
					ctx, cancel := context.WithTimeout(t.Context(), patience)
					defer cancel()
					assert.Error(t, repo.CreateBestEffort(ctx, row))
					ctx, cancel = context.WithTimeout(t.Context(), patience)
					defer cancel()
					_, err := repo.Create(ctx, row)
					assert.Error(t, err)
				})
				time.Sleep(10*time.Second + 500*time.Millisecond)
				require.True(t, stub.isStored("late"))
				stub.remove("late")
				time.Sleep(time.Minute)
				require.False(t, stub.isStored("late"))
			})
		})
	}
}

func TestUsageLogCreateRetry_GivesUp(t *testing.T) {
	for name, tc := range map[string]struct {
		err                    error
		minRetries, maxRetries int
	}{
		"after the limit":      {&pq.Error{Code: "55P03"}, 20, 30},
		"on a permanent error": {&pq.Error{Code: "23503"}, 0, 0},
		"on a closed database": {errors.New("sql: database is closed"), 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			runUsageLogRetryTest(t, func(context.Context, string) error { return tc.err }, func(t *testing.T, stub *usageLogStubDB, repo *usageLogRepository) {
				createUsageLogs(t, repo, "a")
				time.Sleep(time.Hour)
				require.GreaterOrEqual(t, stub.retriesOf("a"), tc.minRetries)
				require.LessOrEqual(t, stub.retriesOf("a"), tc.maxRetries)
			})
		})
	}
}
