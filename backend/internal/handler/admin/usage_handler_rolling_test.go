package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

func TestAdminUsageRollingWindow(t *testing.T) {
	repo := &adminUsageRepoCapture{}
	router := newAdminUsageRequestTypeTestRouter(repo)
	const query = "?period=24h&as_of=2026-11-01T23:30:45Z&timezone=America/New_York&user_id=7&nocache=true"
	for _, path := range []string{"/admin/usage", "/admin/usage/stats"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+query, nil))
		require.Equal(t, http.StatusOK, rec.Code)
	}
	for _, f := range []usagestats.UsageLogFilters{repo.listFilters, repo.statsFilters} {
		require.Equal(t, int64(7), f.UserID)
		require.NotNil(t, f.StartTime)
		require.NotNil(t, f.EndTime)
		require.Equal(t, "2026-10-31T19:30:00-04:00", f.StartTime.Format(time.RFC3339))
		require.Equal(t, "2026-11-01T18:30:00-05:00", f.EndTime.Format(time.RFC3339))
	}
}

func TestAdminUsageRejectsInvalidRanges(t *testing.T) {
	router := newAdminUsageRequestTypeTestRouter(&adminUsageRepoCapture{})
	const rolling = "period=24h&as_of=2026-01-01T00:00:00Z"
	for _, path := range []string{"/admin/usage", "/admin/usage/stats"} {
		for query, message := range map[string]string{
			"period=24h":                             "as_of",
			"period=24h&as_of=bad":                   "as_of",
			"period=week&as_of=2026-01-01T00:00:00Z": "period=24h",
			rolling + "&start_date=2025-12-31":       "start_date",
			rolling + "&end_date=":                   "end_date",
			"start_date=bad&end_date=2026-01-01":     "Invalid start_date format, use YYYY-MM-DD",
			"start_date=2026-01-01&end_date=bad":     "Invalid end_date format, use YYYY-MM-DD",
		} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?"+query, nil))
			require.Equal(t, http.StatusBadRequest, rec.Code, path+"?"+query)
			require.Contains(t, rec.Body.String(), message)
		}
	}
}

func TestAdminUsageLegacyPartialRange(t *testing.T) {
	repo := &adminUsageRepoCapture{}
	router := newAdminUsageRequestTypeTestRouter(repo)
	for _, path := range []string{"/admin/usage", "/admin/usage/stats"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?period=week&end_date=2026-03-08&timezone=UTC&nocache=true", nil))
		require.Equal(t, http.StatusOK, rec.Code)
	}
	require.Nil(t, repo.listFilters.StartTime)
	require.NotNil(t, repo.listFilters.EndTime)
	require.Equal(t, "2026-03-09T00:00:00Z", repo.listFilters.EndTime.Format(time.RFC3339))
	require.NotNil(t, repo.statsFilters.StartTime)
	require.NotNil(t, repo.statsFilters.EndTime)
	require.Equal(t, 7*24*time.Hour, repo.statsFilters.EndTime.Sub(*repo.statsFilters.StartTime))
}
