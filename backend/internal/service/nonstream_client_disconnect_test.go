package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// attemptDrainingUpstream 模拟生产 transport（repository.doUpstreamRequest）的上游生命周期：
// 每次尝试用 NewUpstreamAttemptContext 派生 attempt context，再发往本地测试服务器。
type attemptDrainingUpstream struct {
	target       *url.URL
	defaultDrain time.Duration
}

func (u *attemptDrainingUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	ctx, cancel := pkghttputil.NewUpstreamAttemptContext(req.Context(), u.defaultDrain)
	out := req.Clone(ctx)
	out.URL.Scheme = u.target.Scheme
	out.URL.Host = u.target.Host
	out.Host = ""
	out.RequestURI = ""
	resp, err := http.DefaultClient.Do(out)
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

func (u *attemptDrainingUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

type cancelOnCloseReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (b *cancelOnCloseReadCloser) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.cancel)
	return err
}

// blockingAnthropicUpstream 在收到请求后阻塞，直到测试放行或请求被取消。
type blockingAnthropicUpstream struct {
	server   *httptest.Server
	received chan struct{}
	release  chan struct{}
	canceled chan struct{}
}

const nonStreamDrainUpstreamJSON = `{"id":"msg_drain","type":"message","model":"claude-3-5-sonnet-latest","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":120,"output_tokens":34,"cache_read_input_tokens":5}}`

func newBlockingAnthropicUpstream(t *testing.T) *blockingAnthropicUpstream {
	t.Helper()
	u := &blockingAnthropicUpstream{
		received: make(chan struct{}),
		release:  make(chan struct{}),
		canceled: make(chan struct{}),
	}
	var receivedOnce, canceledOnce sync.Once
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		receivedOnce.Do(func() { close(u.received) })
		select {
		case <-u.release:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("x-request-id", "rid-drain")
			_, _ = io.WriteString(w, nonStreamDrainUpstreamJSON)
		case <-r.Context().Done():
			canceledOnce.Do(func() { close(u.canceled) })
		}
	}))
	t.Cleanup(u.server.Close)
	return u
}

func (u *blockingAnthropicUpstream) httpUpstream(t *testing.T) *attemptDrainingUpstream {
	t.Helper()
	target, err := url.Parse(u.server.URL)
	require.NoError(t, err)
	// 生产默认的流式存活时间；非流式开启续跑后应使用自己的上限而不是它。
	return &attemptDrainingUpstream{target: target, defaultDrain: 30 * time.Second}
}

type forwardOutcome struct {
	result *ForwardResult
	err    error
}

func startNonStreamPassthroughForward(t *testing.T, upstream *blockingAnthropicUpstream, clientCtx context.Context) (<-chan forwardOutcome, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(clientCtx)

	svc := &GatewayService{
		cfg:              &config.Config{},
		httpUpstream:     upstream.httpUpstream(t),
		rateLimitService: &RateLimitService{},
	}
	body := []byte(`{"model":"claude-3-5-sonnet-latest","stream":false,"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`)
	done := make(chan forwardOutcome, 1)
	go func() {
		result, err := svc.forwardAnthropicAPIKeyPassthrough(clientCtx, c, newAnthropicAPIKeyAccountForTest(), body, "claude-3-5-sonnet-latest", "claude-3-5-sonnet-latest", false, time.Now())
		done <- forwardOutcome{result: result, err: err}
	}()
	return done, rec
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitOutcome(t *testing.T, ch <-chan forwardOutcome) forwardOutcome {
	t.Helper()
	select {
	case out := <-ch:
		return out
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Forward to return")
		return forwardOutcome{}
	}
}

func TestNonStreamDisconnectDrain_ClientCancelKeepsUpstreamAndReturnsUsage(t *testing.T) {
	upstream := newBlockingAnthropicUpstream(t)
	clientCtx, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()
	drainCtx, drain := WithNonStreamDisconnectDrain(clientCtx, 5*time.Second)
	require.NotNil(t, drain)
	defer drain.Stop()

	done, _ := startNonStreamPassthroughForward(t, upstream, drainCtx)
	waitClosed(t, upstream.received, "upstream request")

	cancelClient()
	// 客户端已断开：上游请求不能跟着被取消。
	select {
	case <-upstream.canceled:
		t.Fatal("upstream request was cancelled after the client disconnected")
	case out := <-done:
		t.Fatalf("Forward returned before upstream finished: result=%v err=%v", out.result, out.err)
	case <-time.After(300 * time.Millisecond):
	}
	disconnectedAt, ok := drain.DisconnectedAt()
	require.True(t, ok)

	close(upstream.release)
	out := waitOutcome(t, done)
	require.NoError(t, out.err)
	require.NotNil(t, out.result)
	require.Equal(t, 120, out.result.Usage.InputTokens)
	require.Equal(t, 34, out.result.Usage.OutputTokens)
	require.Equal(t, 5, out.result.Usage.CacheReadInputTokens)
	require.Equal(t, "rid-drain", out.result.RequestID)
	require.False(t, out.result.Stream)
	require.GreaterOrEqual(t, time.Since(disconnectedAt), 300*time.Millisecond)
}

func TestNonStreamDisconnectDrain_DisabledCancelsUpstreamWithClient(t *testing.T) {
	upstream := newBlockingAnthropicUpstream(t)
	clientCtx, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()

	// 未开启续跑（如 OpenAI 网关入口或配置为 0）：保持原行为，客户端断开即取消上游。
	done, _ := startNonStreamPassthroughForward(t, upstream, clientCtx)
	waitClosed(t, upstream.received, "upstream request")

	cancelClient()
	waitClosed(t, upstream.canceled, "upstream cancellation")
	out := waitOutcome(t, done)
	require.Error(t, out.err)
	require.Nil(t, out.result)
}

func TestNonStreamDisconnectDrain_TimeoutCancelsUpstream(t *testing.T) {
	upstream := newBlockingAnthropicUpstream(t)
	clientCtx, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()
	const drainTimeout = 400 * time.Millisecond
	drainCtx, drain := WithNonStreamDisconnectDrain(clientCtx, drainTimeout)
	require.NotNil(t, drain)
	defer drain.Stop()

	done, _ := startNonStreamPassthroughForward(t, upstream, drainCtx)
	waitClosed(t, upstream.received, "upstream request")

	cancelledAt := time.Now()
	cancelClient()
	// 上游一直不返回：超过后台等待上限后上游请求被取消（而不是沿用 30s 的流式默认值）。
	waitClosed(t, upstream.canceled, "upstream cancellation after drain timeout")
	require.GreaterOrEqual(t, time.Since(cancelledAt), drainTimeout)
	require.Less(t, time.Since(cancelledAt), 10*time.Second)
	out := waitOutcome(t, done)
	require.Error(t, out.err)
	require.Nil(t, out.result)
}

func TestDetachStreamUpstreamContext_NonStreamDrainPolicy(t *testing.T) {
	t.Run("non-stream without drain follows client", func(t *testing.T) {
		clientCtx, cancel := context.WithCancel(context.Background())
		upstreamCtx, release := detachStreamUpstreamContext(clientCtx, false)
		defer release()
		cancel()
		require.Error(t, upstreamCtx.Err())
	})

	t.Run("non-stream with drain survives client cancel until its own timeout", func(t *testing.T) {
		clientCtx, cancel := context.WithCancel(context.Background())
		drainCtx, drain := WithNonStreamDisconnectDrain(clientCtx, 200*time.Millisecond)
		defer drain.Stop()
		upstreamCtx, release := detachStreamUpstreamContext(drainCtx, false)
		defer release()
		attemptCtx, releaseAttempt := pkghttputil.NewUpstreamAttemptContext(upstreamCtx, time.Hour)
		defer releaseAttempt()

		cancel()
		require.NoError(t, upstreamCtx.Err())
		require.NoError(t, attemptCtx.Err())
		require.Eventually(t, func() bool { return attemptCtx.Err() != nil }, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("stream keeps the default drain even when a non-stream drain is attached", func(t *testing.T) {
		clientCtx, cancel := context.WithCancel(context.Background())
		drainCtx, drain := WithNonStreamDisconnectDrain(clientCtx, 50*time.Millisecond)
		defer drain.Stop()
		upstreamCtx, release := detachStreamUpstreamContext(drainCtx, true)
		defer release()
		attemptCtx, releaseAttempt := pkghttputil.NewUpstreamAttemptContext(upstreamCtx, time.Hour)
		defer releaseAttempt()

		cancel()
		time.Sleep(300 * time.Millisecond)
		require.NoError(t, attemptCtx.Err(), "stream drain must use the transport default, not the non-stream timeout")
	})
}

func TestWithNonStreamDisconnectDrain_DisabledAndDisconnectTime(t *testing.T) {
	ctx := context.Background()
	got, drain := WithNonStreamDisconnectDrain(ctx, 0)
	require.Nil(t, drain)
	require.Equal(t, ctx, got)
	require.Nil(t, NonStreamDisconnectDrainFromContext(got))

	clientCtx, cancel := context.WithCancel(context.Background())
	drainCtx, drain := WithNonStreamDisconnectDrain(clientCtx, time.Minute)
	require.NotNil(t, drain)
	require.Same(t, drain, NonStreamDisconnectDrainFromContext(drainCtx))
	_, ok := drain.DisconnectedAt()
	require.False(t, ok)
	cancel()
	require.Eventually(t, func() bool { _, ok := drain.DisconnectedAt(); return ok }, time.Second, 5*time.Millisecond)
	drain.Stop()
	drain.Stop() // idempotent
}
