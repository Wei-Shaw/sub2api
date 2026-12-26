//go:build unit

package handler

import (
	"context"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesRequestFiltered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const filtered = filteredEnvelope
	const normal = `{"model":"gpt-5.1","input":"hello","prompt_cache_key":"shared"}`
	reply := func(status int, body string) *http.Response {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	for _, tc := range []struct {
		name   string
		want   []int64
		status int
	}{
		{"default off", []int64{1}, 400},
		{"different host", []int64{1, 4}, 200},
		{"different inner code", []int64{1}, 400},
		{"suffix", []int64{1}, 400},
		{"read error", []int64{1}, 400},
		{"source bridge", []int64{1}, 400},
		{"alternate bridge", []int64{1}, 400},
		{"stream", []int64{1, 4}, 200},
		{"structured", []int64{1, 4}, 200},
		{"repeat rejection", []int64{1, 4}, 400},
		{"budget exhausted", []int64{1}, 400},
		{"no alternate", []int64{1}, 400},
		{"passthrough account", []int64{1}, 400},
		{"non-pool alternate", []int64{1, 5}, 200},
		{"ineligible alternates", []int64{1}, 400},
		{"shared pool", []int64{1}, 400},
		{"untrusted source", []int64{1}, 400},
		{"private state", []int64{1}, 400},
		{"turn state", []int64{1}, 400},
		{"passthrough rule", []int64{1}, 422},
		{"cyber policy", []int64{1}, 400},
		{"committed", []int64{1}, 200},
		{"alternate failure", []int64{1, 4}, 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := []service.Account{}
			for i, host := range []string{"a.example", "A.example:8443", "untrusted.example", "b.example", "c.example"} {
				accounts = append(accounts, service.Account{
					ID: int64(i + 1), Name: host, Platform: service.PlatformOpenAI, GroupIDs: []int64{3132},
					Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Priority: i + 1,
					Credentials: map[string]any{"api_key": "test", "base_url": "https://" + host, "pool_mode": true, "pool_mode_retry_count": float64(2)}})
			}
			first := reply(400, filtered)
			second := reply(200, `{"id":"resp_example","model":"gpt-5.1","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
			body := normal
			switch tc.name {
			case "different inner code":
				first = reply(400, strings.Replace(filtered, "request_filtered", "content_filter", 1))
			case "suffix":
				first = reply(400, strings.Replace(filtered, "example123)", "example123) extra", 1))
			case "read error":
				first.Body = io.NopCloser(io.MultiReader(first.Body, iotest.ErrReader(io.ErrUnexpectedEOF)))
			case "source bridge", "alternate bridge":
				index := 0
				if tc.name == "alternate bridge" {
					index = 3
				}
				accounts[index].Extra = map[string]any{"codex_image_generation_bridge_enabled": true}
			case "structured":
				first = reply(400, `{"error":{"code":"request_filtered"}}`)
			case "repeat rejection":
				second = reply(400, filtered)
			case "alternate failure":
				second = reply(502, `{"error":{"message":"failure"}}`)
			case "no alternate":
				accounts = accounts[:3]
			case "passthrough account":
				accounts[0].Extra = map[string]any{"openai_passthrough": true}
			case "non-pool alternate":
				delete(accounts[3].Credentials, "pool_mode")
			case "ineligible alternates":
				accounts[3].Extra = map[string]any{"openai_passthrough": true}
				accounts[4].Extra = map[string]any{"openai_responses_supported": false}
			case "private state":
				body = `{"model":"gpt-5.1","input":"hello","store":true}`
			case "cyber policy":
				first = reply(400, `{"error":{"code":"cyber_policy","message":"Request filtered"}}`)
			case "stream":
				body = `{"model":"gpt-5.1","input":"hello","stream":true}`
				second = reply(200, "data: "+`{"type":"response.completed","response":{"id":"resp_example","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}`+"\n\n")
				second.Header.Set("Content-Type", "text/event-stream")
			}
			upstream := newAstraProCapturedUpstream(first, second)
			fixture := &filteredFixture{}
			sticky := tc.name == "different host" || tc.name == "repeat rejection" || tc.name == "non-pool alternate"
			if sticky {
				fixture.cache = &filteredStickyCache{account: 1}
			}
			h, repo := newRequestFilteredHandler(t, accounts, upstream, fixture)
			if tc.name == "passthrough rule" {
				rule := newBodyLimitPassthroughRule(422, "mapped")
				rule.ErrorCodes = []int{400}
				h.errorPassthroughService = newBodyLimitPassthroughHandler(t, rule).errorPassthroughService
			}
			h.cfg.SimpleMode.GroupIsolation = tc.name != "shared pool"
			if tc.name == "default off" {
				h.cfg.Gateway.OpenAIRequestFilteredHosts = nil
			}
			if tc.name == "untrusted source" {
				h.cfg.Gateway.OpenAIRequestFilteredHosts = []string{"b.example", "c.example"}
			}
			if tc.name == "budget exhausted" {
				h.maxAccountSwitches = 0
			}
			c, rec := newAstraProFailoverContext(t, body)
			if sticky {
				cache := fixture.cache.(*filteredStickyCache)
				cache.key = "openai:" + h.gatewayService.GenerateSessionHash(c, []byte(body))
				first.Body = &stickyWritebackBody{Reader: first.Body, finish: func() { cache.afterFirst = true }}
			}
			if strings.HasSuffix(tc.name, "bridge") {
				key, _ := c.Get(string(middleware.ContextKeyAPIKey))
				key.(*service.APIKey).Group.AllowImageGeneration = true
				c.Request.Header.Set("User-Agent", "codex_cli_rs/0.112.0")
			}
			if tc.name == "turn state" {
				c.Request.Header.Set("X-Codex-Turn-State", "opaque")
			}
			if tc.name == "committed" {
				service.MarkResponseCommitted(c)
				c.String(200, "done")
			}
			h.Responses(c)
			urls, ids, bodies := upstream.snapshot()
			require.Equal(t, tc.want, ids, rec.Body.String())
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			if len(ids) == 2 {
				target := "https://b.example/v1/responses"
				if tc.name == "non-pool alternate" {
					target = "https://c.example/v1/responses"
				}
				require.Equal(t, []string{"https://a.example/v1/responses", target}, urls)
				for _, b := range bodies {
					require.Equal(t, "gpt-5.1", gjson.GetBytes(b, "model").String())
				}
			}
			if tc.name == "committed" {
				require.Equal(t, "done", rec.Body.String())
			}
			if tc.name == "repeat rejection" || tc.name == "budget exhausted" || tc.name == "no alternate" {
				require.Equal(t, "request_filtered", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
			}
			if tc.status == 200 && tc.name != "committed" {
				require.Contains(t, rec.Body.String(), "resp_example")
				require.NotContains(t, rec.Body.String(), "request_filtered")
			}
			if tc.name == "source bridge" {
				require.Contains(t, string(bodies[0]), "image_generation")
			}
			if tc.name == "alternate bridge" {
				require.NotContains(t, string(bodies[0]), "image_generation")
				require.Equal(t, "request_filtered", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
			}
			if sticky {
				cache := fixture.cache.(*filteredStickyCache)
				require.Positive(t, cache.lookups)
				require.True(t, cache.afterFirst)
				require.Zero(t, cache.lateAccesses)
				require.Equal(t, int64(1), cache.account)
				cache.afterFirst = false
				cache.lookups = 0
				if tc.status == 200 {
					require.Len(t, fixture.logs.created, 1)
					require.Equal(t, ids[1], (<-fixture.logs.created).AccountID)
				} else {
					require.Empty(t, fixture.logs.created)
				}
				other, _ := newAstraProFailoverContext(t, normal)
				other.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 101})
				key, _ := other.Get(string(middleware.ContextKeyAPIKey))
				key.(*service.APIKey).User.ID = 101
				key.(*service.APIKey).ID = 102
				upstream.answers = []*http.Response{astra200()}
				h.Responses(other)
				_, ids, _ = upstream.snapshot()
				require.Equal(t, append(tc.want, 1), ids)
				require.Positive(t, cache.lookups)
			}
			if tc.name != "alternate failure" {
				require.Empty(t, repo.errorIDs())
				require.Empty(t, repo.rateLimitedAccountIDs())
				require.Empty(t, repo.setTempIDs)
			}
		})
	}
}

const filteredEnvelope = `{"error":{"code":"request_rejected","type":"new_api_error","param":"","message":"请求被策略拒绝 (code: request_filtered) (request id: example123)"}}`

// Response ownership and sticky selection share a cache, but not a key.
type filteredStickyCache struct {
	service.GatewayCache
	key                   string
	account               int64
	afterFirst            bool
	lookups, lateAccesses int
}

func (c *filteredStickyCache) match(key string) bool {
	if key != c.key {
		return false
	}
	if c.afterFirst {
		c.lateAccesses++
	}
	return true
}
func (c *filteredStickyCache) GetSessionAccountID(_ context.Context, _ int64, key string) (int64, error) {
	if c.match(key) {
		c.lookups++
		return c.account, nil
	}
	return 0, nil
}
func (c *filteredStickyCache) SetSessionAccountID(_ context.Context, _ int64, key string, id int64, _ time.Duration) error {
	if c.match(key) {
		c.account = id
	}
	return nil
}
func (c *filteredStickyCache) RefreshSessionTTL(_ context.Context, _ int64, key string, _ time.Duration) error {
	c.match(key)
	return nil
}
func (c *filteredStickyCache) DeleteSessionAccountID(_ context.Context, _ int64, key string) error {
	if c.match(key) {
		c.account = 0
	}
	return nil
}

type filteredFixture struct {
	cache    service.GatewayCache
	snapshot *service.SchedulerSnapshotService
	slots    *service.ConcurrencyService
	logs     openAIWSUsageHandlerUsageLogRepoStub
}

func newRequestFilteredHandler(t *testing.T, accounts []service.Account, upstream service.HTTPUpstream, f *filteredFixture) (*OpenAIGatewayHandler, *grokCredentialHandlerRepo) {
	t.Helper()
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.SimpleMode.GroupIsolation = true
	cfg.Gateway.OpenAIRequestFilteredHosts = []string{"a.example", "b.example", "c.example"}
	f.logs.created = make(chan *service.UsageLog, 4)
	repo := &grokCredentialHandlerRepo{accounts: accounts}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, &f.logs, nil, nil, nil, nil, f.cache, cfg, f.snapshot, f.slots,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	return NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg), repo
}

func filteredAccounts(count int) []service.Account {
	accounts := make([]service.Account, count)
	for i := range accounts {
		a := profitSlotTestAccount(int64(i+1), 0.3)
		host := "b.example"
		if i == 0 {
			host = "a.example"
		}
		a.GroupIDs = []int64{3132}
		a.Priority = i + 1
		a.Credentials = map[string]any{"api_key": "test", "base_url": "https://" + host, "pool_mode": true}
		accounts[i] = *a
	}
	return accounts
}

// Mirror the repository's per-request redirect policy using an in-memory
// transport. Even an unexpected third request never reaches the network.
type filteredRedirectTransport struct {
	service.HTTPUpstream
	hosts      []string
	disabled   []bool
	redirectAt int
}

func (u *filteredRedirectTransport) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	disabled := service.HTTPUpstreamRedirectsDisabled(req.Context())
	u.disabled = append(u.disabled, disabled)
	client := http.Client{Transport: u}
	if disabled {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return client.Do(req)
}

func (u *filteredRedirectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	u.hosts = append(u.hosts, r.URL.Hostname())
	resp := &http.Response{StatusCode: 400, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(filteredEnvelope)), Request: r}
	if len(u.hosts) == u.redirectAt {
		resp.StatusCode = http.StatusTemporaryRedirect
		if u.redirectAt == 2 {
			resp.StatusCode = http.StatusPermanentRedirect
		}
		resp.Header.Set("Location", "https://other.example/v1/responses")
	}
	return resp, nil
}

func TestResponsesRequestFilteredRedirect(t *testing.T) {
	for _, tc := range []struct {
		name       string
		at, status int
		hosts      []string
	}{
		{"source", 1, 502, []string{"a.example"}},
		{"alternate", 2, 400, []string{"a.example", "b.example"}},
		{"disabled", 1, 400, []string{"a.example", "other.example"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &filteredRedirectTransport{redirectAt: tc.at}
			f := &filteredFixture{}
			h, _ := newRequestFilteredHandler(t, filteredAccounts(2), transport, f)
			if tc.name == "disabled" {
				h.cfg.Gateway.OpenAIRequestFilteredHosts = nil
			}
			c, rec := newAstraProFailoverContext(t, `{"model":"gpt-5.1","input":"hello"}`)
			h.Responses(c)
			require.Equal(t, tc.hosts, transport.hosts)
			for _, disabled := range transport.disabled {
				require.Equal(t, tc.name != "disabled", disabled)
			}
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Empty(t, f.logs.created)
		})
	}
}

// Legacy selection hydrates after acquisition, then the optional profit gate
// refreshes again. Advanced selection returns the DB account before that gate.
type filteredSnapshot struct {
	fakeSchedulerCache
	acquired, released, reads map[int64]int
	mode                      string
}

func (s *filteredSnapshot) GetSnapshot(ctx context.Context, bucket service.SchedulerBucket) ([]*service.Account, bool, error) {
	// Make the first pick deterministic even with weighted selection.
	if s.mode == "advanced projection" && s.acquired[1] == 0 {
		return s.accounts[:1], true, nil
	}
	return s.fakeSchedulerCache.GetSnapshot(ctx, bucket)
}

func (s *filteredSnapshot) GetAccount(ctx context.Context, id int64) (*service.Account, error) {
	a, err := s.fakeSchedulerCache.GetAccount(ctx, id)
	if id == 1 || s.acquired[id] == 0 {
		return a, err
	}
	s.reads[id]++
	if s.reads[id] == 1 && !strings.HasPrefix(s.mode, "hydrated") {
		return a, err
	}
	changed := *a
	changed.Credentials = maps.Clone(a.Credentials)
	switch s.mode {
	case "profit veto limit":
		rate := 0.9
		changed.RateMultiplier = &rate
	case "privacy revoked":
		changed.Extra = maps.Clone(a.Extra)
		delete(changed.Extra, "privacy_mode")
	case "unschedulable":
		changed.Schedulable = false
	case "mapped target changed":
		changed.Credentials["model_mapping"] = map[string]any{"gpt-5.1": "gpt-5.2"}
	case "group changed":
		changed.GroupIDs = []int64{12345}
	case "model revoked", "hydrated revoked", "hydrated revoked no gate":
		changed.Credentials["model_mapping"] = map[string]any{"other": "other"}
	}
	return &changed, nil
}

type filteredSlots struct {
	fakeConcurrencyCache
	state *filteredSnapshot
}

func (s *filteredSlots) AcquireAccountSlot(_ context.Context, id int64, _ int, _ string) (bool, error) {
	s.state.acquired[id]++
	return true, nil
}
func (s *filteredSlots) ReleaseAccountSlot(_ context.Context, id int64, _ string) error {
	s.state.released[id]++
	return nil
}

func TestResponsesRequestFilteredTerminalCheck(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
	}{
		{"fresh equivalent", 2},
		{"hydrated revoked", 2},
		{"hydrated revoked no gate", 2},
		{"advanced projection", 2},
		{"model revoked", 2},
		{"group changed", 2},
		{"privacy revoked", 2},
		{"unschedulable", 2},
		{"mapped target changed", 2},
		{"profit veto limit", maxProfitVetoAttempts + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := filteredAccounts(tc.count)
			if tc.name == "privacy revoked" {
				for i := range accounts {
					accounts[i].Extra["privacy_mode"] = service.PrivacyModeTrainingOff
				}
			}
			state := &filteredSnapshot{acquired: map[int64]int{}, released: map[int64]int{}, reads: map[int64]int{}, mode: tc.name}
			if tc.name == "advanced projection" {
				service.EnableOpenAIAdvancedSchedulerStickyWeightedForTest(t)
				group := &service.Group{ID: 3132, Platform: service.PlatformOpenAI}
				accounts[1].Groups = []*service.Group{group}
				accounts[1].AccountGroups = []service.AccountGroup{{AccountID: 2, GroupID: group.ID, Priority: 1, Group: group}}
			}
			for i := range accounts {
				cached := accounts[i]
				if tc.name == "advanced projection" && i == 1 {
					cached.Groups = nil
					cached.AccountGroups = []service.AccountGroup{{AccountID: 2, GroupID: 3132, Priority: 1}}
				}
				state.accounts = append(state.accounts, &cached)
			}
			f := &filteredFixture{snapshot: service.NewSchedulerSnapshotService(state, nil, nil, nil, nil), slots: service.NewConcurrencyService(&filteredSlots{state: state})}
			upstream := newAstraProCapturedUpstream(&http.Response{StatusCode: 400, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(filteredEnvelope))}, astra200())
			h, _ := newRequestFilteredHandler(t, accounts, upstream, f)
			c, rec := newAstraProFailoverContext(t, `{"model":"gpt-5.1","input":"hello"}`)
			if tc.name == "privacy revoked" {
				key, _ := c.Get(string(middleware.ContextKeyAPIKey))
				key.(*service.APIKey).Group.RequirePrivacySet = true
			}
			c.Request = c.Request.WithContext(profitSlotTestContext(t, h.gatewayService, 3132, tc.name == "hydrated revoked no gate"))
			h.Responses(c)
			_, ids, _ := upstream.snapshot()
			if tc.name == "fresh equivalent" || tc.name == "advanced projection" {
				require.Equal(t, []int64{1, 2}, ids)
				require.Equal(t, 200, rec.Code)
				require.Len(t, f.logs.created, 1)
				require.Equal(t, int64(2), (<-f.logs.created).AccountID)
			} else {
				require.Equal(t, []int64{1}, ids)
				require.Equal(t, 400, rec.Code, rec.Body.String())
				require.Equal(t, "request_filtered", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
				require.Empty(t, f.logs.created)
			}
			require.Len(t, state.acquired, tc.count)
			require.Equal(t, state.acquired, state.released)
			for id, count := range state.acquired {
				require.Equal(t, 1, count)
				if id != 1 {
					if tc.name == "hydrated revoked no gate" {
						require.Equal(t, 1, state.reads[id])
					} else {
						require.Equal(t, 2, state.reads[id])
					}
				}
			}
		})
	}
}

func TestResponsesRequestFilteredSelectionBound(t *testing.T) {
	accounts := filteredAccounts(101)
	for i := 1; i < len(accounts); i++ {
		delete(accounts[i].Credentials, "pool_mode")
	}
	upstream := newAstraProCapturedUpstream(&http.Response{StatusCode: 400, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(filteredEnvelope))})
	h, repo := newRequestFilteredHandler(t, accounts, upstream, &filteredFixture{})
	c, rec := newAstraProFailoverContext(t, `{"model":"gpt-5.1","input":"hello"}`)
	h.Responses(c)
	_, ids, _ := upstream.snapshot()
	require.Equal(t, []int64{1}, ids)
	require.Equal(t, 400, rec.Code)
	require.LessOrEqual(t, repo.selectorCalls(), 2+maxProfitVetoAttempts)
}
