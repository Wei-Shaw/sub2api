package service

import (
	"database/sql"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/migrations"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func fpTestAccount(id int64, identity string, groups ...int64) Account {
	return Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, GroupIDs: groups, UpdatedAt: time.Unix(1700000000, 0), Credentials: map[string]any{"access_token": "mock-only", "chatgpt_account_id": identity}}
}
func TestNumericFPScheduleSafety(t *testing.T) {
	a := fpTestAccount(1, "main", 1, 2)
	b := fpTestAccount(2, "backup", 1)
	c := fpTestAccount(3, "another", 2)
	p := FPPlan{FPKey: fpTestKey, ID: 7, Account: 1, Threshold: 3, Version: 1, origin: fpIdentity(&a), Streak: 2}
	r := FPResult{FPKey: fpTestKey, PlanID: 7, Account: 1, Version: 1, Mode: "verify", State: "shift", Usable: 10, NumericUsable: 10, Sample: FPSample{Origin: p.origin, Numbers: fpTestSeq(1)}}
	require.Equal(t, 3, fpStreak(p, r))
	for _, state := range []string{"unknown", "review", "limited", "consistent", "conflict", "cancelled", "error", "mapping", "collected"} {
		v := r
		v.State = state
		require.Zero(t, fpStreak(p, v))
	}
	v := r
	v.Sample.Numbers = v.Sample.Numbers[:327]
	require.Zero(t, fpStreak(p, v))
	v = r
	v.Sample.Extra = true
	require.Zero(t, fpStreak(p, v))
	v = r
	v.NumericUsable = 9
	require.Zero(t, fpStreak(p, v))
	v = r
	v.PlanID = 0
	require.Zero(t, fpStreak(p, v))
	v = r
	v.Version = 2
	require.Zero(t, fpStreak(p, v))
	v = r
	v.Sample.Origin = ""
	require.Zero(t, fpStreak(p, v))
	refs := make([]FPSample, 10)
	for i := range refs {
		refs[i].Numbers = fpTestSeq(i + 1)
	}
	refs[9].Numbers = []int{42}
	require.Error(t, fpPlanEligible(&a, p.origin, refs, &p))
	refs[9].Numbers = fpTestSeq(10)
	require.Error(t, fpPlanEligible(&a, p.origin, refs[:9], &p))
	require.NoError(t, fpPlanEligible(&a, p.origin, refs, &p))
	p.Threshold = 0
	require.NoError(t, fpPlanEligible(&a, p.origin, refs[:5], &p))
	require.Empty(t, fpAlternatives(t.Context(), &a, []Account{a, b}, p.Model))
	require.NotEmpty(t, fpAlternatives(t.Context(), &a, []Account{a, b, c}, p.Model))
	c.Credentials = a.Credentials
	require.Empty(t, fpAlternatives(t.Context(), &a, []Account{a, b, c}, p.Model))
}

// Optional integration test. All tables are temporary, and the session cannot
// resolve application tables outside its own pg_temp schema.
func TestNumericFPPostgresSchedule(t *testing.T) {
	dsn := os.Getenv("FP_TEST_PG")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL via FP_TEST_PG")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	exec := func(q string, args ...any) { t.Helper(); _, err := db.Exec(q, args...); require.NoError(t, err) }
	exec("SET search_path=pg_temp")
	for _, file := range []string{"256_numeric_fingerprints_v1.sql", "257_numeric_fp_schedules.sql", "258_numeric_fp_single_shift.sql", "259_numeric_fp_cycles.sql"} {
		b, err := migrations.FS.ReadFile(file)
		require.NoError(t, err)
		exec(strings.ReplaceAll(string(b), "CREATE TABLE IF NOT EXISTS", "CREATE TEMP TABLE"))
	}
	exec(`CREATE TEMP TABLE accounts(id bigint primary key,updated_at timestamptz,deleted_at timestamptz,schedulable boolean,status text,platform text,type text);
 CREATE TEMP TABLE scheduler_outbox(event_type text,account_id bigint);
 CREATE TEMP TABLE account_groups(account_id bigint,group_id bigint);
 INSERT INTO account_groups VALUES(1,2),(2,2);
 INSERT INTO accounts VALUES(2,to_timestamp(1700000000),NULL,true,'active','openai','oauth');
 INSERT INTO accounts VALUES(1,to_timestamp(1700000000),NULL,true,'active','openai','oauth')`)
	ctx := t.Context()
	a := fpTestAccount(1, "main", 2)
	b := fpTestAccount(2, "backup", 2)
	repo := &stubOpenAIAccountRepo{accounts: []Account{a, b}}
	upstream := &httpUpstreamRecorder{}
	s := &AccountTestService{fpDB: db, accountRepo: repo, httpUpstream: upstream}
	profile := FPProfile{FPKey: fpTestKey}
	for i := 1; i <= 10; i++ {
		profile.Samples = append(profile.Samples, FPSample{Numbers: fpTestSeq(i)})
	}
	profile, err = s.FPSave(ctx, profile)
	require.NoError(t, err)
	e := FPPlanEdit{Action: "save", FPPlan: FPPlan{FPKey: fpTestKey, Version: 1, Account: 1, Hours: 24, Attempts: 1}}
	require.NoError(t, s.FPEditPlan(ctx, e))
	require.Error(t, s.FPEditPlan(ctx, e))
	get := func() FPPlan {
		t.Helper()
		ps, err := s.fpPlans(ctx)
		require.NoError(t, err)
		require.Len(t, ps, 1)
		return ps[0]
	}
	run := func(code int) FPPlan {
		t.Helper()
		exec("UPDATE numeric_fp_lock SET available_at=now()")
		exec("UPDATE numeric_fp_schedules SET next_at=now()")
		upstream.resp = &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(fpTestStream(fpTestKey.Model, "medium", strings.Repeat("320 ", 328))))}
		s.fpTick(ctx)
		return get()
	}
	sched := func() bool {
		var v bool
		require.NoError(t, db.QueryRow("SELECT schedulable FROM accounts WHERE id=1").Scan(&v))
		return v
	}
	s.fpTick(ctx)
	require.Empty(t, upstream.requests)
	for i := 1; i <= 3; i++ {
		require.Equal(t, i, run(200).Streak)
	}
	require.True(t, sched())
	e.FPPlan = get()
	e.Threshold = 3
	require.NoError(t, s.FPEditPlan(ctx, e))
	require.Equal(t, 1, run(200).Streak)
	require.Zero(t, run(429).Streak)
	before := len(upstream.requests)
	exec("UPDATE numeric_fp_schedules SET next_at=now()")
	s.fpTick(ctx)
	require.Len(t, upstream.requests, before)
	require.Equal(t, 1, run(200).Streak)
	require.Equal(t, 2, run(200).Streak)
	repo.accounts = []Account{a}
	blocked := run(200)
	require.False(t, blocked.Enabled)
	require.True(t, sched())
	repo.accounts = []Account{a, b}
	e.FPPlan = blocked
	require.NoError(t, s.FPEditPlan(ctx, e))
	stale := get()
	require.NoError(t, s.FPEditPlan(ctx, FPPlanEdit{FPPlan: stale, Action: "pause"}))
	stale.Streak = 2
	require.NoError(t, s.fpFinish(ctx, stale, FPLog{ID: 1, Result: FPResult{FPKey: fpTestKey, PlanID: stale.ID, Version: 1, Account: 1, Mode: "verify", Usable: 10, NumericUsable: 10, State: "shift", Sample: FPSample{Origin: stale.origin, Numbers: fpTestSeq(1)}}}, nil))
	require.True(t, sched())
	e.FPPlan = get()
	require.NoError(t, s.FPEditPlan(ctx, e))
	_, err = s.FPSave(ctx, profile)
	require.NoError(t, err)
	before = len(upstream.requests)
	require.False(t, run(200).Enabled)
	require.Len(t, upstream.requests, before)
	e.FPPlan = get()
	e.Version = 2
	require.NoError(t, s.FPEditPlan(ctx, e))
	require.Equal(t, 1, run(200).Streak)
	require.Equal(t, 2, run(200).Streak)
	// Simulate an alternative disabled between the repository read and commit.
	exec("UPDATE accounts SET schedulable=false WHERE id=2")
	require.False(t, run(200).Enabled)
	require.True(t, sched())
	e.FPPlan = get()
	for _, invalid := range []int{-1, 6} {
		e.Threshold = invalid
		require.Error(t, s.FPEditPlan(ctx, e))
	}
	e.Threshold = 1
	require.NoError(t, s.FPEditPlan(ctx, e))
	require.False(t, run(200).Enabled)
	require.True(t, sched(), "single shift must still respect the backup guard")
	exec("UPDATE accounts SET schedulable=true WHERE id=2")
	e.FPPlan = get()
	require.NoError(t, s.FPEditPlan(ctx, e))
	require.Zero(t, run(429).Streak)
	require.True(t, sched())
	paused := run(200)
	require.Equal(t, 1, paused.Streak)
	require.False(t, paused.Enabled)
	require.False(t, sched())
	var count int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM scheduler_outbox WHERE account_id=1 AND event_type='account_changed'").Scan(&count))
	require.Equal(t, 1, count)
	var decision string
	require.NoError(t, db.QueryRow("SELECT result->>'Decision' FROM numeric_fp_runs ORDER BY id DESC LIMIT 1").Scan(&decision))
	require.Contains(t, decision, "已关闭")
	require.NoError(t, s.FPEditPlan(ctx, FPPlanEdit{Action: "delete", FPPlan: get()}))
	require.False(t, sched())

	// Use a fresh monitor-only plan with two distinct profile keys.
	exec("UPDATE accounts SET schedulable=true WHERE id=1")
	e = FPPlanEdit{Action: "save", FPPlan: FPPlan{FPKey: fpTestKey, Version: 2, Account: 1, Hours: 6, Attempts: 3}}
	for _, bad := range []int{0, 11} {
		x := e
		x.Attempts = bad
		require.Error(t, s.FPEditPlan(ctx, x))
	}
	require.NoError(t, s.FPEditPlan(ctx, e))
	p1 := run(200)
	require.Equal(t, 1, p1.Completed)
	require.NotNil(t, p1.CycleDue)
	require.True(t, p1.Next.Before(*p1.CycleDue))
	before = len(upstream.requests)
	s.fpTick(ctx)
	require.Len(t, upstream.requests, before)
	require.Equal(t, 2, run(200).Completed)
	last := run(200)
	require.Equal(t, 0, last.Completed)
	require.Nil(t, last.CycleDue)
	require.Equal(t, *p1.CycleDue, last.Next)
	require.Equal(t, 1, run(200).Completed)
	require.Equal(t, 0, run(429).Completed)
	require.Equal(t, 1, run(200).Completed)
	old := get()
	second := profile
	second.Effort = "high"
	second.Version = 0
	_, err = s.FPSave(ctx, second)
	require.NoError(t, err)
	e.FPPlan = old
	e.Effort = "high"
	e.Version = 1
	e.Attempts = 5
	require.NoError(t, s.FPEditPlan(ctx, e))
	rebound := get()
	require.Equal(t, old.ID, rebound.ID)
	require.Equal(t, 0, rebound.Completed)
	require.Equal(t, "high", rebound.Effort)
	require.Equal(t, 5, rebound.Attempts)
	e.ID = 0
	e.FPKey = fpTestKey
	e.Version = 2
	e.Attempts = 2
	require.NoError(t, s.FPEditPlan(ctx, e))
	plans, err := s.fpPlans(ctx)
	require.NoError(t, err)
	require.Len(t, plans, 2)
	require.NotEqual(t, plans[0].Attempts, plans[1].Attempts)
	e.ID = rebound.ID
	e.Generation = rebound.Generation
	require.Error(t, s.FPEditPlan(ctx, e), "rebinding must not overwrite another plan")
	warnings := func() []FPWarning {
		ws, err := s.FPWarnings(ctx, []int64{1, 2})
		require.NoError(t, err)
		return ws
	}
	require.Len(t, warnings(), 1)
	require.Equal(t, "shift", warnings()[0].State)
	r := FPResult{Account: 1, FPKey: second.FPKey, Version: 1, Sample: FPSample{Origin: fpIdentity(&a)}, Mode: "verify", State: "conflict", Reported: "gpt-other"}
	record := func() { _, err := s.fpStore(ctx, r); require.NoError(t, err) }
	record()
	require.Len(t, warnings(), 2)
	r.State = "consistent"
	r.Mode = "capture"
	record()
	require.Len(t, warnings(), 2)
	r.Mode = "verify"
	r.State = "error"
	record()
	require.Len(t, warnings(), 2)
	r.State = "consistent"
	record()
	require.Len(t, warnings(), 1)
	r.FPKey = fpTestKey
	r.Version = 2
	record()
	require.Empty(t, warnings())
	r.State = "shift"
	r.Sample.Origin = "different"
	record()
	require.Empty(t, warnings())
}
