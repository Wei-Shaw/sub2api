package service

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type zhipuAutoResetTestCall struct {
	resetType string
	recordID  int64
	requestID string
}

type zhipuAutoResetTestQuota struct {
	probe        *CNProviderQuotaProbeResult
	cards        *ZhipuResetCards
	queryErr     error
	listErr      error
	onList       func()
	failFirstUse bool
	useEntered   chan struct{}
	releaseUse   chan struct{}
	enterOnce    sync.Once
	useCalls     atomic.Int32
	mu           sync.Mutex
	calls        []zhipuAutoResetTestCall
}

func (q *zhipuAutoResetTestQuota) QueryUsage(context.Context, int64) (*CNProviderQuotaProbeResult, error) {
	if q.queryErr != nil {
		return nil, q.queryErr
	}
	cp := *q.probe
	cp.Tiers = append([]CNQuotaTier(nil), q.probe.Tiers...)
	return &cp, nil
}

func (q *zhipuAutoResetTestQuota) ListZhipuResetCards(context.Context, int64) (*ZhipuResetCards, error) {
	if q.listErr != nil {
		return nil, q.listErr
	}
	if q.onList != nil {
		q.onList()
	}
	return cloneZhipuResetCards(q.cards), nil
}

func (q *zhipuAutoResetTestQuota) UseZhipuResetCardTargeted(_ context.Context, _ int64, resetType string, recordID int64, requestID string) (*ZhipuResetCardUseResult, error) {
	if resetType == "" || recordID <= 0 || requestID == "" {
		panic("targeted zhipu reset identifiers must be present")
	}
	callNum := q.useCalls.Add(1)
	q.mu.Lock()
	q.calls = append(q.calls, zhipuAutoResetTestCall{resetType: resetType, recordID: recordID, requestID: requestID})
	q.mu.Unlock()
	if q.failFirstUse && callNum == 1 {
		return nil, context.DeadlineExceeded
	}
	if q.useEntered != nil {
		q.enterOnce.Do(func() { close(q.useEntered) })
	}
	if q.releaseUse != nil {
		<-q.releaseUse
	}
	return &ZhipuResetCardUseResult{
		Provider:              PlatformZhipu,
		Success:               true,
		ResetType:             resetType,
		Window:                zhipuResetWindow(resetType),
		RecordID:              recordID,
		WeekResetsLeft:        max(0, len(q.cards.WeekCards)-1),
		FiveHourResetsLeft:    len(q.cards.FiveHourCards),
		AccountStateRecovered: true,
	}, nil
}

func newTestZhipuCodingAccount(id int64, extra map[string]any) *Account {
	return &Account{
		ID:          id,
		Platform:    PlatformZhipu,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"api_key":      "test-key",
			"account_mode": AccountModeCoding,
			"base_url":     "https://open.bigmodel.cn/api/coding/paas/v4",
		},
		Extra: extra,
	}
}

func newTestZhipuAutoResetCoordinator() *IdempotencyCoordinator {
	cfg := DefaultIdempotencyConfig()
	cfg.ObserveOnly = false
	cfg.ProcessingTimeout = time.Second
	return NewIdempotencyCoordinator(newInMemoryIdempotencyRepo(), cfg)
}

func TestNormalizeZhipuAutoResetExtra(t *testing.T) {
	codingCreds := map[string]any{
		"account_mode": AccountModeCoding,
		"base_url":     "https://open.bigmodel.cn/api/coding/paas/v4",
	}

	t.Run("defaults disabled and 100 percent thresholds", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(1, nil)
		cfg := ResolveZhipuAutoResetConfig(acc)
		require.False(t, cfg.Enabled)
		require.Equal(t, 1.0, cfg.Threshold5h)
		require.Equal(t, 1.0, cfg.Threshold7d)
		require.False(t, cfg.Disabled5h)
		require.False(t, cfg.Disabled7d)
	})

	t.Run("fills defaults and strips runtime keys when enabled", func(t *testing.T) {
		out, err := normalizeZhipuAutoResetExtra(PlatformZhipu, AccountTypeAPIKey, false, codingCreds, map[string]any{
			ZhipuAutoResetEnabledExtraKey: true,
			ZhipuAutoResetStateExtraKey:   map[string]any{"status": "success"},
			ZhipuFairUseLimitedAtExtraKey: "2026-12-22T01:00:00Z",
		})
		require.NoError(t, err)
		require.Equal(t, 1.0, out[ZhipuAutoReset5hThresholdExtraKey])
		require.Equal(t, 1.0, out[ZhipuAutoReset7dThresholdExtraKey])
		require.NotContains(t, out, ZhipuAutoResetStateExtraKey)
		require.NotContains(t, out, ZhipuFairUseLimitedAtExtraKey)
	})

	t.Run("rejects ineligible accounts", func(t *testing.T) {
		_, err := normalizeZhipuAutoResetExtra(PlatformZhipu, AccountTypeAPIKey, false, map[string]any{"account_mode": "payg"}, map[string]any{
			ZhipuAutoResetEnabledExtraKey: true,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "only supported for Zhipu GLM coding plan")

		_, err = normalizeZhipuAutoResetExtra(PlatformZhipu, AccountTypeAPIKey, false, map[string]any{
			"account_mode": AccountModeCoding,
			"base_url":     "https://api.z.ai/api/coding/paas/v4",
		}, map[string]any{
			ZhipuAutoResetEnabledExtraKey: true,
		})
		require.Error(t, err)
	})

	t.Run("rejects both windows disabled or out-of-range thresholds", func(t *testing.T) {
		_, err := normalizeZhipuAutoResetExtra(PlatformZhipu, AccountTypeAPIKey, false, codingCreds, map[string]any{
			ZhipuAutoResetEnabledExtraKey:    true,
			ZhipuAutoReset5hDisabledExtraKey: true,
			ZhipuAutoReset7dDisabledExtraKey: true,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "at least one")

		_, err = normalizeZhipuAutoResetExtra(PlatformZhipu, AccountTypeAPIKey, false, codingCreds, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset5hThresholdExtraKey: 0,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "between 0.001 and 1.0")
	})

	t.Run("supports adaptive chat_completions base URL", func(t *testing.T) {
		adaptiveCreds := map[string]any{
			"account_mode": AccountModeCoding,
			"api_protocol": APIProtocolAdaptive,
			"api_base_urls": map[string]any{
				APIProtocolChatCompletions: "https://open.bigmodel.cn/api/coding/paas/v4",
			},
		}
		_, err := normalizeZhipuAutoResetExtra(PlatformZhipu, AccountTypeAPIKey, false, adaptiveCreds, map[string]any{
			ZhipuAutoResetEnabledExtraKey: true,
		})
		require.NoError(t, err)
	})
}

func TestZhipuAutoResetSelectionMatrix(t *testing.T) {
	now := time.Now().UTC()
	baseExtra := func(used5h, used7d float64) map[string]any {
		return map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset5hThresholdExtraKey: 1.0,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_5h_used_percent":           used5h,
			"zhipu_weekly_used_percent":       used7d,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
		}
	}

	t.Run("5h and 7d both exhausted uses only earliest weekly card", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(11, baseExtra(100, 100))
		repo := &autoResetTestAccountRepo{account: acc}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{
					{Window: "5h", UsedPercent: 100, ResetAt: now.Add(time.Hour).Format(time.RFC3339)},
					{Window: "weekly", UsedPercent: 100, ResetAt: now.Add(24 * time.Hour).Format(time.RFC3339)},
				},
			},
			cards: &ZhipuResetCards{
				WeekCards: []ZhipuResetCard{
					{RecordID: 202, ExpireTime: "2026-12-27 23:59:59", Available: true},
					{RecordID: 101, ExpireTime: "2026-12-22 23:59:59", Available: true},
				},
				FiveHourCards: []ZhipuResetCard{
					{RecordID: 303, ExpireTime: "2026-12-22 20:00:00", Available: true},
				},
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		require.NoError(t, svc.evaluateAccount(context.Background(), acc.ID))
		require.Equal(t, int32(1), quota.useCalls.Load())
		require.Equal(t, ZhipuResetTypeWeek, quota.calls[0].resetType)
		require.Equal(t, int64(101), quota.calls[0].recordID)
		state := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.NotNil(t, state)
		require.Equal(t, ZhipuAutoResetStatusSuccess, state.Status)
		require.Equal(t, "5h+7d", state.TriggerWindow)
		encoded, err := json.Marshal(state)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), "101")
	})

	t.Run("5h only with only weekly card never burns weekly card", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(12, baseExtra(100, 20))
		repo := &autoResetTestAccountRepo{account: acc}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{
					{Window: "5h", UsedPercent: 100, ResetAt: now.Add(time.Hour).Format(time.RFC3339)},
					{Window: "weekly", UsedPercent: 20, ResetAt: now.Add(24 * time.Hour).Format(time.RFC3339)},
				},
			},
			cards: &ZhipuResetCards{
				WeekCards:     []ZhipuResetCard{{RecordID: 101, ExpireTime: "2026-12-22 23:59:59", Available: true}},
				FiveHourCards: []ZhipuResetCard{},
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		require.NoError(t, svc.evaluateAccount(context.Background(), acc.ID))
		require.Equal(t, int32(0), quota.useCalls.Load())
		state := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.NotNil(t, state)
		require.Equal(t, ZhipuAutoResetStatusNoCredit, state.Status)
		require.Equal(t, "NO_5H_RESET_CARD", state.ErrorCode)
	})

	t.Run("7d only with only 5h card never burns 5h card", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(13, baseExtra(10, 100))
		repo := &autoResetTestAccountRepo{account: acc}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{
					{Window: "5h", UsedPercent: 10, ResetAt: now.Add(time.Hour).Format(time.RFC3339)},
					{Window: "weekly", UsedPercent: 100, ResetAt: now.Add(24 * time.Hour).Format(time.RFC3339)},
				},
			},
			cards: &ZhipuResetCards{
				WeekCards:     []ZhipuResetCard{},
				FiveHourCards: []ZhipuResetCard{{RecordID: 303, ExpireTime: "2026-12-22 23:59:59", Available: true}},
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		require.NoError(t, svc.evaluateAccount(context.Background(), acc.ID))
		require.Equal(t, int32(0), quota.useCalls.Load())
		state := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.NotNil(t, state)
		require.Equal(t, ZhipuAutoResetStatusNoCredit, state.Status)
		require.Equal(t, "NO_WEEK_RESET_CARD", state.ErrorCode)
	})

	t.Run("disabled window does not trigger even at 100 percent", func(t *testing.T) {
		extra := baseExtra(100, 30)
		extra[ZhipuAutoReset5hDisabledExtraKey] = true
		acc := newTestZhipuCodingAccount(14, extra)
		repo := &autoResetTestAccountRepo{account: acc}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{
					{Window: "5h", UsedPercent: 100},
					{Window: "weekly", UsedPercent: 30},
				},
			},
			cards: &ZhipuResetCards{
				FiveHourCards: []ZhipuResetCard{{RecordID: 303, ExpireTime: "2026-12-22 23:59:59", Available: true}},
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		require.NoError(t, svc.evaluateAccount(context.Background(), acc.ID))
		require.Equal(t, int32(0), quota.useCalls.Load())
	})
}

func TestZhipuAutoResetIdempotencyAndAntiSwitch(t *testing.T) {
	now := time.Now().UTC()

	t.Run("concurrent instances consume once", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(21, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset5hThresholdExtraKey: 1.0,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       100.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
		})
		repo := &autoResetTestAccountRepo{account: acc}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100, ResetAt: now.Add(24 * time.Hour).Format(time.RFC3339)}},
			},
			cards:      &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 55, ExpireTime: "2026-12-22 23:59:59", Available: true}}},
			useEntered: make(chan struct{}),
			releaseUse: make(chan struct{}),
		}
		coord := newTestZhipuAutoResetCoordinator()
		svcA := NewZhipuQuotaAutoResetService(repo, quota, coord, nil, nil)
		svcB := NewZhipuQuotaAutoResetService(repo, quota, coord, nil, nil)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = svcA.evaluateAccount(context.Background(), acc.ID)
		}()
		<-quota.useEntered
		go func() {
			defer wg.Done()
			_ = svcB.evaluateAccount(context.Background(), acc.ID)
		}()
		time.Sleep(50 * time.Millisecond)
		close(quota.releaseUse)
		wg.Wait()

		require.Equal(t, int32(1), quota.useCalls.Load())
	})

	t.Run("retry refuses switching cards if original disappeared", func(t *testing.T) {
		resetAt := now.Add(24 * time.Hour).Format(time.RFC3339)
		cycleHash := shortZhipuAutoResetHash("5h:|7d:" + resetAt + "|type:WEEK")
		acc := newTestZhipuCodingAccount(22, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       100.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
			ZhipuAutoResetStateExtraKey: ZhipuAutoResetState{
				Status:           ZhipuAutoResetStatusFailed,
				AttemptCycleHash: cycleHash,
				AttemptCardHash:  shortZhipuAutoResetHash("WEEK:101"),
			},
		})
		repo := &autoResetTestAccountRepo{account: acc}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100, ResetAt: resetAt}},
			},
			cards: &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 202, ExpireTime: "2026-12-27 23:59:59", Available: true}}},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		err := svc.evaluateAccount(context.Background(), acc.ID)
		require.Error(t, err)
		require.Equal(t, int32(0), quota.useCalls.Load())
		state := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.NotNil(t, state)
		require.Equal(t, "ZHIPU_AUTO_RESET_ORIGINAL_CARD_UNAVAILABLE", state.ErrorCode)
	})
}

type zhipuFairUseTestAccountRepo struct {
	autoResetTestAccountRepo
}

func (r *zhipuFairUseTestAccountRepo) SetRateLimited(context.Context, int64, time.Time) error {
	return nil
}

func TestZhipuAutoResetFairUse1313Pause(t *testing.T) {
	now := time.Now().UTC()

	require.True(t, isZhipuFairUseErrorBody([]byte(`{"error":{"code":"1313","message":"fair use limit"}}`)))
	require.True(t, isZhipuFairUseErrorBody([]byte(`{"code":1313,"msg":"fair use"}`)))
	require.False(t, isZhipuFairUseErrorBody([]byte(`{"error":{"code":"1302","message":"rate limit"}}`)))

	t.Run("pauses when zhipu_fair_use_limited_at is recent", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(31, map[string]any{
			ZhipuAutoResetEnabledExtraKey: true,
			ZhipuFairUseLimitedAtExtraKey: now.Add(-time.Hour).Format(time.RFC3339),
			"zhipu_weekly_used_percent":   100.0,
		})
		repo := &autoResetTestAccountRepo{account: acc}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{Provider: PlatformZhipu, Success: true},
			cards: &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 1, Available: true}}},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		require.NoError(t, svc.evaluateAccount(context.Background(), acc.ID))
		require.Equal(t, int32(0), quota.useCalls.Load())
		state := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.NotNil(t, state)
		require.Equal(t, ZhipuAutoResetStatusPausedRisk, state.Status)
		require.Equal(t, "ZHIPU_FAIR_USE_1313", state.ErrorCode)
	})

	t.Run("HandleUpstreamError records 1313 timestamp for zhipu", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(32, nil)
		repo := &zhipuFairUseTestAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		rl := &RateLimitService{accountRepo: repo}
		_ = rl.HandleUpstreamError(
			context.Background(),
			acc,
			http.StatusTooManyRequests,
			http.Header{},
			[]byte(`{"error":{"code":"1313","message":"fair use limit"}}`),
		)
		repo.mu.Lock()
		raw := repo.account.Extra[ZhipuFairUseLimitedAtExtraKey]
		repo.mu.Unlock()
		require.NotEmpty(t, raw)
		rawStr, ok := raw.(string)
		require.True(t, ok)
		_, err := time.Parse(time.RFC3339, rawStr)
		require.NoError(t, err)
	})
}

type zhipuHookedResetUpstream struct {
	*zhipuResetUpstream
	once        sync.Once
	onFirstList func()
}

func (u *zhipuHookedResetUpstream) Do(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	resp, err := u.zhipuResetUpstream.Do(req, proxyURL, accountID, concurrency)
	if u.onFirstList != nil && strings.Contains(req.URL.String(), "/customer-package-reset/list") {
		u.once.Do(u.onFirstList)
	}
	return resp, err
}

func (u *zhipuHookedResetUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	resp, err := u.zhipuResetUpstream.DoWithTLS(req, proxyURL, accountID, concurrency, profile)
	if u.onFirstList != nil && strings.Contains(req.URL.String(), "/customer-package-reset/list") {
		u.once.Do(u.onFirstList)
	}
	return resp, err
}

func TestZhipuAutoResetRequiresExplicitBooleanOptIn(t *testing.T) {
	now := time.Now().UTC()
	for _, enabled := range []any{nil, false, "true", "1", 1, float64(1), json.Number("1"), true} {
		acc := newTestZhipuCodingAccount(41, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     enabled,
			ZhipuAutoReset5hThresholdExtraKey: 1.0,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       100.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
		})
		require.Equal(t, enabled == true, ResolveZhipuAutoResetConfig(acc).Enabled, "unexpected enabled state for %T(%v)", enabled, enabled)

		repo := &autoResetTestAccountRepo{account: acc}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu,
				Success:  true,
				Tiers: []CNQuotaTier{
					{Window: "weekly", UsedPercent: 100, ResetAt: now.Add(24 * time.Hour).Format(time.RFC3339)},
				},
			},
			cards: &ZhipuResetCards{
				WeekCards: []ZhipuResetCard{{RecordID: 301, ExpireTime: "2026-12-30 23:59:59", Available: true}},
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		if enabled == true {
			require.EqualValues(t, 1, quota.useCalls.Load())
		} else {
			require.Zero(t, quota.useCalls.Load(), "auto-reset must stay off for %T(%v)", enabled, enabled)
		}
	}
}

func TestZhipuAutoResetRechecksOptInBeforePostUse(t *testing.T) {
	now := time.Now().UTC()

	t.Run("worker aborts before targeted use when toggle disabled during probing", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(51, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset5hThresholdExtraKey: 1.0,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       100.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
		})
		repo := &autoResetTestAccountRepo{account: acc}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu,
				Success:  true,
				Tiers: []CNQuotaTier{
					{Window: "weekly", UsedPercent: 100, ResetAt: now.Add(24 * time.Hour).Format(time.RFC3339)},
				},
			},
			cards: &ZhipuResetCards{
				WeekCards: []ZhipuResetCard{{RecordID: 301, ExpireTime: "2026-12-30 23:59:59", Available: true}},
			},
			onList: func() {
				repo.setExtraForTest(ZhipuAutoResetEnabledExtraKey, false)
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.Zero(t, quota.useCalls.Load())
	})

	t.Run("targeted use rechecks opt-in before POST use while manual use remains available", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(52, map[string]any{
			ZhipuAutoResetEnabledExtraKey: true,
		})
		repo := &autoResetTestAccountRepo{account: acc}
		baseUpstream := &zhipuResetUpstream{
			responses: []zhipuResetResponse{
				zhipuOK(zhipuResetListBody),
				zhipuOK(zhipuResetListBody),
				zhipuOK(zhipuResetUseOKBody),
				zhipuOK(zhipuResetListAfterWeekUse),
				zhipuOK(zhipuResetQuotaBody),
			},
		}
		hooked := &zhipuHookedResetUpstream{
			zhipuResetUpstream: baseUpstream,
			onFirstList: func() {
				repo.setExtraForTest(ZhipuAutoResetEnabledExtraKey, false)
			},
		}
		svc := NewCNProviderQuotaService(repo, nil, hooked, nil)
		_, err := svc.UseZhipuResetCardTargeted(t.Context(), acc.ID, ZhipuResetTypeWeek, 301, "req-auto-1")
		require.Error(t, err)
		require.Equal(t, "ZHIPU_AUTO_RESET_DISABLED", infraerrors.Reason(err))
		require.Equal(t, 0, baseUpstream.countPath("/customer-package-reset/use"))

		res, err := svc.UseZhipuResetCard(t.Context(), acc.ID, ZhipuResetCardUseRequest{ResetType: ZhipuResetTypeWeek, RecordID: 301})
		require.NoError(t, err)
		require.True(t, res.Success)
		require.Equal(t, 1, baseUpstream.countPath("/customer-package-reset/use"))
	})

	t.Run("targeted use aborts when fair-use 1313 pause arrives before POST use", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(53, map[string]any{
			ZhipuAutoResetEnabledExtraKey: true,
		})
		repo := &autoResetTestAccountRepo{account: acc}
		baseUpstream := &zhipuResetUpstream{
			responses: []zhipuResetResponse{
				zhipuOK(zhipuResetListBody),
			},
		}
		hooked := &zhipuHookedResetUpstream{
			zhipuResetUpstream: baseUpstream,
			onFirstList: func() {
				repo.setExtraForTest(ZhipuFairUseLimitedAtExtraKey, time.Now().UTC().Format(time.RFC3339))
			},
		}
		svc := NewCNProviderQuotaService(repo, nil, hooked, nil)
		_, err := svc.UseZhipuResetCardTargeted(t.Context(), acc.ID, ZhipuResetTypeWeek, 301, "req-auto-2")
		require.Error(t, err)
		require.Equal(t, "ZHIPU_FAIR_USE_1313", infraerrors.Reason(err))
		require.Equal(t, 0, baseUpstream.countPath("/customer-package-reset/use"))
	})
}
