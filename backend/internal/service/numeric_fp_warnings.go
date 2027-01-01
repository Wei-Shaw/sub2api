package service

import (
	"context"
	"time"

	"github.com/lib/pq"
)

// Only the last decisive verification of each model/effort can raise or clear
// its own warning. Collection attempts, rate limits and inconclusive results
// leave earlier evidence intact. Never send samples or account credentials.
type FPWarning struct {
	Account int64
	FPKey
	Version         int
	State, Reported string
	At              time.Time
}

func (s *AccountTestService) FPWarnings(ctx context.Context, ids []int64) ([]FPWarning, error) {
	warnings := []FPWarning{}
	if len(ids) == 0 {
		return warnings, nil
	}
	rows, err := s.fpDB.QueryContext(ctx, `WITH latest AS (
 SELECT DISTINCT ON ((result->>'Account')::bigint,result->>'Model',result->>'Effort',result->>'Suite')
 (result->>'Account')::bigint AS account_id, result, created_at
 FROM numeric_fp_runs
 WHERE result->>'Mode'='verify' AND result->>'State' IN ('shift','conflict','consistent')
 AND (result->>'Account')::bigint=ANY($1::bigint[])
 ORDER BY (result->>'Account')::bigint,result->>'Model',result->>'Effort',result->>'Suite',id DESC
 )
 SELECT account_id,result->>'Model',result->>'Effort',result->>'Suite',(result->>'Version')::int,
 result->>'State',coalesce(result->>'Reported',''),created_at,coalesce(result#>>'{Sample,Origin}','')
 FROM latest WHERE result->>'State'<>'consistent' ORDER BY created_at DESC`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type pending struct {
		w      FPWarning
		origin string
	}
	var found []pending
	var flagged []int64
	seen := map[int64]bool{}
	for rows.Next() {
		var item pending
		w := &item.w
		if err = rows.Scan(&w.Account, &w.Model, &w.Effort, &w.Suite, &w.Version, &w.State, &w.Reported, &w.At, &item.origin); err != nil {
			return nil, err
		}
		found = append(found, item)
		if !seen[w.Account] {
			seen[w.Account] = true
			flagged = append(flagged, w.Account)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return warnings, nil
	}
	accounts, err := s.accountRepo.GetByIDs(ctx, flagged)
	if err != nil {
		return nil, err
	}
	origins := map[int64]string{}
	for _, a := range accounts {
		if a != nil {
			origins[a.ID] = fpIdentity(a)
		}
	}
	for _, item := range found {
		if current, ok := origins[item.w.Account]; ok && current == item.origin {
			warnings = append(warnings, item.w)
		}
	}
	return warnings, nil
}
