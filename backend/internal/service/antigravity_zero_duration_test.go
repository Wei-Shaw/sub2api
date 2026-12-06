//go:build unit

package service

import (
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

type zeroDurationAntigravityRepo struct {
	errorPolicyRepoStub
	rateCalls int
}

func (r *zeroDurationAntigravityRepo) SetRateLimited(context.Context, int64, time.Time) error {
	r.rateCalls++
	return nil
}

func TestAntigravityRetryLoop_ZeroDurationPreservesRetriesAndFailover(t *testing.T) {
	setupBare429Test(t)
	const model = "claude-sonnet-4-5"
	rateLimitBody := func(delay string) string {
		return fmt.Sprintf(`{"error":{"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{"model":%q}},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":%q}]}}`, model, delay)
	}
	for _, tc := range []struct {
		name       string
		statusCode int
		body       string
		headers    http.Header
		attempts   int
		switches   bool
	}{
		{name: "quota exhausted", statusCode: 429, body: quotaExhaustedAntigravity429Body, attempts: 1, switches: true},
		{name: "explicit retry after", statusCode: 429, body: bareAntigravity429Body, headers: http.Header{"Retry-After": {"120"}}, attempts: 1, switches: true},
		{name: "429 long delay", statusCode: 429, body: rateLimitBody("60s"), attempts: 1, switches: true},
		{name: "503 long delay", statusCode: 503, body: rateLimitBody("60s"), attempts: 1, switches: true},
		{name: "429 smart retry exhausted", statusCode: 429, body: rateLimitBody("1s"), attempts: 1 + antigravitySmartRetryMaxAttempts, switches: true},
		{name: "503 smart retry exhausted", statusCode: 503, body: rateLimitBody("1s"), attempts: 1 + antigravitySmartRetryMaxAttempts, switches: true},
		{name: "model capacity exhausted", statusCode: 503, body: fmt.Sprintf(`{"error":{"status":"UNAVAILABLE","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MODEL_CAPACITY_EXHAUSTED","metadata":{"model":%q}},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"1s"}]}}`, model), attempts: 1 + antigravityModelCapacityRetryMaxAttempts},
		{name: "bare 429", statusCode: 429, body: bareAntigravity429Body, attempts: antigravityMaxRetries},
		{name: "plain 503", statusCode: 503, body: `{"error":{"message":"unavailable"}}`, attempts: antigravityMaxRetries},
		{name: "internal 500", statusCode: 500, body: `{"error":{"code":500,"message":"Internal error encountered.","status":"INTERNAL"}}`, attempts: antigravityMaxRetries},
		{name: "non retryable 403", statusCode: 403, body: `{"error":{"message":"service_tier_not_allowed"}}`, attempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				account := zeroDurationAccount(tc.statusCode, "error")
				account.Platform = PlatformAntigravity
				account.Type = AccountTypeOAuth
				repo := &zeroDurationAntigravityRepo{}
				counter := &recordingInternal500CounterCache{}
				gateway := &AntigravityGatewayService{
					accountRepo: repo, rateLimitService: &RateLimitService{accountRepo: repo}, internal500Cache: counter,
				}
				upstream := &queuedHTTPUpstreamStub{}
				for range tc.attempts {
					upstream.responses = append(upstream.responses, &http.Response{
						StatusCode: tc.statusCode, Header: tc.headers.Clone(), Body: io.NopCloser(strings.NewReader(tc.body)),
					})
				}
				handleErrorCalls := 0
				params := newRetryParams(account, upstream, func(ctx context.Context, prefix string, acc *Account, code int, headers http.Header, body []byte, requestedModel string, groupID int64, sessionHash string, sticky bool) *handleModelRateLimitResult {
					handleErrorCalls++
					return gateway.handleUpstreamError(ctx, prefix, acc, code, headers, body, requestedModel, groupID, sessionHash, sticky)
				})
				params.accountRepo = repo
				params.c = newBare429TestContext()
				params.isStickySession = true
				result, err := gateway.antigravityRetryLoop(params)
				if tc.switches {
					switchErr, ok := IsAntigravityAccountSwitchError(err)
					require.True(t, ok, "expected account switch, got %v", err)
					require.Equal(t, account.ID, switchErr.OriginalAccountID)
					require.Equal(t, model, switchErr.RateLimitedModel)
					require.True(t, switchErr.IsStickySession)
					require.Nil(t, result)
				} else {
					require.NoError(t, err)
					require.NotNil(t, result)
					defer func() { _ = result.resp.Body.Close() }()
					require.Equal(t, tc.statusCode, result.resp.StatusCode)
					body, readErr := io.ReadAll(result.resp.Body)
					require.NoError(t, readErr)
					require.Equal(t, tc.body, string(body))
				}
				require.Equal(t, tc.attempts, upstream.callCount)
				require.Zero(t, handleErrorCalls)
				// Final protocol error handlers also call this after the retry loop.
				gateway.handleUpstreamError(context.Background(), "[test]", account, tc.statusCode, tc.headers, []byte(tc.body), model, 0, "", true)
				gateway.handleUpstreamErrorAfterRetryLoop(context.Background(), params.c, "[test]", account, tc.statusCode, tc.headers, []byte(tc.body), model, 0, "", true)
				require.True(t, claimBare429Cooldown(params.c, account.ID+1), "an ignored error must not consume another account's cooldown slot")
				require.Zero(t, repo.rateCalls)
				require.Zero(t, repo.tempCalls)
				require.Zero(t, repo.setErrCalls)
				require.Empty(t, repo.modelRateLimitCalls)
				require.Empty(t, counter.incrementCalls)
				require.Nil(t, account.TempUnschedulableUntil)
				modelCapacityExhaustedMu.RLock()
				_, capacityCooldown := modelCapacityExhaustedUntil[model]
				modelCapacityExhaustedMu.RUnlock()
				require.False(t, capacityCooldown)
			})
		})
	}
}

func TestAntigravityRetryLoop_ZeroDurationUsesLatestRetryError(t *testing.T) {
	setupBare429Test(t)
	for _, finalStatus := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusOK} {
		t.Run(fmt.Sprint(finalStatus), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const body = `{"error":{"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{"model":"claude-sonnet-4-5"}},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"1s"}]}}`
				account := zeroDurationAccount(http.StatusTooManyRequests, "RATE_LIMIT_EXCEEDED")
				account.Platform = PlatformAntigravity
				account.Type = AccountTypeOAuth
				repo := &zeroDurationAntigravityRepo{}
				gateway := &AntigravityGatewayService{accountRepo: repo, rateLimitService: &RateLimitService{accountRepo: repo}}
				upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{
					{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(strings.NewReader(body))},
					{StatusCode: finalStatus, Body: io.NopCloser(strings.NewReader(body))},
				}}
				params := newRetryParams(account, upstream, gateway.handleUpstreamError)
				params.accountRepo = repo
				result, err := gateway.antigravityRetryLoop(params)
				if finalStatus == http.StatusOK {
					require.NoError(t, err)
					require.Equal(t, http.StatusOK, result.resp.StatusCode)
					_ = result.resp.Body.Close()
				} else {
					_, ok := IsAntigravityAccountSwitchError(err)
					require.True(t, ok, "expected account switch, got %v", err)
					require.Nil(t, result)
				}
				require.Equal(t, 2, upstream.callCount)
				if finalStatus == http.StatusServiceUnavailable {
					require.Len(t, repo.modelRateLimitCalls, 1, "a later unmatched error must still cool the model")
				} else {
					require.Empty(t, repo.modelRateLimitCalls)
				}
			})
		})
	}
}

func TestAntigravityCreditsRetry_ZeroDurationSkipsCooldown(t *testing.T) {
	setupBare429Test(t)
	account := zeroDurationAccount(http.StatusTooManyRequests, "error")
	account.Platform = PlatformAntigravity
	account.Type = AccountTypeOAuth
	account.Extra = map[string]any{"allow_overages": true}
	repo := &zeroDurationAntigravityRepo{}
	gateway := &AntigravityGatewayService{accountRepo: repo, rateLimitService: &RateLimitService{accountRepo: repo}}
	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{
		{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(strings.NewReader(quotaExhaustedMessageOnly429Body))},
		{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"insufficient credits"}}`))},
	}}
	params := newRetryParams(account, upstream, gateway.handleUpstreamError)
	params.accountRepo = repo
	result, err := gateway.antigravityRetryLoop(params)
	_, ok := IsAntigravityAccountSwitchError(err)
	require.True(t, ok, "expected account switch, got %v", err)
	require.Nil(t, result)
	require.Equal(t, 2, upstream.callCount)
	require.Contains(t, string(upstream.requestBodies[1]), "enabledCreditTypes")
	require.Empty(t, repo.modelRateLimitCalls)
	require.Zero(t, repo.rateCalls)
}
