package usagestats

import (
	"context"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
)

// CanPreaggregateTrend reports whether the calendar aggregates cover the trend dimensions.
func (f UsageLogFilters) CanPreaggregateTrend(granularity string) bool {
	return (granularity == "day" || granularity == "hour") &&
		f.UserID == 0 && f.APIKeyID == 0 && f.AccountID == 0 && f.GroupID == 0 &&
		f.Model == "" && f.RequestType == nil && f.Stream == nil &&
		f.BillingType == nil && f.BillingMode == "" &&
		f.UpstreamModelMismatch == nil && f.NativeCompactionV2 == nil
}

// RollingTrendHours returns the half-open range of whole hourly buckets. The
// writer truncates local wall time, whereas Time.Truncate uses absolute hours.
// They agree only for whole-hour offsets without a transition in the window.
func (f UsageLogFilters) RollingTrendHours(start, end time.Time, granularity string) (first, last time.Time, ok bool) {
	if !f.Rolling24h || !f.CanPreaggregateTrend(granularity) || f.RequestID != "" ||
		end.Sub(start) != 24*time.Hour {
		return time.Time{}, time.Time{}, false
	}
	_, startOffset := start.Zone()
	_, endOffset := end.Zone()
	loc := timezone.Location()
	_, writerStart := start.In(loc).Zone()
	_, writerEnd := end.In(loc).Zone()
	if startOffset%3600 != 0 || startOffset != endOffset || writerStart%3600 != 0 || writerStart != writerEnd {
		return time.Time{}, time.Time{}, false
	}
	first, last = start.Truncate(time.Hour), end.Truncate(time.Hour)
	if first.Before(start) {
		first = first.Add(time.Hour)
	} else {
		// A fall-back instant can start the window. The writer folds the
		// preceding occurrence into this same wall-clock bucket.
		_, previous := start.Add(-time.Nanosecond).In(loc).Zone()
		if previous > writerStart {
			return time.Time{}, time.Time{}, false
		}
	}
	return first, last, true
}

// TrendQueryInterruption prevents a second, more expensive raw query after a
// cancellation or timeout, including PostgreSQL statement_timeout (57014).
func TrendQueryInterruption(ctx context.Context, err error) error {
	if cause := ctx.Err(); cause != nil {
		return cause
	}
	if err == nil {
		return nil
	}
	var state interface{ SQLState() string }
	var timeout interface{ Timeout() bool }
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &state) && state.SQLState() == "57014") ||
		(errors.As(err, &timeout) && timeout.Timeout()) {
		return err
	}
	return nil
}
