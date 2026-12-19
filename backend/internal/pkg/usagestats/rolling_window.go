package usagestats

import (
	"errors"
	"strings"
	"time"
)

// RollingWindowFromQuery leaves calendar parsing to each endpoint. A date key
// conflicts with a rolling window even when its value is empty.
func RollingWindowFromQuery(getQuery func(string) (string, bool), now time.Time) (start, end time.Time, rolling bool, err error) {
	period, _ := getQuery("period")
	asOf, _ := getQuery("as_of")
	start, end, rolling, err = RollingWindow(period, asOf, now)
	if err != nil || !rolling {
		return
	}
	_, hasStart := getQuery("start_date")
	_, hasEnd := getQuery("end_date")
	if hasStart || hasEnd {
		return time.Time{}, time.Time{}, false, errors.New("period=24h cannot be combined with start_date or end_date")
	}
	return
}

// RollingWindow resolves the explicit 24h preset, never inferring it from dates.
// Every request in a view (including later export pages) supplies the same cutoff.
func RollingWindow(period, asOf string, now time.Time) (start, end time.Time, rolling bool, err error) {
	if strings.TrimSpace(period) != "24h" {
		if asOf != "" {
			err = errors.New("as_of requires period=24h")
		}
		return
	}
	cutoff, err := time.Parse(time.RFC3339, strings.TrimSpace(asOf))
	if err != nil {
		return start, end, false, errors.New("period=24h requires an RFC3339 as_of")
	}
	// Canonicalize before querying as well as caching. Subtract elapsed hours,
	// not a local calendar day (which may be 23 or 25 hours across DST).
	end = cutoff.In(now.Location()).Truncate(time.Minute)
	start = end.Add(-24 * time.Hour)
	// Error-log filters treat a zero boundary as unbounded.
	if start.IsZero() || end.IsZero() {
		return time.Time{}, time.Time{}, false, errors.New("as_of produces a zero time boundary")
	}
	return start, end, true, nil
}
