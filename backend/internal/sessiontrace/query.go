package sessiontrace

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

type Query struct {
	Since  time.Time
	UserID int64
	Client string
	Search string
	Live   bool
	Limit  int
}

type List struct {
	Enabled   bool      `json:"enabled"`
	Retention int       `json:"retention_days"`
	Storage   int       `json:"max_storage_mb"`
	Dropped   int64     `json:"dropped"`
	Items     []Session `json:"items"`
	More      bool      `json:"more"`
}

type User struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (r *Recorder) Users(ctx context.Context) ([]User, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT ON (user_id) user_id,summary->>'user'
		FROM gateway_session_recordings WHERE (expires_at IS NULL OR expires_at>now())
		ORDER BY user_id,started_at DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	seen := map[int64]string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		seen[id] = name
	}
	for _, s := range r.live(time.Time{}) {
		seen[s.UserID] = s.User
	}
	out := make([]User, 0, len(seen))
	for id, name := range seen {
		out = append(out, User{id, name})
	}
	slices.SortFunc(out, func(a, b User) int { return cmp.Compare(a.Name, b.Name) })
	return out, rows.Err()
}

func (r *Recorder) live(since time.Time) []Summary {
	r.mu.RLock()
	active := make([]*capture, 0, len(r.active))
	for _, t := range r.active {
		if !t.started.Before(since) {
			active = append(active, t)
		}
	}
	r.mu.RUnlock()
	summaries := make([]Summary, 0, len(active))
	for _, t := range active {
		s := t.snapshot(false).Summary
		if s.Live && (s.Model != "" || s.Route != "") {
			summaries = append(summaries, s)
		}
	}
	return summaries
}

const sessionSQL = `WITH grouped AS (
	SELECT session_id, max(started_at) AS latest, count(*) AS requests,
	count(*) FILTER (WHERE summary->>'prompt'<>'') AS turns,
	sum(jsonb_array_length(summary->'tools')) AS tools,
	count(*) FILTER (WHERE summary->>'failed'='true') AS failures,
	bool_or($4='' OR strpos(lower(concat_ws(' ',session_id,summary->>'label',summary->>'client_session',summary->>'prompt',
		summary->>'answer',summary->>'model',summary->>'upstream_model',summary->>'tools',summary->>'key_name')),lower($4))>0) AS matched
	FROM gateway_session_recordings
	WHERE started_at >= $1 AND (expires_at IS NULL OR expires_at>now())
	AND ($2::bigint=0 OR user_id=$2) AND ($3='' OR client=$3)
	GROUP BY session_id
), selected AS (
	SELECT * FROM grouped WHERE (matched AND NOT $5) OR session_id=ANY($6::text[])
	ORDER BY latest DESC LIMIT $7
)
SELECT s.session_id,s.latest,s.requests,s.turns,s.tools,s.failures,
	last.user_id,last.client,last.summary->>'label',last.summary->>'user',last.summary->>'key_name',
	COALESCE(question.prompt,''),s.matched
FROM selected s
CROSS JOIN LATERAL (
	SELECT user_id,client,summary FROM gateway_session_recordings
	WHERE session_id=s.session_id AND (expires_at IS NULL OR expires_at>now())
	ORDER BY started_at DESC,id DESC LIMIT 1
) last
LEFT JOIN LATERAL (
	SELECT left(summary->>'prompt',240) prompt FROM gateway_session_recordings
	WHERE session_id=s.session_id AND started_at>=$1 AND summary->>'prompt'<>''
	AND (expires_at IS NULL OR expires_at>now()) ORDER BY started_at DESC,id DESC LIMIT 1
) question ON true`

func (r *Recorder) List(ctx context.Context, q Query) (List, error) {
	out := List{Enabled: r.options.Enabled, Retention: r.options.RetentionDays, Storage: r.options.MaxStorageMB,
		Dropped: r.dropped.Load(), Items: []Session{}}
	live := r.live(q.Since)
	ids := []string{}
	for _, s := range live {
		if (q.UserID == 0 || s.UserID == q.UserID) && (q.Client == "" || s.Client == q.Client) {
			ids = append(ids, s.Session)
		}
	}
	if q.Live && len(ids) == 0 {
		return out, nil
	}
	// Session IDs are server-generated hexadecimal digests, never client values.
	rows, err := r.db.QueryContext(ctx, sessionSQL, q.Since, q.UserID, q.Client, q.Search, q.Live, "{"+strings.Join(ids, ",")+"}", q.Limit+1+len(ids))
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	grouped := map[string]Session{}
	matches := map[string]bool{}
	for rows.Next() {
		var s Session
		var match bool
		if err := rows.Scan(&s.ID, &s.Latest, &s.Requests, &s.Turns, &s.Tools, &s.Failures, &s.UserID, &s.Client, &s.Label, &s.User, &s.KeyName, &s.Prompt, &match); err != nil {
			return out, err
		}
		grouped[s.ID] = s
		matches[s.ID] = match
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	for _, s := range live {
		if !slices.Contains(ids, s.Session) {
			continue
		}
		match := strings.Contains(strings.ToLower(strings.Join([]string{s.Label, s.ClientSession, s.Session, s.Prompt, s.KeyName, s.Model}, " ")), strings.ToLower(q.Search))
		matches[s.Session] = matches[s.Session] || match
		item := grouped[s.Session]
		item.ID, item.Label, item.Client = s.Session, s.Label, s.Client
		item.User, item.UserID, item.KeyName = s.User, s.UserID, s.KeyName
		if s.Prompt != "" {
			if s.Started.After(item.Latest) || item.Prompt == "" {
				item.Prompt = clip(s.Prompt, 360)
			}
			item.Turns++
		}
		if s.Started.After(item.Latest) {
			item.Latest = s.Started
		}
		item.Requests++
		item.Live = true
		grouped[s.Session] = item
	}
	for _, s := range grouped {
		if matches[s.ID] {
			out.Items = append(out.Items, s)
		}
	}
	slices.SortFunc(out.Items, func(a, b Session) int { return cmp.Or(b.Latest.Compare(a.Latest), cmp.Compare(b.ID, a.ID)) })
	if len(out.Items) > q.Limit {
		out.More = true
		out.Items = out.Items[:q.Limit]
	}
	return out, nil
}

type History struct {
	Items []Summary `json:"items"`
	More  bool      `json:"more"`
}

func sortRows(items []Summary) {
	slices.SortFunc(items, func(a, b Summary) int { return cmp.Or(a.Started.Compare(b.Started), cmp.Compare(a.ID, b.ID)) })
}

func (r *Recorder) History(ctx context.Context, session string, since time.Time, before string, limit int) (History, error) {
	out := History{Items: []Summary{}}
	rows, err := r.db.QueryContext(ctx, `SELECT summary FROM gateway_session_recordings
		WHERE session_id=$1 AND started_at >= $2 AND (expires_at IS NULL OR expires_at>now())
		AND ($3='' OR (started_at,id)<(SELECT started_at,id FROM gateway_session_recordings WHERE id=$3 AND session_id=$1))
		ORDER BY started_at DESC,id DESC LIMIT $4`, session, since, before, limit+1)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if len(out.Items) >= limit {
			out.More = true
			break
		}
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return out, err
		}
		var s Summary
		if err := json.Unmarshal(raw, &s); err != nil {
			return out, err
		}
		out.Items = append(out.Items, s)
	}
	if before == "" {
		for _, s := range r.live(since) {
			if s.Session == session {
				out.Items = append(out.Items, s)
			}
		}
	}
	sortRows(out.Items)
	return out, rows.Err()
}

func (r *Recorder) Detail(ctx context.Context, id string) (Detail, error) {
	r.mu.RLock()
	t := r.active[id]
	r.mu.RUnlock()
	var d Detail
	if t != nil {
		d = t.snapshot(true)
	} else {
		var meta []byte
		var payload *string
		if err := r.db.QueryRowContext(ctx, `SELECT summary,payload FROM gateway_session_recordings
			WHERE id=$1 AND (expires_at IS NULL OR expires_at>now())`, id).Scan(&meta, &payload); err != nil {
			return d, err
		}
		if err := json.Unmarshal(meta, &d.Summary); err != nil {
			return d, err
		}
		p, err := r.open(payload)
		if err != nil {
			return d, err
		}
		d.Packets = p
		d.Replies = []Reply{}
		if p != nil {
			for i := range p.Attempts {
				d.Replies = append(d.Replies, p.Attempts[i].finalizeReply())
			}
		}
	}
	if n := len(d.Replies); n > 0 && len(d.Replies[n-1].Tools) > 0 {
		if err := r.results(ctx, d.Summary, d.Replies[n-1].Tools); err != nil {
			return d, err
		}
	}
	return d, nil
}

func (r *Recorder) results(ctx context.Context, s Summary, tools []Tool) error {
	var next string
	var payload *string
	err := r.db.QueryRowContext(ctx, `SELECT id,payload FROM gateway_session_recordings
		WHERE session_id=$1 AND agent=$2 AND (started_at,id)>($3,$4) AND summary->>'auxiliary'='false'
		AND (expires_at IS NULL OR expires_at>now()) ORDER BY started_at,id LIMIT 1`, s.Session, s.Agent, s.Started, s.ID).Scan(&next, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		live := r.live(s.Started)
		sortRows(live)
		for _, row := range live {
			if row.ID == s.ID || row.Session != s.Session || row.Agent != s.Agent || row.Auxiliary {
				continue
			}
			r.mu.RLock()
			t := r.active[row.ID]
			r.mu.RUnlock()
			if t != nil {
				matchResults(tools, t.snapshot(true).Packets.Received.Body, row.ID)
			}
			break
		}
		return nil
	}
	if err != nil {
		return err
	}
	p, err := r.open(payload)
	if err == nil && p != nil {
		matchResults(tools, p.Received.Body, next)
	}
	return err
}

func (r *Recorder) FirstView(ctx context.Context, viewer int64, session string) (bool, error) {
	result, err := r.db.ExecContext(ctx, `INSERT INTO gateway_session_views(viewer_id,session_id,viewed_at)
		VALUES($1,$2,now()) ON CONFLICT(viewer_id,session_id) DO UPDATE SET viewed_at=now()
		WHERE gateway_session_views.viewed_at <= now()-interval '1 hour'`, viewer, session)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}
