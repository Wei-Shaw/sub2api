package admin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type usageExportCursor struct {
	Version    int       `json:"v"`
	Start      time.Time `json:"s"`
	End        time.Time `json:"e"`
	APIKeyID   int64     `json:"k"`
	Descending bool      `json:"d"`
	CreatedAt  time.Time `json:"t"`
	ID         int64     `json:"i"`
}

// Export handles GET /api/v1/admin/usage/export.
func (h *UsageHandler) Export(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	query, err := parseUsageExportQuery(c.Request.URL.RawQuery)
	if err != nil {
		response.ErrorWithDetails(c, http.StatusBadRequest, err.Error(), "INVALID_USAGE_EXPORT_QUERY", nil)
		return
	}
	rows, next, err := h.usageService.ExportUsage(c.Request.Context(), query)
	if errors.Is(err, context.DeadlineExceeded) {
		response.ErrorWithDetails(c, http.StatusServiceUnavailable, "Usage export query timed out; retry with a smaller window", "USAGE_EXPORT_TIMEOUT", nil)
		return
	}
	if response.ErrorFrom(c, err) {
		return
	}
	var cursor *string
	if next != nil {
		encoded, err := json.Marshal(usageExportCursor{
			Version: 1, Start: *query.StartTime, End: query.EndTime, APIKeyID: query.APIKeyID, Descending: query.Descending,
			CreatedAt: next.CreatedAt, ID: next.ID,
		})
		if response.ErrorFrom(c, err) {
			return
		}
		token := base64.RawURLEncoding.EncodeToString(encoded)
		cursor = &token
	}
	response.Success(c, gin.H{"items": rows, "next_cursor": cursor})
}

func parseUsageExportQuery(raw string) (service.UsageExportQuery, error) {
	q := service.UsageExportQuery{Limit: service.UsageExportDefaultLimit}
	if len(raw) > 2048 {
		return q, errors.New("usage export query is too long")
	}
	params, err := url.ParseQuery(raw)
	if err != nil {
		return q, errors.New("invalid query encoding")
	}
	for key, values := range params {
		if len(values) != 1 || values[0] == "" {
			return q, errors.New("export parameters must appear once and may not be empty")
		}
		switch key {
		case "start_time", "end_time", "api_key_id", "sort_order", "limit", "cursor":
		default:
			return q, errors.New("unsupported usage export parameter")
		}
	}
	q.EndTime, err = parseUsageExportTime(params.Get("end_time"))
	if err != nil {
		return q, errors.New("end_time must be RFC3339 with at most microsecond precision")
	}
	if rawStart := params.Get("start_time"); rawStart != "" {
		start, err := parseUsageExportTime(rawStart)
		if err != nil {
			return q, errors.New("start_time must be RFC3339 with at most microsecond precision")
		}
		q.StartTime = &start
	}
	if rawKey := params.Get("api_key_id"); rawKey != "" {
		q.APIKeyID, err = strconv.ParseInt(rawKey, 10, 64)
		if err != nil || q.APIKeyID <= 0 {
			return q, errors.New("api_key_id must be a positive integer")
		}
	}
	switch params.Get("sort_order") {
	case "asc", "":
	case "desc":
		q.Descending = true
	default:
		return q, errors.New("sort_order must be asc or desc")
	}
	if rawLimit := params.Get("limit"); rawLimit != "" {
		q.Limit, err = strconv.Atoi(rawLimit)
		if err != nil || q.Limit < 1 || q.Limit > service.UsageExportMaxLimit {
			return q, errors.New("limit must be an integer from 1 to 1000")
		}
	}
	if token := params.Get("cursor"); token != "" {
		if len(token) > 512 {
			return q, errors.New("invalid cursor")
		}
		var cursor usageExportCursor
		decoded, err := base64.RawURLEncoding.Strict().DecodeString(token)
		if err != nil || json.Unmarshal(decoded, &cursor) != nil || cursor.Version != 1 || cursor.CreatedAt.Nanosecond()%1000 != 0 {
			return q, errors.New("invalid cursor")
		}
		if q.StartTime == nil || !cursor.Start.Equal(*q.StartTime) || !cursor.End.Equal(q.EndTime) || cursor.APIKeyID != q.APIKeyID || cursor.Descending != q.Descending {
			return q, errors.New("cursor does not match the time range, API key filter, or direction")
		}
		q.After = &service.UsageExportPosition{CreatedAt: cursor.CreatedAt.UTC(), ID: cursor.ID}
	}
	return q, q.Validate()
}

var usageExportTimePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func parseUsageExportTime(value string) (time.Time, error) {
	if !usageExportTimePattern.MatchString(value) {
		return time.Time{}, errors.New("invalid timestamp")
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil || at.UTC().Year() < 1 || at.UTC().Year() > 9999 {
		return time.Time{}, errors.New("invalid timestamp")
	}
	return at.UTC(), nil
}
