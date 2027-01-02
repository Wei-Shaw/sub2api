package sessiontrace

import (
	"context"
	"database/sql"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Keep this test self-contained even when sharing a local PostgreSQL instance.
func integrationDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("SESSION_RECORDING_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("SESSION_RECORDING_TEST_POSTGRES_DSN not set")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	name := pq.QuoteIdentifier("test_gateway_" + strings.ReplaceAll(uuid.NewString(), "-", ""))
	_, err = db.Exec("CREATE SCHEMA " + name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec("DROP SCHEMA " + name + " CASCADE")
		require.NoError(t, err)
		require.NoError(t, db.Close())
	})
	_, err = db.Exec("SET search_path TO " + name)
	require.NoError(t, err)
	migration, err := os.ReadFile(filepath.Join("..", "..", "migrations", "255_gateway_session_recordings.sql"))
	require.NoError(t, err)
	for range 2 {
		_, err = db.Exec(string(migration))
		require.NoError(t, err)
	}
	return db
}

type testCipher struct{}

func (testCipher) Encrypt(raw string) (string, error) {
	return base64.StdEncoding.EncodeToString([]byte(raw)), nil
}
func (testCipher) Decrypt(raw string) (string, error) {
	v, e := base64.StdEncoding.DecodeString(raw)
	return string(v), e
}

func TestSessionRecordingPostgres(t *testing.T) {
	db := integrationDB(t)
	ctx := context.Background()
	r := &Recorder{db: db, options: config.SessionRecordingConfig{Enabled: true, RetentionDays: 7, MaxStorageMB: 1}, cipher: testCipher{}}
	encoder, err := zstd.NewWriter(nil)
	require.NoError(t, err)
	defer func() { _ = encoder.Close() }()
	when := time.Now().Add(-time.Minute)
	s := Summary{ID: uuid.NewString(), Session: strings.Repeat("a", 32), Client: "Codex", User: "Alice", UserID: 1, KeyID: 2, GroupID: 3,
		Prompt: "Which file?", Started: when, Model: "example", Tools: []Tool{{Name: "read", ID: "t", Preview: "example.go"}}}
	p := &Packets{Received: Message{Body: `{"model":"example","input":"Which file?"}`}, Attempts: []Exchange{{Returned: Message{Body: `{"output":[{"type":"function_call","call_id":"t","name":"read","arguments":"{}"}]}`}}}}
	require.NoError(t, r.save(ctx, &Detail{Summary: s, Packets: p}, encoder))
	next := s
	next.Prompt = ""
	next.Tools = []Tool{}
	next.Agent = "other"
	next.Started = when.Add(time.Second)
	next.ID = uuid.NewString()
	result := &Packets{Received: Message{Body: `{"input":[{"type":"function_call_output","call_id":"t","output":"unrelated"}]}`}}
	require.NoError(t, r.save(ctx, &Detail{Summary: next, Packets: result}, encoder))
	d, err := r.Detail(ctx, s.ID)
	require.NoError(t, err)
	require.Empty(t, d.Replies[0].Tools[0].ResultID)
	next.Agent = ""
	next.Started = when.Add(2 * time.Second)
	next.ID = uuid.NewString()
	result.Received.Body = `{"input":[{"type":"function_call_output","call_id":"t","output":"matched"}]}`
	require.NoError(t, r.save(ctx, &Detail{Summary: next, Packets: result}, encoder))
	d, err = r.Detail(ctx, s.ID)
	require.NoError(t, err)
	require.Equal(t, next.ID, d.Replies[0].Tools[0].ResultID)
	require.Equal(t, "matched", d.Replies[0].Tools[0].Result)
	require.Equal(t, p.Received.Body, d.Packets.Received.Body)
	q := Query{Since: when.Add(-time.Second), Limit: 20, Search: "EXAMPLE.GO"}
	l, err := r.List(ctx, q)
	require.NoError(t, err)
	require.Len(t, l.Items, 1)
	require.Equal(t, 1, l.Items[0].Turns)
	require.Equal(t, 3, l.Items[0].Requests)
	q.Search = "%"
	l, err = r.List(ctx, q)
	require.NoError(t, err)
	require.Empty(t, l.Items)
	page, err := r.History(ctx, s.Session, q.Since, "", 2)
	require.NoError(t, err)
	require.True(t, page.More)
	page, err = r.History(ctx, s.Session, q.Since, page.Items[0].ID, 2)
	require.NoError(t, err)
	require.Equal(t, s.ID, page.Items[0].ID)
	first, err := r.FirstView(ctx, 42, s.Session)
	require.NoError(t, err)
	require.True(t, first)
	again, err := r.FirstView(ctx, 42, s.Session)
	require.NoError(t, err)
	require.False(t, again)
	other, err := r.FirstView(ctx, 43, s.Session)
	require.NoError(t, err)
	require.True(t, other)
	users, err := r.Users(ctx)
	require.NoError(t, err)
	require.Equal(t, []User{{ID: 1, Name: "Alice"}}, users)
	_, err = db.Exec("UPDATE gateway_session_recordings SET expires_at=now()-interval '1 hour'")
	require.NoError(t, err)
	_, err = r.Detail(ctx, s.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)
	r.maintain(ctx)
	var left int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM gateway_session_recordings").Scan(&left))
	require.Zero(t, left)
}

func TestUsagePostgres(t *testing.T) {
	db := integrationDB(t)
	_, err := db.Exec(`CREATE TABLE users(id bigint,username text,email text);
	CREATE TABLE groups(id bigint,name text);
	CREATE TABLE api_keys(id bigint,name text);
	CREATE TABLE accounts(id bigint,platform text);
	CREATE TABLE usage_logs(user_id bigint,api_key_id bigint,account_id bigint,group_id bigint,model text,upstream_model text,user_agent text,input_tokens int,cache_creation_tokens int,cache_read_tokens int,output_tokens int,duration_ms int,created_at timestamptz);
	CREATE TABLE ops_error_logs(user_id bigint,api_key_id bigint,group_id bigint,platform text,model text,user_agent text,duration_ms int,status_code int,is_count_tokens bool,created_at timestamptz);
	INSERT INTO users VALUES(1,'A','');
	INSERT INTO groups VALUES(3,'Example');
	INSERT INTO api_keys VALUES(2,'Development');
	INSERT INTO accounts VALUES(4,'openai');
	INSERT INTO usage_logs VALUES(1,2,4,3,'alias','real','codex',10,1,3,7,200,now()),(1,2,4,3,'alias','real','codex_exec',4,0,1,1,30,now()-interval '1 day');
	INSERT INTO ops_error_logs VALUES(1,2,3,'openai','real','codex',30,429,false,now()),(1,2,3,'openai','real','codex',10,200,false,now());`)
	require.NoError(t, err)
	day, err := timezone.ParseInLocation(time.DateOnly, timezone.Now().Format(time.DateOnly))
	require.NoError(t, err)
	ctx := context.Background()
	r := &Recorder{db: db, days: make(chan time.Time, 20)}
	_, pending, err := r.Usage(ctx, day, day)
	require.NoError(t, err)
	require.Equal(t, 2, pending)
	for range pending {
		require.NoError(t, r.rollup(ctx, <-r.days))
	}
	rows, pending, err := r.Usage(ctx, day, day)
	require.NoError(t, err)
	require.Zero(t, pending)
	require.Len(t, rows, 2)
	require.Equal(t, "real", rows[0].Model)
	require.Equal(t, int64(11), rows[0].Input)
	require.Equal(t, int64(2), rows[0].Requests)
	require.Equal(t, int64(1), rows[0].Failures)
	require.True(t, rows[0].Coding)
	require.False(t, rows[1].Coding)
	require.True(t, rows[1].Previous)
	r.scheduled.Clear()
	_, err = db.Exec("UPDATE gateway_model_usage_days SET calculated_at=now()-interval '10 minutes'")
	require.NoError(t, err)
	_, pending, err = r.Usage(ctx, day, day)
	require.NoError(t, err)
	require.Equal(t, 2, pending)
	require.Len(t, r.days, 2)
}

func TestPacketCapacityDoesNotRemoveSummary(t *testing.T) {
	db := integrationDB(t)
	ctx := context.Background()
	r := &Recorder{db: db, options: config.SessionRecordingConfig{Enabled: true, MaxStorageMB: 1}, cipher: testCipher{}}
	r.stored.Store(1 << 20)
	encoder, err := zstd.NewWriter(nil)
	require.NoError(t, err)
	defer func() { _ = encoder.Close() }()
	d := Detail{Summary: Summary{ID: uuid.NewString(), Session: strings.Repeat("a", 32), UserID: 1, Model: "sample", Prompt: "searchable", Started: time.Now(), Tools: []Tool{}}, Packets: &Packets{Received: Message{Body: "private body"}}}
	require.NoError(t, r.save(ctx, &d, encoder))
	got, err := r.Detail(ctx, d.Summary.ID)
	require.NoError(t, err)
	require.Nil(t, got.Packets)
	require.True(t, got.Summary.NoBody)
	require.Equal(t, d.Summary.Prompt, got.Summary.Prompt)
	var indefinite bool
	require.NoError(t, db.QueryRow("SELECT expires_at IS NULL AND payload IS NULL AND payload_size=0 FROM gateway_session_recordings WHERE id=$1", d.Summary.ID).Scan(&indefinite))
	require.True(t, indefinite)
	r.maintain(ctx)
	require.Zero(t, r.stored.Load())
	d.Summary.ID = uuid.NewString()
	require.NoError(t, r.save(ctx, &d, encoder))
	got, err = r.Detail(ctx, d.Summary.ID)
	require.NoError(t, err)
	require.NotNil(t, got.Packets)
	require.False(t, got.Summary.NoBody)
	require.Equal(t, d.Packets.Received.Body, got.Packets.Received.Body)
}
