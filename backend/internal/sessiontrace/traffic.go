package sessiontrace

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
)

// TrafficRow never includes message content, tool arguments, headers or encrypted bodies.
type TrafficRow struct {
	ID            string    `json:"id"`
	RequestID     string    `json:"request_id,omitempty"`
	Session       string    `json:"session"`
	UserID        int64     `json:"user_id"`
	User          string    `json:"user"`
	KeyID         int64     `json:"key_id"`
	KeyName       string    `json:"key_name"`
	GroupID       int64     `json:"group_id"`
	Client        string    `json:"client"`
	Agent         string    `json:"agent,omitempty"`
	Auxiliary     bool      `json:"auxiliary"`
	WebSocket     bool      `json:"websocket"`
	Started       time.Time `json:"started"`
	DurationMS    int64     `json:"duration_ms"`
	Live          bool      `json:"live"`
	Status        int       `json:"status"`
	Failed        bool      `json:"failed"`
	Attempts      int       `json:"attempts"`
	AccountID     int64     `json:"account_id"`
	Model         string    `json:"model"`
	UpstreamModel string    `json:"upstream_model"`
	Route         string    `json:"route,omitempty"`
	Input         int64     `json:"input"`
	Output        int64     `json:"output"`
	NoBody        bool      `json:"no_body"`
}

type TrafficPage struct {
	AllGroups bool         `json:"all_groups"`
	Retention int          `json:"retention_days"`
	Enabled   bool         `json:"enabled"`
	Dropped   int64        `json:"dropped"`
	Items     []TrafficRow `json:"items"`
	Next      string       `json:"next"`
}

const trafficSQL = `SELECT summary - ARRAY['prompt','answer','tools']::text[]
FROM gateway_session_recordings
WHERE started_at >= $1 AND (expires_at IS NULL OR expires_at>now())
AND ($2::bigint=0 OR user_id=$2) AND ($3='' OR client=$3)
AND ($4='' OR (started_at,id)<(SELECT started_at,id FROM gateway_session_recordings WHERE id=$4))
AND (NOT $5 OR summary->>'auxiliary' IS DISTINCT FROM 'true')
AND ($6='' OR strpos(lower(concat_ws(' ',id,session_id,api_key_id,group_id,client,summary->>'request_id',
 summary->>'user',summary->>'label',summary->>'key_name',summary->>'client_session',summary->>'agent',summary->>'account_id',
 summary->>'model',summary->>'upstream_model',summary->>'route',summary->>'prompt',summary->>'answer',summary->>'tools')),lower($6))>0)
ORDER BY started_at DESC,id DESC LIMIT $7`

func trafficRow(s Summary) TrafficRow {
	return TrafficRow{ID: s.ID, Route: s.Route, RequestID: s.RequestID, Session: s.Session,
		UserID: s.UserID, User: s.User, KeyID: s.KeyID, KeyName: s.KeyName, GroupID: s.GroupID,
		Client: s.Client, Agent: s.Agent, Auxiliary: s.Auxiliary, WebSocket: s.WebSocket, Started: s.Started,
		DurationMS: s.DurationMS, Live: s.Live, Status: s.Status, Failed: s.Failed, Attempts: s.Attempts,
		AccountID: s.AccountID, Model: s.Model, UpstreamModel: s.UpstreamModel, Input: s.Input, Output: s.Output, NoBody: s.NoBody}
}

func trafficMatches(s Summary, q Query, hideAuxiliary bool) bool {
	if (q.UserID != 0 && s.UserID != q.UserID) || (q.Client != "" && s.Client != q.Client) || (hideAuxiliary && s.Auxiliary) {
		return false
	}
	if q.Search == "" {
		return true
	}
	text := strings.Join([]string{s.ID, s.Session, strconv.FormatInt(s.KeyID, 10), strconv.FormatInt(s.GroupID, 10), s.Client,
		s.RequestID, s.User, s.Label, s.KeyName, s.ClientSession, s.Agent, strconv.FormatInt(s.AccountID, 10), s.Model, s.UpstreamModel, s.Route, s.Prompt, s.Answer}, " ")
	return strings.Contains(strings.ToLower(text), strings.ToLower(q.Search))
}

// Live rows are pinned to the first page, outside the immutable database cursor.
// If a request settles during the query its persisted copy wins.
func (r *Recorder) Traffic(ctx context.Context, q Query, before string, hideAuxiliary bool) (TrafficPage, error) {
	out := TrafficPage{
		Enabled: r.Enabled(), Dropped: r.dropped.Load(), Items: []TrafficRow{},
		AllGroups: r.Enabled() && len(r.options.GroupIDs) == 0, Retention: r.options.RetentionDays,
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 200)
	var live []TrafficRow
	if before == "" && r.Enabled() {
		for _, s := range r.live(q.Since) {
			if trafficMatches(s, q, hideAuxiliary) {
				live = append(live, trafficRow(s))
			}
		}
		slices.SortFunc(live, func(a, b TrafficRow) int { return cmp.Or(b.Started.Compare(a.Started), cmp.Compare(b.ID, a.ID)) })
	}
	if q.Live {
		out.Items = append(out.Items, live...)
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, trafficSQL, q.Since, q.UserID, q.Client, before, hideAuxiliary, q.Search, limit+1)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	stored := make([]TrafficRow, 0, limit)
	seen := make(map[string]bool, limit)
	for rows.Next() {
		if len(stored) == limit {
			out.Next = stored[len(stored)-1].ID
			break
		}
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return out, err
		}
		var row TrafficRow
		if err := json.Unmarshal(raw, &row); err != nil {
			return out, err
		}
		stored = append(stored, row)
		seen[row.ID] = true
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	for _, row := range live {
		if !seen[row.ID] {
			out.Items = append(out.Items, row)
		}
	}
	out.Items = append(out.Items, stored...)
	return out, nil
}
