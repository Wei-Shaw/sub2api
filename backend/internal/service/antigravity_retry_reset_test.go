//go:build unit

package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAntigravityRetryLoop_ExplicitRetryAfter(t *testing.T) {
	setupBare429Test(t)
	t.Setenv(antigravityFallbackSecondsEnv, "60")

	tests := []struct {
		name          string
		retryAfter    string
		body          string
		wantCooldown  time.Duration
		wantRetryWait time.Duration
	}{
		{
			name: "delta-seconds", retryAfter: "120",
			body: bareAntigravity429Body, wantCooldown: 120 * time.Second,
		},
		{
			name: "http-date",
			body: bareAntigravity429Body, wantCooldown: 120 * time.Second,
		},
		{
			name: "later-body-reset", retryAfter: "3",
			body: string(buildGeminiRateLimitBody("180s")), wantCooldown: 180 * time.Second,
		},
		{
			name: "short-delay", retryAfter: "3",
			body: bareAntigravity429Body, wantRetryWait: 3 * time.Second,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				retryAfter := test.retryAfter
				if retryAfter == "" {
					retryAfter = start.Add(test.wantCooldown).UTC().Format(http.TimeFormat)
				}
				upstream := &queuedHTTPUpstreamStub{
					responses: []*http.Response{{
						StatusCode: http.StatusTooManyRequests,
						Header:     http.Header{"Retry-After": []string{retryAfter}},
						Body:       io.NopCloser(strings.NewReader(test.body)),
					}},
				}
				var attempts []time.Time
				upstream.onCall = func(_ *http.Request, _ *queuedHTTPUpstreamStub) {
					attempts = append(attempts, time.Now())
				}
				if test.wantRetryWait > 0 {
					upstream.responses = append(upstream.responses, &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader("ok")),
					})
				}
				repo := &stubAntigravityAccountRepo{}
				svc := &AntigravityGatewayService{accountRepo: repo}
				account := bare429Account(13)
				account.Type = AccountTypeOAuth
				c := newBare429TestContext()
				require.True(t, claimBare429Cooldown(c, 7))

				result, err := svc.antigravityRetryLoop(antigravityRetryLoopParams{
					ctx: context.Background(), prefix: "[test]", account: account,
					accessToken: "synthetic-test-token", action: "generateContent", body: []byte(`{"input":"test"}`),
					httpUpstream: upstream, accountRepo: repo, handleError: svc.handleUpstreamError,
					requestedModel: "claude-sonnet-4-5", isStickySession: true, c: c,
				})
				if test.wantRetryWait > 0 {
					require.NoError(t, err)
					require.NotNil(t, result.resp)
					defer func() { _ = result.resp.Body.Close() }()
					require.Equal(t, http.StatusOK, result.resp.StatusCode)
					require.Len(t, attempts, 2)
					require.Equal(t, test.wantRetryWait, attempts[1].Sub(attempts[0]))
					require.Empty(t, repo.modelRateLimitCalls)
					return
				}

				require.Len(t, attempts, 1, "a long Retry-After must not be retried in place")
				require.Nil(t, result)
				switchErr, ok := IsAntigravityAccountSwitchError(err)
				require.True(t, ok, "unexpected error: %v", err)
				failover := switchErr.failoverError()
				require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
				require.Equal(t, retryAfter, failover.ResponseHeaders.Get("Retry-After"))
				require.Equal(t, test.body, string(failover.ResponseBody))
				require.True(t, failover.ForceCacheBilling)
				require.Len(t, repo.modelRateLimitCalls, 1)
				require.Equal(t, "claude-sonnet-4-5", repo.modelRateLimitCalls[0].modelKey)
				require.Equal(t, test.wantCooldown, repo.modelRateLimitCalls[0].resetAt.Sub(start))
			})
		})
	}
}

func TestHandleSmartRetry_LastRetryInfoControlsCooldown(t *testing.T) {
	for _, delay := range []time.Duration{5 * time.Second, 60 * time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			makeBody := func(d string) string {
				return fmt.Sprintf(`{"error":{"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{"model":"gemini-3-flash"}},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":%q}]}}`, d)
			}
			first := []byte(makeBody("1s"))
			upstream := &mockSmartRetryUpstream{
				responses: []*http.Response{{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(makeBody(delay.String())))}},
				errors:    []error{nil},
			}
			repo := &stubAntigravityAccountRepo{}
			account := &Account{ID: 2, Type: AccountTypeOAuth, Platform: PlatformAntigravity}
			params := antigravityRetryLoopParams{
				ctx: context.Background(), prefix: "[test]", account: account,
				accessToken: "synthetic-test-token", action: "generateContent", body: []byte(`{"input":"test"}`),
				httpUpstream: upstream, accountRepo: repo,
			}
			resp := &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(first))}
			start := time.Now()
			result := (&AntigravityGatewayService{}).handleSmartRetry(params, resp, first, "https://ag-1.test", 0, []string{"https://ag-1.test"})
			end := time.Now()
			require.NotNil(t, result)
			require.NotNil(t, result.switchError)
			require.Len(t, upstream.calls, 1, "the final reset must not cause another retry")
			require.Len(t, repo.modelRateLimitCalls, 2)
			for _, call := range repo.modelRateLimitCalls {
				require.False(t, call.resetAt.Before(start.Add(delay)), "cooldown must honor the final response")
				require.False(t, call.resetAt.After(end.Add(delay)), "cooldown must not exceed the final delay")
			}
		})
	}
}

func TestHandleSmartRetry_FinalRetryAfterControlsCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := []byte(`{"error":{"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{"model":"claude-sonnet-4-5"}},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"1s"}]}}`)
		upstream := &queuedHTTPUpstreamStub{
			responses: []*http.Response{{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Retry-After": []string{"120"}},
				Body:       io.NopCloser(strings.NewReader(bareAntigravity429Body)),
			}},
		}
		repo := &stubAntigravityAccountRepo{}
		svc := &AntigravityGatewayService{accountRepo: repo}
		params := antigravityRetryLoopParams{
			ctx: context.Background(), prefix: "[test]", account: bare429Account(13),
			accessToken: "synthetic-test-token", action: "generateContent", body: []byte(`{"input":"test"}`),
			httpUpstream: upstream, accountRepo: repo, handleError: svc.handleUpstreamError,
			requestedModel: "claude-sonnet-4-5",
		}
		resp := &http.Response{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(bytes.NewReader(first))}
		defer func() { _ = resp.Body.Close() }()
		start := time.Now()
		result := svc.handleSmartRetry(params, resp, first, "https://ag-1.test", 0, []string{"https://ag-1.test"})
		require.Equal(t, 1, upstream.callCount)
		require.NotNil(t, result.switchError)
		require.Equal(t, http.StatusTooManyRequests, result.switchError.failoverError().StatusCode)
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, start.Add(121*time.Second), repo.modelRateLimitCalls[0].resetAt)
	})
}
