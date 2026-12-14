package repository

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

const addModelMappingEntriesSQL = `(?s)UPDATE accounts\s+SET credentials = jsonb_set\(credentials, '\{model_mapping\}', \$1::jsonb \|\| \(credentials -> 'model_mapping'\)\).*` +
	`WHERE id = \$2.*jsonb_typeof\(credentials -> 'model_mapping'\) = 'object'.*credentials -> 'model_mapping' <> '\{\}'::jsonb`

func newModelMappingExtendMockRepo(t *testing.T) (*accountRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	return newAccountRepositoryWithSQL(client, db, nil), mock
}

func TestAddModelMappingEntriesMergesAndEnqueuesSchedulerChange(t *testing.T) {
	repo, mock := newModelMappingExtendMockRepo(t)
	mock.ExpectBegin()
	mock.ExpectExec(addModelMappingEntriesSQL).
		WithArgs(`{"gpt-6.3-astra":"gpt-6.3-astra"}`, int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO scheduler_outbox")).
		WithArgs(service.SchedulerOutboxEventAccountChanged, int64(42), nil, nil, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	applied, err := repo.AddModelMappingEntries(context.Background(), 42, map[string]string{"gpt-6.3-astra": "gpt-6.3-astra"})

	require.NoError(t, err)
	require.True(t, applied)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddModelMappingEntriesReportsGuardRejection(t *testing.T) {
	repo, mock := newModelMappingExtendMockRepo(t)
	mock.ExpectBegin()
	mock.ExpectExec(addModelMappingEntriesSQL).
		WithArgs(`{"m":"m"}`, int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()

	applied, err := repo.AddModelMappingEntries(context.Background(), 7, map[string]string{"m": "m"})

	require.NoError(t, err)
	require.False(t, applied, "an account no longer in whitelist mode must not be written")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddModelMappingEntriesRollsBackWhenOutboxFails(t *testing.T) {
	repo, mock := newModelMappingExtendMockRepo(t)
	mock.ExpectBegin()
	mock.ExpectExec(addModelMappingEntriesSQL).
		WithArgs(`{"m":"m"}`, int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO scheduler_outbox")).
		WillReturnError(errors.New("outbox down"))
	mock.ExpectRollback()

	applied, err := repo.AddModelMappingEntries(context.Background(), 7, map[string]string{"m": "m"})

	require.EqualError(t, err, "outbox down")
	require.False(t, applied)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAddModelMappingEntriesNoopForEmptyInput(t *testing.T) {
	repo, mock := newModelMappingExtendMockRepo(t)

	applied, err := repo.AddModelMappingEntries(context.Background(), 7, nil)

	require.NoError(t, err)
	require.False(t, applied)
	require.NoError(t, mock.ExpectationsWereMet())
}
