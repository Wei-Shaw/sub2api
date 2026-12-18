package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type dashboardUsageRepoCacheProbe struct {
	service.UsageLogRepository
	trendCalls      atomic.Int32
	usersTrendCalls atomic.Int32
}

func (r *dashboardUsageRepoCacheProbe) GetUsageTrendWithUsageFilters(ctx context.Context, start, end time.Time, granularity string, filters usagestats.UsageLogFilters) ([]usagestats.TrendDataPoint, error) {
	return r.GetUsageTrendWithFilters(ctx, start, end, granularity, filters.UserID, filters.APIKeyID, filters.AccountID, filters.GroupID, filters.Model, filters.RequestType, filters.Stream, filters.BillingType)
}

func (r *dashboardUsageRepoCacheProbe) GetUsageTrendWithFilters(
	ctx context.Context,
	startTime, endTime time.Time,
	granularity string,
	userID, apiKeyID, accountID, groupID int64,
	model string,
	requestType *int16,
	stream *bool,
	billingType *int8,
) ([]usagestats.TrendDataPoint, error) {
	r.trendCalls.Add(1)
	return []usagestats.TrendDataPoint{{
		Date:        "2026-03-11",
		Requests:    1,
		TotalTokens: 2,
		Cost:        3,
		ActualCost:  4,
	}}, nil
}

func (r *dashboardUsageRepoCacheProbe) GetUserUsageTrend(
	ctx context.Context,
	startTime, endTime time.Time,
	granularity string,
	limit int,
	metric string,
	rolling24h bool,
) ([]usagestats.UserUsageTrendPoint, error) {
	r.usersTrendCalls.Add(1)
	return []usagestats.UserUsageTrendPoint{{
		Date:       probeTrendDate(startTime, rolling24h),
		UserID:     1,
		Email:      "cache@test.dev",
		Requests:   2,
		Tokens:     20,
		Cost:       2,
		ActualCost: 1,
	}}, nil
}

func probeTrendDate(start time.Time, rolling bool) string {
	if rolling {
		return start.Format("2006-01-02 15:04")
	}
	return start.Format(time.DateOnly)
}

func (r *dashboardUsageRepoCacheProbe) GetAPIKeyUsageTrend(_ context.Context, start, end time.Time, granularity string, limit int, rolling24h bool) ([]usagestats.APIKeyUsageTrendPoint, error) {
	return []usagestats.APIKeyUsageTrendPoint{{Date: probeTrendDate(start, rolling24h)}}, nil
}

func resetDashboardReadCachesForTest() {
	dashboardTrendCache = newSnapshotCache(30 * time.Second)
	dashboardUsersTrendCache = newSnapshotCache(30 * time.Second)
	dashboardAPIKeysTrendCache = newSnapshotCache(30 * time.Second)
	dashboardModelStatsCache = newSnapshotCache(30 * time.Second)
	dashboardGroupStatsCache = newSnapshotCache(30 * time.Second)
	dashboardSnapshotV2Cache = newSnapshotCache(30 * time.Second)
}

func TestDashboardRollingRangeCache(t *testing.T) {
	resetDashboardReadCachesForTest()
	t.Cleanup(resetDashboardReadCachesForTest)
	repo := &dashboardUsageRepoCacheProbe{}
	h := NewDashboardHandler(service.NewDashboardService(repo, nil, nil, nil), nil)
	router := gin.New()
	router.GET("/trend", h.GetUsageTrend)
	router.GET("/snapshot", h.GetSnapshotV2)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"&timezone=UTC", nil))
		return rec
	}
	const rolling = "period=24h&as_of=2026-03-12T00:00:00Z"
	for _, query := range []string{
		"period=24h", "as_of=2026-03-12T00:00:00Z",
		rolling + "&start_date=", rolling + "&end_date=", rolling + "&end_date=2026-03-11",
	} {
		require.Equal(t, http.StatusBadRequest, get("/trend?"+query).Code, query)
	}
	const snapshot = "/snapshot?include_stats=false&include_model_stats=false&"
	legacy := get(snapshot + "start_date=2026-03-11&end_date=2026-03-11")
	require.Equal(t, http.StatusOK, legacy.Code)
	require.NotContains(t, legacy.Body.String(), `"end_time"`)
	atMidnight := get(snapshot + rolling)
	require.Equal(t, "miss", atMidnight.Header().Get("X-Snapshot-Cache"))
	require.Contains(t, atMidnight.Body.String(), `"end_date":"2026-03-11"`)
	require.Contains(t, atMidnight.Body.String(), `"end_time":"2026-03-12T00:00:00Z"`)
	require.Equal(t, int32(2), repo.trendCalls.Load())
	require.Equal(t, "hit", get("/trend?"+rolling).Header().Get("X-Snapshot-Cache"))
	require.Equal(t, "hit", get(snapshot+"period=24h&as_of=2026-03-12T00:00:59Z").Header().Get("X-Snapshot-Cache"))
	next := get(snapshot + "period=24h&as_of=2026-03-12T00:01:00Z")
	require.Equal(t, "miss", next.Header().Get("X-Snapshot-Cache"))
	require.Contains(t, next.Body.String(), `"start_time":"2026-03-11T00:01:00Z"`)
	require.Contains(t, next.Body.String(), `"end_date":"2026-03-12"`)
	require.Equal(t, int32(3), repo.trendCalls.Load())
}

func TestDashboardRollingCacheTimezonePaths(t *testing.T) {
	// Windows' bundled zoneinfo may reject redundant separators before caching.
	for _, name := range []string{"Asia/Shanghai", "Asia//Shanghai", "Asia///Shanghai", "Asia/./Shanghai"} {
		window := dashboardRange{rolling: true, start: time.Unix(0, 0).In(time.FixedZone(name, 8*3600))}
		require.Equal(t, "Asia/Shanghai", window.cacheTimezone())
	}
}

func TestDashboardTrendCacheWindowIsolation(t *testing.T) {
	resetDashboardReadCachesForTest()
	t.Cleanup(resetDashboardReadCachesForTest)
	repo := &dashboardUsageRepoCacheProbe{}
	h := NewDashboardHandler(service.NewDashboardService(repo, nil, nil, nil), nil)
	router := gin.New()
	router.GET("/trend", h.GetUsageTrend)
	router.GET("/users", h.GetUserUsageTrend)
	router.GET("/keys", h.GetAPIKeyUsageTrend)
	router.GET("/snapshot", h.GetSnapshotV2)

	const rolling = "period=24h&as_of=2026-03-12T00:00:00Z&timezone="
	for _, tc := range []struct{ query, date string }{
		{"start_date=2026-03-11&end_date=2026-03-11&timezone=UTC", "2026-03-11"},
		{rolling + "UTC", "2026-03-11 00:00"},
		{rolling + "Asia/Shanghai", "2026-03-11 08:00"},
		{rolling + "Asia/Singapore", "2026-03-11 08:00"},
		{rolling + "Asia/Kathmandu", "2026-03-11 05:45"},
	} {
		for _, path := range []string{
			"/trend?", "/users?", "/keys?",
			"/snapshot?include_stats=false&include_model_stats=false&include_users_trend=true&users_trend_limit=8&",
		} {
			url := path + "granularity=hour&" + tc.query
			for _, status := range []string{"miss", "hit"} {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
				require.Equal(t, http.StatusOK, rec.Code, url)
				require.Equal(t, status, rec.Header().Get("X-Snapshot-Cache"), url)
				if path != "/trend?" {
					require.Contains(t, rec.Body.String(), `"date":"`+tc.date+`"`, url)
				}
			}
		}
	}
}

func TestDashboardHandler_GetUsageTrend_UsesCache(t *testing.T) {
	t.Cleanup(resetDashboardReadCachesForTest)
	resetDashboardReadCachesForTest()

	gin.SetMode(gin.TestMode)
	repo := &dashboardUsageRepoCacheProbe{}
	dashboardSvc := service.NewDashboardService(repo, nil, nil, nil)
	handler := NewDashboardHandler(dashboardSvc, nil)
	router := gin.New()
	router.GET("/admin/dashboard/trend", handler.GetUsageTrend)

	req1 := httptest.NewRequest(http.MethodGet, "/admin/dashboard/trend?start_date=2026-03-01&end_date=2026-03-07&granularity=day", nil)
	rec1 := httptest.NewRecorder()
	router.ServeHTTP(rec1, req1)
	require.Equal(t, http.StatusOK, rec1.Code)
	require.Equal(t, "miss", rec1.Header().Get("X-Snapshot-Cache"))

	req2 := httptest.NewRequest(http.MethodGet, "/admin/dashboard/trend?start_date=2026-03-01&end_date=2026-03-07&granularity=day", nil)
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	require.Equal(t, http.StatusOK, rec2.Code)
	require.Equal(t, "hit", rec2.Header().Get("X-Snapshot-Cache"))
	require.Equal(t, int32(1), repo.trendCalls.Load())
}

func TestDashboardHandler_GetUserUsageTrend_UsesCache(t *testing.T) {
	t.Cleanup(resetDashboardReadCachesForTest)
	resetDashboardReadCachesForTest()

	gin.SetMode(gin.TestMode)
	repo := &dashboardUsageRepoCacheProbe{}
	dashboardSvc := service.NewDashboardService(repo, nil, nil, nil)
	handler := NewDashboardHandler(dashboardSvc, nil)
	router := gin.New()
	router.GET("/admin/dashboard/users-trend", handler.GetUserUsageTrend)

	req1 := httptest.NewRequest(http.MethodGet, "/admin/dashboard/users-trend?start_date=2026-03-01&end_date=2026-03-07&granularity=day&limit=8", nil)
	rec1 := httptest.NewRecorder()
	router.ServeHTTP(rec1, req1)
	require.Equal(t, http.StatusOK, rec1.Code)
	require.Equal(t, "miss", rec1.Header().Get("X-Snapshot-Cache"))

	req2 := httptest.NewRequest(http.MethodGet, "/admin/dashboard/users-trend?start_date=2026-03-01&end_date=2026-03-07&granularity=day&limit=8", nil)
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	require.Equal(t, http.StatusOK, rec2.Code)
	require.Equal(t, "hit", rec2.Header().Get("X-Snapshot-Cache"))
	require.Equal(t, int32(1), repo.usersTrendCalls.Load())

	for _, tc := range []struct {
		metric, cache string
		calls         int32
	}{
		{"actual_cost", "miss", 2},
		{"actual_cost", "hit", 2},
		{"tokens", "hit", 2},
	} {
		req := httptest.NewRequest(http.MethodGet, "/admin/dashboard/users-trend?start_date=2026-03-01&end_date=2026-03-07&granularity=day&limit=8&metric="+tc.metric, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, tc.cache, rec.Header().Get("X-Snapshot-Cache"))
		require.Equal(t, tc.calls, repo.usersTrendCalls.Load())
	}
}
