package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// zhipuResetEvents records extra writes and account recovery in execution order.
type zhipuResetEvents struct {
	mu  sync.Mutex
	log []string
}

func (e *zhipuResetEvents) add(event string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.log = append(e.log, event)
}

func (e *zhipuResetEvents) snapshot() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.log...)
}

type zhipuResetResponse struct {
	status  int
	body    string
	err     error
	hold    <-chan struct{}
	arrived chan struct{}
}

func zhipuOK(body string) zhipuResetResponse {
	return zhipuResetResponse{status: http.StatusOK, body: body}
}

type zhipuResetRequest struct {
	method  string
	url     string
	auth    string
	org     string
	project string
	body    string
}

type zhipuResetUpstream struct {
	mu        sync.Mutex
	responses []zhipuResetResponse
	requests  []zhipuResetRequest
}

func (u *zhipuResetUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	recorded := zhipuResetRequest{
		method:  req.Method,
		url:     req.URL.String(),
		auth:    req.Header.Get("Authorization"),
		org:     req.Header.Get("bigmodel-organization"),
		project: req.Header.Get("bigmodel-project"),
	}
	if req.Body != nil {
		raw, _ := io.ReadAll(req.Body)
		recorded.body = string(raw)
	}
	u.mu.Lock()
	u.requests = append(u.requests, recorded)
	if len(u.responses) == 0 {
		u.mu.Unlock()
		return nil, errors.New("no scripted response")
	}
	next := u.responses[0]
	u.responses = u.responses[1:]
	u.mu.Unlock()
	if next.hold != nil {
		close(next.arrived)
		<-next.hold
	}
	if next.err != nil {
		return nil, next.err
	}
	return &http.Response{
		StatusCode: next.status,
		Body:       io.NopCloser(strings.NewReader(next.body)),
		Header:     make(http.Header),
	}, nil
}

func (u *zhipuResetUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func (u *zhipuResetUpstream) recorded() []zhipuResetRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]zhipuResetRequest(nil), u.requests...)
}

func (u *zhipuResetUpstream) countPath(path string) int {
	n := 0
	for _, req := range u.recorded() {
		if strings.Contains(req.url, path) {
			n++
		}
	}
	return n
}

type zhipuResetRepo struct {
	AccountRepository
	account *Account
	events  *zhipuResetEvents

	mu     sync.Mutex
	writes []map[string]any
}

func (r *zhipuResetRepo) GetByID(context.Context, int64) (*Account, error) {
	if r.account == nil {
		return nil, ErrAccountNotFound
	}
	cloned := *r.account
	return &cloned, nil
}

func (r *zhipuResetRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	r.mu.Lock()
	r.writes = append(r.writes, updates)
	r.mu.Unlock()
	switch {
	case updates["zhipu_reset_cards_updated_at"] != nil:
		r.events.add("cards")
	case updates["zhipu_usage_updated_at"] != nil:
		r.events.add("quota")
	}
	return nil
}

func (r *zhipuResetRepo) extraWrites() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any(nil), r.writes...)
}

type zhipuResetRecorder struct {
	events     *zhipuResetEvents
	probe      *CNProviderQuotaProbeResult
	probeErr   error
	recoverErr error
}

func (r *zhipuResetRecorder) RefreshUsageAfterReset(context.Context, int64) (*CNProviderQuotaProbeResult, error) {
	r.events.add("refresh")
	return r.probe, r.probeErr
}

func (r *zhipuResetRecorder) RecoverAccountState(_ context.Context, _ int64, options AccountRecoveryOptions) (*SuccessfulTestRecoveryResult, error) {
	r.events.add("recover")
	if options != (AccountRecoveryOptions{}) {
		return nil, errors.New("api key accounts have no token cache to invalidate")
	}
	if r.recoverErr != nil {
		return nil, r.recoverErr
	}
	return &SuccessfulTestRecoveryResult{ClearedRateLimit: true}, nil
}

func zhipuResetAccount(id int64) *Account {
	return &Account{
		ID:          id,
		Platform:    PlatformZhipu,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Concurrency: 1,
		Credentials: map[string]any{"account_mode": AccountModeCoding, "api_key": "sk-test"},
	}
}

type zhipuResetFixture struct {
	svc      *CNProviderQuotaService
	repo     *zhipuResetRepo
	upstream *zhipuResetUpstream
	events   *zhipuResetEvents
}

func newZhipuResetFixture(account *Account, responses ...zhipuResetResponse) *zhipuResetFixture {
	events := &zhipuResetEvents{}
	repo := &zhipuResetRepo{account: account, events: events}
	upstream := &zhipuResetUpstream{responses: responses}
	svc := NewCNProviderQuotaService(repo, nil, upstream, nil)
	svc.SetZhipuResetRecoverer(&zhipuResetRecorder{events: events})
	return &zhipuResetFixture{svc: svc, repo: repo, upstream: upstream, events: events}
}

func requireZhipuResetReason(t *testing.T, err error, reason string, status int) {
	t.Helper()
	require.Error(t, err)
	require.Equal(t, reason, infraerrors.Reason(err))
	require.Equal(t, status, infraerrors.Code(err))
}

const zhipuResetListBody = `{
	"code": 200,
	"success": true,
	"msg": "ok",
	"data": {
		"weekResets": [
			{"recordId": 302, "grantType": "PACKAGE_GIFT", "expireTime": "2026-10-20 23:59:59", "available": true},
			{"recordId": 301, "grantType": "PACKAGE_GIFT", "expireTime": "2026-10-05 23:59:59", "available": true},
			{"recordId": 300, "grantType": "PACKAGE_GIFT", "expireTime": "2026-09-01 23:59:59", "available": false}
		],
		"fiveHourResets": [
			{"recordId": 401, "grantType": "ACTIVITY", "expireTime": "2026-10-10 12:00:00", "available": true},
			{"recordId": 400, "grantType": "ACTIVITY", "expireTime": "2026-09-02 12:00:00", "available": false}
		],
		"lastWeekResetTime": "2026-09-20 10:00:00",
		"lastFiveHourResetTime": null
	}
}`

const zhipuResetListAfterWeekUse = `{"code":200,"success":true,"data":{
	"weekResets":[
		{"recordId":302,"grantType":"PACKAGE_GIFT","expireTime":"2026-10-20 23:59:59","available":true},
		{"recordId":301,"grantType":"PACKAGE_GIFT","expireTime":"2026-10-05 23:59:59","available":false}
	],
	"fiveHourResets":[{"recordId":401,"grantType":"ACTIVITY","expireTime":"2026-10-10 12:00:00","available":true}]
}}`

const zhipuResetListAfterFiveHourUse = `{"code":200,"success":true,"data":{
	"weekResets":[
		{"recordId":302,"grantType":"PACKAGE_GIFT","expireTime":"2026-10-20 23:59:59","available":true},
		{"recordId":301,"grantType":"PACKAGE_GIFT","expireTime":"2026-10-05 23:59:59","available":true}
	],
	"fiveHourResets":[{"recordId":401,"grantType":"ACTIVITY","expireTime":"2026-10-10 12:00:00","available":false}]
}}`

const zhipuResetEmptyListBody = `{"code":200,"success":true,"data":{
	"weekResets":[{"recordId":300,"grantType":"PACKAGE_GIFT","expireTime":"2026-09-01 23:59:59","available":false}],
	"fiveHourResets":[]
}}`

const zhipuResetUseOKBody = `{"code":200,"success":true,"msg":"ok","data":null}`

const zhipuResetQuotaBody = `{"success":true,"data":{"level":"pro","limits":[
	{"type":"TOKENS_LIMIT","unit":3,"percentage":0,"nextResetTime":1790000000000},
	{"type":"TOKENS_LIMIT","unit":6,"percentage":0,"nextResetTime":1790500000000}
]}}`

func TestZhipuResetCards_ListPersistsSnapshot(t *testing.T) {
	t.Run("available cards sorted earliest first and snapshot redacted", func(t *testing.T) {
		f := newZhipuResetFixture(zhipuResetAccount(51), zhipuOK(zhipuResetListBody))

		cards, err := f.svc.ListZhipuResetCards(context.Background(), 51)
		require.NoError(t, err)

		requests := f.upstream.recorded()
		require.Len(t, requests, 1)
		require.Equal(t, http.MethodGet, requests[0].method)
		require.Equal(t, "https://open.bigmodel.cn/api/biz/customer-package-reset/list?targetType=PERSONAL", requests[0].url)
		require.Equal(t, "sk-test", requests[0].auth, "zhipu data-plane auth carries the raw key without Bearer")
		require.Empty(t, requests[0].org)
		require.Empty(t, requests[0].project)

		require.Equal(t, []ZhipuResetCard{
			{RecordID: 301, GrantType: "PACKAGE_GIFT", ExpireTime: "2026-10-05 23:59:59", Available: true},
			{RecordID: 302, GrantType: "PACKAGE_GIFT", ExpireTime: "2026-10-20 23:59:59", Available: true},
		}, cards.WeekCards)
		require.Equal(t, []ZhipuResetCard{
			{RecordID: 401, GrantType: "ACTIVITY", ExpireTime: "2026-10-10 12:00:00", Available: true},
		}, cards.FiveHourCards)
		require.Equal(t, "2026-09-20 10:00:00", cards.LastWeekResetTime)
		require.Empty(t, cards.LastFiveHourResetTime)
		require.True(t, cards.Persisted)

		writes := f.repo.extraWrites()
		require.Len(t, writes, 1)
		updates := writes[0]
		require.Equal(t, true, updates["zhipu_week_reset_available"])
		require.Equal(t, 2, updates["zhipu_week_reset_count"])
		require.Equal(t, "2026-10-05 23:59:59", updates["zhipu_week_reset_expire_at"])
		require.Equal(t, true, updates["zhipu_5h_reset_available"])
		require.Equal(t, 1, updates["zhipu_5h_reset_count"])
		require.Equal(t, "2026-10-10 12:00:00", updates["zhipu_5h_reset_expire_at"])
		updatedAt, ok := updates["zhipu_reset_cards_updated_at"].(string)
		require.True(t, ok)
		_, err = time.Parse(time.RFC3339, updatedAt)
		require.NoError(t, err)

		snapshot, ok := updates["zhipu_reset_cards_snapshot"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, []map[string]any{
			{"expire_time": "2026-10-05 23:59:59"},
			{"expire_time": "2026-10-20 23:59:59"},
		}, snapshot["week_cards"])
		require.Equal(t, []map[string]any{
			{"expire_time": "2026-10-10 12:00:00"},
		}, snapshot["five_hour_cards"])
		require.Len(t, updates, 8, "card snapshot must not touch quota window keys")
	})

	t.Run("no available cards writes explicit nulls and empty snapshot lists", func(t *testing.T) {
		f := newZhipuResetFixture(zhipuResetAccount(52), zhipuOK(zhipuResetEmptyListBody))

		cards, err := f.svc.ListZhipuResetCards(context.Background(), 52)
		require.NoError(t, err)
		require.NotNil(t, cards.WeekCards)
		require.Empty(t, cards.WeekCards)
		require.Empty(t, cards.FiveHourCards)

		updates := f.repo.extraWrites()[0]
		require.Equal(t, false, updates["zhipu_week_reset_available"])
		require.Equal(t, false, updates["zhipu_5h_reset_available"])
		require.Equal(t, 0, updates["zhipu_week_reset_count"])
		require.Equal(t, 0, updates["zhipu_5h_reset_count"])
		for _, key := range []string{"zhipu_week_reset_expire_at", "zhipu_5h_reset_expire_at"} {
			value, present := updates[key]
			require.Truef(t, present, "%s must be written explicitly", key)
			require.Nil(t, value)
		}
		snapshot, ok := updates["zhipu_reset_cards_snapshot"].(map[string]any)
		require.True(t, ok)
		require.Empty(t, snapshot["week_cards"])
		require.Empty(t, snapshot["five_hour_cards"])
	})
}

func TestZhipuResetCards_TeamPlanListAndUse(t *testing.T) {
	t.Run("bare team org and project IDs are normalized for list and use", func(t *testing.T) {
		account := zhipuResetAccount(71)
		account.Credentials["zhipu_organization"] = "abc123"
		account.Credentials["zhipu_project"] = "def456"
		f := newZhipuResetFixture(account,
			zhipuOK(zhipuResetListBody),
			zhipuOK(zhipuResetUseOKBody),
			zhipuOK(zhipuResetListAfterWeekUse),
			zhipuOK(zhipuResetQuotaBody))

		result, err := f.svc.UseZhipuResetCard(context.Background(), 71, ZhipuResetCardUseRequest{})
		require.NoError(t, err)
		require.True(t, result.Success)
		require.Equal(t, 1, result.WeekResetsLeft)

		requests := f.upstream.recorded()
		require.Len(t, requests, 4)

		listReq := requests[0]
		require.Equal(t, "https://open.bigmodel.cn/api/biz/customer-package-reset/list?targetType=TEAM", listReq.url)
		require.Equal(t, "org-abc123", listReq.org)
		require.Equal(t, "proj_def456", listReq.project)

		useReq := requests[1]
		require.Equal(t, "https://open.bigmodel.cn/api/biz/customer-package-reset/use", useReq.url)
		require.Equal(t, "org-abc123", useReq.org)
		require.Equal(t, "proj_def456", useReq.project)
		require.Equal(t, "TEAM", gjson.Get(useReq.body, "targetType").String())
		require.Equal(t, "WEEK", gjson.Get(useReq.body, "resetType").String())
		require.Equal(t, int64(301), gjson.Get(useReq.body, "recordId").Int())

		postListReq := requests[2]
		require.Equal(t, "https://open.bigmodel.cn/api/biz/customer-package-reset/list?targetType=TEAM", postListReq.url)
		require.Equal(t, "org-abc123", postListReq.org)
		require.Equal(t, "proj_def456", postListReq.project)

		quotaReq := requests[3]
		require.Equal(t, "https://open.bigmodel.cn/api/monitor/usage/quota/limit?type=2", quotaReq.url)
		require.Equal(t, "org-abc123", quotaReq.org)
		require.Equal(t, "proj_def456", quotaReq.project)
	})

	t.Run("team plan without project omits bigmodel-project header", func(t *testing.T) {
		account := zhipuResetAccount(72)
		account.Credentials["zhipu_organization"] = "ORG-xyz789"
		f := newZhipuResetFixture(account, zhipuOK(zhipuResetListBody))

		_, err := f.svc.ListZhipuResetCards(context.Background(), 72)
		require.NoError(t, err)

		requests := f.upstream.recorded()
		require.Len(t, requests, 1)
		require.Equal(t, "https://open.bigmodel.cn/api/biz/customer-package-reset/list?targetType=TEAM", requests[0].url)
		require.Equal(t, "org-xyz789", requests[0].org)
		require.Empty(t, requests[0].project)
	})

	t.Run("bare prefix-only org ID falls back to personal target", func(t *testing.T) {
		account := zhipuResetAccount(73)
		account.Credentials["zhipu_organization"] = "org-"
		account.Credentials["zhipu_project"] = "proj_should_be_ignored"
		f := newZhipuResetFixture(account, zhipuOK(zhipuResetListBody))

		_, err := f.svc.ListZhipuResetCards(context.Background(), 73)
		require.NoError(t, err)

		requests := f.upstream.recorded()
		require.Len(t, requests, 1)
		require.Equal(t, "https://open.bigmodel.cn/api/biz/customer-package-reset/list?targetType=PERSONAL", requests[0].url)
		require.Empty(t, requests[0].org)
		require.Empty(t, requests[0].project)
	})
}

func TestZhipuResetCards_ListFailuresKeepSnapshot(t *testing.T) {
	cases := []struct {
		name     string
		response zhipuResetResponse
		reason   string
		contains string
	}{
		{name: "success=false", response: zhipuOK(`{"code":500,"success":false,"msg":"service busy"}`), reason: ZhipuResetErrRejected, contains: "service busy"},
		{name: "code is not 200", response: zhipuOK(`{"code":1001,"msg":"token expired"}`), reason: ZhipuResetErrRejected, contains: "token expired"},
		{name: "unauthorized", response: zhipuResetResponse{status: http.StatusUnauthorized, body: `{}`}, reason: ZhipuResetErrAuthFailed, contains: "HTTP 401"},
		{name: "forbidden", response: zhipuResetResponse{status: http.StatusForbidden, body: `{}`}, reason: ZhipuResetErrAuthFailed, contains: "HTTP 403"},
		{name: "server error", response: zhipuResetResponse{status: http.StatusBadGateway, body: `bad gateway`}, reason: ZhipuResetErrUpstream, contains: "HTTP 502"},
		{name: "network", response: zhipuResetResponse{err: errors.New("dial timeout")}, reason: ZhipuResetErrRequestFailed, contains: "dial timeout"},
		{name: "non json", response: zhipuOK(`<html>login</html>`), reason: ZhipuResetErrInvalidResponse, contains: "not valid JSON"},
		{name: "missing data", response: zhipuOK(`{"code":200,"success":true}`), reason: ZhipuResetErrInvalidResponse, contains: `"data"`},
		{name: "both lists missing", response: zhipuOK(`{"code":200,"success":true,"data":{"lastWeekResetTime":"2026-09-20 10:00:00"}}`), reason: ZhipuResetErrInvalidResponse, contains: "weekResets"},
		{name: "both lists null", response: zhipuOK(`{"code":200,"success":true,"data":{"weekResets":null,"fiveHourResets":null}}`), reason: ZhipuResetErrInvalidResponse, contains: "weekResets"},
		{name: "week list is an object", response: zhipuOK(`{"code":200,"success":true,"data":{"weekResets":{},"fiveHourResets":[]}}`), reason: ZhipuResetErrInvalidResponse, contains: "weekResets"},
		{name: "five hour list is a string", response: zhipuOK(`{"code":200,"success":true,"data":{"weekResets":[],"fiveHourResets":"none"}}`), reason: ZhipuResetErrInvalidResponse, contains: "fiveHourResets"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newZhipuResetFixture(zhipuResetAccount(54), tc.response)

			cards, err := f.svc.ListZhipuResetCards(context.Background(), 54)
			require.Nil(t, cards)
			requireZhipuResetReason(t, err, tc.reason, http.StatusBadGateway)
			require.Contains(t, infraerrors.Message(err), tc.contains)
			require.Empty(t, f.repo.extraWrites(), "a failed list must keep the previous card snapshot")
		})
	}
}

func TestParseZhipuResetCards_ValidShapes(t *testing.T) {
	for name, data := range map[string]string{
		"both empty arrays":        `{"weekResets":[],"fiveHourResets":[]}`,
		"one array, other missing": `{"weekResets":[]}`,
		"one array, other null":    `{"weekResets":[],"fiveHourResets":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			cards, failure := parseZhipuResetCards([]byte(`{"code":200,"success":true,"data":`+data+`}`), time.Unix(1_700_000_000, 0))
			require.Nil(t, failure)
			require.NotNil(t, cards.WeekCards)
			require.NotNil(t, cards.FiveHourCards)
			require.Equal(t, int64(1_700_000_000), cards.FetchedAt)
		})
	}

	cards, failure := parseZhipuResetCards([]byte(`{"code":200,"success":true,"data":{"weekResets":[
		{"recordId":"77","grantType":"G","expireTime":1790000000000,"available":true},
		{"grantType":"G","expireTime":"2026-10-01 00:00:00","available":true}
	]}}`), time.Now())
	require.Nil(t, failure)
	require.Len(t, cards.WeekCards, 1)
	require.Equal(t, int64(77), cards.WeekCards[0].RecordID)
	require.Equal(t, cnMillisToRFC3339(1790000000000), cards.WeekCards[0].ExpireTime)
}

func TestSelectZhipuResetCard_PicksEarliestExpiry(t *testing.T) {
	cards := &ZhipuResetCards{WeekCards: []ZhipuResetCard{
		{RecordID: 1, ExpireTime: "not-a-date"},
		{RecordID: 2, ExpireTime: "2026-10-05 23:59:59"},
		{RecordID: 3, ExpireTime: "2026-10-01T02:00:00Z"}, // 2026-10-01 10:00 UTC+8
		{RecordID: 4, ExpireTime: "2026-10-01 09:00:00"},  // earlier in UTC+8
		{RecordID: 5, ExpireTime: ""},
	}}
	card, failure := selectZhipuResetCard(cards, ZhipuResetTypeWeek, 0)
	require.Nil(t, failure)
	require.Equal(t, int64(4), card.RecordID)

	sorted := append([]ZhipuResetCard(nil), cards.WeekCards...)
	sortZhipuResetCards(sorted)
	ids := make([]int64, 0, len(sorted))
	for _, c := range sorted {
		ids = append(ids, c.RecordID)
	}
	require.Equal(t, []int64{4, 3, 2, 5, 1}, ids)

	card, failure = selectZhipuResetCard(cards, ZhipuResetTypeWeek, 2)
	require.Nil(t, failure)
	require.Equal(t, int64(2), card.RecordID)
}

func TestZhipuResetCards_UseSucceeds(t *testing.T) {
	cases := []struct {
		name         string
		req          ZhipuResetCardUseRequest
		afterList    string
		wantType     string
		wantWindow   string
		wantRecord   int64
		wantGrant    string
		wantWeekLeft int
		wantFiveLeft int
	}{
		{
			name: "defaults to the earliest weekly card", req: ZhipuResetCardUseRequest{},
			afterList: zhipuResetListAfterWeekUse, wantType: "WEEK", wantWindow: "weekly",
			wantRecord: 301, wantGrant: "PACKAGE_GIFT", wantWeekLeft: 1, wantFiveLeft: 1,
		},
		{
			name: "explicit five hour card", req: ZhipuResetCardUseRequest{ResetType: "five_hour", RecordID: 401},
			afterList: zhipuResetListAfterFiveHourUse, wantType: "FIVE_HOUR", wantWindow: "5h",
			wantRecord: 401, wantGrant: "ACTIVITY", wantWeekLeft: 2, wantFiveLeft: 0,
		},
	}
	seenRequestIDs := map[string]bool{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newZhipuResetFixture(zhipuResetAccount(55),
				zhipuOK(zhipuResetListBody), zhipuOK(zhipuResetUseOKBody), zhipuOK(tc.afterList), zhipuOK(zhipuResetQuotaBody))

			result, err := f.svc.UseZhipuResetCard(context.Background(), 55, tc.req)
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			require.Equal(t, tc.wantType, result.ResetType)
			require.Equal(t, tc.wantWindow, result.Window)
			require.Equal(t, tc.wantRecord, result.RecordID)
			require.Equal(t, tc.wantWeekLeft, result.WeekResetsLeft)
			require.Equal(t, tc.wantFiveLeft, result.FiveHourResetsLeft)
			require.Len(t, result.Cards.WeekCards, tc.wantWeekLeft)

			requests := f.upstream.recorded()
			require.Len(t, requests, 4)
			require.Equal(t, http.MethodGet, requests[0].method)
			require.Equal(t, http.MethodGet, requests[2].method)
			require.Equal(t, "https://open.bigmodel.cn/api/monitor/usage/quota/limit", requests[3].url)

			use := requests[1]
			require.Equal(t, http.MethodPost, use.method)
			require.Equal(t, "https://open.bigmodel.cn/api/biz/customer-package-reset/use", use.url)
			require.Equal(t, "sk-test", use.auth)
			require.Equal(t, "PERSONAL", gjson.Get(use.body, "targetType").String())
			require.Equal(t, tc.wantType, gjson.Get(use.body, "resetType").String())
			require.Equal(t, gjson.Number, gjson.Get(use.body, "recordId").Type, "recordId is sent as a number")
			require.Equal(t, tc.wantRecord, gjson.Get(use.body, "recordId").Int())
			require.Equal(t, tc.wantGrant, gjson.Get(use.body, "grantType").String())
			requestID := gjson.Get(use.body, "requestId").String()
			_, err = uuid.Parse(requestID)
			require.NoError(t, err, "requestId must be a valid UUID")
			require.False(t, seenRequestIDs[requestID], "requestId must be fresh per call")
			seenRequestIDs[requestID] = true

			require.Equal(t, []string{"cards", "cards", "quota", "recover"}, f.events.snapshot())
			require.True(t, result.AccountStateRecovered)
			require.Empty(t, result.WarningCode)
			require.True(t, result.Probe.Success)
			require.True(t, result.Probe.Persisted)
		})
	}
}

func TestZhipuResetCards_UseRefreshFailureDerivesRemaining(t *testing.T) {
	f := newZhipuResetFixture(zhipuResetAccount(56),
		zhipuOK(zhipuResetListBody), zhipuOK(zhipuResetUseOKBody), zhipuResetResponse{err: errors.New("connection reset")}, zhipuOK(zhipuResetQuotaBody))

	result, err := f.svc.UseZhipuResetCard(context.Background(), 56, ZhipuResetCardUseRequest{})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, 1, result.WeekResetsLeft)
	require.Equal(t, 1, result.FiveHourResetsLeft)
	require.Equal(t, int64(302), result.Cards.WeekCards[0].RecordID)
	require.True(t, result.Cards.Persisted)

	writes := f.repo.extraWrites()
	derived := writes[1]
	require.Equal(t, 1, derived["zhipu_week_reset_count"])
	require.Equal(t, "2026-10-20 23:59:59", derived["zhipu_week_reset_expire_at"])
	snapshot, ok := derived["zhipu_reset_cards_snapshot"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []map[string]any{{"expire_time": "2026-10-20 23:59:59"}}, snapshot["week_cards"])
	require.Equal(t, []string{"cards", "cards", "quota", "recover"}, f.events.snapshot())
}

func TestZhipuResetCards_UseFailures(t *testing.T) {
	useThen := func(use zhipuResetResponse) []zhipuResetResponse {
		return []zhipuResetResponse{zhipuOK(zhipuResetListBody), use, zhipuOK(zhipuResetListBody)}
	}
	cases := []struct {
		name         string
		req          ZhipuResetCardUseRequest
		responses    []zhipuResetResponse
		wantCode     string
		wantStatus   int
		wantContains string
		wantRequests int
	}{
		{name: "record already used", req: ZhipuResetCardUseRequest{RecordID: 300}, responses: []zhipuResetResponse{zhipuOK(zhipuResetListBody)}, wantCode: ZhipuResetErrCardNotAvailable, wantRequests: 1},
		{name: "five hour record under week type", req: ZhipuResetCardUseRequest{RecordID: 401}, responses: []zhipuResetResponse{zhipuOK(zhipuResetListBody)}, wantCode: ZhipuResetErrCardNotAvailable, wantRequests: 1},
		{name: "no weekly card", responses: []zhipuResetResponse{zhipuOK(zhipuResetEmptyListBody)}, wantCode: ZhipuResetErrNoCard, wantContains: "WEEK", wantRequests: 1},
		{name: "no five hour card", req: ZhipuResetCardUseRequest{ResetType: "FIVE_HOUR"}, responses: []zhipuResetResponse{zhipuOK(zhipuResetEmptyListBody)}, wantCode: ZhipuResetErrNoCard, wantContains: "FIVE_HOUR", wantRequests: 1},
		{name: "list forbidden before use", responses: []zhipuResetResponse{{status: http.StatusForbidden, body: `{}`}}, wantCode: ZhipuResetErrAuthFailed, wantStatus: http.StatusForbidden, wantRequests: 1},
		{
			name: "upstream success=false", responses: useThen(zhipuOK(`{"code":500,"success":false,"msg":"reset card unavailable"}`)),
			wantCode: ZhipuResetErrRejected, wantStatus: http.StatusOK, wantContains: "reset card unavailable", wantRequests: 3,
		},
		{name: "code is not 200", responses: useThen(zhipuOK(`{"code":201,"success":true}`)), wantCode: ZhipuResetErrRejected, wantRequests: 3},
		{name: "success without code", responses: useThen(zhipuOK(`{"success":true}`)), wantCode: ZhipuResetErrInvalidResponse, wantRequests: 3},
		{name: "use unauthorized", responses: useThen(zhipuResetResponse{status: http.StatusUnauthorized, body: `{}`}), wantCode: ZhipuResetErrAuthFailed, wantStatus: http.StatusUnauthorized, wantContains: "HTTP 401", wantRequests: 3},
		{name: "use network error", responses: useThen(zhipuResetResponse{err: errors.New("i/o timeout")}), wantCode: ZhipuResetErrRequestFailed, wantContains: "i/o timeout", wantRequests: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newZhipuResetFixture(zhipuResetAccount(57), tc.responses...)

			result, err := f.svc.UseZhipuResetCard(context.Background(), 57, tc.req)
			require.NoError(t, err)
			require.False(t, result.Success)
			require.Equal(t, tc.wantCode, result.ErrorCode)
			require.NotEmpty(t, result.Error)
			if tc.wantContains != "" {
				require.Contains(t, result.Error, tc.wantContains)
			}
			if tc.wantStatus != 0 {
				require.Equal(t, tc.wantStatus, result.StatusCode)
			}
			require.Len(t, f.upstream.recorded(), tc.wantRequests)
			require.Equal(t, 0, f.upstream.countPath("/api/monitor/usage/quota/limit"), "no post-reset probe on failure")
			require.NotContains(t, f.events.snapshot(), "recover", "a failed use never lifts the cooldown")
			require.False(t, result.AccountStateRecovered)
			require.Nil(t, result.Probe)
		})
	}
}

func TestZhipuResetCards_RejectsUnsupportedRequests(t *testing.T) {
	withCredential := func(account *Account, key, value string) *Account {
		account.Credentials[key] = value
		return account
	}
	kimi := zhipuResetAccount(60)
	kimi.Platform = PlatformKimi

	cases := []struct {
		name    string
		account *Account
		req     ZhipuResetCardUseRequest
		reason  string
		useOnly bool
	}{
		{name: "kimi coding plan", account: kimi, reason: ZhipuResetErrUnsupported},
		{name: "zhipu behind a custom relay", account: withCredential(zhipuResetAccount(61), "base_url", "https://relay.example.com/v1"), reason: ZhipuResetErrUnsupported},
		{name: "zhipu international site", account: withCredential(zhipuResetAccount(62), "base_url", "https://api.z.ai/api/coding/paas/v4"), reason: ZhipuResetErrRegionUnsupported},
		{name: "zhipu payg", account: withCredential(zhipuResetAccount(64), "account_mode", AccountModePayG), reason: "CN_QUOTA_NOT_CODING_PLAN"},
		{name: "unknown reset type", account: zhipuResetAccount(65), req: ZhipuResetCardUseRequest{ResetType: "MONTH"}, reason: ZhipuResetErrInvalidType, useOnly: true},
		{name: "negative record id", account: zhipuResetAccount(66), req: ZhipuResetCardUseRequest{RecordID: -1}, reason: ZhipuResetErrInvalidRecord, useOnly: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newZhipuResetFixture(tc.account, zhipuOK(zhipuResetListBody))

			if !tc.useOnly {
				_, err := f.svc.ListZhipuResetCards(context.Background(), tc.account.ID)
				requireZhipuResetReason(t, err, tc.reason, http.StatusBadRequest)
			}
			_, err := f.svc.UseZhipuResetCard(context.Background(), tc.account.ID, tc.req)
			requireZhipuResetReason(t, err, tc.reason, http.StatusBadRequest)

			require.Empty(t, f.upstream.recorded(), "rejected requests never reach upstream")
			require.Empty(t, f.repo.extraWrites())
		})
	}
}

func TestZhipuResetCards_UseCompletesAfterCallerCancels(t *testing.T) {
	release := make(chan struct{})
	arrived := make(chan struct{})
	f := newZhipuResetFixture(zhipuResetAccount(67),
		zhipuOK(zhipuResetListBody),
		zhipuResetResponse{status: http.StatusOK, body: zhipuResetUseOKBody, hold: release, arrived: arrived},
		zhipuOK(zhipuResetListAfterWeekUse),
		zhipuOK(zhipuResetQuotaBody))

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := f.svc.UseZhipuResetCard(ctx, 67, ZhipuResetCardUseRequest{})
		errCh <- err
	}()

	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("use request never reached upstream")
	}
	cancel()
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("caller should return as soon as its context is cancelled")
	}

	close(release)
	require.Eventually(t, func() bool {
		events := f.events.snapshot()
		return len(events) > 0 && events[len(events)-1] == "recover"
	}, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, []string{"cards", "cards", "quota", "recover"}, f.events.snapshot())
	require.Equal(t, 1, f.upstream.countPath("/customer-package-reset/use"))
}

func TestRunZhipuResetCardPostProcess(t *testing.T) {
	okProbe := &CNProviderQuotaProbeResult{Provider: PlatformZhipu, Success: true, Persisted: true}
	cases := []struct {
		name          string
		recorder      zhipuResetRecorder
		noRecoverer   bool
		wantEvents    []string
		wantRecovered bool
		wantWarning   string
	}{
		{name: "refresh then recover", recorder: zhipuResetRecorder{probe: okProbe},
			wantEvents: []string{"refresh", "recover"}, wantRecovered: true},
		{name: "probe error still recovers", recorder: zhipuResetRecorder{probeErr: errors.New("timeout")},
			wantEvents: []string{"refresh", "recover"}, wantRecovered: true, wantWarning: ZhipuResetWarningQuotaRefreshFailed},
		{name: "unpersisted probe still recovers", recorder: zhipuResetRecorder{probe: &CNProviderQuotaProbeResult{Success: true}},
			wantEvents: []string{"refresh", "recover"}, wantRecovered: true, wantWarning: ZhipuResetWarningQuotaRefreshFailed},
		{name: "recovery failure", recorder: zhipuResetRecorder{probe: okProbe, recoverErr: errors.New("db down")},
			wantEvents: []string{"refresh", "recover"}, wantWarning: ZhipuResetWarningAccountRecoveryFailed},
		{name: "missing recoverer", recorder: zhipuResetRecorder{probe: okProbe}, noRecoverer: true,
			wantEvents: []string{"refresh"}, wantWarning: ZhipuResetWarningAccountRecoveryFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := tc.recorder
			recorder.events = &zhipuResetEvents{}
			var recoverer ZhipuResetAccountRecoverer = &recorder
			if tc.noRecoverer {
				recoverer = nil
			}
			result := runZhipuResetCardPostProcess(context.Background(), 1, &recorder, recoverer)
			require.Equal(t, tc.wantEvents, recorder.events.snapshot())
			require.Equal(t, tc.wantRecovered, result.AccountStateRecovered)
			require.Equal(t, tc.wantWarning, result.WarningCode)
		})
	}
}
