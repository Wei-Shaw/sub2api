package service

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// Hold each request's slot until the entire burst has been scheduled. All
// callers see the same load snapshot, so only admission can prevent overbooking.
type stickyBurstSlots struct {
	schedulerTestConcurrencyCache
	mu       sync.Mutex
	owners   map[int64]string
	releases []int64
}

func (c *stickyBurstSlots) AcquireAccountSlot(_ context.Context, id int64, limit int, request string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, busy := c.owners[id]; busy || limit != 1 {
		return false, nil
	}
	c.owners[id] = request
	return true, nil
}

func (c *stickyBurstSlots) ReleaseAccountSlot(_ context.Context, id int64, request string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releases = append(c.releases, id)
	if c.owners[id] == request {
		delete(c.owners, id)
	}
	return nil
}

type stickyBurstBindings struct {
	schedulerTestGatewayCache
	mu sync.Mutex
}

func (c *stickyBurstBindings) GetSessionAccountID(ctx context.Context, groupID int64, hash string) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.schedulerTestGatewayCache.GetSessionAccountID(ctx, groupID, hash)
}

func (c *stickyBurstBindings) SetSessionAccountID(ctx context.Context, groupID int64, hash string, id int64, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.schedulerTestGatewayCache.SetSessionAccountID(ctx, groupID, hash, id, ttl)
}

func TestOpenAIStickyCapacityBurst(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		batch, advanced, weighted bool
	}{
		{"legacy", false, false, false},
		{"legacy-batch", true, false, false},
		{"advanced", true, true, false},
		{"weighted", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			group := int64(17)
			var accounts []Account
			for id := int64(1); id <= 5; id++ {
				account := Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: int(id), GroupIDs: []int64{group}}
				if id%2 == 1 {
					account.Type = AccountTypeOAuth
				}
				if id == 5 {
					account.GroupIDs = []int64{group + 1}
				} // stale group listing
				accounts = append(accounts, account)
			}
			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Gateway.Scheduling.LoadBatchEnabled = tc.batch
			cfg.Gateway.Scheduling.StickySessionMaxWaiting = 2
			cfg.Gateway.Scheduling.StickySessionWaitTimeout = 3 * time.Second
			cfg.Gateway.OpenAIWS.LBTopK = 1
			cache := &stickyBurstBindings{}
			cache.sessionBindings = map[string]int64{"openai:burst": 1}
			t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
			slots := &stickyBurstSlots{owners: map[int64]string{}}
			svc := &OpenAIGatewayService{
				accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cache: cache, cfg: cfg,
				rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService(strconv.FormatBool(tc.advanced), strconv.FormatBool(tc.weighted)),
				concurrencyService: NewConcurrencyService(slots),
			}
			schedule := func() (*AccountSelectionResult, error) {
				result, _, err := svc.SelectAccountWithScheduler(ctx, &group, "", "burst", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
				return result, err
			}
			var results [4]*AccountSelectionResult
			var errs [4]error
			var wg sync.WaitGroup
			for i := range results {
				wg.Go(func() { results[i], errs[i] = schedule() })
			}
			wg.Wait()
			var ids []int64
			for i, result := range results {
				require.NoError(t, errs[i])
				require.NotNil(t, result)
				if result.Acquired {
					require.Nil(t, result.WaitPlan)
					ids = append(ids, result.Account.ID)
				}
			}
			require.ElementsMatch(t, []int64{1, 2, 3, 4}, ids)
			require.Equal(t, int64(1), cache.sessionBindings["openai:burst"])
			waiting, err := schedule()
			require.NoError(t, err)
			require.False(t, waiting.Acquired)
			require.Nil(t, waiting.ReleaseFunc)
			require.Equal(t, &AccountWaitPlan{AccountID: 1, MaxConcurrency: 1, Timeout: 3 * time.Second, MaxWaiting: 2}, waiting.WaitPlan)
			for _, result := range results {
				result.ReleaseFunc()
			}
			require.Empty(t, slots.owners)
			require.ElementsMatch(t, ids, slots.releases)
			next, err := schedule()
			require.NoError(t, err)
			require.True(t, next.Acquired)
			require.Equal(t, int64(1), next.Account.ID)
			next.ReleaseFunc()
		})
	}
}
