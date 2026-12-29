package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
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

func (r *dashboardUsageRepoCacheProbe) GetUsageTrendWithUsageFilters(_ context.Context, start, end time.Time, granularity string, filters usagestats.UsageLogFilters) ([]usagestats.TrendDataPoint, error) {
	r.trendCalls.Add(1)
	return []usagestats.TrendDataPoint{{
		Date:        probeTrendDate(start, filters.RollingRange),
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
	rollingRange bool,
) ([]usagestats.UserUsageTrendPoint, error) {
	r.usersTrendCalls.Add(1)
	return []usagestats.UserUsageTrendPoint{{
		Date:       probeTrendDate(startTime, rollingRange),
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

func (r *dashboardUsageRepoCacheProbe) GetAPIKeyUsageTrend(_ context.Context, start, end time.Time, granularity string, limit int, rollingRange bool) ([]usagestats.APIKeyUsageTrendPoint, error) {
	return []usagestats.APIKeyUsageTrendPoint{{Date: probeTrendDate(start, rollingRange)}}, nil
}

func resetDashboardReadCachesForTest() {
	dashboardTrendCache = newSnapshotCache(30 * time.Second)
	dashboardUsersTrendCache = newSnapshotCache(30 * time.Second)
	dashboardAPIKeysTrendCache = newSnapshotCache(30 * time.Second)
	dashboardModelStatsCache = newSnapshotCache(30 * time.Second)
	dashboardGroupStatsCache = newSnapshotCache(30 * time.Second)
	dashboardSnapshotV2Cache = newSnapshotCache(30 * time.Second)
}

func rollingDashboardRouter(t *testing.T) (*gin.Engine, *dashboardUsageRepoCacheProbe) {
	t.Helper()
	resetDashboardReadCachesForTest()
	t.Cleanup(resetDashboardReadCachesForTest)
	repo := &dashboardUsageRepoCacheProbe{}
	h := NewDashboardHandler(service.NewDashboardService(repo, nil, nil, nil), nil)
	router := gin.New()
	router.GET("/trend", h.GetUsageTrend)
	router.GET("/users", h.GetUserUsageTrend)
	router.GET("/keys", h.GetAPIKeyUsageTrend)
	router.GET("/snapshot", h.GetSnapshotV2)
	return router, repo
}

func TestDashboardRollingRangeCache(t *testing.T) {
	router, repo := rollingDashboardRouter(t)
	get := func(url string) *httptest.ResponseRecorder { return adminRangeGET(router, url+"&timezone=UTC") }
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
		require.Equal(t, "Asia/Shanghai", window.cacheKey().RollingZone)
	}
}

func TestDashboardTrendCacheWindowIsolation(t *testing.T) {
	router, _ := rollingDashboardRouter(t)
	const rolling = "period=24h&as_of=2026-03-12T00:00:00Z&timezone="
	for _, tc := range []struct{ query, date string }{
		{"start_date=2026-03-11&end_date=2026-03-11&timezone=UTC", "2026-03-11"},
		{rolling + "UTC", "2026-03-11 00:00"},
		{"period=6h&as_of=2026-03-12T00:00:00Z&timezone=UTC", "2026-03-11 18:00"},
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
				rec := adminRangeGET(router, url)
				require.Equal(t, http.StatusOK, rec.Code, url)
				require.Equal(t, status, rec.Header().Get("X-Snapshot-Cache"), url)
				require.Contains(t, rec.Body.String(), `"date":"`+tc.date+`"`, url)
			}
		}
	}
}

func TestDashboardRollingSnapshotTimezone(t *testing.T) {
	previous, local := timezone.Name(), time.Local
	require.NoError(t, timezone.Init("Asia/Shanghai"))
	t.Cleanup(func() {
		require.NoError(t, timezone.Init(previous))
		time.Local = local
	})
	router, _ := rollingDashboardRouter(t)
	const query = "/snapshot?period=24h&granularity=day&include_stats=false&include_model_stats=false&include_users_trend=true&as_of="
	for _, tc := range []struct {
		zone, cutoff, start, end string
	}{
		{"Asia/Kathmandu", "2026-12-16T18:15:00Z", "2026-12-16T00:00:00+05:45", "2026-12-16"},
		{"CET", "2026-07-01T22:00:00Z", "2026-07-01T00:00:00+02:00", "2026-07-01"},
		{"", "2026-12-16T18:15:00Z", "2026-12-16T02:15:00+08:00", "2026-12-17"},
		{"Local", "2026-12-16T18:15:00Z", "2026-12-16T02:15:00+08:00", "2026-12-17"},
		{"Invalid/Zone", "2026-12-16T18:15:00Z", "2026-12-16T02:15:00+08:00", "2026-12-17"},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			w := adminRangeGET(router, query+tc.cutoff+"&timezone="+tc.zone)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var result struct{ Data dashboardSnapshotV2Response }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			data := result.Data
			start, err := time.Parse(time.RFC3339, tc.start)
			require.NoError(t, err)
			require.Equal(t, tc.start, data.StartTime)
			require.Equal(t, start.Add(24*time.Hour).Format(time.RFC3339), data.EndTime)
			require.Equal(t, start.Format(time.DateOnly), data.StartDate)
			require.Equal(t, tc.end, data.EndDate)
			require.Len(t, data.UsersTrend, 1)
			require.Equal(t, start.Format("2006-01-02 15:04"), data.UsersTrend[0].Date)
		})
	}
}

func TestDashboardCalendarRangeDST(t *testing.T) {
	for date, hours := range map[string]time.Duration{"2026-03-08": 23, "2026-11-01": 25} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/?start_date="+date+"&end_date="+date+"&timezone=America/New_York", nil)
		window, ok := parseDashboardRange(c)
		require.True(t, ok)
		require.False(t, window.rolling)
		require.Equal(t, date, window.endDate())
		require.Equal(t, hours*time.Hour, window.end.Sub(window.start))
		require.Equal(t, 0, window.end.Hour())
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
