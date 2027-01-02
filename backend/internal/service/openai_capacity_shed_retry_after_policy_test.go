//go:build unit

package service

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestOpenAICapacityShedLongRetryAfterPolicyBoundaries(t *testing.T) {
	for _, policy := range []string{config.OpenAICapacityShedLongRetryAfterPolicySwitch, config.OpenAICapacityShedLongRetryAfterPolicyRetry} {
		for _, tc := range []struct {
			name          string
			status        int
			hintSeconds   int
			pool          bool
			callerRetries bool
			shouldDisable bool
			wantRetry     bool
			wantDeadline  bool
		}{
			{name: "non_pool_503", status: http.StatusServiceUnavailable, hintSeconds: 315, wantRetry: policy == config.OpenAICapacityShedLongRetryAfterPolicyRetry},
			{name: "model_cooldown_overrides_retry", status: http.StatusServiceUnavailable, hintSeconds: 315, shouldDisable: true},
			{name: "pool_503_retries_if_allowed", status: http.StatusServiceUnavailable, hintSeconds: 315, pool: true, callerRetries: true, wantRetry: true},
			{name: "pool_503_switches_if_excluded", status: http.StatusServiceUnavailable, hintSeconds: 315, pool: true},
			{name: "long_429_has_no_deadline", status: http.StatusTooManyRequests, hintSeconds: 315},
			{name: "short_429_keeps_deadline", status: http.StatusTooManyRequests, hintSeconds: 7, wantRetry: true, wantDeadline: true},
		} {
			t.Run(policy+"/"+tc.name, func(t *testing.T) {
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{OpenAICapacityShedLongRetryAfterPolicy: policy}}}
				account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
				if tc.pool {
					account.Type = AccountTypeAPIKey
					account.Credentials = map[string]any{"pool_mode": true}
				}
				body := []byte(fmt.Sprintf(`{"type":"error","error":{"code":"slow_down","message":"Our servers are currently overloaded.","headers":{"retry-after":"%d"}}}`, tc.hintSeconds))
				err := svc.newOpenAIAccountFailoverError(account, tc.status, nil, body, "Our servers are currently overloaded.", tc.shouldDisable, tc.callerRetries)

				require.True(t, err.RequestScopedTransient)
				require.Equal(t, tc.wantRetry, err.RetryableOnSameAccount)
				require.Equal(t, tc.wantDeadline, !err.SameAccountRetryDeadline.IsZero())
				require.Equal(t, time.Duration(tc.hintSeconds)*time.Second, err.UpstreamRetryAfter)
				if tc.hintSeconds > 8 {
					require.Equal(t, 8*time.Second, err.SameAccountRetryDelay)
				}
				repo := &capacityShedAccountRepoStub{}
				(&GatewayService{accountRepo: repo}).TempUnscheduleRetryableError(context.Background(), account.ID, err)
				require.Zero(t, repo.tempUnschedCalls)
			})
		}
	}
}
