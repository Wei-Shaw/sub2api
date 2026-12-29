package repository

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestBuildUsageWhereResolvesCompositeGroupToAccountPlatform(t *testing.T) {
	start := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	groupID := int64(10)

	join, where, args, next := buildUsageWhere(&service.OpsDashboardFilter{
		Platform: " DeepSeek ",
		GroupID:  &groupID,
	}, start, end, 1)

	require.Contains(t, join, "LEFT JOIN groups g ON g.id = ul.group_id")
	require.Contains(t, join, "LEFT JOIN accounts a ON a.id = ul.account_id")
	require.Contains(t, where, usageLogEffectivePlatformExpr+" = $4")
	require.Equal(t, []any{start, end, groupID, "deepseek"}, args)
	require.Equal(t, 5, next)
}

func TestBuildErrorWhereResolvesCompositePlatform(t *testing.T) {
	start := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	join, where, args, next := buildErrorWhere(&service.OpsDashboardFilter{
		Platform: " DeepSeek ",
	}, start, end, 1)

	require.Contains(t, join, "LEFT JOIN groups g ON g.id = e.group_id")
	require.Contains(t, join, "LEFT JOIN accounts a ON a.id = e.account_id")
	require.Contains(t, where, opsErrorEffectivePlatformExpr("e", "g", "a")+" = $3")
	require.Contains(t, where, "e.created_at >= $1 AND e.created_at < $2")
	require.Equal(t, []any{start, end, "deepseek"}, args)
	require.Equal(t, 4, next)

	noPlatformJoin, noPlatformWhere, noPlatformArgs, _ := buildErrorWhere(&service.OpsDashboardFilter{}, start, end, 1)
	require.Empty(t, noPlatformJoin)
	require.NotContains(t, noPlatformWhere, "composite")
	require.Equal(t, []any{start, end}, noPlatformArgs)
}

func TestBuildOpsErrorLogsWhereNormalizesAndResolvesCompositePlatform(t *testing.T) {
	where, args := buildOpsErrorLogsWhere(&service.OpsErrorLogFilter{
		Platform: " DeepSeek ",
	})

	require.Contains(t, where, opsErrorEffectivePlatformExpr("e", "g", "a")+" = $1")
	require.Equal(t, []any{"deepseek"}, args)
	require.NotEmpty(t, opsErrorLogsPlatformJoin(&service.OpsErrorLogFilter{Platform: "deepseek"}))
	require.Empty(t, opsErrorLogsPlatformJoin(&service.OpsErrorLogFilter{}))
}

func TestOpsRepositoryListErrorLogsJoinsGroupAndAccountForPlatformCount(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &opsRepository{db: db}

	effectiveExpr := regexp.QuoteMeta(opsErrorEffectivePlatformExpr("e", "g", "a"))
	mock.ExpectQuery(`(?s)SELECT COUNT\(\*\) FROM ops_error_logs e LEFT JOIN accounts a ON e\.account_id = a\.id LEFT JOIN groups g ON e\.group_id = g\.id WHERE .*` + effectiveExpr + ` = \$1`).
		WithArgs("deepseek").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))

	mock.ExpectQuery(`(?s)COALESCE\(` + effectiveExpr + `, ''\).*FROM ops_error_logs e\s+LEFT JOIN accounts a ON e\.account_id = a\.id\s+LEFT JOIN groups g ON e\.group_id = g\.id.*` + effectiveExpr + ` = \$1.*LIMIT \$2 OFFSET \$3`).
		WithArgs("deepseek", 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "created_at", "error_phase", "error_type", "error_owner", "error_source", "severity",
			"status_code", "platform", "model", "resolved", "resolved_at", "resolved_by_user_id",
			"resolved_by_email", "client_request_id", "request_id", "error_message", "user_id",
			"user_email", "api_key_id", "account_id", "account_name", "group_id", "group_name",
			"client_ip", "request_path", "stream", "inbound_endpoint", "upstream_endpoint",
			"requested_model", "upstream_model", "user_agent", "request_type", "api_key_name", "api_key_deleted_at",
		}))

	res, err := repo.ListErrorLogs(context.Background(), &service.OpsErrorLogFilter{
		Platform: "DeepSeek",
		Page:     1,
		PageSize: 20,
	})
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Zero(t, res.Total)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpsRepositoryGetThroughputTopGroupsIncludesCompositeGroups(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &opsRepository{db: db}
	start := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	usageExpr := regexp.QuoteMeta(usageLogEffectivePlatformExpr)
	errExpr := regexp.QuoteMeta(opsErrorEffectivePlatformExpr("e", "g", "a"))

	mock.ExpectQuery(`(?s)FROM usage_logs ul\s+JOIN groups g ON g\.id = ul\.group_id\s+LEFT JOIN accounts a ON a\.id = ul\.account_id.*AND ` + usageExpr + ` = \$3.*FROM ops_error_logs e\s+LEFT JOIN groups g ON g\.id = e\.group_id\s+LEFT JOIN accounts a ON a\.id = e\.account_id.*AND ` + errExpr + ` = \$3`).
		WithArgs(start, end, "deepseek", 10).
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "group_name", "request_count", "token_consumed"}).
			AddRow(int64(7), "Composite Pool", int64(42), int64(12000)))

	items, err := repo.getThroughputTopGroupsByPlatform(context.Background(), start, end, "DeepSeek", 10)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, int64(7), items[0].GroupID)
	require.Equal(t, "Composite Pool", items[0].GroupName)
	require.Equal(t, int64(42), items[0].RequestCount)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpsRepositoryListRequestDetailsResolvesCompositePlatform(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &opsRepository{db: db}
	start := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	usageExpr := regexp.QuoteMeta(usageLogEffectivePlatformExpr)
	errExpr := regexp.QuoteMeta(opsErrorEffectivePlatformExpr("o", "g", "a"))
	ctePattern := `(?s)COALESCE\(NULLIF\(` + usageExpr + `, ''\), ''\) AS platform.*UNION ALL.*COALESCE\(` + errExpr + `, ''\) AS platform`

	mock.ExpectQuery(ctePattern + `.*SELECT COUNT\(1\) FROM combined WHERE platform = \$3`).
		WithArgs(start, end, "deepseek").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(int64(0)))
	mock.ExpectQuery(ctePattern + `.*WHERE platform = \$3.*LIMIT \$4 OFFSET \$5`).
		WithArgs(start, end, "deepseek", 10, 0).
		WillReturnRows(sqlmock.NewRows([]string{
			"kind", "created_at", "request_id", "platform", "model", "duration_ms", "first_token_ms",
			"status_code", "error_id", "phase", "severity", "message", "user_id", "api_key_id",
			"account_id", "group_id", "stream",
		}))

	items, total, err := repo.ListRequestDetails(context.Background(), &service.OpsRequestDetailFilter{
		StartTime: &start,
		EndTime:   &end,
		Platform:  "DeepSeek",
		Page:      1,
		PageSize:  10,
	})
	require.NoError(t, err)
	require.Empty(t, items)
	require.Zero(t, total)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpsRepositoryUpsertHourlyMetricsClearsStaleCompositeRowsAndResolvesConcretePlatform(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &opsRepository{db: db}
	start := time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	usageExpr := regexp.QuoteMeta(usageLogEffectivePlatformExpr)
	errExpr := regexp.QuoteMeta(opsErrorEffectivePlatformExpr("e", "g", "a"))

	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM ops_metrics_hourly WHERE bucket_start >= \$1 AND bucket_start < \$2 AND platform = 'composite'`).
		WithArgs(start, end).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`(?s)WITH usage_base AS .*` + usageExpr + `.*FROM usage_logs ul\s+LEFT JOIN groups g ON g\.id = ul\.group_id\s+LEFT JOIN accounts a ON a\.id = ul\.account_id.*HAVING GROUPING\(group_id\) = 1 OR group_id IS NOT NULL.*error_base AS .*` + errExpr + `.*FROM ops_error_logs e\s+LEFT JOIN groups g ON g\.id = e\.group_id\s+LEFT JOIN accounts a ON a\.id = e\.account_id`).
		WithArgs(start, end).
		WillReturnResult(sqlmock.NewResult(0, 3))
	mock.ExpectCommit()

	require.NoError(t, repo.UpsertHourlyMetrics(context.Background(), start, end))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpsRepositoryUpsertDailyMetricsExplicitlyCastsTimestamptzParams(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &opsRepository{db: db}
	start := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)

	mock.ExpectBegin()
	mock.ExpectExec(`(?s)DELETE FROM ops_metrics_daily\s+WHERE platform = 'composite'\s+AND bucket_date >= \(\$1::timestamptz AT TIME ZONE 'UTC'\)::date\s+AND bucket_date <= \(\(\$2::timestamptz - INTERVAL '1 microsecond'\) AT TIME ZONE 'UTC'\)::date`).
		WithArgs(start, end).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`(?s)INSERT INTO ops_metrics_daily`).
		WithArgs(start, end).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	require.NoError(t, repo.UpsertDailyMetrics(context.Background(), start, end))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpsRepositoryPreaggFallsBackWhenLegacyCompositeHourlyRowsExist(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &opsRepository{db: db}
	start := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	end := start.Add(6 * time.Hour)

	mock.ExpectQuery(`(?s)FROM ops_metrics_hourly\s+WHERE bucket_start >= \$1\s+AND bucket_start < \$2\s+AND platform = 'composite'\s+AND group_id IS NULL\s+AND success_count > 0`).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	overview, err := repo.getDashboardOverviewPreaggregated(context.Background(), &service.OpsDashboardFilter{
		StartTime: start,
		EndTime:   end,
		Platform:  "deepseek",
		QueryMode: service.OpsQueryModeAuto,
	})
	require.Nil(t, overview)
	require.ErrorIs(t, err, service.ErrOpsPreaggregatedNotPopulated)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpsRepositoryPreaggLegacyCheckScopesByGroupID(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &opsRepository{db: db}
	start := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	end := start.Add(6 * time.Hour)
	groupID := int64(42)

	mock.ExpectQuery(`(?s)FROM ops_metrics_hourly\s+WHERE bucket_start >= \$1\s+AND bucket_start < \$2\s+AND platform = 'composite'\s+AND group_id = \$3\s+AND success_count > 0`).
		WithArgs(start, end, groupID).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	overview, err := repo.getDashboardOverviewPreaggregated(context.Background(), &service.OpsDashboardFilter{
		StartTime: start,
		EndTime:   end,
		Platform:  "deepseek",
		GroupID:   &groupID,
		QueryMode: service.OpsQueryModeAuto,
	})
	require.Nil(t, overview)
	require.ErrorIs(t, err, service.ErrOpsPreaggregatedNotPopulated)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpsErrorEffectivePlatformExprCoversCompositeAndNonComposite(t *testing.T) {
	expr := opsErrorEffectivePlatformExpr("e", "g", "a")
	require.True(t, strings.Contains(expr, "g.platform = 'composite'"))
	require.True(t, strings.Contains(expr, "LOWER(COALESCE(e.platform, '')) = 'composite'"))
	require.True(t, strings.Contains(expr, "a.platform"))
}
