package service

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const dayMinutes = 24 * 60

var accountScheduleZone = time.FixedZone("Beijing", 8*60*60)

func normalizeAccountUnavailableWindows(windows []domain.AccountUnavailableWindow) ([]domain.AccountUnavailableWindow, error) {
	invalid := func(message string) error {
		return infraerrors.New(http.StatusBadRequest, "INVALID_ACCOUNT_UNAVAILABLE_WINDOWS", message)
	}
	if len(windows) > 32 {
		return nil, invalid("At most 32 unavailable windows are allowed")
	}
	result := make([]domain.AccountUnavailableWindow, 0, len(windows))
	for i, window := range windows {
		days := slices.Clone(window.Days)
		slices.Sort(days)
		days = slices.Compact(days)
		if len(days) == 0 || days[0] < 1 || days[len(days)-1] > 7 {
			return nil, invalid(fmt.Sprintf("Window %d must select weekdays from 1 (Monday) to 7 (Sunday)", i+1))
		}
		if _, _, ok := unavailableWindowMinutes(window); !ok {
			return nil, invalid(fmt.Sprintf("Window %d needs valid HH:MM times with different start and end, or 00:00–00:00 for a full day", i+1))
		}
		window.Days = days
		result = append(result, window)
	}
	return result, nil
}

func unavailableWindowMinutes(window domain.AccountUnavailableWindow) (int, int, bool) {
	start, okStart := parseAccountClockMinute(window.Start)
	end, okEnd := parseAccountClockMinute(window.End)
	if !okStart || !okEnd || (start == end && start != 0) {
		return 0, 0, false
	}
	if end <= start {
		end += dayMinutes
	}
	return start, end, true
}

func parseAccountClockMinute(value string) (int, bool) {
	if len(value) != 5 || value[2] != ':' {
		return 0, false
	}
	for _, i := range [...]int{0, 1, 3, 4} {
		if value[i] < '0' || value[i] > '9' {
			return 0, false
		}
	}
	hour := int(value[0]-'0')*10 + int(value[1]-'0')
	minute := int(value[3]-'0')*10 + int(value[4]-'0')
	return hour*60 + minute, hour < 24 && minute < 60
}

// UnavailableAt reports whether the account is currently in a scheduled closure.
func (a *Account) UnavailableAt(now time.Time) bool {
	if a == nil || len(a.UnavailableWindows) == 0 {
		return false
	}
	local := now.In(accountScheduleZone)
	weekday := (int(local.Weekday())+6)%7 + 1
	previousDay := (weekday+5)%7 + 1
	minute := local.Hour()*60 + local.Minute()
	for _, window := range a.UnavailableWindows {
		start, end, ok := unavailableWindowMinutes(window)
		if !ok {
			continue
		}
		if minute >= start && minute < end && slices.Contains(window.Days, weekday) {
			return true
		}
		if minute+dayMinutes < end && slices.Contains(window.Days, previousDay) {
			return true
		}
	}
	return false
}
