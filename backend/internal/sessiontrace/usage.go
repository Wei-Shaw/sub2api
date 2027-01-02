package sessiontrace

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
)

type UsageRow struct {
	Previous bool      `json:"previous"`
	UserID   int64     `json:"user_id"`
	User     string    `json:"user"`
	GroupID  int64     `json:"group_id"`
	Group    string    `json:"group"`
	KeyID    int64     `json:"key_id"`
	KeyName  string    `json:"key_name"`
	Platform string    `json:"platform"`
	Model    string    `json:"model"`
	Coding   bool      `json:"coding"`
	Requests int64     `json:"requests"`
	Failures int64     `json:"failures"`
	Input    int64     `json:"input"`
	Cached   int64     `json:"cached"`
	Output   int64     `json:"output"`
	Duration int64     `json:"duration_ms"`
	LastUsed time.Time `json:"last_used"`
}

// Count a failed request only when its final downstream status is an error,
// not once for every recovered upstream failure. Input in usage_logs already
// excludes cache reads. Cache writes are fresh input.
const dailySQL = `INSERT INTO gateway_model_usage_daily
	(day,user_id,api_key_id,group_id,platform,model,coding,requests,failures,input_tokens,cache_tokens,output_tokens,duration_ms,last_used)
SELECT $1::date,user_id,api_key_id,group_id,platform,model,
	COALESCE(user_agent,'') ~* '(claude-cli|claude-code|codex|deepseek-harness|dsh-profile|antigravity|opencode|gemini-cli|cursor|copilot)'
	AND COALESCE(user_agent,'') !~* '(codex[_-]exec|headless|sdk-cli|sdk-ts|sdk-py|agent-sdk)' AS coding,
	count(*),sum(failure),sum(fresh),sum(cached),sum(output_tokens),sum(COALESCE(duration_ms,0)),max(created_at)
FROM (
	SELECT l.user_id,l.api_key_id,COALESCE(l.group_id,0) AS group_id,COALESCE(a.platform,'') AS platform,
		COALESCE(NULLIF(l.upstream_model,''),l.model) AS model,l.user_agent,0 AS failure,
		l.input_tokens::bigint+l.cache_creation_tokens AS fresh,l.cache_read_tokens AS cached,
		l.output_tokens,l.duration_ms,l.created_at
	FROM usage_logs l LEFT JOIN accounts a ON a.id=l.account_id
	WHERE l.created_at>=$2 AND l.created_at<$3 AND l.model<>''
	UNION ALL
	SELECT e.user_id,COALESCE(e.api_key_id,0),COALESCE(e.group_id,0),COALESCE(e.platform,''),e.model,
		e.user_agent,1,0,0,0,e.duration_ms,e.created_at
	FROM ops_error_logs e
	WHERE e.created_at>=$2 AND e.created_at<$3 AND e.status_code>=400
		AND NOT e.is_count_tokens AND e.model<>'' AND e.user_id IS NOT NULL
) events
GROUP BY 2,3,4,5,6,7`

func (r *Recorder) rollup(ctx context.Context, day time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	date := day.Format(time.DateOnly)
	var locked bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtext('gateway_model_usage'),hashtext($1))`, date).Scan(&locked); err != nil || !locked {
		return err
	}
	var fresh bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM gateway_model_usage_days WHERE day=$1 AND calculated_at>now()-interval '5 minutes')`, date).Scan(&fresh); err != nil || fresh {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM gateway_model_usage_daily WHERE day=$1`, date); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, dailySQL, date, day, day.AddDate(0, 0, 1)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO gateway_model_usage_days(day,calculated_at) VALUES($1,now())
		ON CONFLICT(day) DO UPDATE SET calculated_at=EXCLUDED.calculated_at`, date); err != nil {
		return err
	}
	return tx.Commit()
}

// Historical days are backfilled once on demand, newest first. Refresh the
// current and previous day every five minutes while the report is being used.
func (r *Recorder) schedule(ctx context.Context, from, to time.Time) (int, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT to_char(day,'YYYY-MM-DD'),calculated_at FROM gateway_model_usage_days
		WHERE day BETWEEN $1 AND $2`, from.Format(time.DateOnly), to.Format(time.DateOnly))
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	ready := map[string]time.Time{}
	for rows.Next() {
		var date string
		var when time.Time
		if err := rows.Scan(&date, &when); err != nil {
			return 0, err
		}
		ready[date] = when
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	now := timezone.Now()
	yesterday := now.AddDate(0, 0, -1).Format(time.DateOnly)
	missing := 0
	for day := to; !day.Before(from); day = day.AddDate(0, 0, -1) {
		key := day.Format(time.DateOnly)
		at, ok := ready[key]
		if ok && (key < yesterday || now.Sub(at) < 5*time.Minute) {
			continue
		}
		// Keep polling until a stale bucket has been replaced as well.
		missing++
		if _, busy := r.scheduled.LoadOrStore(key, true); busy {
			continue
		}
		select {
		case r.days <- day:
		default:
			r.scheduled.Delete(key)
		}
	}
	return missing, nil
}

const usageSQL = `SELECT d.day<$1::date AS previous, d.user_id,COALESCE(NULLIF(u.username,''),u.email,''),
	d.group_id,COALESCE(g.name,''),d.api_key_id,COALESCE(k.name,''),d.platform,d.model,d.coding,
	sum(d.requests),sum(d.failures),sum(d.input_tokens),sum(d.cache_tokens),sum(d.output_tokens),
	sum(d.duration_ms),max(d.last_used)
FROM gateway_model_usage_daily d
LEFT JOIN users u ON u.id=d.user_id
LEFT JOIN groups g ON g.id=d.group_id
LEFT JOIN api_keys k ON k.id=d.api_key_id
WHERE d.day BETWEEN $2 AND $3
GROUP BY 1,2,3,4,5,6,7,8,9,10 ORDER BY 1,11 DESC`

func (r *Recorder) Usage(ctx context.Context, from, to time.Time) ([]UsageRow, int, error) {
	previous := from
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		previous = previous.AddDate(0, 0, -1)
	}
	n, err := r.schedule(ctx, previous, to)
	if err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx, usageSQL, from.Format(time.DateOnly), previous.Format(time.DateOnly), to.Format(time.DateOnly))
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	result := []UsageRow{}
	for rows.Next() {
		var row UsageRow
		if err := rows.Scan(&row.Previous, &row.UserID, &row.User, &row.GroupID, &row.Group, &row.KeyID, &row.KeyName, &row.Platform, &row.Model, &row.Coding, &row.Requests, &row.Failures, &row.Input, &row.Cached, &row.Output, &row.Duration, &row.LastUsed); err != nil {
			return nil, 0, err
		}
		result = append(result, row)
	}
	return result, n, rows.Err()
}
