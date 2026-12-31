//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type pingNotifyingResponseWriter struct {
	gin.ResponseWriter
	once   sync.Once
	pinged chan struct{}
}

func newPingNotifyingResponseWriter(base gin.ResponseWriter) *pingNotifyingResponseWriter {
	return &pingNotifyingResponseWriter{
		ResponseWriter: base,
		pinged:         make(chan struct{}),
	}
}

func (w *pingNotifyingResponseWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if strings.Contains(string(p), "event: ping") {
		w.once.Do(func() { close(w.pinged) })
	}
	return n, err
}

func (w *pingNotifyingResponseWriter) WriteString(s string) (int, error) {
	n, err := w.ResponseWriter.WriteString(s)
	if strings.Contains(s, "event: ping") {
		w.once.Do(func() { close(w.pinged) })
	}
	return n, err
}

func newAnthropicPassthroughStreamTestService(repo AccountRepository, keepaliveSec int) *GatewayService {
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			MaxLineSize:             defaultMaxLineSize,
			StreamKeepaliveInterval: keepaliveSec,
			LogUpstreamErrorBody:    true,
		},
	}
	rl := NewRateLimitService(repo, nil, cfg, nil, nil)
	return &GatewayService{
		cfg:              cfg,
		rateLimitService: rl,
	}
}

func newAnthropicPassthroughPoolAccount(id int64, rules ...map[string]any) *Account {
	rawRules := make([]any, 0, len(rules))
	for _, r := range rules {
		rawRules = append(rawRules, r)
	}
	creds := map[string]any{
		"api_key":               "sk-test-key",
		"base_url":              "https://direct.example.com",
		"pool_mode":             true,
		"pool_mode_retry_count": float64(3),
	}
	if len(rawRules) > 0 {
		creds["temp_unschedulable_enabled"] = true
		creds["temp_unschedulable_rules"] = rawRules
	}
	return &Account{
		ID:          id,
		Name:        "anthropic-pool-test",
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: creds,
		Extra: map[string]any{
			"anthropic_passthrough": true,
		},
	}
}

func requireOpsStreamErrorEvents(t *testing.T, c *gin.Context) []*OpsUpstreamErrorEvent {
	t.Helper()
	raw, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	events, ok := raw.([]*OpsUpstreamErrorEvent)
	require.True(t, ok)
	return events
}

func TestAnthropicPassthroughStreamErrorStatus(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    int
	}{
		{
			name:    "explicit_error_status_code",
			payload: `{"type":"error","error":{"status_code":503,"type":"api_error","message":"temporarily unavailable"}}`,
			want:    http.StatusServiceUnavailable,
		},
		{
			name:    "overloaded_error",
			payload: `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			want:    529,
		},
		{
			name:    "rate_limit_concurrency_limit",
			payload: `{"type":"error","error":{"type":"rate_limit_error","code":"gateway_concurrency_limit","message":"Concurrency limit exceeded for account, please retry later"}}`,
			want:    http.StatusTooManyRequests,
		},
		{
			name:    "code_only_concurrency_limit",
			payload: `{"type":"error","error":{"code":"gateway_concurrency_limit","message":"busy"}}`,
			want:    http.StatusTooManyRequests,
		},
		{
			name:    "authentication_error",
			payload: `{"type":"error","error":{"type":"authentication_error","message":"invalid api key"}}`,
			want:    http.StatusUnauthorized,
		},
		{
			name:    "permission_error",
			payload: `{"type":"error","error":{"type":"permission_error","message":"forbidden"}}`,
			want:    http.StatusForbidden,
		},
		{
			name:    "billing_error",
			payload: `{"type":"error","error":{"type":"billing_error","message":"insufficient balance"}}`,
			want:    http.StatusPaymentRequired,
		},
		{
			name:    "not_found_error",
			payload: `{"type":"error","error":{"type":"not_found_error","message":"model not found"}}`,
			want:    http.StatusNotFound,
		},
		{
			name:    "request_too_large",
			payload: `{"type":"error","error":{"type":"request_too_large","message":"too large"}}`,
			want:    http.StatusRequestEntityTooLarge,
		},
		{
			name:    "invalid_request_error",
			payload: `{"type":"error","error":{"type":"invalid_request_error","message":"bad prompt"}}`,
			want:    http.StatusBadRequest,
		},
		{
			name:    "upstream_error_defaults_502",
			payload: `{"type":"error","error":{"type":"upstream_error","message":"Upstream access forbidden, please contact administrator"}}`,
			want:    http.StatusBadGateway,
		},
		{
			name:    "non_json_defaults_502",
			payload: `upstream broken`,
			want:    http.StatusBadGateway,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, anthropicPassthroughStreamErrorStatus([]byte(tc.payload)))
		})
	}
}

func TestAnthropicAPIKeyPassthrough_PreCommitInBandConcurrencyErrorFailsOverAndTriggersModelTempUnsched(t *testing.T) {
	gin.SetMode(gin.TestMode)

	streamPayload := strings.Join([]string{
		"event: error",
		`data: {"type":"error","error":{"type":"rate_limit_error","code":"gateway_concurrency_limit","message":"Concurrency limit exceeded for account, please retry later"}}`,
		"",
		"",
	}, "\n")

	t.Run("unmatched_pool_account_keeps_same_account_retryable", func(t *testing.T) {
		repo := &tempUnschedScopeRepoStub{}
		svc := newAnthropicPassthroughStreamTestService(repo, 0)
		account := newAnthropicPassthroughPoolAccount(253)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type": []string{"text/event-stream"},
				"x-request-id": []string{"req-inband-429-nomatch"},
			},
			Body: io.NopCloser(strings.NewReader(streamPayload)),
		}

		res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
		require.Nil(t, res)
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
		require.True(t, failover.RetryableOnSameAccount)
		require.Empty(t, rec.Body.String())
		require.Empty(t, rec.Header().Get("Content-Type"))
		require.Empty(t, rec.Header().Get("x-request-id"))
		require.False(t, IsResponseCommitted(c))
		require.Zero(t, repo.tempCalls)
		require.Empty(t, repo.modelRateLimitCalls)
		opsErrs := requireOpsStreamErrorEvents(t, c)
		require.Len(t, opsErrs, 1)
		require.Equal(t, "stream_error", opsErrs[0].Kind)
		require.True(t, opsErrs[0].Passthrough)
		require.Equal(t, http.StatusTooManyRequests, opsErrs[0].UpstreamStatusCode)
	})

	t.Run("matched_model_rule_cools_model_and_disables_same_account_retry", func(t *testing.T) {
		repo := &tempUnschedScopeRepoStub{}
		svc := newAnthropicPassthroughStreamTestService(repo, 0)
		account := newAnthropicPassthroughPoolAccount(253, map[string]any{
			"error_code":       float64(http.StatusTooManyRequests),
			"keywords":         []any{"concurrency limit exceeded"},
			"scope":            TempUnschedScopeModel,
			"duration_minutes": float64(3),
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type": []string{"text/event-stream"},
				"x-request-id": []string{"req-inband-429-match"},
			},
			Body: io.NopCloser(strings.NewReader(streamPayload)),
		}

		res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
		require.Nil(t, res)
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
		require.False(t, failover.RetryableOnSameAccount)
		require.Empty(t, rec.Body.String())
		require.Empty(t, rec.Header().Get("Content-Type"))
		require.Empty(t, rec.Header().Get("x-request-id"))
		require.Zero(t, repo.tempCalls)
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, account.ID, repo.modelRateLimitCalls[0].accountID)
		require.Equal(t, "claude-opus-5-5", repo.modelRateLimitCalls[0].scope)
	})
}

func TestAnthropicAPIKeyPassthrough_BareDataErrorWithoutEventLineFailsOverAndTriggers502Rule(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &tempUnschedScopeRepoStub{}
	svc := newAnthropicPassthroughStreamTestService(repo, 0)
	account := newAnthropicPassthroughPoolAccount(253, map[string]any{
		"error_code":       float64(http.StatusBadGateway),
		"keywords":         []any{"upstream access forbidden"},
		"scope":            TempUnschedScopeModel,
		"duration_minutes": float64(3),
	})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			`data: {"error":{"message":"Upstream access forbidden, please contact administrator","type":"upstream_error"},"type":"error"}` + "\n\n",
		)),
	}

	res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-sonnet-5-5")
	require.Nil(t, res)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusBadGateway, failover.StatusCode)
	require.Empty(t, rec.Body.String())
	require.Empty(t, rec.Header().Get("Content-Type"))
	require.Zero(t, repo.tempCalls)
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, "claude-sonnet-5-5", repo.modelRateLimitCalls[0].scope)
}

func TestAnthropicAPIKeyPassthrough_LeadingPingAndCommentsBeforeErrorStillFailOver(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &tempUnschedScopeRepoStub{}
	svc := newAnthropicPassthroughStreamTestService(repo, 0)
	account := newAnthropicPassthroughPoolAccount(253, map[string]any{
		"error_code":       float64(http.StatusTooManyRequests),
		"keywords":         []any{"concurrency limit exceeded"},
		"scope":            TempUnschedScopeModel,
		"duration_minutes": float64(3),
	})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(strings.Join([]string{
			": keepalive",
			"",
			"event: ping",
			`data: {"type":"ping"}`,
			"",
			"event: error",
			`data: {"type":"error","error":{"type":"rate_limit_error","code":"gateway_concurrency_limit","message":"Concurrency limit exceeded for account, please retry later"}}`,
			"",
		}, "\n"))),
	}

	res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
	require.Nil(t, res)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
	require.Empty(t, rec.Body.String())
	require.Empty(t, rec.Header().Get("Content-Type"))
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, "claude-opus-5-5", repo.modelRateLimitCalls[0].scope)
}

func TestAnthropicAPIKeyPassthrough_LeadingPingAndNormalStreamForwardsMidStreamPing(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &tempUnschedScopeRepoStub{}
	svc := newAnthropicPassthroughStreamTestService(repo, 0)
	account := newAnthropicPassthroughPoolAccount(253)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(strings.Join([]string{
			": leading comment",
			"",
			"event: ping",
			`data: {"type":"ping"}`,
			"",
			"event: message_start",
			`data: {"type":"message_start","message":{"usage":{"input_tokens":12}}}`,
			"",
			"event: ping",
			`data: {"type":"ping"}`,
			"",
			"event: message_delta",
			`data: {"type":"message_delta","usage":{"output_tokens":4}}`,
			"",
			"event: message_stop",
			`data: {"type":"message_stop"}`,
			"",
		}, "\n"))),
	}

	res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Equal(t, 12, res.usage.InputTokens)
	require.Equal(t, 4, res.usage.OutputTokens)
	body := rec.Body.String()
	require.NotContains(t, body, ": leading comment")
	require.Equal(t, 1, strings.Count(body, "event: ping"), "mid-stream ping after message_start must be forwarded")
	require.Contains(t, body, "message_stop")
}

func TestAnthropicAPIKeyPassthrough_EventHeaderOverrideDoesNotDropMessageStart(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &tempUnschedScopeRepoStub{}
	svc := newAnthropicPassthroughStreamTestService(repo, 0)
	account := newAnthropicPassthroughPoolAccount(253)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(strings.Join([]string{
			"event: ping",
			"event: message_start",
			`data: {"type":"message_start","message":{"usage":{"input_tokens":15}}}`,
			"",
			"event: message_stop",
			`data: {"type":"message_stop"}`,
			"",
		}, "\n"))),
	}

	res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Equal(t, 15, res.usage.InputTokens)
	require.Contains(t, rec.Body.String(), "message_start")
}

func TestAnthropicAPIKeyPassthrough_ErrorWithoutTrailingBlankLineOnEOFStillFailsOver(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &tempUnschedScopeRepoStub{}
	svc := newAnthropicPassthroughStreamTestService(repo, 0)
	account := newAnthropicPassthroughPoolAccount(253, map[string]any{
		"error_code":       float64(529),
		"keywords":         []any{"overloaded"},
		"scope":            TempUnschedScopeAccount,
		"duration_minutes": float64(3),
	})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"event: error\n" + `data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
		)),
	}

	res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
	require.Nil(t, res)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, 529, failover.StatusCode)
	require.Empty(t, rec.Body.String())
	require.Equal(t, 1, repo.tempCalls)
}

func TestAnthropicAPIKeyPassthrough_MultiLineErrorDataAndReadErrorMidEvent(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("multiline_error_data_json", func(t *testing.T) {
		repo := &tempUnschedScopeRepoStub{}
		svc := newAnthropicPassthroughStreamTestService(repo, 0)
		account := newAnthropicPassthroughPoolAccount(253, map[string]any{
			"error_code":       float64(http.StatusTooManyRequests),
			"keywords":         []any{"concurrency limit exceeded"},
			"scope":            TempUnschedScopeModel,
			"duration_minutes": float64(3),
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(strings.Join([]string{
				"event: error",
				`data: {"type":"error",`,
				`data: "error":{"type":"rate_limit_error","message":"Concurrency limit exceeded"}}`,
				"",
			}, "\n"))),
		}

		res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
		require.Nil(t, res)
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
		require.Len(t, repo.modelRateLimitCalls, 1)
	})

	t.Run("read_error_after_buffered_error_event_still_fails_over", func(t *testing.T) {
		repo := &tempUnschedScopeRepoStub{}
		svc := newAnthropicPassthroughStreamTestService(repo, 0)
		account := newAnthropicPassthroughPoolAccount(253, map[string]any{
			"error_code":       float64(529),
			"keywords":         []any{"overloaded"},
			"scope":            TempUnschedScopeModel,
			"duration_minutes": float64(3),
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: &streamReadCloser{
				payload: []byte("event: error\n" + `data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}` + "\n"),
				err:     io.ErrUnexpectedEOF,
			},
		}

		res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
		require.Nil(t, res)
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.Equal(t, 529, failover.StatusCode)
		require.Len(t, repo.modelRateLimitCalls, 1)
	})
}

func TestAnthropicAPIKeyPassthrough_PostCommitKeepalivePingStillTriggersTempUnschedOnInBandError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &tempUnschedScopeRepoStub{}
	svc := newAnthropicPassthroughStreamTestService(repo, 1)
	account := newAnthropicPassthroughPoolAccount(253, map[string]any{
		"error_code":       float64(http.StatusTooManyRequests),
		"keywords":         []any{"concurrency limit exceeded"},
		"scope":            TempUnschedScopeModel,
		"duration_minutes": float64(3),
	})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	nw := newPingNotifyingResponseWriter(c.Writer)
	c.Writer = nw

	pr, pw := io.Pipe()
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       pr,
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-nw.pinged:
		case <-time.After(5 * time.Second):
		}
		_, _ = pw.Write([]byte(strings.Join([]string{
			"event: error",
			`data: {"type":"error","error":{"type":"rate_limit_error","code":"gateway_concurrency_limit","message":"Concurrency limit exceeded for account, please retry later"}}`,
			"",
			"",
		}, "\n")))
		_ = pw.Close()
	}()

	res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
	_ = pr.Close()
	<-done

	require.NotNil(t, res)
	require.ErrorContains(t, err, "missing terminal event")
	var failover *UpstreamFailoverError
	require.False(t, errors.As(err, &failover), "already-committed stream must not fail over")
	require.True(t, IsResponseCommitted(c), "verbatim forwarded error must mark ResponseCommitted to avoid duplicate 502 frame")
	require.Contains(t, rec.Body.String(), "event: ping\ndata: {\"type\": \"ping\"}\n\n")
	require.Contains(t, rec.Body.String(), "gateway_concurrency_limit")
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, "claude-opus-5-5", repo.modelRateLimitCalls[0].scope)
	opsErrs := requireOpsStreamErrorEvents(t, c)
	require.Len(t, opsErrs, 1)
	require.Equal(t, http.StatusTooManyRequests, opsErrs[0].UpstreamStatusCode)
}

func TestAnthropicAPIKeyPassthrough_PostCommitAfterMessageStartErrorStillTriggersTempUnsched(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &tempUnschedScopeRepoStub{}
	svc := newAnthropicPassthroughStreamTestService(repo, 0)
	account := newAnthropicPassthroughPoolAccount(253, map[string]any{
		"error_code":       float64(http.StatusBadGateway),
		"keywords":         []any{"upstream access forbidden"},
		"scope":            TempUnschedScopeModel,
		"duration_minutes": float64(3),
	})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(strings.Join([]string{
			`data: {"type":"message_start","message":{"usage":{"input_tokens":17}}}`,
			"",
			`data: {"type":"error","error":{"type":"upstream_error","message":"Upstream access forbidden, please contact administrator"}}`,
			"",
		}, "\n"))),
	}

	res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
	require.NotNil(t, res)
	require.ErrorContains(t, err, "missing terminal event")
	require.True(t, IsResponseCommitted(c))
	require.Equal(t, 17, res.usage.InputTokens)
	require.Contains(t, rec.Body.String(), "message_start")
	require.Contains(t, rec.Body.String(), "Upstream access forbidden")
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, "claude-opus-5-5", repo.modelRateLimitCalls[0].scope)
	opsErrs := requireOpsStreamErrorEvents(t, c)
	require.Len(t, opsErrs, 1)
	require.Equal(t, http.StatusBadGateway, opsErrs[0].UpstreamStatusCode)
}

func TestAnthropicAPIKeyPassthrough_InvalidRequest400ErrorDoesNotFailOver(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("no_rule_passthrough_verbatim", func(t *testing.T) {
		repo := &tempUnschedScopeRepoStub{}
		svc := newAnthropicPassthroughStreamTestService(repo, 0)
		account := newAnthropicPassthroughPoolAccount(253)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(
				"event: error\n" + `data: {"type":"error","error":{"type":"invalid_request_error","message":"invalid prompt"}}` + "\n\n",
			)),
		}

		res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
		require.NotNil(t, res)
		require.ErrorContains(t, err, "missing terminal event")
		var failover *UpstreamFailoverError
		require.False(t, errors.As(err, &failover))
		require.True(t, IsResponseCommitted(c), "forwarded 400 error must mark ResponseCommitted to prevent fallback 502 frame")
		require.Contains(t, rec.Body.String(), "invalid prompt")
		require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
		require.Zero(t, repo.tempCalls)
		require.Empty(t, repo.modelRateLimitCalls)
	})

	t.Run("matching_400_rule_still_triggers_temp_unsched", func(t *testing.T) {
		repo := &tempUnschedScopeRepoStub{}
		svc := newAnthropicPassthroughStreamTestService(repo, 0)
		account := newAnthropicPassthroughPoolAccount(253, map[string]any{
			"error_code":       float64(http.StatusBadRequest),
			"keywords":         []any{"consumer terms"},
			"scope":            TempUnschedScopeAccount,
			"duration_minutes": float64(15),
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(
				"event: error\n" + `data: {"type":"error","error":{"type":"invalid_request_error","message":"Updated consumer terms"}}` + "\n\n",
			)),
		}

		res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
		require.NotNil(t, res)
		require.ErrorContains(t, err, "missing terminal event")
		require.True(t, IsResponseCommitted(c))
		require.Equal(t, 1, repo.tempCalls)
	})
}

func TestAnthropicAPIKeyPassthrough_EmptyCleanEOFFailsOverAndChecks502Rule(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("uncommitted_empty_stream_fails_over", func(t *testing.T) {
		repo := &tempUnschedScopeRepoStub{}
		svc := newAnthropicPassthroughStreamTestService(repo, 0)
		account := newAnthropicPassthroughPoolAccount(253, map[string]any{
			"error_code":       float64(http.StatusBadGateway),
			"keywords":         []any{"stream ended without a response"},
			"scope":            TempUnschedScopeModel,
			"duration_minutes": float64(3),
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("event: ping\ndata: {\"type\":\"ping\"}\n\n")),
		}

		res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
		require.Nil(t, res)
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.Equal(t, http.StatusBadGateway, failover.StatusCode)
		require.Empty(t, rec.Body.String())
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "claude-opus-5-5", repo.modelRateLimitCalls[0].scope)
	})

	t.Run("post_keepalive_empty_stream_with_upstream_ping_checks_rule", func(t *testing.T) {
		repo := &tempUnschedScopeRepoStub{}
		svc := newAnthropicPassthroughStreamTestService(repo, 1)
		account := newAnthropicPassthroughPoolAccount(253, map[string]any{
			"error_code":       float64(http.StatusBadGateway),
			"keywords":         []any{"stream ended without a response"},
			"scope":            TempUnschedScopeModel,
			"duration_minutes": float64(3),
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		nw := newPingNotifyingResponseWriter(c.Writer)
		c.Writer = nw
		pr, pw := io.Pipe()
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       pr,
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			select {
			case <-nw.pinged:
			case <-time.After(5 * time.Second):
			}
			_, _ = pw.Write([]byte("event: ping\ndata: {\"type\":\"ping\"}\n\n"))
			_ = pw.Close()
		}()

		res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
		_ = pr.Close()
		<-done

		require.NotNil(t, res)
		require.ErrorContains(t, err, "missing terminal event")
		require.False(t, IsResponseCommitted(c), "empty EOF after keepalive ping should leave handler free to emit terminal error event")
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "claude-opus-5-5", repo.modelRateLimitCalls[0].scope)
		opsErrs := requireOpsStreamErrorEvents(t, c)
		require.Len(t, opsErrs, 1)
		require.Equal(t, http.StatusBadGateway, opsErrs[0].UpstreamStatusCode)
	})
}

func TestAnthropicAPIKeyPassthrough_NonPoolAccountInBandErrorInvokesHandleUpstreamError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &tempUnschedScopeRepoStub{}
	svc := newAnthropicPassthroughStreamTestService(repo, 0)
	account := &Account{
		ID:          301,
		Name:        "non-pool-apikey",
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"api_key": "sk-test",
		},
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"event: error\n" + `data: {"type":"error","error":{"type":"authentication_error","message":"invalid api key"}}` + "\n\n",
		)),
	}

	res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
	require.Nil(t, res)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusUnauthorized, failover.StatusCode)
	require.Equal(t, 1, repo.errorCalls)
}

func TestAnthropicAPIKeyPassthrough_CustomErrorCodesRespectedForInBandError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &tempUnschedScopeRepoStub{}
	svc := newAnthropicPassthroughStreamTestService(repo, 0)
	account := &Account{
		ID:          253,
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"api_key":                    "sk-test",
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(http.StatusBadGateway)},
			"temp_unschedulable_enabled": true,
			"temp_unschedulable_rules": []any{map[string]any{
				"error_code":       float64(http.StatusTooManyRequests),
				"keywords":         []any{"concurrency limit exceeded"},
				"scope":            TempUnschedScopeAccount,
				"duration_minutes": float64(3),
			}},
		},
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"event: error\n" + `data: {"type":"error","error":{"type":"rate_limit_error","code":"gateway_concurrency_limit","message":"Concurrency limit exceeded for account, please retry later"}}` + "\n\n",
		)),
	}

	res, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, time.Now(), "claude-opus-5-5")
	require.Nil(t, res)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
	require.Zero(t, repo.tempCalls)
	require.Empty(t, repo.modelRateLimitCalls)
}

func TestAnthropicAPIKeyPassthrough_ForwardEntryPointPreservesFailoverNilResult(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &tempUnschedScopeRepoStub{}
	svc := newAnthropicPassthroughStreamTestService(repo, 0)
	svc.httpUpstream = &anthropicHTTPUpstreamRecorder{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(
				"event: error\n" + `data: {"type":"error","error":{"type":"rate_limit_error","code":"gateway_concurrency_limit","message":"Concurrency limit exceeded for account, please retry later"}}` + "\n\n",
			)),
		},
	}
	account := newAnthropicPassthroughPoolAccount(253, map[string]any{
		"error_code":       float64(http.StatusTooManyRequests),
		"keywords":         []any{"concurrency limit exceeded"},
		"scope":            TempUnschedScopeModel,
		"duration_minutes": float64(3),
	})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	body := []byte(`{"model":"claude-opus-5-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`)

	result, err := svc.forwardAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "claude-opus-5-5", "claude-opus-5-5", true, time.Now())
	require.Nil(t, result)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
	require.Empty(t, rec.Body.String())
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, "claude-opus-5-5", repo.modelRateLimitCalls[0].scope)
}
