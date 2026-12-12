//go:build unit

package admin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const exportWindow = "start_time=2026-01-01T00:00:00Z&end_time=2026-01-02T00:00:00Z"

func TestUsageExportQueryBounds(t *testing.T) {
	q, err := parseUsageExportQuery(exportWindow)
	require.NoError(t, err)
	require.Equal(t, 500, q.Limit)
	require.False(t, q.Descending)
	q, err = parseUsageExportQuery("end_time=2026-01-02T08:00:00%2B08:00&api_key_id=1&sort_order=desc&limit=1")
	require.NoError(t, err)
	require.Nil(t, q.StartTime)
	require.Equal(t, "2026-01-02T00:00:00Z", q.EndTime.Format(time.RFC3339))
	for _, raw := range []string{
		"", "end_time=2026-01-02T00:00:00Z", "end_time=2026-01-02T00:00:00Z&api_key_id=1&limit=1",
		"start_time=2026-01-01T00:00:00Z&end_time=2026-01-01T00:00:00Z",
		"start_time=2026-01-02T00:00:00Z&end_time=2026-01-01T00:00:00Z",
		"start_time=2026-01-01T00:00:00Z&end_time=2026-01-02T00:00:00.000001Z",
		"start_time=2026-01-01T00:00:00Z&end_time=2026-01-01T01:00:00.0000000Z",
		"start_time=2026-01-01T00:00:00Z&end_time=2026-01-01T01:00:00%2B01:60",
		exportWindow + "&limit=0", exportWindow + "&limit=1001", exportWindow + "&limit=1&limit=2",
		exportWindow + "&api_key_id=0", exportWindow + "&sort_order=id", exportWindow + "&start_date=2026-01-01",
		exportWindow + "&cursor=%21", exportWindow + "&cursor=" + strings.Repeat("a", 513), exportWindow + strings.Repeat("x", 2048),
	} {
		_, err := parseUsageExportQuery(raw)
		require.Error(t, err, raw)
	}
}

func TestUsageExportCursorScope(t *testing.T) {
	q, err := parseUsageExportQuery(exportWindow)
	require.NoError(t, err)
	params := exportWindow + "&api_key_id=7&sort_order=desc"
	cursor := usageExportCursor{Version: 1, Start: *q.StartTime, End: q.EndTime, APIKeyID: 7, Descending: true, CreatedAt: q.StartTime.Add(time.Microsecond), ID: 103}
	marshal := func(value usageExportCursor) string {
		payload, err := json.Marshal(value)
		require.NoError(t, err)
		return "&cursor=" + base64.RawURLEncoding.EncodeToString(payload)
	}
	token := marshal(cursor)
	parsed, err := parseUsageExportQuery(params + token + "&limit=22")
	require.NoError(t, err)
	require.Equal(t, &service.UsageExportPosition{CreatedAt: cursor.CreatedAt, ID: 103}, parsed.After)
	for _, other := range []string{
		strings.Replace(params, "2026-01-01T00", "2026-01-01T01", 1), strings.Replace(params, "2026-01-02T00", "2026-01-01T23", 1),
		strings.Replace(params, "api_key_id=7", "api_key_id=8", 1), strings.Replace(params, "desc", "asc", 1),
		"end_time=2026-01-02T00:00:00Z&api_key_id=7&sort_order=desc&limit=1",
	} {
		_, err := parseUsageExportQuery(other + token)
		require.Error(t, err, other)
	}
	for _, at := range []time.Time{q.EndTime, q.StartTime.Add(-time.Microsecond), q.StartTime.Add(time.Nanosecond)} {
		cursor.CreatedAt = at
		_, err := parseUsageExportQuery(params + marshal(cursor))
		require.Error(t, err)
	}
}

type exportHandlerRepo struct {
	service.UsageLogRepository
	read func(context.Context, service.UsageExportQuery) ([]service.UsageExportRow, error)
}

func (r *exportHandlerRepo) ListUsageExportRows(ctx context.Context, q service.UsageExportQuery) ([]service.UsageExportRow, error) {
	return r.read(ctx, q)
}

func TestUsageExportHandlerResponseAndContinuation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	q, err := parseUsageExportQuery(exportWindow)
	require.NoError(t, err)
	at := q.StartTime.Add(time.Microsecond)
	var reads int
	repo := &exportHandlerRepo{read: func(ctx context.Context, query service.UsageExportQuery) ([]service.UsageExportRow, error) {
		reads++
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		require.LessOrEqual(t, time.Until(deadline), 3*time.Second)
		row := service.UsageExportRow{ID: 11, APIKeyID: 7, UserID: 9, CreatedAt: at, ActualCost: "1234567890.1234567890"}
		if query.After == nil {
			return []service.UsageExportRow{row, {ID: 12, ActualCost: "0"}}, nil
		}
		require.Equal(t, &service.UsageExportPosition{CreatedAt: at, ID: 11}, query.After)
		return nil, nil
	}}
	r := gin.New()
	r.GET("/export", NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), nil, nil, nil).Export)
	call := func(params string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/export?"+params, nil))
		return w
	}
	w := call(exportWindow + "&limit=1")
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var response struct {
		Data struct {
			Items []json.RawMessage `json:"items"`
			Next  string            `json:"next_cursor"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.NotEmpty(t, response.Data.Next)
	require.Len(t, response.Data.Items, 1)
	var item map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(response.Data.Items[0], &item))
	require.Len(t, item, 7)
	require.Equal(t, "1234567890.1234567890", string(item["actual_cost"]))
	require.Equal(t, "null", string(item["ip_address"]))
	require.Equal(t, "null", string(item["api_key_created_at"]))
	w = call(exportWindow + "&limit=1&cursor=" + url.QueryEscape(response.Data.Next))
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `{"code":0,"message":"success","data":{"items":[],"next_cursor":null}}`, w.Body.String())
	require.Equal(t, 400, call(exportWindow+"&limit=1001").Code)
	require.Equal(t, 2, reads)

	repo.read = func(context.Context, service.UsageExportQuery) ([]service.UsageExportRow, error) {
		return nil, context.DeadlineExceeded
	}
	w = call(exportWindow)
	require.Equal(t, 503, w.Code)
	require.Contains(t, w.Body.String(), "USAGE_EXPORT_TIMEOUT")
}
