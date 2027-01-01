package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

var fpTestKey = FPKey{"gpt-6.3-astra", "medium", FPSuite}

func fpTestSeq(start int) []int {
	v := make([]int, 328)
	for i := range v {
		v[i] = start + i%50
	}
	return v
}

func TestNumericFPValidation(t *testing.T) {
	seq := strings.Repeat("１，", 327) + "355"
	nums, extra := fpParse(seq)
	require.Len(t, nums, 328)
	require.False(t, extra)
	vals, extra := fpParse("结果：-１，０，３５６，+7 2.5 6e8")
	require.Equal(t, []int{-1, 0, 356, 7}, vals)
	require.True(t, extra)
	for _, v := range []string{seq + " 3", seq + "x", "-1 " + seq, strings.Replace(seq, "355", "356", 1), seq[:len(seq)-3], strings.Replace(seq, "355", "0", 1), "no numbers"} {
		nums, extra = fpParse(v)
		require.NotNil(t, nums)
		require.NoError(t, (FPProfile{FPKey: fpTestKey, Samples: []FPSample{{Numbers: nums, Extra: extra}}}).validate())
	}
	for _, v := range []string{"  ", strings.Repeat("1", fpTextLimit+1)} {
		nums, _ = fpParse(v)
		require.Nil(t, nums)
	}
	require.Error(t, (FPProfile{FPKey: fpTestKey, Samples: []FPSample{{}}}).validate())
	require.Error(t, (FPProfile{FPKey: fpTestKey, Samples: []FPSample{{Numbers: make([]int, fpMaxItems+1)}}}).validate())
	s := FPSample{Numbers: fpTestSeq(1), Source: 3, Origin: strings.Repeat("a", 64)}
	p := FPProfile{FPKey: fpTestKey, Samples: []FPSample{s}}
	require.NoError(t, p.validate())
	p.Samples = append(p.Samples, s)
	require.Error(t, p.validate())
	refs := []FPSample{s, {Source: 8, Origin: s.Origin}, {Source: 3}, {Source: 4}, {Source: 0}}
	require.Equal(t, refs[3:], fpExclude(refs, 3, s.Origin))
	require.Len(t, fpExclude(refs, 3, ""), 3)
}

func TestNumericFPDistance(t *testing.T) {
	v := fpTestSeq(1)
	a := fpFeatures(v)
	require.Equal(t, FPDistance{Cosine: 1}, fpCompare(a, a))
	for i, j := 0, len(v)-1; i < j; i, j = i+1, j-1 {
		v[i], v[j] = v[j], v[i]
	}
	require.Zero(t, fpCompare(a, fpFeatures(v)).Wasserstein)
	refs := make([]FPSample, 5)
	for i := range refs {
		refs[i].Numbers = fpTestSeq(i + 1)
	}
	r := FPResult{Sample: FPSample{Numbers: fpTestSeq(300)}}
	r.score(refs[:1])
	require.Nil(t, r.Distance)
	r.score(refs[:4])
	require.Equal(t, "unknown", r.State)
	require.NotNil(t, r.Distance)
	r.score(refs)
	require.Equal(t, "shift", r.State)
	r.Sample = refs[2]
	r.score(refs)
	require.Equal(t, "consistent", r.State)
}

func fpTestStream(model, effort, nums string) string {
	return fmt.Sprintf("data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", nums) +
		fmt.Sprintf(`data: {"type":"response.completed","response":{"status":"completed","model":%q,"reasoning":{"effort":%q},"output":[]}}`, model, effort)
}

func TestNumericFPRead(t *testing.T) {
	v := strings.Repeat("12 ", 328)
	ok := fpTestStream(fpTestKey.Model, "medium", v)
	for _, tc := range []struct{ in, state string }{
		{ok, "collected"},
		{fpTestStream("gpt-5.6-luna", "medium", v), "conflict"},
		{fpTestStream("", "medium", v), "unknown"},
		{fpTestStream(fpTestKey.Model, "high", v), "unknown"},
		{fpTestStream(fpTestKey.Model, "medium", v+"356"), "collected"},
		{ok[:len(ok)-10], "error"},
		{`data: {"type":"response.created","response":{"model":"gpt-5.6-luna"}}` + "\n\n" + ok, "conflict"},
		{strings.Replace(ok, `"output":[]`, `"output":[{"type":"function_call"}]`, 1), "unknown"},
		{strings.Replace(ok, `"output":[]`, `"output":[{"content":[{"type":"output_text","text":"9"}]}]`, 1), "unknown"},
	} {
		r := FPResult{FPKey: fpTestKey, Sent: fpTestKey.Model}
		fpRead(strings.NewReader(tc.in), &r)
		require.Equal(t, tc.state, r.State, r.Message)
		require.Equal(t, r.State == "collected", r.Sample.Numbers != nil)
	}
}

func TestNumericFPVariableOutput(t *testing.T) {
	refs := make([]FPSample, 10)
	for i := range refs {
		refs[i].Numbers = fpTestSeq(i + 1)
	}
	r := FPResult{FPKey: fpTestKey, Sent: fpTestKey.Model}
	fpRead(strings.NewReader(fpTestStream(fpTestKey.Model, "medium", "Reply: 0 -4 356")), &r)
	require.Equal(t, "collected", r.State)
	require.True(t, r.Sample.Extra)
	require.Equal(t, 3, r.Sample.outside())
	r.score(refs)
	require.Equal(t, "review", r.State)
	require.True(t, r.Shape.Unusual)
	require.Nil(t, r.Distance)
	r.Sample = FPSample{Numbers: append(fpTestSeq(3), 356)}
	r.score(refs)
	require.Zero(t, r.Shape.MaxOutside)
	require.Equal(t, "review", r.State)
	require.NotNil(t, r.Distance)
	require.True(t, r.Shape.Unusual)
	refs[0] = r.Sample
	r.score(refs)
	require.False(t, r.Shape.Unusual)
	require.Equal(t, "consistent", r.State)
	r.Sample = FPSample{Numbers: fpTestSeq(3)[:327]}
	r.score(refs)
	require.NotNil(t, r.Distance)
	require.Equal(t, "review", r.State)
	r.Sample = FPSample{Extra: true, Numbers: []int{}}
	r.score(refs)
	require.Equal(t, "review", r.State)
	require.Nil(t, r.Distance)
	refs[1] = r.Sample
	r.score(refs)
	require.False(t, r.Shape.Unusual)
	require.Equal(t, 9, r.NumericUsable)
	require.Equal(t, 1, r.Shape.WithExtra)
	require.Equal(t, "unknown", r.State)
	_, err := json.Marshal(r)
	require.NoError(t, err)
	// Identical proportions must give the same histogram at different lengths.
	d := fpCompare(fpFeatures([]int{1, 2}), fpFeatures([]int{1, 2, 1, 2, -1, 400}))
	require.InDelta(t, 1, d.Cosine, 1e-9)
	require.Zero(t, d.Wasserstein)
	require.Zero(t, d.JS)
}

func TestNumericFPManualInput(t *testing.T) {
	db, m, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	svc := AccountTestService{fpDB: db}
	p := FPProfile{FPKey: fpTestKey, Samples: []FPSample{{Input: "Other content: -1, 7, 356"}, {Input: "No numbers"}, {Numbers: fpTestSeq(2)}}}
	m.ExpectQuery("INSERT INTO numeric_fp_versions").WillReturnRows(sqlmock.NewRows([]string{"revision", "created_at"}).AddRow(1, time.Now()))
	saved, err := svc.FPSave(t.Context(), p)
	require.NoError(t, err)
	require.Equal(t, []int{-1, 7, 356}, saved.Samples[0].Numbers)
	require.True(t, saved.Samples[0].Extra)
	require.Empty(t, saved.Samples[1].Numbers)
	require.True(t, saved.Samples[1].Extra)
	raw, err := json.Marshal(saved)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "Other content")
	require.NotContains(t, string(raw), "No numbers")
	var restored FPProfile
	require.NoError(t, json.Unmarshal(raw, &restored))
	require.NoError(t, restored.validate())
	require.NoError(t, m.ExpectationsWereMet())
}

func TestNumericFPCheck(t *testing.T) {
	id := int64(7)
	a := Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, ProxyID: &id,
		Credentials: map[string]any{"access_token": "mock-only", "chatgpt_account_id": "mock-id"}}
	require.Error(t, fpAccount(t.Context(), &a, fpTestKey.Model))
	a.Proxy = &Proxy{ID: id, Protocol: "http", Host: "localhost", Port: 4242, Status: StatusActive}
	require.NoError(t, fpAccount(t.Context(), &a, fpTestKey.Model))
	db, m, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	upstream := &httpUpstreamRecorder{}
	s := AccountTestService{fpDB: db, accountRepo: &stubOpenAIAccountRepo{accounts: []Account{a}}, httpUpstream: upstream}
	req := FPRequest{FPKey: fpTestKey, Version: 1, Mode: "verify", Account: 3}
	refs := []FPSample{{Numbers: fpTestSeq(1), Source: 3}, {Numbers: fpTestSeq(2), Source: 4, Origin: fpIdentity(&a)}, {Numbers: fpTestSeq(3)}, {Numbers: fpTestSeq(4)}}
	profile := func(n int) {
		raw, _ := json.Marshal(refs[:n])
		m.ExpectQuery("SELECT revision,samples").WillReturnRows(sqlmock.NewRows([]string{"revision", "samples", "created_at"}).AddRow(1, raw, time.Now()))
	}
	profile(3)
	_, err = s.FPCheck(t.Context(), req)
	require.ErrorContains(t, err, "未发送请求")
	profile(4)
	m.ExpectQuery("INSERT INTO numeric_fp_account_locks").WithArgs(fpIdentity(&a), sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"singleton"}))
	_, err = s.FPCheck(t.Context(), req)
	require.ErrorContains(t, err, "冷却")
	require.Empty(t, upstream.requests)
	for _, tc := range []struct {
		code, delay int
		mode, state string
	}{{200, 120, "verify", "unknown"}, {200, 120, "capture", "collected"}, {429, 900, "capture", "limited"}} {
		profile(4)
		req.Mode = tc.mode
		m.ExpectQuery("INSERT INTO numeric_fp_account_locks").WithArgs(fpIdentity(&a), sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"singleton"}).AddRow(true))
		m.ExpectQuery("INSERT INTO numeric_fp_runs").WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(1, time.Now()))
		m.ExpectExec("UPDATE numeric_fp_account_locks").WithArgs(fpIdentity(&a), sqlmock.AnyArg(), tc.delay).WillReturnResult(sqlmock.NewResult(0, 1))
		upstream.resp = &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(fpTestStream(fpTestKey.Model, "medium", strings.Repeat("7 ", 328))))}
		l, err := s.FPCheck(t.Context(), req)
		require.NoError(t, err)
		require.Equal(t, tc.state, l.Result.State)
		require.Equal(t, 2, l.Result.Excluded)
		require.Equal(t, a.Proxy.URL(), upstream.lastProxyURL)
		require.Equal(t, chatgptCodexAPIURL, upstream.lastReq.URL.String())
		require.Equal(t, FPPrompt, gjson.GetBytes(upstream.lastBody, "input.0.content.0.text").String())
		require.Equal(t, "none", gjson.GetBytes(upstream.lastBody, "tool_choice").String())
		require.Equal(t, "medium", gjson.GetBytes(upstream.lastBody, "reasoning.effort").String())
		require.False(t, gjson.GetBytes(upstream.lastBody, "store").Bool())
		b, _ := json.Marshal(l)
		require.NotContains(t, string(b), "mock-")
	}
	require.Len(t, upstream.requests, 3)
	require.NoError(t, m.ExpectationsWereMet())
}
