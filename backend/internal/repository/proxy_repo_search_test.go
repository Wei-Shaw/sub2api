package repository

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func proxyColumns() []string {
	return []string{
		"id", "created_at", "updated_at", "deleted_at", "name", "protocol", "host", "port",
		"username", "password", "status", "expires_at", "fallback_mode", "backup_proxy_id", "expiry_warn_days",
	}
}

func newSearchQueryMatcher() sqlmock.QueryMatcher {
	return sqlmock.QueryMatcherFunc(func(expected, actual string) error {
		switch expected {
		case "count", "select":
			if !strings.Contains(actual, `"proxies"."name" ILIKE`) ||
				!strings.Contains(actual, `"proxies"."host" ILIKE`) ||
				!strings.Contains(actual, " OR ") {
				return fmt.Errorf("expected case-insensitive OR search across name and host, got: %s", actual)
			}
		case "account_counts":
			if !strings.Contains(actual, "FROM accounts") {
				return fmt.Errorf("expected account counts query, got: %s", actual)
			}
		}
		return nil
	})
}

func TestProxyRepoSearchByNameOrHostSQL(t *testing.T) {
	t.Run("ListWithFilters matches name or host case-insensitively", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(newSearchQueryMatcher()))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		t.Cleanup(func() { _ = client.Close() })

		now := time.Now()
		mock.ExpectQuery("count").
			WithArgs("%192.168.1%", "%192.168.1%").
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
		mock.ExpectQuery("select").
			WithArgs("%192.168.1%", "%192.168.1%").
			WillReturnRows(sqlmock.NewRows(proxyColumns()).AddRow(
				int64(42), now, now, nil, "tokyo-node", "socks5", "192.168.1.50", 1080,
				nil, nil, service.StatusActive, nil, service.FallbackModeNone, nil, 7,
			))

		repo := newProxyRepositoryWithSQL(client, db)
		items, page, err := repo.ListWithFilters(
			context.Background(),
			pagination.PaginationParams{Page: 1, PageSize: 20},
			"",
			"",
			" 192.168.1 ",
		)
		require.NoError(t, err)
		require.Equal(t, int64(1), page.Total)
		require.Len(t, items, 1)
		require.Equal(t, "192.168.1.50", items[0].Host)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("ListWithFiltersAndAccountCount matches name or host case-insensitively", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(newSearchQueryMatcher()))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		t.Cleanup(func() { _ = client.Close() })

		now := time.Now()
		mock.ExpectQuery("count").
			WithArgs("%proxy.example%", "%proxy.example%").
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
		mock.ExpectQuery("select").
			WithArgs("%proxy.example%", "%proxy.example%").
			WillReturnRows(sqlmock.NewRows(proxyColumns()).AddRow(
				int64(7), now, now, nil, "us-west", "http", "Proxy.Example.net", 8080,
				nil, nil, service.StatusActive, nil, service.FallbackModeNone, nil, 7,
			))
		mock.ExpectQuery("account_counts").
			WillReturnRows(sqlmock.NewRows([]string{"proxy_id", "count"}).AddRow(int64(7), int64(3)))

		repo := newProxyRepositoryWithSQL(client, db)
		items, page, err := repo.ListWithFiltersAndAccountCount(
			context.Background(),
			pagination.PaginationParams{Page: 1, PageSize: 20},
			"",
			"",
			"Proxy.Example",
		)
		require.NoError(t, err)
		require.Equal(t, int64(1), page.Total)
		require.Len(t, items, 1)
		require.Equal(t, "Proxy.Example.net", items[0].Host)
		require.Equal(t, int64(3), items[0].AccountCount)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
