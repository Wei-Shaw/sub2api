//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type failingPassthroughDialer struct {
	statusCode int
	headers    http.Header
	err        error
}

func (d failingPassthroughDialer) Dial(context.Context, string, http.Header, string) (openAIWSClientConn, int, http.Header, error) {
	return nil, d.statusCode, d.headers, d.err
}

type wsDialFailoverTestAccountRepo struct {
	AccountRepository
	setErrorCalls       int
	setOverloadedCalls  int
	setTempUnschedCalls int
	setRateLimitedCalls int
	lastRateLimitReset  time.Time
}

func (r *wsDialFailoverTestAccountRepo) SetError(context.Context, int64, string) error {
	r.setErrorCalls++
	return nil
}

func (r *wsDialFailoverTestAccountRepo) SetOverloaded(context.Context, int64, time.Time) error {
	r.setOverloadedCalls++
	return nil
}

func (r *wsDialFailoverTestAccountRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	r.setTempUnschedCalls++
	return nil
}

func (r *wsDialFailoverTestAccountRepo) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	r.setRateLimitedCalls++
	r.lastRateLimitReset = resetAt
	return nil
}

func (r *wsDialFailoverTestAccountRepo) UpdateExtra(context.Context, int64, map[string]any) error {
	return nil
}

func (r *wsDialFailoverTestAccountRepo) SetModelRateLimit(context.Context, int64, string, time.Time, ...string) error {
	return nil
}

func TestHandleOpenAIWSIngressDialFailure_CrossAccountFailoverMatrix(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newTestSvc := func() (*OpenAIGatewayService, *wsDialFailoverTestAccountRepo) {
		repo := &wsDialFailoverTestAccountRepo{}
		return &OpenAIGatewayService{
			cfg:              &config.Config{},
			accountRepo:      repo,
			rateLimitService: NewRateLimitService(repo, nil, &config.Config{}, nil, nil),
		}, repo
	}
	newGinCtx := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		return c
	}

	failoverCases := []struct {
		name           string
		err            error
		expectedStatus int
	}{
		{
			name: "http_502_bad_gateway",
			err: &openAIWSDialError{
				StatusCode:      http.StatusBadGateway,
				ResponseHeaders: http.Header{"X-Request-Id": []string{"req-502"}},
				ResponseBody:    []byte(`{"error":{"message":"bad gateway"}}`),
				Err:             errors.New("handshake status 502"),
			},
			expectedStatus: http.StatusBadGateway,
		},
		{
			name: "http_503_service_unavailable",
			err: &openAIWSDialError{
				StatusCode:   http.StatusServiceUnavailable,
				ResponseBody: []byte(`{"error":{"message":"unavailable"}}`),
				Err:          errors.New("handshake status 503"),
			},
			expectedStatus: http.StatusServiceUnavailable,
		},
		{
			name: "http_529_overloaded",
			err: &openAIWSDialError{
				StatusCode:   529,
				ResponseBody: []byte(`{"error":{"message":"overloaded"}}`),
				Err:          errors.New("handshake status 529"),
			},
			expectedStatus: 529,
		},
		{
			name: "http_401_unauthorized",
			err: &openAIWSDialError{
				StatusCode:   http.StatusUnauthorized,
				ResponseBody: []byte(`{"error":{"message":"invalid api key"}}`),
				Err:          errors.New("handshake status 401"),
			},
			expectedStatus: http.StatusUnauthorized,
		},
		{
			name: "http_403_forbidden",
			err: &openAIWSDialError{
				StatusCode:   http.StatusForbidden,
				ResponseBody: []byte(`{"error":{"message":"forbidden"}}`),
				Err:          errors.New("handshake status 403"),
			},
			expectedStatus: http.StatusForbidden,
		},
		{
			name: "http_404_ws_endpoint_not_found",
			err: &openAIWSDialError{
				StatusCode: http.StatusNotFound,
				Err:        errors.New("handshake status 404"),
			},
			expectedStatus: http.StatusNotFound,
		},
		{
			name: "http_405_method_not_allowed",
			err: &openAIWSDialError{
				StatusCode: http.StatusMethodNotAllowed,
				Err:        errors.New("handshake status 405"),
			},
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name: "http_426_upgrade_required",
			err: &openAIWSDialError{
				StatusCode: http.StatusUpgradeRequired,
				Err:        errors.New("handshake status 426"),
			},
			expectedStatus: http.StatusUpgradeRequired,
		},
		{
			name: "http_501_not_implemented",
			err: &openAIWSDialError{
				StatusCode: http.StatusNotImplemented,
				Err:        errors.New("handshake status 501"),
			},
			expectedStatus: http.StatusNotImplemented,
		},
		{
			name: "network_connection_refused",
			err: &openAIWSDialError{
				StatusCode: 0,
				Err:        syscall.ECONNREFUSED,
			},
			expectedStatus: http.StatusBadGateway,
		},
		{
			name: "dial_timeout_with_live_client_ctx",
			err: &openAIWSDialError{
				StatusCode: 0,
				Err:        context.DeadlineExceeded,
			},
			expectedStatus: http.StatusBadGateway,
		},
	}

	for _, tc := range failoverCases {
		t.Run("turn1_failover/"+tc.name, func(t *testing.T) {
			svc, repo := newTestSvc()
			c := newGinCtx()
			account := &Account{ID: 7101, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

			mapped, handled := svc.handleOpenAIWSIngressDialFailure(context.Background(), c, account, "gpt-5.4", tc.err, true, true)
			require.True(t, handled)
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, mapped, &failoverErr)
			require.Equal(t, tc.expectedStatus, failoverErr.StatusCode)

			events, ok := c.Get(OpsUpstreamErrorsKey)
			require.True(t, ok, "dial failover must record an Ops upstream error event")
			require.NotEmpty(t, events)
			if tc.expectedStatus == http.StatusUnauthorized || tc.expectedStatus == http.StatusForbidden {
				require.Equal(t, 1, repo.setErrorCalls, "401/403 dial failure must trigger account auth error handling")
			}
			if isOpenAIWSDialUnsupportedStatus(tc.expectedStatus) {
				require.Zero(t, repo.setErrorCalls, "WS-unsupported handshake status must not disable the account for HTTP traffic")
			}
		})
	}

	t.Run("5xx_dial_increments_transient_streak_only_once", func(t *testing.T) {
		svc, _ := newTestSvc()
		c := newGinCtx()
		account := &Account{ID: 7102, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		dialErr := &openAIWSDialError{
			StatusCode:   http.StatusBadGateway,
			ResponseBody: []byte(`{"error":{"message":"bad gateway"}}`),
			Err:          errors.New("handshake status 502"),
		}

		// One 502 dial failure must leave streak at 1 (not blocked yet; threshold is streak >= 2).
		mapped, handled := svc.handleOpenAIWSIngressDialFailure(context.Background(), c, account, "gpt-5.4", dialErr, true, true)
		require.True(t, handled)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, mapped, &failoverErr)
		require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.4"),
			"single 502 dial failure must not double-count into an immediate streak-2 cooldown")
	})

	t.Run("client_canceled_does_not_failover_or_record_ops_error", func(t *testing.T) {
		svc, _ := newTestSvc()
		c := newGinCtx()
		account := &Account{ID: 7103, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		dialErr := &openAIWSDialError{StatusCode: 0, Err: context.Canceled}
		mapped, handled := svc.handleOpenAIWSIngressDialFailure(ctx, c, account, "gpt-5.4", dialErr, true, true)
		require.True(t, handled)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(mapped, &failoverErr))
		require.ErrorIs(t, mapped, context.Canceled)
		_, hasOpsErr := c.Get(OpsUpstreamErrorsKey)
		require.False(t, hasOpsErr)
	})

	t.Run("http_400_bad_request_does_not_failover", func(t *testing.T) {
		svc, _ := newTestSvc()
		c := newGinCtx()
		account := &Account{ID: 7104, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		dialErr := &openAIWSDialError{
			StatusCode:   http.StatusBadRequest,
			ResponseBody: []byte(`{"error":{"message":"invalid header"}}`),
			Err:          errors.New("handshake status 400"),
		}
		_, handled := svc.handleOpenAIWSIngressDialFailure(context.Background(), c, account, "gpt-5.4", dialErr, true, true)
		require.False(t, handled, "non-retryable 400 must fall through to client policy violation instead of failover")
	})

	t.Run("turn2_does_not_cross_account_failover_on_5xx_or_426_or_timeout", func(t *testing.T) {
		svc, _ := newTestSvc()
		account := &Account{ID: 7105, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

		_, handled502 := svc.handleOpenAIWSIngressDialFailure(
			context.Background(), newGinCtx(), account, "gpt-5.4",
			&openAIWSDialError{StatusCode: http.StatusBadGateway, Err: errors.New("502")},
			false, false,
		)
		require.False(t, handled502)

		_, handled426 := svc.handleOpenAIWSIngressDialFailure(
			context.Background(), newGinCtx(), account, "gpt-5.4",
			&openAIWSDialError{StatusCode: http.StatusUpgradeRequired, Err: errors.New("426")},
			false, false,
		)
		require.False(t, handled426)

		mappedAuth, handledAuth := svc.handleOpenAIWSIngressDialFailure(
			context.Background(), newGinCtx(), account, "gpt-5.4",
			&openAIWSDialError{StatusCode: http.StatusUnauthorized, Err: errors.New("401")},
			false, false,
		)
		require.True(t, handledAuth)
		var closeErr *OpenAIWSClientCloseError
		require.ErrorAs(t, mappedAuth, &closeErr)
		require.Equal(t, coderws.StatusPolicyViolation, closeErr.StatusCode())

		mappedTimeout, handledTimeout := svc.handleOpenAIWSIngressDialFailure(
			context.Background(), newGinCtx(), account, "gpt-5.4",
			context.DeadlineExceeded,
			false, false,
		)
		require.True(t, handledTimeout)
		require.ErrorAs(t, mappedTimeout, &closeErr)
		require.Equal(t, coderws.StatusTryAgainLater, closeErr.StatusCode())
	})

	t.Run("http_429_dial_preserves_real_handshake_headers_even_with_json_body", func(t *testing.T) {
		svc, repo := newTestSvc()
		c := newGinCtx()
		account := &Account{ID: 7107, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		dialErr := &openAIWSDialError{
			StatusCode: http.StatusTooManyRequests,
			ResponseHeaders: http.Header{
				"X-Codex-Primary-Used-Percent":        []string{"100"},
				"X-Codex-Primary-Reset-After-Seconds": []string{"120"},
				"X-Codex-Primary-Window-Minutes":      []string{"300"},
			},
			ResponseBody: []byte(`{"error":{"type":"rate_limit_error","message":"rate limit exceeded"}}`),
			Err:          errors.New("handshake status 429"),
		}

		mapped, handled := svc.handleOpenAIWSIngressDialFailure(context.Background(), c, account, "gpt-5.4", dialErr, true, true)
		require.True(t, handled)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, mapped, &failoverErr)
		require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
		require.Equal(t, 1, repo.setRateLimitedCalls, "429 dial with JSON body must preserve x-codex-* headers for SetRateLimited")
		require.InDelta(t, 120, time.Until(repo.lastRateLimitReset).Seconds(), 5)
	})

	t.Run("non_dial_pool_queue_timeout_and_headers_error_do_not_enter_transport_failover", func(t *testing.T) {
		svc, repo := newTestSvc()
		c := newGinCtx()
		account := &Account{ID: 7108, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

		// Bare context.DeadlineExceeded from pool.Acquire queue wait (not wrapped in *openAIWSDialError).
		mappedTimeout, handledTimeout := svc.handleOpenAIWSIngressDialFailure(
			context.Background(), c, account, "gpt-5.4", context.DeadlineExceeded, true, false,
		)
		require.True(t, handledTimeout)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(mappedTimeout, &failoverErr), "local pool queue wait timeout must not become a 502 transport failover")
		var closeErr *OpenAIWSClientCloseError
		require.ErrorAs(t, mappedTimeout, &closeErr)
		require.Equal(t, coderws.StatusTryAgainLater, closeErr.StatusCode())
		_, hasOpsErr := c.Get(OpsUpstreamErrorsKey)
		require.False(t, hasOpsErr, "local pool busyness must not record a fake Ops upstream request_error")

		// Non-dial error from HeadersFactory containing "authentication failed" must not temp-unschedule account.
		mappedHdr, handledHdr := svc.handleOpenAIWSIngressDialFailure(
			context.Background(), newGinCtx(), account, "gpt-5.4", errors.New("authentication failed"), true, false,
		)
		require.False(t, handledHdr)
		require.EqualError(t, mappedHdr, "authentication failed")
		require.Zero(t, repo.setTempUnschedCalls)
	})

	t.Run("http_501_ws_unsupported_does_not_trip_apikey_health_breaker", func(t *testing.T) {
		_, _, eligible501 := classifyOpenAIAPIKeyHealthFailure(&UpstreamFailoverError{StatusCode: http.StatusNotImplemented})
		require.False(t, eligible501, "501 Not Implemented must not trip API key HTTP health breaker")

		_, _, eligible502 := classifyOpenAIAPIKeyHealthFailure(&UpstreamFailoverError{StatusCode: http.StatusBadGateway})
		require.True(t, eligible502, "502 Bad Gateway must remain eligible for API key health breaker")
	})

	t.Run("pool_local_errors_keep_client_close_semantics", func(t *testing.T) {
		svc, _ := newTestSvc()
		account := &Account{ID: 7106, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

		mappedPref, handledPref := svc.handleOpenAIWSIngressDialFailure(
			context.Background(), newGinCtx(), account, "gpt-5.4",
			errOpenAIWSPreferredConnUnavailable, true, false,
		)
		require.True(t, handledPref)
		var closeErr *OpenAIWSClientCloseError
		require.ErrorAs(t, mappedPref, &closeErr)
		require.Equal(t, coderws.StatusPolicyViolation, closeErr.StatusCode())

		mappedQueue, handledQueue := svc.handleOpenAIWSIngressDialFailure(
			context.Background(), newGinCtx(), account, "gpt-5.4",
			errOpenAIWSConnQueueFull, true, false,
		)
		require.True(t, handledQueue)
		require.ErrorAs(t, mappedQueue, &closeErr)
		require.Equal(t, coderws.StatusTryAgainLater, closeErr.StatusCode())
	})
}

func TestProxyResponsesWebSocketV2Passthrough_DialFailureTriggersFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := newSchedulerTestOpenAIWSV2Config()
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	account := &Account{
		ID:          7110,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"base_url": "https://upstream.example.com/v1"},
		Extra: map[string]any{
			"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModePassthrough,
		},
	}

	svc := &OpenAIGatewayService{
		cfg:                       cfg,
		openaiWSPassthroughDialer: failingPassthroughDialer{statusCode: http.StatusUpgradeRequired, err: errors.New("426 upgrade required")},
		rateLimitService:          NewRateLimitService(transientCooldownAccountRepo{}, nil, cfg, nil, nil),
	}

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	firstMsg := []byte(`{"type":"response.create","model":"gpt-5.4","input":"hello"}`)

	err := svc.proxyResponsesWebSocketV2Passthrough(
		context.Background(), c, new(coderws.Conn), account, "sk-test", firstMsg, nil,
		OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2, Reason: "ws_v2_mode_passthrough"},
	)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusUpgradeRequired, failoverErr.StatusCode)
}
