package admin

import (
	"context"
	"encoding/csv"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// pagedAdminService clamps page sizes like the repositories do.
type pagedAdminService struct {
	*stubAdminService
	codes    []service.RedeemCode
	accounts []service.Account
}

func pageOf[T any](rows []T, page, pageSize int) ([]T, int64, error) {
	params := pagination.PaginationParams{Page: page, PageSize: pageSize}
	start := min(params.Offset(), len(rows))
	end := min(start+params.Limit(), len(rows))
	return rows[start:end], int64(len(rows)), nil
}

func (s *pagedAdminService) ListRedeemCodes(_ context.Context, page, pageSize int, _, _, _, _, _ string) ([]service.RedeemCode, int64, error) {
	return pageOf(s.codes, page, pageSize)
}

func (s *pagedAdminService) ListAccounts(_ context.Context, page, pageSize int, _, _, _, _ string, _ int64, _, _, _ string) ([]service.Account, int64, error) {
	return pageOf(s.accounts, page, pageSize)
}

func TestRedeemExportIncludesEveryPage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, count := range []int{0, 999, 1000, 1001, 2500} {
		svc := &pagedAdminService{stubAdminService: newStubAdminService()}
		for i := range count {
			svc.codes = append(svc.codes, service.RedeemCode{ID: int64(i + 1), Code: "C", Type: "balance"})
		}
		router := gin.New()
		router.GET("/export", NewRedeemHandler(svc, nil).Export)

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/export", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		rows, err := csv.NewReader(rec.Body).ReadAll()
		require.NoError(t, err)
		require.Len(t, rows, count+1, "header plus every code")
	}
}

func TestBatchRefreshTierCoversEveryPage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &pagedAdminService{stubAdminService: newStubAdminService()}
	for i := range 1001 {
		// No access token: the refresh fails before any network call and is counted as failed.
		svc.accounts = append(svc.accounts, service.Account{
			ID: int64(i + 1), Platform: service.PlatformGemini, Type: service.AccountTypeOAuth,
			Credentials: map[string]any{"oauth_type": "google_one"},
		})
	}
	h := &AccountHandler{adminService: svc, geminiOAuthService: &service.GeminiOAuthService{}}
	router := gin.New()
	router.POST("/refresh", h.BatchRefreshTier)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/refresh", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"total":1001`)
	require.Contains(t, rec.Body.String(), `"failed":1001`)
}

func TestListAllPagesSkipsShiftedRowsAndReturnsErrors(t *testing.T) {
	id := func(n int64) int64 { return n }
	// A row inserted between two reads pushes ID 1000 onto the second page as well.
	got, err := listAllPages(func(page, pageSize int) ([]int64, int64, error) {
		if page > 1 {
			return []int64{1000, 1001}, 1002, nil
		}
		rows := make([]int64, pageSize)
		for i := range rows {
			rows[i] = int64(i + 1)
		}
		return rows, 1001, nil
	}, id)
	require.NoError(t, err)
	require.Len(t, got, 1001)

	boom := errors.New("boom")
	_, err = listAllPages(func(int, int) ([]int64, int64, error) { return nil, 0, boom }, id)
	require.ErrorIs(t, err, boom)
}
