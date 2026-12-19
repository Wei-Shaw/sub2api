//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Forwarding paths build the upstream request on a detached context whose Done is nil; the
// caller still has to leave when the original client context ends.
func TestOpenAIOAuth401CallerLeavesWhenDetachedClientCancels(t *testing.T) {
	account := oauth401Account(1)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{oauth401UnauthorizedResponse("A")}}
	fixture := newOAuth401Fixture(t, upstream, nil, account)
	entered := make(chan struct{})
	fixture.executor.onRefresh = func() { close(entered) }
	fixture.executor.release = make(chan struct{})
	var released sync.Once
	release := func() { released.Do(func() { close(fixture.executor.release) }) }
	t.Cleanup(release)

	clientCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		resp *http.Response
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		resp, err := fixture.sendCtx(t, pkghttputil.DetachUpstreamContext(clientCtx), account, "A")
		done <- outcome{resp, err}
	}()
	awaitOAuth401(t, entered, "the refresh to start")
	cancel()

	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, http.StatusUnauthorized, got.resp.StatusCode)
		readOAuth401Body(t, got.resp)
	case <-time.After(5 * time.Second):
		t.Fatal("the caller kept waiting for the refresh after the client left")
	}
	// The refresh still persists the rotation after the client left.
	release()
	require.Eventually(t, func() bool { return fixture.repo.token() == "B" }, 5*time.Second, 10*time.Millisecond)
}

// A token another worker stored is resent without a refresh here, so nothing else drops the
// cached token that still holds the rejected one.
func TestOpenAIOAuth401ReplacedTokenDropsCachedToken(t *testing.T) {
	resendsB := func(t *testing.T, upstream *httpUpstreamRecorder, fixture *oauth401Fixture) {
		t.Helper()
		resp, err := fixture.send(t, fixture.repo.snapshot(), "A")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		readOAuth401Body(t, resp)
		require.Len(t, upstream.requests, 2)
		require.Equal(t, "Bearer B", upstream.requests[1].Header.Get("Authorization"))
		require.Equal(t, 0, fixture.executor.refreshCalls)
	}
	responses := func() []*http.Response {
		return []*http.Response{oauth401UnauthorizedResponse("A"), oauth401Response(http.StatusOK, oauth401OKBody)}
	}

	t.Run("stored token already replaced", func(t *testing.T) {
		account := oauth401Account(1)
		account.Credentials["access_token"] = "B"
		cache := &refreshAPICacheStub{lockResult: true}
		upstream := &httpUpstreamRecorder{responses: responses()}
		fixture := newOAuth401Fixture(t, upstream, cache, account)
		fixture.provider.tokenCache = cache

		resendsB(t, upstream, fixture)
		require.Equal(t, 1, cache.deleteCalls)
		require.Equal(t, OpenAITokenCacheKey(account), cache.deleteKey)
	})

	t.Run("token persisted while another worker holds the lock", func(t *testing.T) {
		account := oauth401Account(1)
		cache := &oauth401LockCache{}
		cache.held.Store(true)
		upstream := &httpUpstreamRecorder{responses: responses()}
		fixture := newOAuth401Fixture(t, upstream, cache, account)
		fixture.provider.tokenCache = cache
		var armed atomic.Bool
		var reads atomic.Int32
		cache.onAcquire = func() { armed.Store(true) }
		fixture.repo.onGetByID = func() {
			if armed.Load() && reads.Add(1) == 2 {
				fixture.repo.setToken("B")
			}
		}

		resendsB(t, upstream, fixture)
		require.Equal(t, 1, cache.deleteCalls)
		require.Equal(t, OpenAITokenCacheKey(account), cache.deleteKey)
	})
}

// A body that cannot be replayed after the refresh leaves the client with the original 401;
// the refresh itself is not lost.
func TestOpenAIOAuth401ResendBodyReplayFails(t *testing.T) {
	account := oauth401Account(1)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{oauth401UnauthorizedResponse("A")}}
	fixture := newOAuth401Fixture(t, upstream, nil, account)
	req := oauth401Request(t, context.Background(), "A", oauth401RequestBody)
	req.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("replay failed") }

	resp, err := fixture.svc.doOpenAIUpstream(req, "", account)
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	require.Contains(t, readOAuth401Body(t, resp), `"rejected":"A"`)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, 1, fixture.executor.refreshCalls)
	require.Equal(t, "B", fixture.repo.token())
}

// oauth401ResendErrorUpstream rejects the old token with 401 and fails the connection for
// the replacement.
type oauth401ResendErrorUpstream struct {
	first  *http.Response
	bodies [][]byte
}

func (u *oauth401ResendErrorUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	u.bodies = append(u.bodies, body)
	if req.Header.Get("Authorization") == "Bearer A" {
		u.first = oauth401UnauthorizedResponse("A")
		return u.first, nil
	}
	return nil, errors.New("dial tcp 104.18.0.1:443: connection refused")
}

func (u *oauth401ResendErrorUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

// A failure of the resend itself reaches the caller as a transport error, with the body replayed
// and the rejected response released.
func TestOpenAIOAuth401ResendTransportError(t *testing.T) {
	account := oauth401Account(1)
	upstream := &oauth401ResendErrorUpstream{}
	fixture := newOAuth401Fixture(t, upstream, nil, account)

	resp, err := fixture.send(t, account, "A")
	require.ErrorContains(t, err, "connection refused")
	require.Nil(t, resp)
	require.Equal(t, [][]byte{[]byte(oauth401RequestBody), []byte(oauth401RequestBody)}, upstream.bodies)
	rest, readErr := io.ReadAll(upstream.first.Body)
	require.NoError(t, readErr)
	require.Empty(t, rest, "the rejected response was drained")
	require.Equal(t, "B", fixture.repo.token())
}

// Whatever the refresh led to, a 401 that reaches Forward goes through the existing 401
// handling once: the client-side failover carries the last response and the account is cooled
// down exactly once.
func TestOpenAIOAuth401ForwardKeepsExistingHandling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	expired := func(rejected string) *http.Response {
		return oauth401Response(http.StatusUnauthorized, `{"error":{"message":"Provided authentication token is expired.","code":"token_expired","rejected":"`+rejected+`"}}`)
	}
	cases := []struct {
		name         string
		responses    []*http.Response
		executorErr  error
		wantRequests int
		wantBody     string
		wantRefresh  int
	}{
		{name: "second attempt unauthorized", responses: []*http.Response{expired("A"), expired("B")}, wantRequests: 2, wantBody: `"rejected":"B"`, wantRefresh: 1},
		{name: "refresh failed", responses: []*http.Response{expired("A")}, executorErr: errors.New("dial tcp 1.2.3.4:443: i/o timeout"), wantRequests: 1, wantBody: `"rejected":"A"`, wantRefresh: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := oauth401Account(1)
			upstream := &httpUpstreamRecorder{responses: tc.responses}
			fixture := newOAuth401Fixture(t, upstream, nil, account)
			fixture.executor.err = tc.executorErr
			fixture.svc.cfg = &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
			fixture.svc.rateLimitService = NewRateLimitService(fixture.repo, nil, fixture.svc.cfg, nil, nil)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			body := []byte(`{"model":"gpt-5.5","input":"hello","stream":false}`)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")

			_, err := fixture.svc.Forward(context.Background(), c, account, body)
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, http.StatusUnauthorized, failoverErr.StatusCode)
			require.Contains(t, string(failoverErr.ResponseBody), tc.wantBody)
			require.Len(t, upstream.requests, tc.wantRequests)
			require.Equal(t, tc.wantRefresh, fixture.executor.refreshCalls)
			require.Equal(t, []int64{1}, fixture.repo.cooldowns)
		})
	}
}

// The lock requirement only changes the 401 path: without the marker a lock backend error
// still degrades to the unlocked refresh in the same API.
func TestOpenAIOAuth401LockRequiredMarker(t *testing.T) {
	lockErr := &oauth401LockCache{refreshAPICacheStub: refreshAPICacheStub{lockErr: errors.New("redis: connection refused")}}
	for _, tc := range []struct {
		name     string
		ctx      context.Context
		degrades bool
	}{
		{name: "marked returns the lock error", ctx: withOAuthRefreshLockRequired(context.Background())},
		{name: "unmarked still degrades", ctx: context.Background(), degrades: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newOAuth401Fixture(t, &oauth401AlwaysUpstream{}, lockErr, oauth401Account(1))
			fixture.executor.needsRefresh = true
			result, err := fixture.svc.openAITokenProvider.refreshAPI.RefreshIfNeeded(tc.ctx, fixture.repo.snapshot(), fixture.executor, 0)
			if !tc.degrades {
				require.Nil(t, result)
				require.ErrorIs(t, err, errOAuthRefreshLockUnavailable)
				require.Equal(t, 0, fixture.executor.refreshCalls)
				require.Equal(t, "A", fixture.repo.token())
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.True(t, result.Refreshed)
			require.Equal(t, 1, fixture.executor.refreshCalls)
			require.Equal(t, "B", fixture.repo.token())
		})
	}
}

// After a 401 was fixed by a replacement token, the later turns of the same WebSocket HTTP
// bridge session go out with that token instead of meeting the same 401 again.
func TestOpenAIOAuth401WSBridgeKeepsReplacedTokenForLaterTurns(t *testing.T) {
	gin.SetMode(gin.TestMode)
	completed := func() *http.Response {
		return oauth401Response(http.StatusOK, `data: {"type":"response.completed","response":{"id":"resp_1","model":"gpt-5.5","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`+"\n\n")
	}
	account := oauth401Account(1)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{oauth401UnauthorizedResponse("A"), completed(), completed()}}
	fixture := newOAuth401Fixture(t, upstream, nil, account)
	fixture.svc.cfg = &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	payload := []byte(`{"type":"response.create","model":"gpt-5.5","stream":true,"input":"hi"}`)

	for turn := 1; turn <= 2; turn++ {
		// The ingress hands every turn the token it read when the session started.
		_, err := fixture.svc.proxyOpenAIWSHTTPBridgeTurn(
			context.Background(), c, account, "A", payload, len(payload),
			"gpt-5.5", "", "", "", "", turn,
			nil,
			func([]byte) error { return nil },
		)
		require.NoError(t, err)
	}

	require.Len(t, upstream.requests, 3)
	require.Equal(t, "Bearer A", upstream.requests[0].Header.Get("Authorization"))
	require.Equal(t, "Bearer B", upstream.requests[1].Header.Get("Authorization"))
	require.Equal(t, "Bearer B", upstream.requests[2].Header.Get("Authorization"))
	require.Equal(t, 1, fixture.executor.refreshCalls)
}
