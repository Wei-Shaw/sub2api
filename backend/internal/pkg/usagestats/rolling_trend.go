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
	if !f.RollingRange || !f.CanPreaggregateTrend(granularity) || f.RequestID != "" ||
		end.Sub(start) != 24*time.Hour {
		return time.Time{}, time.Time{}, false
	}
	_, startOffset := start.Zone()
	_, endOffset := end.Zone()
	loc := timezone.Location()
	writerTime := start.In(loc)
	_, writerStart := writerTime.Zone()
	_, writerEnd := end.In(loc).Zone()
	_, requestChange := start.ZoneBounds()
	writerSince, writerChange := writerTime.ZoneBounds()
	if startOffset%3600 != 0 || startOffset != endOffset || writerStart%3600 != 0 || writerStart != writerEnd ||
		(!requestChange.IsZero() && requestChange.Before(end)) || (!writerChange.IsZero() && writerChange.Before(end)) {
		return time.Time{}, time.Time{}, false
	}
	first, last = start.Truncate(time.Hour), end.Truncate(time.Hour)
	if first.Before(start) {
		first = first.Add(time.Hour)
	}
	// The writer folds both occurrences of a repeated wall hour into one
	// bucket. A multi-hour rollback can affect even the next whole hour.
	if !writerSince.IsZero() {
		_, previous := writerSince.Add(-time.Nanosecond).Zone()
		repeated := time.Duration(previous-writerStart) * time.Second
		if first.Sub(writerSince) < repeated {
			return time.Time{}, time.Time{}, false
		}
	}
	// Before a rollback the writer can move the first occurrence into a
	// later bucket outside [first, last). A raw tail alone is unaffected.
	if !writerChange.IsZero() {
		_, next := writerChange.Zone()
		repeated := time.Duration(writerStart-next) * time.Second
		if writerChange.Sub(last) < repeated {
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
