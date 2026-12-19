//go:build unit || integration

package repository

import (
	"context"
	"database/sql"
	"strings"
)

// Count attempts too: a failed hourly query can be hidden by the raw fallback.
type rollingTrendSQLCounter struct {
	sqlExecutor
	queries int
	hourly  bool
}

func (c *rollingTrendSQLCounter) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	c.queries++
	c.hourly = strings.Contains(query, "FROM usage_dashboard_hourly")
	return c.sqlExecutor.QueryContext(ctx, query, args...)
}
