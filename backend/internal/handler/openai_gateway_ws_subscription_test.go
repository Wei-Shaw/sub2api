package handler

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Only the stores are simulated. The handler uses standard-mode admission,
// usage billing and the asynchronous subscription cache update.
type wsSubscriptionBilling struct {
	service.BillingCache
	service.UserRPMCache
	service.UsageBillingRepository
	mu       sync.Mutex
	daily    float64
	updated  chan struct{}
	charges  []*service.UsageBillingCommand
	userRPM  atomic.Int32
	groupRPM atomic.Int32
}

func (b *wsSubscriptionBilling) GetSubscriptionCache(context.Context, int64, int64) (*service.SubscriptionCacheData, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return &service.SubscriptionCacheData{
		Status: service.SubscriptionStatusActive, ExpiresAt: time.Now().Add(time.Hour), DailyUsage: b.daily,
	}, nil
}

func (b *wsSubscriptionBilling) UpdateSubscriptionUsage(_ context.Context, _, _ int64, cost float64) error {
	b.mu.Lock()
	b.daily += cost
	b.mu.Unlock()
	b.updated <- struct{}{}
	return nil
}

func (b *wsSubscriptionBilling) Apply(_ context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.charges = append(b.charges, cmd)
	return &service.UsageBillingApplyResult{Applied: true}, nil
}

func (b *wsSubscriptionBilling) IncrementUserRPM(context.Context, int64) (int, error) {
	return int(b.userRPM.Add(1)), nil
}

func (b *wsSubscriptionBilling) IncrementUserGroupRPM(context.Context, int64, int64) (int, error) {
	return int(b.groupRPM.Add(1)), nil
}

func TestOpenAIResponsesWebSocket_SubscriptionDailyLimit(t *testing.T) {
	limit := 10.0
	for _, mode := range []string{
		service.OpenAIWSIngressModePassthrough,
		service.OpenAIWSIngressModeCtxPool,
		service.OpenAIWSIngressModeHTTPBridge,
	} {
		for _, tc := range []struct {
			name   string
			limit  *float64
			usage  float64
			reject bool
		}{
			{"at-limit", &limit, 10, true},
			{"above-limit", &limit, 11, true},
			{"below-limit", &limit, 9.5, false},
			{"no-limit", nil, 11, false},
			{"reset", &limit, 0, false},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				repo := newWSGroupPricingAPIKeyRepoStub(1)
				repo.group.SubscriptionType = service.SubscriptionTypeSubscription
				repo.group.DailyLimitUSD = tc.limit
				repo.group.RPMLimit = 10
				repo.apiKey.User.RPMLimit = 10
				b := &wsSubscriptionBilling{daily: 9, updated: make(chan struct{}, 2)}
				conn := openAIResponsesWSUsageLogCase{
					firstPayload: wsGroupPricingFirst, ingressMode: mode,
					apiKeyService: newWSGroupPricingAPIKeyService(repo), apiKeyCredential: wsGroupPricingKey,
					subscriptionBilling: b, closeReason: "billing check failed",
				}
				session := conn
				session.secondPayload = wsGroupPricingSecond
				session.secondTurnCloseExpected = tc.reject
				session.beforeSecondTurn = func() {
					// Wait for turn 1 to settle, then expose the new total (or reset).
					select {
					case <-b.updated:
					case <-time.After(3 * time.Second):
						t.Fatal("first turn did not update subscription usage")
					}
					b.mu.Lock()
					b.daily = tc.usage
					b.mu.Unlock()
				}
				got := runOpenAIResponsesWebSocketUsageLogCase(t, session)
				wantCharges := 2
				if tc.reject {
					wantCharges = 1
					conn.firstFrameCloseExpected = true
					runOpenAIResponsesWebSocketUsageLogCase(t, conn)
				} else {
					require.Len(t, got.upstreamPayloads, 2)
					require.Len(t, got.logs, 2)
				}
				require.Equal(t, int32(1), b.userRPM.Load())
				require.Equal(t, int32(1), b.groupRPM.Load())
				b.mu.Lock()
				defer b.mu.Unlock()
				require.Len(t, b.charges, wantCharges)
				for _, cmd := range b.charges {
					require.NotNil(t, cmd.SubscriptionID)
					require.Positive(t, cmd.SubscriptionCost)
					require.Zero(t, cmd.BalanceCost)
				}
			})
		}
	}
}
