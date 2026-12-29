package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const userRollingQuery = "period=24h&as_of=2026-03-08T22:30:59Z&timezone=America/New_York"

func getUsageData(t *testing.T, router http.Handler, url string) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
	require.Equal(t, http.StatusOK, rec.Code, url)
	var response struct{ Data map[string]any }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	return response.Data
}

func TestUserUsageRollingWindow(t *testing.T) {
	const start, end = "2026-03-07T17:30:00-05:00", "2026-03-08T18:30:00-04:00"
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)
	check := func(path string, filters ...*usagestats.UsageLogFilters) map[string]any {
		t.Helper()
		*repo = userUsageRepoCapture{} // Do not reuse another endpoint's captured filters.
		data := getUsageData(t, router, path+"?"+userRollingQuery+"&include_group_stats=true&page=2")
		require.Equal(t, start, data["start_time"], path)
		require.Equal(t, end, data["end_time"], path)
		if strings.HasPrefix(path, "/usage/dashboard/") {
			require.Equal(t, "2026-03-07", data["start_date"])
			require.Equal(t, "2026-03-08", data["end_date"])
		}
		for _, f := range filters {
			require.Equal(t, int64(42), f.UserID)
			require.NotNil(t, f.StartTime)
			require.NotNil(t, f.EndTime)
			require.Equal(t, start, f.StartTime.Format(time.RFC3339))
			require.Equal(t, end, f.EndTime.Format(time.RFC3339))
		}
		return data
	}
	list := check("/usage", &repo.listFilters)
	require.Equal(t, float64(2), list["page"])
	require.Contains(t, list, "items")
	require.Contains(t, check("/usage/stats", &repo.statsFilters), "total_requests")
	check("/usage/dashboard/trend", &repo.trendFilters)
	require.True(t, repo.trendFilters.RollingRange)
	check("/usage/dashboard/models", &repo.modelFilters)
	check("/usage/dashboard/snapshot-v2", &repo.trendFilters, &repo.modelFilters, &repo.groupFilters)
	require.True(t, repo.trendFilters.RollingRange)
}

func TestUserUsageMidnightAndCalendarDescriptors(t *testing.T) {
	router := newUserUsageRequestTypeTestRouter(&userUsageRepoCapture{})
	const snapshot = "/usage/dashboard/snapshot-v2"
	const calendar = "?timezone=America/New_York&start_date=2025-12-31&end_date=2025-12-31"
	for _, path := range []string{"/usage", "/usage/stats", snapshot} {
		data := getUsageData(t, router, path+calendar)
		require.NotContains(t, data, "start_time")
		require.NotContains(t, data, "end_time")
		if path == snapshot {
			require.Equal(t, "2025-12-31", data["start_date"])
			require.Equal(t, "2025-12-31", data["end_date"])
		}
	}
	data := getUsageData(t, router, snapshot+"?timezone=America/New_York&period=24h&as_of=2026-01-01T05:00:00Z")
	require.Equal(t, "2025-12-31", data["start_date"])
	require.Equal(t, "2025-12-31", data["end_date"])
	require.Equal(t, "2026-01-01T00:00:00-05:00", data["end_time"])
}

type rollingErrorSettings struct{ service.SettingRepository }

func (rollingErrorSettings) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{service.SettingKeyAllowUserViewErrorRequests: "true"}, nil
}

type rollingErrorRepo struct {
	service.OpsRepository
	filter *service.OpsErrorLogFilter
}

func (r *rollingErrorRepo) ListErrorLogs(_ context.Context, filter *service.OpsErrorLogFilter) (*service.OpsErrorLogList, error) {
	r.filter = filter
	return &service.OpsErrorLogList{Page: filter.Page, PageSize: filter.PageSize}, nil
}

func rollingErrorRouter(repo *rollingErrorRepo) *gin.Engine {
	router := newUserUsageRequestTypeTestRouter(&userUsageRepoCapture{})
	ops := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h := NewUsageHandler(nil, nil, ops, service.NewSettingService(rollingErrorSettings{}, nil), nil)
	router.GET("/usage/errors", h.ListErrors)
	return router
}

func TestUserUsageErrorsRollingWindow(t *testing.T) {
	repo := &rollingErrorRepo{}
	getUsageData(t, rollingErrorRouter(repo), "/usage/errors?"+userRollingQuery+"&status_code=429")
	require.NotNil(t, repo.filter)
	require.Equal(t, int64(42), *repo.filter.UserID)
	require.Equal(t, []int{429}, repo.filter.StatusCodes)
	require.NotNil(t, repo.filter.StartTime)
	require.NotNil(t, repo.filter.EndTime)
	require.Equal(t, "2026-03-07T17:30:00-05:00", repo.filter.StartTime.Format(time.RFC3339))
	require.Equal(t, "2026-03-08T18:30:00-04:00", repo.filter.EndTime.Format(time.RFC3339))
}

func TestUserUsageRejectsInvalidRanges(t *testing.T) {
	router := rollingErrorRouter(&rollingErrorRepo{})
	for _, path := range []string{"/usage", "/usage/stats", "/usage/errors", "/usage/dashboard/snapshot-v2"} {
		for query, message := range map[string]string{
			"period=24h":                              "as_of",
			"period=24h&as_of=invalid":                "as_of",
			"period=24h&as_of=0001-01-01T00:00:30Z":   "as_of",
			"as_of=2026-01-01T00:00:00Z":              "rolling period",
			userRollingQuery + "&start_date=":         "start_date",
			userRollingQuery + "&end_date=2026-03-08": "end_date",
			"start_date=bad":                          "Invalid start_date format, use YYYY-MM-DD",
			"end_date=bad":                            "Invalid end_date format, use YYYY-MM-DD",
		} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?"+query, nil))
			require.Equal(t, http.StatusBadRequest, rec.Code, path+"?"+query)
			require.Contains(t, rec.Body.String(), message)
		}
	}
}
