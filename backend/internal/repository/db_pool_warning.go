package repository

import (
	"fmt"
	"log/slog"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

const postgresDefaultMaxConnections = 100

// dbPoolMaxConnectionsWarning reports a pool ceiling above PostgreSQL's stock
// max_connections. This is a static, per-process check: it does not see
// psql/pg_dump sessions or PostgreSQL's reserved superuser slots.
func dbPoolMaxConnectionsWarning(cfg *config.Config) (string, bool) {
	if cfg == nil || cfg.Database.MaxOpenConns <= postgresDefaultMaxConnections {
		return "", false
	}
	return fmt.Sprintf("database.max_open_conns=%d exceeds PostgreSQL's stock max_connections=%d; if this server uses the stock limit, raise max_connections (for compose deployments, check POSTGRES_MAX_CONNECTIONS) or lower database.max_open_conns (static per-process check; excludes psql/pg_dump and reserved superuser slots)", cfg.Database.MaxOpenConns, postgresDefaultMaxConnections), true
}

func warnDBPoolMaxConnections(cfg *config.Config) {
	msg, ok := dbPoolMaxConnectionsWarning(cfg)
	if !ok {
		return
	}
	slog.Warn(msg, "max_open_conns", cfg.Database.MaxOpenConns, "postgres_default_max_connections", postgresDefaultMaxConnections)
}
