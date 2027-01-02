package repository

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Search text must reach PostgreSQL with LIKE wildcards escaped, so "a_b" does not match "axb".
func TestSearchFiltersEscapeLikeWildcards(t *testing.T) {
	const search = `A_b%\`
	const escaped = `%A\_b\%\\%`
	const escapedLower = `%a\_b\%\\%`

	_, args := buildOpsErrorLogsWhere(&service.OpsErrorLogFilter{Query: search})
	require.Contains(t, args, escaped)
	_, args = buildOpsErrorLogsWhere(&service.OpsErrorLogFilter{UserQuery: search})
	require.Contains(t, args, escaped)

	_, args, _ = buildOpsSystemLogsWhere(&service.OpsSystemLogFilter{Query: search})
	require.Contains(t, args, escaped)
	_, args, _ = buildOpsSystemLogsCleanupWhere(&service.OpsSystemLogCleanupFilter{Query: search})
	require.Contains(t, args, escaped)

	_, args = buildContentModerationLogWhere(service.ContentModerationLogFilter{Search: search})
	require.Equal(t, []any{escaped, escaped, escaped, escaped, escaped}, args)

	_, args = buildAffiliateRecordWhere(service.AffiliateRecordFilter{Search: search}, "t", []string{"email"})
	require.Equal(t, []any{escapedLower}, args)
}

func TestFilterUsersByAttributesEscapesLikeWildcards(t *testing.T) {
	db, mock := newSQLMock(t)
	mock.ExpectQuery("value ILIKE").
		WithArgs(int64(7), `%a\_b%`, 1).
		WillReturnRows(sqlmock.NewRows([]string{"user_id"}))

	_, err := (&userRepository{sql: db}).filterUsersByAttributes(context.Background(), map[int64]string{7: "a_b"})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}
