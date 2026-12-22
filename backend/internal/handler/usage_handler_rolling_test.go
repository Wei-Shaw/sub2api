package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const userRollingQuery = "period=24h&as_of=2026-03-08T22:30:59Z&timezone=America/New_York"

func TestUserUsageRollingWindow(t *testing.T) {
	const start, end = "2026-03-07T17:30:00-05:00", "2026-03-08T18:30:00-04:00"
	for _, path := range []string{"/usage", "/usage/stats", "/usage/dashboard/trend", "/usage/dashboard/models", "/usage/dashboard/snapshot-v2"} {
		t.Run(path, func(t *testing.T) {
			repo := &userUsageRepoCapture{}
			router := newUserUsageRequestTypeTestRouter(repo)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?"+userRollingQuery+"&include_group_stats=true&page=2", nil))
			require.Equal(t, http.StatusOK, rec.Code)
			check := func(f usagestats.UsageLogFilters) {
				t.Helper()
				require.Equal(t, int64(42), f.UserID)
				require.NotNil(t, f.StartTime)
				require.NotNil(t, f.EndTime)
				require.Equal(t, start, f.StartTime.Format(time.RFC3339))
				require.Equal(t, end, f.EndTime.Format(time.RFC3339))
			}
			switch path {
			case "/usage":
				check(repo.listFilters)
			case "/usage/stats":
				check(repo.statsFilters)
			case "/usage/dashboard/trend":
				check(repo.trendFilters)
				require.True(t, repo.trendFilters.Rolling24h)
			case "/usage/dashboard/models":
				check(repo.modelFilters)
			case "/usage/dashboard/snapshot-v2":
				check(repo.trendFilters)
				require.True(t, repo.trendFilters.Rolling24h)
				check(repo.modelFilters)
				check(repo.groupFilters)
			}
			var response struct{ Data map[string]any }
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
			require.Equal(t, start, response.Data["start_time"])
			require.Equal(t, end, response.Data["end_time"])
			switch path {
			case "/usage":
				require.Equal(t, float64(2), response.Data["page"])
				require.Contains(t, response.Data, "items")
			case "/usage/stats":
				require.Contains(t, response.Data, "total_requests")
			default:
				require.Equal(t, "2026-03-07", response.Data["start_date"])
				require.Equal(t, "2026-03-08", response.Data["end_date"])
			}
		})
	}
}

func TestUserUsageCalendarOmitsRollingBounds(t *testing.T) {
	router := newUserUsageRequestTypeTestRouter(&userUsageRepoCapture{})
	for _, path := range []string{"/usage", "/usage/stats"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?start_date=2026-01-01&end_date=2026-01-01&timezone=UTC", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		var response struct{ Data map[string]any }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
		require.NotContains(t, response.Data, "start_time")
		require.NotContains(t, response.Data, "end_time")
	}
}

func TestUserUsageMidnightAndCalendarDescriptors(t *testing.T) {
	router := newUserUsageRequestTypeTestRouter(&userUsageRepoCapture{})
	for _, query := range []string{"period=24h&as_of=2026-01-01T05:00:00Z", "start_date=2025-12-31&end_date=2025-12-31"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage/dashboard/snapshot-v2?timezone=America/New_York&"+query, nil))
		require.Equal(t, http.StatusOK, rec.Code)
		var response struct{ Data map[string]any }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
		require.Equal(t, "2025-12-31", response.Data["start_date"])
		require.Equal(t, "2025-12-31", response.Data["end_date"])
		if query == "start_date=2025-12-31&end_date=2025-12-31" {
			require.NotContains(t, response.Data, "start_time")
			require.NotContains(t, response.Data, "end_time")
		} else {
			require.Equal(t, "2026-01-01T00:00:00-05:00", response.Data["end_time"])
		}
	}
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
	router := rollingErrorRouter(repo)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage/errors?"+userRollingQuery+"&status_code=429", nil))
	require.Equal(t, http.StatusOK, rec.Code)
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
			"as_of=2026-01-01T00:00:00Z":              "period=24h",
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
