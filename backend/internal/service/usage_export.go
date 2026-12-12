package service

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

const (
	UsageExportDefaultLimit = 500
	UsageExportMaxLimit     = 1000
	UsageExportMaxWindow    = 24 * time.Hour
	UsageExportReadTimeout  = 3 * time.Second
)

// UsageExportRow is a deliberately flat projection. No user or key object is loaded.
type UsageExportRow struct {
	ID              int64       `json:"id"`
	APIKeyID        int64       `json:"api_key_id"`
	UserID          int64       `json:"user_id"`
	CreatedAt       time.Time   `json:"created_at"`
	ActualCost      json.Number `json:"actual_cost"`
	IPAddress       *string     `json:"ip_address"`
	APIKeyCreatedAt *time.Time  `json:"api_key_created_at"`
}

type UsageExportPosition struct {
	CreatedAt time.Time
	ID        int64
}

type UsageExportQuery struct {
	StartTime  *time.Time
	EndTime    time.Time
	APIKeyID   int64 // zero means all keys
	Descending bool
	Limit      int
	After      *UsageExportPosition
}

func (q UsageExportQuery) Validate() error {
	if q.Limit < 1 || q.Limit > UsageExportMaxLimit || q.APIKeyID < 0 || q.EndTime.IsZero() {
		return errors.New("invalid usage export bounds")
	}
	if q.StartTime == nil {
		if q.APIKeyID == 0 || !q.Descending || q.Limit != 1 || q.After != nil {
			return errors.New("start_time is required except for a single-key descending lookup with limit=1 and no cursor")
		}
		return nil
	}
	if !q.StartTime.Before(q.EndTime) || q.EndTime.Sub(*q.StartTime) > UsageExportMaxWindow {
		return errors.New("time range must be positive and no longer than 24 hours")
	}
	if q.After != nil && (q.After.ID < 1 || q.After.CreatedAt.Before(*q.StartTime) || !q.After.CreatedAt.Before(q.EndTime)) {
		return errors.New("cursor position falls outside the time range")
	}
	return nil
}

type usageExportReader interface {
	ListUsageExportRows(context.Context, UsageExportQuery) ([]UsageExportRow, error)
}

func (s *UsageService) ExportUsage(ctx context.Context, q UsageExportQuery) ([]UsageExportRow, *UsageExportPosition, error) {
	if err := q.Validate(); err != nil {
		return nil, nil, err
	}
	// Export is an admin-only repository capability; ordinary usage consumers need not implement it.
	reader, ok := s.usageRepo.(usageExportReader)
	if !ok {
		return nil, nil, errors.New("usage export repository unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, UsageExportReadTimeout)
	defer cancel()
	rows, err := reader.ListUsageExportRows(ctx, q)
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if err != nil {
		return nil, nil, err
	}
	if rows == nil {
		rows = []UsageExportRow{}
	}
	if q.StartTime != nil && len(rows) > q.Limit {
		rows = rows[:q.Limit]
		last := rows[q.Limit-1]
		return rows, &UsageExportPosition{CreatedAt: last.CreatedAt, ID: last.ID}, nil
	}
	return rows, nil, nil
}
