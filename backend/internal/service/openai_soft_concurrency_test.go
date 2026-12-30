package service

import (
	"context"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// Batch loads deliberately stay at zero: only the shared counter can protect
// the reserve when multiple requests race on the same snapshot.
type softLimitSlots struct {
	schedulerTestConcurrencyCache
	mu   sync.Mutex
	used map[int64]int
}

func (c *softLimitSlots) AcquireAccountSlot(_ context.Context, id int64, limit int, _ string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.used[id] >= limit {
		return false, nil
	}
	c.used[id]++
	return true, nil
}

func (c *softLimitSlots) ReleaseAccountSlot(_ context.Context, id int64, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.used[id]--
	return nil
}

func softLimitService(slots *softLimitSlots, ids ...int64) *OpenAIGatewayService {
	var accounts []Account
	for _, id := range ids {
		accounts = append(accounts, Account{
			ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
			Schedulable: true, Priority: int(id), Concurrency: 4,
			Extra: map[string]any{OpenAISoftConcurrencyExtraKey: float64(2)},
		})
	}
	cfg := &config.Config{}
	cfg.Gateway.Scheduling.StickySessionMaxWaiting = 3
	cfg.Gateway.OpenAIWS.LBTopK = 1
	return &OpenAIGatewayService{
		cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts},
		cache:              &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:old": 1}},
		concurrencyService: NewConcurrencyService(slots),
	}
}

func TestOpenAISoftConcurrencyDefaults(t *testing.T) {
	for _, soft := range []any{nil, 0, -1, 4, 5, "invalid"} {
		account := Account{Platform: PlatformOpenAI, Concurrency: 4, Extra: map[string]any{OpenAISoftConcurrencyExtraKey: soft}}
		require.Equal(t, 4, account.openAIConcurrencyLimit(false))
	}
	account := Account{Platform: PlatformOpenAI, Extra: map[string]any{OpenAISoftConcurrencyExtraKey: 2}}
	require.Zero(t, account.openAIConcurrencyLimit(false))
	account.Platform, account.Concurrency = PlatformAnthropic, 4
	require.Equal(t, 4, account.openAIConcurrencyLimit(false))
}

func TestOpenAISoftConcurrencyBurst(t *testing.T) {
	slots := &softLimitSlots{used: map[int64]int{}}
	scheduler := newDefaultOpenAIAccountScheduler(softLimitService(slots, 1), nil)
	burst := func(session string, boundID int64, limit int) {
		t.Helper()
		type result struct {
			selection *AccountSelectionResult
			err       error
		}
		results := make(chan result, 16)
		for range cap(results) {
			go func() {
				selection, _, err := scheduler.Select(context.Background(), OpenAIAccountScheduleRequest{
					Platform: PlatformOpenAI, SessionHash: session, StickyAccountID: boundID, RequestedModel: "gpt-5.1",
				})
				results <- result{selection, err}
			}()
		}
		acquired := 0
		for range cap(results) {
			r := <-results
			require.NoError(t, r.err)
			if r.selection.Acquired {
				acquired++
				t.Cleanup(r.selection.ReleaseFunc)
			} else {
				require.NotNil(t, r.selection.WaitPlan)
				require.Equal(t, limit, r.selection.WaitPlan.MaxConcurrency)
			}
		}
		require.Equal(t, 2, acquired)
	}
	burst("", 0, 2)
	burst("old", 1, 4)
}

func TestOpenAISoftConcurrencyLegacy(t *testing.T) {
	for _, mode := range []string{"single", "batch", "batch-error"} {
		t.Run(mode, func(t *testing.T) {
			slots := &softLimitSlots{used: map[int64]int{1: 2}}
			svc := softLimitService(slots, 1)
			svc.cfg.Gateway.Scheduling.LoadBatchEnabled = mode != "single"
			if mode == "batch-error" {
				slots.loadBatchErr = context.DeadlineExceeded
			}
			selectAccount := func(session string) *AccountSelectionResult {
				r, err := svc.SelectAccountWithLoadAwareness(context.Background(), nil, session, "gpt-5.1", nil)
				require.NoError(t, err)
				return r
			}
			for range 2 {
				queued := selectAccount("new")
				require.False(t, queued.Acquired)
				require.NotNil(t, queued.WaitPlan)
				require.Equal(t, 2, queued.WaitPlan.MaxConcurrency)
			}
			sticky := selectAccount("old")
			require.True(t, sticky.Acquired)
			sticky.ReleaseFunc()
			require.Equal(t, 2, slots.used[1])
		})
	}
}

func TestOpenAISoftConcurrencyUnsupportedModel(t *testing.T) {
	groupID := int64(1)
	for _, tc := range []struct {
		mode, advanced, weighted string
	}{
		{"single", "false", "false"},
		{"batch", "false", "false"},
		{"strict", "true", "false"},
		{"weighted", "true", "true"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
			slots := &softLimitSlots{used: map[int64]int{1: 2, 2: 2}}
			accounts := []Account{
				stickyTestAccount(1, 1, groupID, stickyModelCreds("original")),
				stickyTestAccount(2, 2, groupID, stickyModelCreds("alternate")),
			}
			for i := range accounts {
				accounts[i].Extra = map[string]any{OpenAISoftConcurrencyExtraKey: 2}
			}
			svc := softLimitService(slots)
			svc.accountRepo = stubOpenAIAccountRepo{accounts: accounts}
			svc.cfg.Gateway.Scheduling.LoadBatchEnabled = tc.mode != "single"
			svc.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService(tc.advanced, tc.weighted)
			selectModel := func(model string) *AccountSelectionResult {
				t.Helper()
				sel, _, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", "old", model, nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				return sel
			}
			// A temporary model switch cannot borrow the other account's reserve.
			queued := selectModel("alternate")
			require.False(t, queued.Acquired)
			require.NotNil(t, queued.WaitPlan)
			require.Equal(t, int64(2), queued.WaitPlan.AccountID)
			require.Equal(t, 2, queued.WaitPlan.MaxConcurrency)
			require.True(t, queued.PreserveStickyBinding())

			slots.used[2] = 1
			alternate := selectModel("alternate")
			require.True(t, alternate.Acquired)
			require.Equal(t, int64(2), alternate.Account.ID)
			require.True(t, alternate.PreserveStickyBinding())
			alternate.ReleaseFunc()
			boundID, err := svc.getStickySessionAccountID(context.Background(), &groupID, "old")
			require.NoError(t, err)
			require.Equal(t, int64(1), boundID)
			original := selectModel("original")
			require.True(t, original.Acquired)
			require.Equal(t, int64(1), original.Account.ID)
			original.ReleaseFunc()
		})
	}
}

func TestOpenAISoftConcurrencyWeighted(t *testing.T) {
	slots := &softLimitSlots{used: map[int64]int{1: 2}}
	scheduler := newDefaultOpenAIAccountScheduler(softLimitService(slots, 1, 2), nil)
	for _, req := range []OpenAIAccountScheduleRequest{
		{SessionHash: "old", StickyAccountID: 1},
		{StickyPreviousAccountID: 1, PreviousResponseCanMove: true},
		{SessionHash: "new"},
	} {
		req.Platform = PlatformOpenAI
		req.StickyWeighted = true
		req.RequestedModel = "gpt-5.1"
		r, _, err := scheduler.Select(context.Background(), req)
		require.NoError(t, err)
		require.True(t, r.Acquired)
		if req.SessionHash == "new" {
			require.Equal(t, int64(2), r.Account.ID)
		} else {
			require.Equal(t, int64(1), r.Account.ID)
		}
		r.ReleaseFunc()
	}
}
