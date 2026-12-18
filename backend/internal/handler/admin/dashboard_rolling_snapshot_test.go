//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestDashboardRollingSnapshotTimezone(t *testing.T) {
	previous, local := timezone.Name(), time.Local
	require.NoError(t, timezone.Init("Asia/Shanghai"))
	t.Cleanup(func() {
		require.NoError(t, timezone.Init(previous))
		time.Local = local
	})
	resetDashboardReadCachesForTest()
	t.Cleanup(resetDashboardReadCachesForTest)
	repo := &dashboardUsageRepoCacheProbe{}
	h := NewDashboardHandler(service.NewDashboardService(repo, nil, nil, nil), nil)
	router := gin.New()
	router.GET("/snapshot", h.GetSnapshotV2)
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
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, query+tc.cutoff+"&timezone="+tc.zone, nil))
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
