package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// The previous implementation aggregated every historical usage_logs row per
// user with MAX(created_at) ... GROUP BY user_id, so its cost grew with the
// whole history. The replacement must probe only the newest row per user so
// that idx_usage_logs_user_created(user_id, created_at) can serve each lookup
// as a single backward index scan.
const latestUsedAtLateralQueryPattern = `(?s)SELECT u\.user_id, latest\.created_at\s+` +
	`FROM unnest\(\$1::bigint\[\]\) AS u\(user_id\)\s+` +
	`CROSS JOIN LATERAL \(\s+` +
	`SELECT created_at\s+` +
	`FROM usage_logs\s+` +
	`WHERE user_id = u\.user_id\s+` +
	`ORDER BY created_at DESC\s+` +
	`LIMIT 1\s+` +
	`\) AS latest`

func TestUserRepositoryGetLatestUsedAtByUserIDsUsesLateralProbe(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := newUserRepositoryWithSQL(nil, db)

	newestFor7 := time.Date(2026, 5, 4, 3, 2, 1, 0, time.FixedZone("UTC+8", 8*60*60))
	newestFor8 := time.Date(2026, 5, 3, 1, 0, 0, 0, time.UTC)

	// User 9 has no usage rows, so it is absent from the result set.
	mock.ExpectQuery(latestUsedAtLateralQueryPattern).
		WithArgs(pq.Array([]int64{7, 8, 9})).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}).
			AddRow(int64(7), newestFor7).
			AddRow(int64(8), newestFor8))

	got, err := repo.GetLatestUsedAtByUserIDs(context.Background(), []int64{7, 8, 9})
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.NotContains(t, got, int64(9))
	require.NotNil(t, got[7])
	require.NotNil(t, got[8])
	require.True(t, got[7].Equal(newestFor7))
	require.True(t, got[8].Equal(newestFor8))
	require.Equal(t, time.UTC, got[7].Location(), "timestamps must be normalized to UTC")
	require.Equal(t, time.UTC, got[8].Location())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUserRepositoryGetLatestUsedAtByUserIDsEmptyInputSkipsQuery(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := newUserRepositoryWithSQL(nil, db)

	for _, ids := range [][]int64{nil, {}} {
		got, err := repo.GetLatestUsedAtByUserIDs(context.Background(), ids)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Empty(t, got)
	}

	// No query is expected or allowed for an empty ID list.
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUserRepositoryGetLatestUsedAtByUserIDsNoUsageRows(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := newUserRepositoryWithSQL(nil, db)

	mock.ExpectQuery(latestUsedAtLateralQueryPattern).
		WithArgs(pq.Array([]int64{42})).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}))

	got, err := repo.GetLatestUsedAtByUserIDs(context.Background(), []int64{42})
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Empty(t, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUserRepositoryGetLatestUsedAtByUserIDReusesBatchQuery(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := newUserRepositoryWithSQL(nil, db)

	newest := time.Date(2026, 5, 5, 4, 3, 2, 0, time.UTC)
	mock.ExpectQuery(latestUsedAtLateralQueryPattern).
		WithArgs(pq.Array([]int64{7})).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}).AddRow(int64(7), newest))

	got, err := repo.GetLatestUsedAtByUserID(context.Background(), 7)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.True(t, got.Equal(newest))

	mock.ExpectQuery(latestUsedAtLateralQueryPattern).
		WithArgs(pq.Array([]int64{8})).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "created_at"}))
	missing, err := repo.GetLatestUsedAtByUserID(context.Background(), 8)
	require.NoError(t, err)
	require.Nil(t, missing)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUserRepositoryGetLatestUsedAtByUserIDsPropagatesQueryError(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := newUserRepositoryWithSQL(nil, db)

	mock.ExpectQuery(latestUsedAtLateralQueryPattern).
		WithArgs(pq.Array([]int64{7})).
		WillReturnError(context.DeadlineExceeded)

	got, err := repo.GetLatestUsedAtByUserIDs(context.Background(), []int64{7})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Nil(t, got)
	require.NoError(t, mock.ExpectationsWereMet())
}
