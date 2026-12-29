package usagestats

import (
	"errors"
	"strings"
	"time"
)

// ExplicitRange parses usage-list and stats bounds. Keep open ends distinct from
// midnight: lists accept either bound, while stats supply their own defaults.
func ExplicitRange(get func(string) (string, bool), now time.Time, policy DatePolicy) (start, end *time.Time, rolling bool, err error) {
	from, until, rolling, err := RollingWindowFromQuery(get, now)
	if err != nil {
		return nil, nil, false, err
	}
	if rolling {
		return &from, &until, true, nil
	}
	first, _ := get("start_date")
	last, _ := get("end_date")
	switch policy {
	case TrimDates:
		first, last = strings.TrimSpace(first), strings.TrimSpace(last)
	case PairedDates:
		if first == "" || last == "" {
			return nil, nil, false, nil
		}
	}
	if first != "" {
		from, err = time.ParseInLocation(time.DateOnly, first, now.Location())
		if err != nil {
			return nil, nil, false, errors.New("Invalid start_date format, use YYYY-MM-DD")
		}
		start = &from
	}
	if last != "" {
		until, err = time.ParseInLocation(time.DateOnly, last, now.Location())
		if err != nil {
			return nil, nil, false, errors.New("Invalid end_date format, use YYYY-MM-DD")
		}
		until = until.AddDate(0, 0, 1) // Exclusive next midnight, including on 23/25-hour days.
		end = &until
	}
	return start, end, false, nil
}

type DatePolicy int

const (
	OpenDates   DatePolicy = iota // Admin list and user errors historically use untrimmed dates.
	TrimDates                     // User list and stats.
	PairedDates                   // Admin stats fall back to period for incomplete date pairs.
)

// RollingWindowFromQuery rejects even empty date keys on an explicit rolling request.
func RollingWindowFromQuery(get func(string) (string, bool), now time.Time) (start, end time.Time, rolling bool, err error) {
	period, _ := get("period")
	asOf, _ := get("as_of")
	start, end, rolling, err = RollingWindow(period, asOf, now)
	if rolling {
		_, hasStart := get("start_date")
		_, hasEnd := get("end_date")
		if hasStart || hasEnd {
			return time.Time{}, time.Time{}, false, errors.New("a rolling period cannot be combined with start_date or end_date")
		}
	}
	return
}

var rollingPeriods = map[string]time.Duration{
	"1h": time.Hour, "6h": 6 * time.Hour, "12h": 12 * time.Hour, "24h": 24 * time.Hour,
}

// RollingWindow resolves an explicit rolling preset, never inferring it from dates.
// Every request in a view (including later export pages) supplies the same cutoff.
func RollingWindow(period, asOf string, now time.Time) (start, end time.Time, rolling bool, err error) {
	duration, ok := rollingPeriods[strings.TrimSpace(period)]
	if !ok {
		if asOf != "" {
			err = errors.New("as_of requires a rolling period (1h, 6h, 12h or 24h)")
		}
		return
	}
	cutoff, err := time.Parse(time.RFC3339, strings.TrimSpace(asOf))
	if err != nil {
		return start, end, false, errors.New("a rolling period requires an RFC3339 as_of")
	}
	// Canonicalize before querying as well as caching. Subtract elapsed hours,
	// not a local calendar day (which may be 23 or 25 hours across DST).
	end = cutoff.In(now.Location()).Truncate(time.Minute)
	start = end.Add(-duration)
	// Error-log filters treat a zero boundary as unbounded.
	if start.IsZero() || end.IsZero() {
		return time.Time{}, time.Time{}, false, errors.New("as_of produces a zero time boundary")
	}
	return start, end, true, nil
}
