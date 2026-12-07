package service

import (
	"strings"
	"time"
)

// earliestOpenAIResetCreditID picks the credit a manual reset consumes: the
// available codex_rate_limits credit that expires first, the same order the
// automatic reset follows (selectOpenAIAutoResetCandidate). A consume request
// without credit_id lets upstream choose, which can spend a later credit and
// leave the one closest to expiry to lapse.
//
// It returns "" whenever the details cannot name that credit with certainty
// (query failed, an available credit has no expiry or id, an expiry does not
// parse), and the caller then keeps the untargeted request.
func earliestOpenAIResetCreditID(details *openAIRateLimitResetCreditDetails) string {
	if details == nil || len(details.AutoResetCandidates) == 0 {
		return ""
	}
	candidates := details.AutoResetCandidates
	if len(candidates) < details.AvailableCreditCount {
		return ""
	}
	if details.AvailableCount != nil && len(candidates) < *details.AvailableCount {
		return ""
	}
	earliest := -1
	var earliestAt time.Time
	for i, candidate := range candidates {
		expiresAt, err := time.Parse(time.RFC3339, candidate.ExpiresAt)
		if err != nil {
			return ""
		}
		if earliest < 0 || expiresAt.Before(earliestAt) {
			earliest, earliestAt = i, expiresAt
		}
	}
	return strings.TrimSpace(candidates[earliest].ID)
}
