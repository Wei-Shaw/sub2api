package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

func TestAdminUsageListAccountTypeFilter(t *testing.T) {
	tests := []struct {
		query string
		want  string
	}{
		{"", usagestats.AccountTypeAll},
		{"account_type=real", usagestats.AccountTypeReal},
		{"account_type=detection", usagestats.AccountTypeDetection},
		{"account_type=admin", usagestats.AccountTypeAdmin},
	}

	for _, tc := range tests {
		repo := &adminUsageRepoCapture{}
		router := newAdminUsageRequestTypeTestRouter(repo)

		req := httptest.NewRequest(http.MethodGet, "/admin/usage?"+tc.query, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, "query=%q", tc.query)
		require.Equal(t, tc.want, repo.listFilters.AccountType, "query=%q", tc.query)
	}
}

func TestAdminUsageListInvalidAccountType(t *testing.T) {
	repo := &adminUsageRepoCapture{}
	router := newAdminUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/admin/usage?account_type=bogus", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	// 非法值必须报错而不是静默当成「不筛」：否则管理员以为自己筛了，其实没有。
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

// 验收口径（2026-11-19 主人要求）：明细列表选「管理员账户 / 检测账号」只改变下面的明细，
// 上方的账单合计必须一动不动 —— 也就是统计接口既不读 account_type，又恒定排除这两类。
func TestAdminUsageStatsIgnoresAccountTypeAndAlwaysExcludesNonBilling(t *testing.T) {
	for _, query := range []string{
		"",
		"account_type=real",
		"account_type=detection",
		"account_type=admin",
	} {
		repo := &adminUsageRepoCapture{}
		router := newAdminUsageRequestTypeTestRouter(repo)

		// nocache=1：绕过 30 秒进程内缓存，保证这次确实落到了 repo 层，
		// 否则断言到的可能是别的用例写进缓存的旧结果。
		req := httptest.NewRequest(http.MethodGet, "/admin/usage/stats?nocache=1&"+query, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, "query=%q", query)
		require.True(t, repo.statsFilters.ExcludeNonBillingAccounts, "query=%q", query)
		require.Equal(t, usagestats.AccountTypeAll, repo.statsFilters.AccountType, "query=%q 不得影响统计口径", query)
	}
}
