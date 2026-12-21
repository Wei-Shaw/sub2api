//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type videoSettlementTestCache struct {
	GatewayCache
	key      string
	snapshot []byte
	claim    string
	billed   bool
	next     time.Time
}

func (c *videoSettlementTestCache) ScheduleGrokVideoSettlement(_ context.Context, key string, data []byte, _ time.Duration, next time.Time) error {
	c.key, c.snapshot, c.next = key, data, next
	return nil
}
func (c *videoSettlementTestCache) GetGrokVideoPendingBilling(context.Context, string) ([]byte, error) {
	return c.snapshot, nil
}
func (c *videoSettlementTestCache) LeaseGrokVideoSettlements(_ context.Context, _, _ time.Time, _ int) ([]string, error) {
	if c.next.IsZero() {
		return nil, nil
	}
	return []string{c.key}, nil
}
func (c *videoSettlementTestCache) RetryGrokVideoSettlement(_ context.Context, _ string, _, next time.Time) error {
	c.next = next
	return nil
}
func (c *videoSettlementTestCache) ClaimGrokVideoSettlement(_ context.Context, _, token string, _ time.Duration) (bool, error) {
	if c.billed || c.claim != "" {
		return false, nil
	}
	c.claim = token
	return true, nil
}
func (c *videoSettlementTestCache) FinishGrokVideoSettlement(_ context.Context, _, token string, ttl time.Duration) error {
	if token != c.claim {
		return errors.New("lost claim")
	}
	c.claim = ""
	if ttl > 0 {
		c.billed = true
		c.next = time.Time{}
	}
	return nil
}

type videoSettlementKeys struct {
	openAIRecordUsageAPIKeyQuotaStub
	key *APIKey
}

func (k *videoSettlementKeys) GetByID(context.Context, int64) (*APIKey, error) { return k.key, nil }

type videoSettlementSubs struct {
	openAIRecordUsageSubRepoStub
	sub *UserSubscription
}

func (r *videoSettlementSubs) GetByID(context.Context, int64) (*UserSubscription, error) {
	return r.sub, nil
}

const videoDoneBody = `{"status":"done","id":"output-id","model":"grok-imagine-video-1.5","video":{"duration":6,"url":"https://example.test/private.mp4"}}`

func newVideoSettlementWorker(t *testing.T, subscription bool, bodies ...string) (*grokVideoWorker, *videoSettlementTestCache, *grokMediaContentUpstreamStub, *openAIRecordUsageBillingRepoStub, *openAIRecordUsageLogRepoStub) {
	t.Helper()
	cache := &videoSettlementTestCache{}
	billing := &openAIRecordUsageBillingRepoStub{}
	usage := &openAIRecordUsageLogRepoStub{inserted: true}
	upstream := &grokMediaContentUpstreamStub{}
	for _, body := range bodies {
		upstream.responses = append(upstream.responses, &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))})
	}
	group := &Group{ID: 24, Platform: PlatformGrok, RateMultiplier: 1}
	keys := &videoSettlementKeys{key: &APIKey{ID: 20, UserID: 10, User: &User{ID: 10}, GroupID: &group.ID, Group: group}}
	account := grokMediaContentTestAccount()
	account.Status = StatusActive
	account.Schedulable = true
	account.GroupIDs = []int64{group.ID}
	subs := &videoSettlementSubs{}
	job := &GrokVideoSettlement{AccountID: account.ID, GroupID: group.ID, QuotaPlatform: PlatformGrok}
	if subscription {
		group.SubscriptionType = SubscriptionTypeSubscription
		job.SubscriptionID = 42
		subs.sub = &UserSubscription{ID: 42, UserID: 10, GroupID: group.ID}
	}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usage, billing, &openAIRecordUsageUserRepoStub{}, subs, nil)
	svc.accountRepo = &openAIRecordUsageAccountRepoStub{account: account}
	svc.httpUpstream = upstream
	svc.cache = cache
	require.NoError(t, svc.StoreGrokVideoPendingBilling(t.Context(), "task", 10, 20, GrokVideoPendingBilling{
		Model: "grok-imagine-video-1.5", OriginalModel: "client-alias",
		VideoDurationSeconds: 8, VideoResolution: "720p", Settlement: job,
		CreatedAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano),
	}))
	require.NotContains(t, string(cache.snapshot), "upstream-key")
	require.False(t, cache.next.IsZero())
	return &grokVideoWorker{gateway: svc, queue: cache, keys: keys}, cache, upstream, billing, usage
}

func TestGrokVideoWorkerSettlesWithoutClientPoll(t *testing.T) {
	for _, subscription := range []bool{false, true} {
		worker, cache, upstream, billing, usage := newVideoSettlementWorker(t, subscription, `{"status":"pending"}`, videoDoneBody)
		worker.runBatch(t.Context())
		require.Zero(t, billing.calls)
		require.False(t, cache.next.IsZero())
		worker.runBatch(t.Context())
		worker.runBatch(t.Context())
		require.True(t, cache.billed)
		require.Len(t, upstream.requests, 2)
		for _, req := range upstream.requests {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "https://relay.example/v1/videos/task", req.URL.String())
			require.Equal(t, "Bearer upstream-key", req.Header.Get("Authorization"))
		}
		require.Equal(t, 1, billing.calls)
		require.Equal(t, "grok-video:task", billing.lastCmd.RequestID)
		require.Equal(t, HashUsageRequestPayload([]byte("task")), billing.lastCmd.RequestPayloadHash)
		require.Equal(t, 1, usage.calls)
		require.Equal(t, "client-alias", usage.lastLog.RequestedModel)
		require.Equal(t, 6, *usage.lastLog.VideoDurationSeconds)
		require.Equal(t, 1, usage.lastLog.VideoCount)
		require.InDelta(t, 0.14*6, usage.lastLog.ActualCost, 1e-9)
		if subscription {
			require.Zero(t, billing.lastCmd.BalanceCost)
			require.Equal(t, int64(42), *billing.lastCmd.SubscriptionID)
			require.InDelta(t, 0.14*6, billing.lastCmd.SubscriptionCost, 1e-9)
		} else {
			require.InDelta(t, 0.14*6, billing.lastCmd.BalanceCost, 1e-9)
		}
	}
}

func TestGrokVideoWorkerUsesOAuthAndRetriesStatusWithoutFollowingRedirects(t *testing.T) {
	worker, cache, upstream, billing, _ := newVideoSettlementWorker(t, false, videoDoneBody, videoDoneBody)
	account := worker.gateway.accountRepo.(*openAIRecordUsageAccountRepoStub).account
	account.Type = AccountTypeOAuth
	account.Credentials = map[string]any{
		"access_token":  "test-token",
		"refresh_token": "test-refresh",
		"expires_at":    time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339),
	}
	worker.gateway.grokTokenProvider = NewGrokTokenProvider(worker.gateway.accountRepo, nil)
	upstream.responses[0].StatusCode = http.StatusTemporaryRedirect
	upstream.responses[0].Header = http.Header{"Location": {"https://example.test/video"}}
	worker.runBatch(t.Context())
	require.Zero(t, billing.calls)
	require.False(t, cache.next.IsZero())
	worker.runBatch(t.Context())
	require.Len(t, upstream.requests, 2)
	for _, req := range upstream.requests {
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, "/v1/videos/task", req.URL.Path)
		require.Equal(t, "Bearer test-token", req.Header.Get("Authorization"))
		require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
	}
	require.Equal(t, 1, billing.calls)
	require.True(t, cache.billed)
}

func TestGrokVideoWorkerUsesOriginalModelIfStatusOmitsIt(t *testing.T) {
	worker, _, _, billing, usage := newVideoSettlementWorker(t, false, `{"status":"done","video":{"url":"https://example.test/video","duration":6}}`)
	worker.runBatch(t.Context())
	require.Equal(t, 1, billing.calls)
	require.Equal(t, "grok-imagine-video-1.5", usage.lastLog.Model)
	require.InDelta(t, 0.14*6, billing.lastCmd.BalanceCost, 1e-9)
}

func TestGrokVideoWorkerRejectsInvalidStatus(t *testing.T) {
	for _, body := range []string{
		`{"status":"done","video":{"url":false}}`,
		`{"status":"done","video":{"url":{"error":"unavailable"}}}`,
		`{"status":"done","video":{"url":"  "}}`,
		`{"status":"pending","video":{"url":"https://example.test/video"}}`,
		`{"status":"done","video":`,
	} {
		worker, cache, _, billing, _ := newVideoSettlementWorker(t, false, body)
		worker.runBatch(t.Context())
		require.Zero(t, billing.calls, "body %s", body)
		require.False(t, cache.next.IsZero())
	}
}

func TestGrokVideoWorkerDoesNotBillFailedOrIncompleteTasks(t *testing.T) {
	for _, state := range []string{"failed", "expired", "cancelled", "done", "pending"} {
		t.Run(state, func(t *testing.T) {
			worker, cache, _, billing, usage := newVideoSettlementWorker(t, false, `{"status":"`+state+`"}`)
			worker.runBatch(t.Context())
			require.Zero(t, billing.calls)
			require.Zero(t, usage.calls)
			require.False(t, cache.billed)
			require.Equal(t, state != "pending" && state != "done", cache.next.IsZero())
		})
	}
}

func TestGrokVideoWorkerRetriesUsageAndSharesPollClaim(t *testing.T) {
	worker, cache, _, billing, _ := newVideoSettlementWorker(t, false, videoDoneBody, videoDoneBody, videoDoneBody)
	ctx := t.Context()
	pending, err := worker.gateway.LoadGrokVideoPendingBilling(ctx, "task", 10, 20)
	require.NoError(t, err)
	poll, err := worker.gateway.PrepareGrokVideoCompletion(ctx, "task", 10, 20, &OpenAIForwardResult{VideoCount: 1}, pending)
	require.NoError(t, err)
	require.NotNil(t, poll)
	worker.runBatch(ctx)
	require.Zero(t, billing.calls)
	require.NoError(t, worker.gateway.FinishGrokVideoBilling(ctx, poll, "task", 10, 20, false))
	billing.err = errors.New("temporary failure")
	worker.runBatch(ctx)
	require.Equal(t, 1, billing.calls)
	require.Empty(t, cache.claim)
	require.False(t, cache.billed)
	billing.err = nil
	worker.runBatch(ctx)
	require.Equal(t, 2, billing.calls)
	require.True(t, cache.billed)
	late, err := worker.gateway.PrepareGrokVideoCompletion(ctx, "task", 10, 20, &OpenAIForwardResult{VideoCount: 1}, pending)
	require.NoError(t, err)
	require.Nil(t, late)
}

func TestGrokVideoWorkerRefusesChangedOwner(t *testing.T) {
	for _, change := range []string{"user", "group", "subscription", "account", "expired snapshot"} {
		t.Run(change, func(t *testing.T) {
			worker, cache, upstream, billing, _ := newVideoSettlementWorker(t, true, videoDoneBody)
			key := worker.keys.(*videoSettlementKeys).key
			switch change {
			case "user":
				key.UserID++
			case "group":
				key.Group.ID++
			case "subscription":
				worker.gateway.userSubRepo.(*videoSettlementSubs).sub.UserID++
			case "account":
				worker.gateway.accountRepo.(*openAIRecordUsageAccountRepoStub).account.ID++
			case "expired snapshot":
				cache.snapshot = nil
			}
			worker.runBatch(t.Context())
			require.Empty(t, upstream.requests)
			require.Zero(t, billing.calls)
			require.Equal(t, change == "expired snapshot", cache.next.IsZero())
		})
	}
}
