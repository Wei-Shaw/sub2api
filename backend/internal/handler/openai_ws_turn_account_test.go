//go:build unit

package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	wsTurnGroupID  = int64(4601)
	wsTurnAccountA = int64(9961)
	wsTurnAccountB = int64(9962)
	wsTurnParent   = int64(9963)
	wsTurnModel    = "gpt-5.1"
)

// wsTurnAccountRepo serves accounts by value, so a test can change one between
// turns the way an administrator changes the database.
type wsTurnAccountRepo struct {
	service.AccountRepository
	mu        sync.Mutex
	accounts  []service.Account
	failsLeft map[int64]int
}

func (r *wsTurnAccountRepo) update(id int64, change func(*service.Account)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			change(&r.accounts[i])
		}
	}
}

// failReads makes the next n reads of one account fail.
func (r *wsTurnAccountRepo) failReads(id int64, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failsLeft = map[int64]int{id: n}
}

func (r *wsTurnAccountRepo) remove(id int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.accounts = slices.DeleteFunc(r.accounts, func(a service.Account) bool { return a.ID == id })
}

// shadowA turns account A into a shadow that borrows its parent credentials.
func (r *wsTurnAccountRepo) shadowA() {
	r.update(wsTurnAccountA, func(a *service.Account) {
		parentID := wsTurnParent
		a.ParentAccountID = &parentID
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.accounts = append(r.accounts, service.Account{
		ID: wsTurnParent, Name: "parent", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Credentials: map[string]any{"access_token": "key-parent"},
	})
}

func (r *wsTurnAccountRepo) list(match func(service.Account) bool) []service.Account {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []service.Account
	for _, account := range r.accounts {
		if account.Schedulable && match(account) {
			out = append(out, account)
		}
	}
	return out
}

func (r *wsTurnAccountRepo) ListSchedulableByPlatform(_ context.Context, platform string) ([]service.Account, error) {
	return r.list(func(a service.Account) bool { return a.Platform == platform }), nil
}

func (r *wsTurnAccountRepo) ListSchedulableByGroupIDAndPlatform(_ context.Context, groupID int64, platform string) ([]service.Account, error) {
	return r.list(func(a service.Account) bool {
		return a.Platform == platform && len(a.GroupIDs) > 0 && a.GroupIDs[0] == groupID
	}), nil
}

func (r *wsTurnAccountRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failsLeft[id] > 0 {
		r.failsLeft[id]--
		return nil, errors.New("connection reset by peer")
	}
	for _, account := range r.accounts {
		if account.ID == id {
			return &account, nil
		}
	}
	return nil, service.ErrAccountNotFound
}

// wsTurnUpstream answers every turn, over WebSocket or HTTP, and records which
// account's key each turn arrived with.
type wsTurnUpstream struct {
	mu   sync.Mutex
	keys []string
}

func (u *wsTurnUpstream) record(header http.Header) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.keys = append(u.keys, strings.TrimPrefix(header.Get("Authorization"), "Bearer "))
	return len(u.keys)
}

func (u *wsTurnUpstream) servedBy() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.keys...)
}

func wsTurnCompleted(n int) string {
	return fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_ws_turn_%d","model":%q,"usage":{"input_tokens":2,"output_tokens":1}}}`, n, wsTurnModel)
}

func (u *wsTurnUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if _, err := io.Copy(io.Discard, req.Body); err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: " + wsTurnCompleted(u.record(req.Header)) + "\n\n")),
	}, nil
}

func (u *wsTurnUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func (u *wsTurnUpstream) serveWS(w http.ResponseWriter, r *http.Request) {
	conn, err := coderws.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	for {
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		if err := conn.Write(r.Context(), coderws.MessageText, []byte(wsTurnCompleted(u.record(r.Header)))); err != nil {
			return
		}
	}
}

type wsTurnGateway struct {
	t        *testing.T
	repo     *wsTurnAccountRepo
	upstream *wsTurnUpstream
	url      string
	model    string // requested by the client
}

func startWSTurnGateway(t *testing.T, mode string) *wsTurnGateway {
	t.Helper()
	return startWSTurnGatewayForGroup(t, mode, nil)
}

func startWSTurnGatewayForGroup(t *testing.T, mode string, route *service.CompositeModelRoute) *wsTurnGateway {
	t.Helper()
	gin.SetMode(gin.TestMode)
	upstream := &wsTurnUpstream{}
	upstreamServer := httptest.NewServer(http.HandlerFunc(upstream.serveWS))
	t.Cleanup(upstreamServer.Close)

	account := func(id int64, key string, priority int) service.Account {
		return service.Account{
			ID: id, Name: key, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: priority,
			GroupIDs:    []int64{wsTurnGroupID},
			Credentials: map[string]any{"api_key": key, "base_url": upstreamServer.URL},
			Extra: map[string]any{
				"openai_apikey_responses_websockets_v2_enabled": true,
				"openai_apikey_responses_websockets_v2_mode":    mode,
			},
		}
	}
	repo := &wsTurnAccountRepo{accounts: []service.Account{
		account(wsTurnAccountA, "key-a", 1),
		account(wsTurnAccountB, "key-b", 50),
	}}

	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.SimpleMode.GroupIsolation = true
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.MaxLineSize = 1 << 20
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	cache := testutil.NewRedisGatewayCache(t)
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 16)}
	gateway := service.NewOpenAIGatewayService(
		repo, usage, nil, nil, nil, nil, cache, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCache, upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(gateway.CloseOpenAIWSPool)
	slots := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := &OpenAIGatewayHandler{
		cfg: cfg, gatewayService: gateway, billingCacheService: billingCache, apiKeyService: &service.APIKeyService{},
		concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(slots), SSEPingFormatNone, time.Second),
	}

	groupID := wsTurnGroupID
	apiKey := &service.APIKey{ID: 1861, GroupID: &groupID, User: &service.User{ID: 1761, Status: service.StatusActive}}
	if route != nil {
		apiKey.Group = &service.Group{ID: groupID, Platform: service.PlatformComposite}
		h.compositeResolver = service.NewCompositeRouteResolver(&compositeWSRouteRepo{routes: []service.CompositeModelRoute{*route}})
	}
	router := gin.New()
	router.GET("/v1/responses", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		h.ResponsesWebSocket(c)
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return &wsTurnGateway{t: t, repo: repo, upstream: upstream, model: wsTurnModel, url: "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/responses"}
}

func (g *wsTurnGateway) dial() *coderws.Conn {
	g.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, _, err := coderws.Dial(ctx, g.url, nil)
	require.NoError(g.t, err)
	g.t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func (g *wsTurnGateway) turn(conn *coderws.Conn) error {
	g.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	frame := fmt.Sprintf(`{"type":"response.create","model":%q,"stream":true,"prompt_cache_key":"ws-turn","input":[{"type":"input_text","text":"hello"}]}`, g.model)
	if err := conn.Write(ctx, coderws.MessageText, []byte(frame)); err != nil {
		return err
	}
	for {
		_, event, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		if gjson.GetBytes(event, "type").String() == "response.completed" {
			return nil
		}
	}
}

func forEachWSTurnMode(t *testing.T, run func(t *testing.T, mode string)) {
	for _, mode := range []string{
		service.OpenAIWSIngressModeCtxPool,
		service.OpenAIWSIngressModeHTTPBridge,
		service.OpenAIWSIngressModePassthrough,
	} {
		t.Run(mode, func(t *testing.T) { run(t, mode) })
	}
}

func TestOpenAIResponsesWebSocket_LeavesAccountThatChangedBetweenTurns(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	future := time.Now().Add(time.Hour)
	proxyID := int64(7)
	cases := []struct {
		name   string
		change func(*service.Account)
		// next is the account that serves the client after it reconnects.
		next string
	}{
		{"removed from group", func(a *service.Account) { a.GroupIDs = []int64{30} }, "key-b"},
		{"scheduling disabled", func(a *service.Account) { a.Schedulable = false }, "key-b"},
		{"account disabled", func(a *service.Account) { a.Status = service.StatusDisabled }, "key-b"},
		{"expired", func(a *service.Account) { a.AutoPauseOnExpired, a.ExpiresAt = true, &past }, "key-b"},
		{"temporarily unschedulable", func(a *service.Account) { a.TempUnschedulableUntil = &future }, "key-b"},
		{"model rate limited", func(a *service.Account) { a.Extra = wsTurnModelRateLimited(a.Extra, wsTurnModel) }, "key-b"},
		{"exit changed", func(a *service.Account) { a.ProxyID = &proxyID }, "key-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachWSTurnMode(t, func(t *testing.T, mode string) {
				gateway := startWSTurnGateway(t, mode)
				conn := gateway.dial()
				require.NoError(t, gateway.turn(conn))
				require.NoError(t, gateway.turn(conn))
				require.Equal(t, []string{"key-a", "key-a"}, gateway.upstream.servedBy())

				gateway.repo.update(wsTurnAccountA, tc.change)
				err := gateway.turn(conn)
				require.Equal(t, coderws.StatusTryAgainLater, coderws.CloseStatus(err), "got %v", err)
				require.Len(t, gateway.upstream.servedBy(), 2, "the turn must not reach the old account")

				require.NoError(t, gateway.turn(gateway.dial()))
				require.Equal(t, []string{"key-a", "key-a", tc.next}, gateway.upstream.servedBy())
			})
		})
	}
}

func TestOpenAIResponsesWebSocket_KeepsConnectionBetweenTurns(t *testing.T) {
	cases := []struct {
		name   string
		change func(*wsTurnGateway)
	}{
		{"account unchanged", func(*wsTurnGateway) {}},
		{"another model rate limited", func(g *wsTurnGateway) {
			g.repo.update(wsTurnAccountA, func(a *service.Account) { a.Extra = wsTurnModelRateLimited(a.Extra, "gpt-5.2") })
		}},
		{"another group added", func(g *wsTurnGateway) {
			g.repo.update(wsTurnAccountA, func(a *service.Account) { a.GroupIDs = []int64{wsTurnGroupID, 30} })
		}},
		{"account state unreadable", func(g *wsTurnGateway) {
			g.repo.update(wsTurnAccountA, func(a *service.Account) { a.GroupIDs = []int64{30} })
			g.repo.failReads(wsTurnAccountA, math.MaxInt)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forEachWSTurnMode(t, func(t *testing.T, mode string) {
				gateway := startWSTurnGateway(t, mode)
				conn := gateway.dial()
				require.NoError(t, gateway.turn(conn))
				tc.change(gateway)
				require.NoError(t, gateway.turn(conn))
				require.NoError(t, gateway.turn(conn))
				require.Equal(t, []string{"key-a", "key-a", "key-a"}, gateway.upstream.servedBy())
			})
		})
	}
}

// An unreadable account delays the switch by a turn; it does not cancel it.
func TestOpenAIResponsesWebSocket_LeavesAccountOnceReadable(t *testing.T) {
	forEachWSTurnMode(t, func(t *testing.T, mode string) {
		gateway := startWSTurnGateway(t, mode)
		conn := gateway.dial()
		require.NoError(t, gateway.turn(conn))
		gateway.repo.update(wsTurnAccountA, func(a *service.Account) { a.GroupIDs = []int64{30} })
		gateway.repo.failReads(wsTurnAccountA, math.MaxInt)
		require.NoError(t, gateway.turn(conn))
		gateway.repo.failReads(wsTurnAccountA, 0)
		require.Equal(t, coderws.StatusTryAgainLater, coderws.CloseStatus(gateway.turn(conn)))
	})
}

// A shadow account depends on its parent. Failing to read the parent says nothing
// about it; reading that it is gone or unusable does.
func TestOpenAIResponsesWebSocket_ShadowAccountFollowsItsParent(t *testing.T) {
	forEachWSTurnMode(t, func(t *testing.T, mode string) {
		start := func(t *testing.T) (*wsTurnGateway, *coderws.Conn) {
			gateway := startWSTurnGateway(t, mode)
			gateway.repo.shadowA()
			conn := gateway.dial()
			require.NoError(t, gateway.turn(conn))
			require.NoError(t, gateway.turn(conn))
			require.Equal(t, []string{"key-parent", "key-parent"}, gateway.upstream.servedBy())
			return gateway, conn
		}
		t.Run("parent unreadable", func(t *testing.T) {
			gateway, conn := start(t)
			for range 2 {
				// Only the recheck read fails: http_bridge reads the parent again
				// for its token, and that read has to work for any turn.
				gateway.repo.failReads(wsTurnParent, 1)
				require.NoError(t, gateway.turn(conn))
			}
			require.NoError(t, gateway.turn(conn))
			// The binding survives: a new connection returns to the same account.
			require.NoError(t, gateway.turn(gateway.dial()))
			require.Equal(t, slices.Repeat([]string{"key-parent"}, 6), gateway.upstream.servedBy())
		})
		changes := map[string]func(*wsTurnAccountRepo){
			"parent deleted": func(r *wsTurnAccountRepo) { r.remove(wsTurnParent) },
			"parent disabled": func(r *wsTurnAccountRepo) {
				r.update(wsTurnParent, func(a *service.Account) { a.Status = service.StatusDisabled })
			},
		}
		for name, change := range changes {
			t.Run(name, func(t *testing.T) {
				gateway, conn := start(t)
				change(gateway.repo)
				require.Equal(t, coderws.StatusTryAgainLater, coderws.CloseStatus(gateway.turn(conn)))
				require.NoError(t, gateway.turn(gateway.dial()))
				require.Equal(t, []string{"key-parent", "key-parent", "key-b"}, gateway.upstream.servedBy())
			})
		}
	})
}

// Composite groups resolve the public model to another upstream model. The
// recheck has to use that model: the public one is unknown to the account.
func TestOpenAIResponsesWebSocket_CompositeGroupRechecksRoutedModel(t *testing.T) {
	route := &service.CompositeModelRoute{
		GroupID: wsTurnGroupID, PublicModel: "public-alias", MatchType: service.CompositeRouteMatchExact,
		TargetPlatform: service.PlatformOpenAI, Endpoint: service.CompositeRouteEndpointResponses,
		UpstreamModel: wsTurnModel, Enabled: true,
	}
	changes := map[string]func(*service.Account){
		"removed from group": func(a *service.Account) { a.GroupIDs = []int64{30} },
		"model rate limited": func(a *service.Account) { a.Extra = wsTurnModelRateLimited(a.Extra, wsTurnModel) },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			forEachWSTurnMode(t, func(t *testing.T, mode string) {
				gateway := startWSTurnGatewayForGroup(t, mode, route)
				gateway.model = route.PublicModel
				gateway.repo.update(wsTurnAccountA, func(a *service.Account) {
					a.Credentials["model_mapping"] = map[string]any{wsTurnModel: wsTurnModel}
				})
				conn := gateway.dial()
				for range 3 {
					require.NoError(t, gateway.turn(conn))
				}
				gateway.repo.update(wsTurnAccountA, change)
				require.Equal(t, coderws.StatusTryAgainLater, coderws.CloseStatus(gateway.turn(conn)))
				require.NoError(t, gateway.turn(gateway.dial()))
				require.Equal(t, []string{"key-a", "key-a", "key-a", "key-b"}, gateway.upstream.servedBy())
			})
		})
	}
}

func wsTurnModelRateLimited(extra map[string]any, model string) map[string]any {
	limited := map[string]any{"model_rate_limits": map[string]any{
		model: map[string]any{"rate_limit_reset_at": time.Now().Add(time.Hour).Format(time.RFC3339)},
	}}
	for key, value := range extra {
		limited[key] = value
	}
	return limited
}
