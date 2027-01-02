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

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type zhipuAutoResetTestCall struct {
	resetType string
	recordID  int64
	requestID string
}

type zhipuAutoResetTestQuota struct {
	mu           sync.Mutex
	probe        *CNProviderQuotaProbeResult
	cards        *ZhipuResetCards
	queryErr     error
	listErr      error
	onList       func()
	onUse        func(callNum int32, resetType string, recordID int64, requestID string) (*ZhipuResetCardUseResult, error)
	failFirstUse bool
	useEntered   chan struct{}
	releaseUse   chan struct{}
	enterOnce    sync.Once
	queryCalls   atomic.Int32
	listCalls    atomic.Int32
	useCalls     atomic.Int32
	calls        []zhipuAutoResetTestCall
}

func (q *zhipuAutoResetTestQuota) QueryUsage(context.Context, int64) (*CNProviderQuotaProbeResult, error) {
	q.queryCalls.Add(1)
	q.mu.Lock()
	queryErr := q.queryErr
	probe := q.probe
	var cp CNProviderQuotaProbeResult
	if probe != nil {
		cp = *probe
		cp.Tiers = append([]CNQuotaTier(nil), probe.Tiers...)
	}
	q.mu.Unlock()
	if queryErr != nil {
		return nil, queryErr
	}
	return &cp, nil
}

func (q *zhipuAutoResetTestQuota) ListZhipuResetCards(context.Context, int64) (*ZhipuResetCards, error) {
	q.listCalls.Add(1)
	q.mu.Lock()
	listErr := q.listErr
	onList := q.onList
	cards := cloneZhipuResetCards(q.cards)
	q.mu.Unlock()
	if listErr != nil {
		return nil, listErr
	}
	if onList != nil {
		onList()
	}
	return cards, nil
}

func (q *zhipuAutoResetTestQuota) UseZhipuResetCardTargeted(_ context.Context, _ int64, resetType string, recordID int64, requestID string) (*ZhipuResetCardUseResult, error) {
	if resetType == "" || recordID <= 0 || requestID == "" {
		panic("targeted zhipu reset identifiers must be present")
	}
	callNum := q.useCalls.Add(1)
	q.mu.Lock()
	q.calls = append(q.calls, zhipuAutoResetTestCall{resetType: resetType, recordID: recordID, requestID: requestID})
	onUse := q.onUse
	failFirstUse := q.failFirstUse
	useEntered := q.useEntered
	releaseUse := q.releaseUse
	weekLeft := 0
	fiveHourLeft := 0
	if q.cards != nil {
		weekLeft = len(q.cards.WeekCards)
		fiveHourLeft = len(q.cards.FiveHourCards)
	}
	q.mu.Unlock()
	if onUse != nil {
		return onUse(callNum, resetType, recordID, requestID)
	}
	if failFirstUse && callNum == 1 {
		return nil, context.DeadlineExceeded
	}
	if useEntered != nil {
		q.enterOnce.Do(func() { close(useEntered) })
	}
	if releaseUse != nil {
		<-releaseUse
	}
	return &ZhipuResetCardUseResult{
		Provider:              PlatformZhipu,
		Success:               true,
		ResetType:             resetType,
		Window:                zhipuResetWindow(resetType),
		RecordID:              recordID,
		WeekResetsLeft:        max(0, weekLeft-1),
		FiveHourResetsLeft:    fiveHourLeft,
		AccountStateRecovered: true,
	}, nil
}

type zhipuCountingAccountRepo struct {
	autoResetTestAccountRepo
	updateExtraCalls atomic.Int32
}

func (r *zhipuCountingAccountRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	acc, err := r.autoResetTestAccountRepo.GetByID(ctx, id)
	if err != nil || acc == nil {
		return acc, err
	}
	r.mu.Lock()
	if acc.Credentials != nil {
		creds := make(map[string]any, len(acc.Credentials))
		for k, v := range acc.Credentials {
			creds[k] = v
		}
		acc.Credentials = creds
	}
	r.mu.Unlock()
	return acc, nil
}

func (r *zhipuCountingAccountRepo) UpdateExtra(ctx context.Context, id int64, updates map[string]any) error {
	r.updateExtraCalls.Add(1)
	return r.autoResetTestAccountRepo.UpdateExtra(ctx, id, updates)
}

func drainZhipuAuditLogs(audit *AuditLogService) []*AuditLog {
	var logs []*AuditLog
	for {
		select {
		case entry := <-audit.queue:
			logs = append(logs, entry)
		default:
			return logs
		}
	}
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
		cycleHash := shortZhipuAutoResetHash(zhipuAutoResetCycleSeed(ZhipuResetTypeWeek, "", resetAt))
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

type zhipuRateLimitTestRepo struct {
	AccountRepository
	onSetRateLimited func()
}

func (r *zhipuRateLimitTestRepo) SetRateLimited(context.Context, int64, time.Time) error {
	if r.onSetRateLimited != nil {
		r.onSetRateLimited()
	}
	return nil
}

func (r *zhipuRateLimitTestRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	return nil
}

func (r *zhipuRateLimitTestRepo) UpdateExtra(context.Context, int64, map[string]any) error {
	return nil
}

type zhipuSettingRepoStub struct {
	SettingRepository
	data map[string]string
}

func (r *zhipuSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	if v, ok := r.data[key]; ok {
		return v, nil
	}
	return "", ErrSettingNotFound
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
			"zhipu_usage_updated_at":      time.Now().UTC().Format(time.RFC3339),
			"zhipu_weekly_used_percent":   100.0,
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
			"zhipu_usage_updated_at":      time.Now().UTC().Format(time.RFC3339),
			"zhipu_weekly_used_percent":   100.0,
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

func TestZhipuAutoResetFailureNotCachedAndBacksOff(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name      string
		errCode   string
		status    int
		retryWait time.Duration
	}{
		{name: "network failure", errCode: ZhipuResetErrRequestFailed, retryWait: zhipuAutoResetRedeemFailureRetryAfter},
		{name: "upstream 502", errCode: ZhipuResetErrUpstream, status: http.StatusBadGateway, retryWait: zhipuAutoResetRedeemFailureRetryAfter},
		{name: "auth 401", errCode: ZhipuResetErrAuthFailed, status: http.StatusUnauthorized, retryWait: zhipuAutoResetTerminalFailureRetryAfter},
		{name: "business rejection", errCode: ZhipuResetErrRejected, status: http.StatusOK, retryWait: zhipuAutoResetTerminalFailureRetryAfter},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			acc := newTestZhipuCodingAccount(61, map[string]any{
				ZhipuAutoResetEnabledExtraKey:     true,
				ZhipuAutoReset5hThresholdExtraKey: 1.0,
				ZhipuAutoReset7dThresholdExtraKey: 1.0,
				"zhipu_weekly_used_percent":       100.0,
				"zhipu_usage_updated_at":          now.Format(time.RFC3339),
				"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
			})
			repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
			idemRepo := newInMemoryIdempotencyRepo()
			cfg := DefaultIdempotencyConfig()
			cfg.ObserveOnly = false
			cfg.FailedRetryBackoff = 0
			coord := NewIdempotencyCoordinator(idemRepo, cfg)
			audit := NewAuditLogService(nil, nil)

			resetAt7d := now.Add(48 * time.Hour).Format(time.RFC3339)
			var firstReqID string
			var secondReqID string
			quota := &zhipuAutoResetTestQuota{
				probe: &CNProviderQuotaProbeResult{
					Provider: PlatformZhipu, Success: true,
					Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100, ResetAt: resetAt7d}},
				},
				cards: &ZhipuResetCards{
					WeekCards: []ZhipuResetCard{{RecordID: 101, ExpireTime: "2026-12-30 23:59:59", Available: true}},
				},
				onUse: func(callNum int32, resetType string, recordID int64, requestID string) (*ZhipuResetCardUseResult, error) {
					if callNum == 1 {
						firstReqID = requestID
						return &ZhipuResetCardUseResult{
							Provider:           PlatformZhipu,
							Success:            false,
							ResetType:          resetType,
							Window:             zhipuResetWindow(resetType),
							RecordID:           recordID,
							StatusCode:         tc.status,
							ErrorCode:          tc.errCode,
							Error:              "simulated failure",
							WeekResetsLeft:     1,
							FiveHourResetsLeft: 0,
							Cards:              &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 101, Available: true}}},
						}, nil
					}
					secondReqID = requestID
					return &ZhipuResetCardUseResult{
						Provider:              PlatformZhipu,
						Success:               true,
						ResetType:             resetType,
						Window:                zhipuResetWindow(resetType),
						RecordID:              recordID,
						WeekResetsLeft:        0,
						FiveHourResetsLeft:    0,
						AccountStateRecovered: true,
					}, nil
				},
			}

			svc := NewZhipuQuotaAutoResetService(repo, quota, coord, audit, nil)
			err := svc.evaluateAccount(t.Context(), acc.ID)
			require.Error(t, err)
			require.Equal(t, tc.errCode, infraerrors.Reason(err))
			require.EqualValues(t, 1, quota.useCalls.Load())
			require.Len(t, drainZhipuAuditLogs(audit), 1)

			// Verify idempotency record is failed_retryable, never succeeded.
			cycleHash := shortZhipuAutoResetHash(zhipuAutoResetCycleSeed(ZhipuResetTypeWeek, "", resetAt7d))
			cardHash := shortZhipuAutoResetHash("WEEK:101")
			stableKey := "zarc:61:" + cardHash + ":" + cycleHash
			rec, getErr := idemRepo.GetByScopeAndKeyHash(t.Context(), "zhipu_auto_reset_card", HashIdempotencyKey(stableKey))
			require.NoError(t, getErr)
			require.NotNil(t, rec)
			require.Equal(t, IdempotencyStatusFailedRetryable, rec.Status)

			// Repeated scans during backoff perform 0 upstream calls, 0 writes, 0 audits.
			queriesAfterFail := quota.queryCalls.Load()
			listsAfterFail := quota.listCalls.Load()
			writesAfterFail := repo.updateExtraCalls.Load()
			// Even if cached usage drops below threshold, Failed state is preserved during backoff.
			repo.setExtraForTest("zhipu_weekly_used_percent", 10.0)
			for range 3 {
				require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
			}
			require.Equal(t, queriesAfterFail, quota.queryCalls.Load())
			require.Equal(t, listsAfterFail, quota.listCalls.Load())
			require.Equal(t, writesAfterFail, repo.updateExtraCalls.Load())
			require.Empty(t, drainZhipuAuditLogs(audit))
			require.Equal(t, ZhipuAutoResetStatusFailed, zhipuAutoResetStateFromExtra(repo.account.Extra).Status)

			// Expire backoff and verify retry reclaims the same idempotency key and succeeds.
			repo.setExtraForTest("zhipu_weekly_used_percent", 100.0)
			state := zhipuAutoResetStateFromExtra(repo.account.Extra)
			state.LastResultAt = now.Add(-tc.retryWait - time.Second).Format(time.RFC3339)
			repo.setExtraForTest(ZhipuAutoResetStateExtraKey, state)
			require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
			require.EqualValues(t, 2, quota.useCalls.Load())
			require.Equal(t, firstReqID, secondReqID)
			finalState := zhipuAutoResetStateFromExtra(repo.account.Extra)
			require.Equal(t, ZhipuAutoResetStatusSuccess, finalState.Status)
			logs := drainZhipuAuditLogs(audit)
			require.Len(t, logs, 1)
			require.Equal(t, "success", logs[0].Extra["result_code"])
		})
	}
}

func TestZhipuAutoResetCycleSeedAndAttemptClearing(t *testing.T) {
	now := time.Now().UTC()

	t.Run("weekly timeout crossing 5h boundary keeps same cycle hash and request id", func(t *testing.T) {
		reset7d := now.Add(72 * time.Hour).Format(time.RFC3339)
		acc := newTestZhipuCodingAccount(71, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       100.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
		})
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		cfg := DefaultIdempotencyConfig()
		cfg.ObserveOnly = false
		cfg.FailedRetryBackoff = 0
		coord := NewIdempotencyCoordinator(newInMemoryIdempotencyRepo(), cfg)
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{
					{Window: "5h", UsedPercent: 100, ResetAt: now.Add(time.Hour).Format(time.RFC3339)},
					{Window: "weekly", UsedPercent: 100, ResetAt: reset7d},
				},
			},
			cards: &ZhipuResetCards{
				WeekCards: []ZhipuResetCard{{RecordID: 101, ExpireTime: "2026-12-30 23:59:59", Available: true}},
			},
			failFirstUse: true,
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, coord, nil, nil)
		require.ErrorIs(t, svc.evaluateAccount(t.Context(), acc.ID), context.DeadlineExceeded)
		firstState := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.NotEmpty(t, firstState.AttemptCycleHash)
		require.NotEmpty(t, firstState.AttemptCardHash)

		// Advance 5h reset timestamp, keep 7d reset timestamp unchanged, expire backoff.
		firstState.LastResultAt = now.Add(-zhipuAutoResetRedeemFailureRetryAfter - time.Second).Format(time.RFC3339)
		repo.setExtraForTest(ZhipuAutoResetStateExtraKey, firstState)
		quota.mu.Lock()
		quota.probe.Tiers[0].ResetAt = now.Add(6 * time.Hour).Format(time.RFC3339)
		quota.mu.Unlock()

		// If original card 101 disappeared, refuse switching to card 202.
		quota.mu.Lock()
		quota.cards.WeekCards = []ZhipuResetCard{{RecordID: 202, ExpireTime: "2026-12-31 23:59:59", Available: true}}
		quota.mu.Unlock()
		err := svc.evaluateAccount(t.Context(), acc.ID)
		require.Error(t, err)
		require.Equal(t, "ZHIPU_AUTO_RESET_ORIGINAL_CARD_UNAVAILABLE", infraerrors.Reason(err))
		require.EqualValues(t, 1, quota.useCalls.Load())

		// Restore original card 101 and expire backoff: same request ID is reused.
		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		st.LastResultAt = now.Add(-zhipuAutoResetTerminalFailureRetryAfter - time.Second).Format(time.RFC3339)
		repo.setExtraForTest(ZhipuAutoResetStateExtraKey, st)
		quota.mu.Lock()
		quota.cards.WeekCards = []ZhipuResetCard{
			{RecordID: 101, ExpireTime: "2026-12-30 23:59:59", Available: true},
			{RecordID: 202, ExpireTime: "2026-12-31 23:59:59", Available: true},
		}
		quota.mu.Unlock()
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.EqualValues(t, 2, quota.useCalls.Load())
		require.Equal(t, quota.calls[0].requestID, quota.calls[1].requestID)
		require.Equal(t, int64(101), quota.calls[1].recordID)
	})

	t.Run("5h cycle seed ignores 7d reset timestamp changes", func(t *testing.T) {
		seedA := zhipuAutoResetCycleSeed(ZhipuResetTypeFiveHour, "2026-12-29T12:00:00Z", "2026-12-31T00:00:00Z")
		seedB := zhipuAutoResetCycleSeed(ZhipuResetTypeFiveHour, "2026-12-29T12:00:00Z", "2027-01-07T00:00:00Z")
		require.Equal(t, seedA, seedB)
	})

	for name, resetAt := range map[string]string{
		"empty nextResetTime":     "",
		"unchanged nextResetTime": now.Add(48 * time.Hour).Format(time.RFC3339),
	} {
		t.Run("consecutive cycles succeed with "+name, func(t *testing.T) {
			acc := newTestZhipuCodingAccount(72, map[string]any{
				ZhipuAutoResetEnabledExtraKey:     true,
				ZhipuAutoReset7dThresholdExtraKey: 1.0,
				"zhipu_weekly_used_percent":       100.0,
				"zhipu_usage_updated_at":          now.Format(time.RFC3339),
				"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
			})
			repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
			quota := &zhipuAutoResetTestQuota{
				probe: &CNProviderQuotaProbeResult{
					Provider: PlatformZhipu, Success: true,
					Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100, ResetAt: resetAt}},
				},
				cards: &ZhipuResetCards{
					WeekCards: []ZhipuResetCard{
						{RecordID: 101, ExpireTime: "2026-12-29 23:59:59", Available: true},
						{RecordID: 202, ExpireTime: "2026-12-30 23:59:59", Available: true},
					},
				},
			}
			svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
			require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
			state1 := zhipuAutoResetStateFromExtra(repo.account.Extra)
			require.Equal(t, ZhipuAutoResetStatusSuccess, state1.Status)
			require.Empty(t, state1.AttemptCycleHash)
			require.Empty(t, state1.AttemptCardHash)

			// Cycle 2 hits 100% with the same/empty resetAt and card 101 gone.
			quota.mu.Lock()
			quota.cards.WeekCards = []ZhipuResetCard{{RecordID: 202, ExpireTime: "2026-12-30 23:59:59", Available: true}}
			quota.mu.Unlock()
			require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
			require.EqualValues(t, 2, quota.useCalls.Load())
			require.Equal(t, int64(202), quota.calls[1].recordID)
		})
	}

	t.Run("ambiguous timeout with empty resetAt pins card then clears after recovery", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(73, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       100.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
		})
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100, ResetAt: ""}},
			},
			cards: &ZhipuResetCards{
				WeekCards: []ZhipuResetCard{{RecordID: 101, ExpireTime: "2026-12-29 23:59:59", Available: true}},
			},
			failFirstUse: true,
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		require.ErrorIs(t, svc.evaluateAccount(t.Context(), acc.ID), context.DeadlineExceeded)

		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		st.LastResultAt = now.Add(-zhipuAutoResetRedeemFailureRetryAfter - time.Second).Format(time.RFC3339)
		repo.setExtraForTest(ZhipuAutoResetStateExtraKey, st)
		quota.mu.Lock()
		quota.cards.WeekCards = []ZhipuResetCard{{RecordID: 202, ExpireTime: "2026-12-30 23:59:59", Available: true}}
		quota.mu.Unlock()
		err := svc.evaluateAccount(t.Context(), acc.ID)
		require.Equal(t, "ZHIPU_AUTO_RESET_ORIGINAL_CARD_UNAVAILABLE", infraerrors.Reason(err))

		// Once a fresh probe confirms usage dropped below threshold, pinning clears.
		st = zhipuAutoResetStateFromExtra(repo.account.Extra)
		st.LastResultAt = now.Add(-zhipuAutoResetTerminalFailureRetryAfter - time.Second).Format(time.RFC3339)
		repo.setExtraForTest(ZhipuAutoResetStateExtraKey, st)
		quota.mu.Lock()
		quota.probe.Tiers[0].UsedPercent = 0
		quota.mu.Unlock()
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		cleared := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.Equal(t, ZhipuAutoResetStatusAvailable, cleared.Status)
		require.Empty(t, cleared.AttemptCycleHash)
		require.Empty(t, cleared.AttemptCardHash)
	})
}

func TestNormalizeZhipuAutoResetExtra_RejectsCustomAndSpoofedRelays(t *testing.T) {
	cases := []struct {
		name      string
		isShadow  bool
		creds     map[string]any
		wantAllow bool
	}{
		{
			name:      "default empty base_url allowed",
			creds:     map[string]any{"account_mode": AccountModeCoding},
			wantAllow: true,
		},
		{
			name:      "official open.bigmodel.cn allowed",
			creds:     map[string]any{"account_mode": AccountModeCoding, "base_url": "https://open.bigmodel.cn/api/coding/paas/v4"},
			wantAllow: true,
		},
		{
			name:  "custom relay rejected",
			creds: map[string]any{"account_mode": AccountModeCoding, "base_url": "https://relay.example.com/v1"},
		},
		{
			name: "adaptive custom relay rejected",
			creds: map[string]any{
				"account_mode": AccountModeCoding,
				"api_protocol": APIProtocolAdaptive,
				"api_base_urls": map[string]any{
					APIProtocolChatCompletions: "https://relay.example.com/v1",
				},
			},
		},
		{
			name:  "path spoofed relay rejected",
			creds: map[string]any{"account_mode": AccountModeCoding, "base_url": "https://evil.example.com/open.bigmodel.cn/v4"},
		},
		{
			name:     "shadow account rejected",
			isShadow: true,
			creds:    map[string]any{"account_mode": AccountModeCoding, "base_url": "https://open.bigmodel.cn/api/coding/paas/v4"},
		},
		{
			name: "adaptive custom anthropic relay with omitted chat url rejected",
			creds: map[string]any{
				"account_mode": AccountModeCoding,
				"api_protocol": APIProtocolAdaptive,
				"api_base_urls": map[string]any{
					APIProtocolAnthropic: "https://relay.example.com/anthropic",
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := normalizeZhipuAutoResetExtra(PlatformZhipu, AccountTypeAPIKey, tc.isShadow, tc.creds, map[string]any{
				ZhipuAutoResetEnabledExtraKey: true,
			})
			if tc.wantAllow {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.Equal(t, "ZHIPU_AUTO_RESET_ACCOUNT_INVALID", infraerrors.Reason(err))
			}
		})
	}

	// Non-Zhipu platform configured with a BigModel URL must also be rejected.
	_, err := normalizeZhipuAutoResetExtra(PlatformKimi, AccountTypeAPIKey, false, map[string]any{
		"account_mode": AccountModeCoding,
		"base_url":     "https://open.bigmodel.cn/api/coding/paas/v4",
	}, map[string]any{
		ZhipuAutoResetEnabledExtraKey: true,
	})
	require.Error(t, err)
	require.Equal(t, "ZHIPU_AUTO_RESET_ACCOUNT_INVALID", infraerrors.Reason(err))
}

func TestZhipuAutoReset429TriggerAndRateLimitProbe(t *testing.T) {
	t.Run("HandleUpstreamError notifies only for zhipu 1308 and 1310 quota exhaustion", func(t *testing.T) {
		svc := &ZhipuQuotaAutoResetService{ctx: context.Background(), queue: make(chan int64, 16)}
		setZhipuAutoResetNotifier(svc)
		t.Cleanup(func() { clearZhipuAutoResetNotifier(svc) })

		drain := func() []int64 {
			var got []int64
			for {
				select {
				case id := <-svc.queue:
					svc.pending.Delete(id)
					got = append(got, id)
				default:
					return got
				}
			}
		}

		newTestZhipuQuota429Account := func(h5Used, weeklyUsed float64, resetIn time.Duration) *Account {
			extra := map[string]any{
				cnExtraKey(PlatformZhipu, cnExtraSuffix5hUsed):     h5Used,
				cnExtraKey(PlatformZhipu, cnExtraSuffixWeeklyUsed): weeklyUsed,
			}
			if resetIn > 0 {
				extra[cnExtraKey(PlatformZhipu, cnExtraSuffix5hReset)] = time.Now().Add(resetIn).UTC().Format(time.RFC3339)
				extra[cnExtraKey(PlatformZhipu, cnExtraSuffixWeeklyReset)] = time.Now().Add(4 * 24 * time.Hour).UTC().Format(time.RFC3339)
			}
			return newTestZhipuCodingAccount(701, extra)
		}
		futureStamp := time.Now().Add(2 * time.Hour).In(time.FixedZone("UTC+8", 8*3600)).Format("2006-01-02 15:04:05")
		cases := []struct {
			name       string
			account    *Account
			body       string
			wantNotify bool
		}{
			{
				name:       "zhipu 1308 with stated reset",
				account:    newTestZhipuQuota429Account(10, 10, 2*time.Hour),
				body:       `{"error":{"code":"1308","message":"5h usage limit reached. \u5c06\u5728 ` + futureStamp + ` \u91cd\u7f6e"}}`,
				wantNotify: true,
			},
			{
				name:       "zhipu 1308 without stated reset falls back to snapshot",
				account:    newTestZhipuQuota429Account(100, 10, 2*time.Hour),
				body:       `{"error":{"code":"1308","message":"5h usage limit reached"}}`,
				wantNotify: true,
			},
			{
				name:       "zhipu 1310 with no snapshot",
				account:    newTestZhipuQuota429Account(10, 10, 0),
				body:       `{"error":{"code":"1310","message":"weekly usage limit reached"}}`,
				wantNotify: true,
			},
			{
				name:       "zhipu 1305 overload does not notify",
				account:    newTestZhipuQuota429Account(10, 10, 2*time.Hour),
				body:       `{"error":{"code":"1305","message":"model overloaded, try again later"}}`,
				wantNotify: false,
			},
			{
				name:       "zhipu 1305 overload at high usage does not notify",
				account:    newTestZhipuQuota429Account(95, 10, 2*time.Hour),
				body:       `{"error":{"code":"1305","message":"model overloaded, try again later"}}`,
				wantNotify: false,
			},
			{
				name:       "zhipu 1302 frequency low usage does not notify",
				account:    newTestZhipuQuota429Account(10, 10, 2*time.Hour),
				body:       `{"error":{"code":"1302","message":"rate limit exceeded, slow down"}}`,
				wantNotify: false,
			},
			{
				name:       "zhipu 1302 frequency at high usage does not notify",
				account:    newTestZhipuQuota429Account(95, 10, 2*time.Hour),
				body:       `{"error":{"code":"1302","message":"rate limit exceeded, slow down"}}`,
				wantNotify: false,
			},
			{
				name:       "zhipu 1302 with stated reset text does not notify",
				account:    newTestZhipuQuota429Account(95, 10, 2*time.Hour),
				body:       `{"error":{"code":"1302","message":"rate limit exceeded. \u5c06\u5728 ` + futureStamp + ` \u91cd\u7f6e"}}`,
				wantNotify: false,
			},
			{
				name:       "zhipu 1305 with stated reset text does not notify",
				account:    newTestZhipuQuota429Account(95, 10, 2*time.Hour),
				body:       `{"error":{"code":"1305","message":"model overloaded. \u5c06\u5728 ` + futureStamp + ` \u91cd\u7f6e"}}`,
				wantNotify: false,
			},
			{
				name: "zhipu payg insufficient balance does not notify",
				account: &Account{
					ID:          705,
					Platform:    PlatformZhipu,
					Type:        AccountTypeAPIKey,
					Credentials: map[string]any{"account_mode": AccountModePayG},
				},
				body:       `{"error":{"message":"insufficient balance"}}`,
				wantNotify: false,
			},
			{
				name: "kimi 1310 does not notify zhipu",
				account: &Account{
					ID:          706,
					Platform:    PlatformKimi,
					Type:        AccountTypeAPIKey,
					Credentials: map[string]any{"account_mode": AccountModeCoding},
					Extra: map[string]any{
						cnExtraKey(PlatformKimi, cnExtraSuffix5hReset): time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
					},
				},
				body:       `{"error":{"code":"1310","message":"weekly usage limit reached. \u5c06\u5728 ` + futureStamp + ` \u91cd\u7f6e"}}`,
				wantNotify: false,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var setRateLimitedSeen atomic.Bool
				var notifiedAfterPersist atomic.Bool
				repo := &zhipuRateLimitTestRepo{
					onSetRateLimited: func() {
						setRateLimitedSeen.Store(true)
					},
				}
				rl := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
				rl.HandleUpstreamError(t.Context(), tc.account, http.StatusTooManyRequests, http.Header{}, []byte(tc.body))
				got := drain()
				if tc.wantNotify {
					notifiedAfterPersist.Store(setRateLimitedSeen.Load())
					require.Equal(t, []int64{tc.account.ID}, got)
					require.True(t, notifiedAfterPersist.Load(), "cooldown must persist before notifying auto-reset worker")
				} else {
					require.Empty(t, got)
				}
			})
		}

		// Verify no-snapshot fallback persists SetRateLimited strictly before enqueueing notification.
		var notifyBeforePersist atomic.Bool
		orderingSvc := NewZhipuQuotaAutoResetService(nil, nil, nil, nil, nil)
		setZhipuAutoResetNotifier(orderingSvc)
		orderingRepo := &zhipuRateLimitTestRepo{
			onSetRateLimited: func() {
				select {
				case id := <-orderingSvc.queue:
					orderingSvc.pending.Delete(id)
					notifyBeforePersist.Store(true)
				default:
				}
			},
		}
		orderingRL := NewRateLimitService(orderingRepo, nil, &config.Config{}, nil, nil)
		orderingRL.HandleUpstreamError(t.Context(), newTestZhipuQuota429Account(10, 10, 0), http.StatusTooManyRequests, http.Header{}, []byte(`{"error":{"code":"1310","message":"weekly usage limit reached"}}`))
		require.False(t, notifyBeforePersist.Load(), "notification must not fire before SetRateLimited completes")
		select {
		case id := <-orderingSvc.queue:
			orderingSvc.pending.Delete(id)
			require.Equal(t, int64(701), id)
		default:
			t.Fatal("expected fallback 1310 notification after SetRateLimited")
		}
	})

	t.Run("active RateLimitResetAt forces fresh probe within snapshot TTL without spin loop", func(t *testing.T) {
		now := time.Now().UTC()
		cooldownUntil := now.Add(2 * time.Hour).Truncate(time.Second)
		acc := newTestZhipuCodingAccount(81, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset5hThresholdExtraKey: 1.0,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_5h_used_percent":           50.0,
			"zhipu_weekly_used_percent":       10.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
			ZhipuAutoResetStateExtraKey: ZhipuAutoResetState{
				Status:            ZhipuAutoResetStatusAvailable,
				FiveHourAvailable: 1,
				CheckedAt:         now.Format(time.RFC3339),
			},
		})
		acc.RateLimitResetAt = &cooldownUntil
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{
					{Window: "5h", UsedPercent: 100, ResetAt: cooldownUntil.Format(time.RFC3339)},
					{Window: "weekly", UsedPercent: 10, ResetAt: now.Add(72 * time.Hour).Format(time.RFC3339)},
				},
			},
			cards: &ZhipuResetCards{
				FiveHourCards: []ZhipuResetCard{},
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.EqualValues(t, 1, quota.queryCalls.Load())
		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.Equal(t, ZhipuAutoResetStatusNoCredit, st.Status)
		require.Equal(t, cooldownUntil.Format(time.RFC3339), st.CheckedRateLimitResetAt)

		// Second scan with the same cooldown does not re-probe.
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.EqualValues(t, 1, quota.queryCalls.Load())

		// New card available + cooldown updated -> probes and redeems.
		nextCooldown := now.Add(3 * time.Hour).Truncate(time.Second)
		repo.mu.Lock()
		repo.account.RateLimitResetAt = &nextCooldown
		repo.mu.Unlock()
		quota.mu.Lock()
		quota.cards.FiveHourCards = []ZhipuResetCard{{RecordID: 401, ExpireTime: "2026-12-30 23:59:59", Available: true}}
		quota.mu.Unlock()
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.EqualValues(t, 2, quota.queryCalls.Load())
		require.EqualValues(t, 1, quota.useCalls.Load())
		require.Equal(t, ZhipuResetTypeFiveHour, quota.calls[0].resetType)
	})

	t.Run("delayed 1310 dequeue forces fresh probe past cooldown while honoring backoff and 1313", func(t *testing.T) {
		now := time.Now().UTC()
		expiredCooldown := now.Add(-time.Second)
		acc := newTestZhipuCodingAccount(84, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset5hThresholdExtraKey: 1.0,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_5h_used_percent":           10.0,
			"zhipu_weekly_used_percent":       10.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
			ZhipuAutoResetStateExtraKey: ZhipuAutoResetState{
				Status:            ZhipuAutoResetStatusAvailable,
				FiveHourAvailable: 1,
				WeekAvailable:     1,
				CheckedAt:         now.Format(time.RFC3339),
			},
		})
		acc.RateLimitResetAt = &expiredCooldown
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{
					{Window: "5h", UsedPercent: 10},
					{Window: "weekly", UsedPercent: 100},
				},
			},
			cards: &ZhipuResetCards{
				WeekCards: []ZhipuResetCard{{RecordID: 501, ExpireTime: "2026-12-30 23:59:59", Available: true}},
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		setZhipuAutoResetNotifier(svc)
		t.Cleanup(func() { clearZhipuAutoResetNotifier(svc) })

		settingsRepo := &zhipuSettingRepoStub{data: map[string]string{
			SettingKeyRateLimit429CooldownSettings: `{"enabled":false,"cooldown_seconds":5}`,
		}}
		rl := NewRateLimitService(&zhipuRateLimitTestRepo{}, nil, &config.Config{}, nil, nil)
		rl.SetSettingService(NewSettingService(settingsRepo, &config.Config{}))
		rl.HandleUpstreamError(t.Context(), acc, http.StatusTooManyRequests, http.Header{}, []byte(`{"error":{"code":"1310","message":"weekly usage limit reached"}}`))

		select {
		case gotID := <-svc.queue:
			require.Equal(t, acc.ID, gotID)
			svc.pending.Delete(gotID)
		default:
			t.Fatal("expected HandleUpstreamError to enqueue forced probe")
		}

		// Cached usage is fresh and low and cooldown already expired, yet forceProbe triggers a probe.
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.EqualValues(t, 1, quota.queryCalls.Load())
		require.EqualValues(t, 1, quota.useCalls.Load())

		// Second evaluation without forceProbe does not re-probe fresh low cache.
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.EqualValues(t, 1, quota.queryCalls.Load())

		// Failure backoff still blocks forceProbe.
		repo.setExtraForTest(ZhipuAutoResetStateExtraKey, ZhipuAutoResetState{
			Status:       ZhipuAutoResetStatusFailed,
			ErrorCode:    "ZHIPU_AUTO_RESET_QUERY_FAILED",
			CheckedAt:    now.Format(time.RFC3339),
			LastResultAt: now.Format(time.RFC3339),
		})
		svc.NotifyForceProbe(acc.ID)
		<-svc.queue
		svc.pending.Delete(acc.ID)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.EqualValues(t, 1, quota.queryCalls.Load())

		// Fair-use 1313 pause still blocks forceProbe.
		repo.setExtraForTest(ZhipuFairUseLimitedAtExtraKey, now.Format(time.RFC3339))
		repo.setExtraForTest(ZhipuAutoResetStateExtraKey, ZhipuAutoResetState{
			Status:    ZhipuAutoResetStatusAvailable,
			CheckedAt: now.Format(time.RFC3339),
		})
		svc.NotifyForceProbe(acc.ID)
		<-svc.queue
		svc.pending.Delete(acc.ID)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.EqualValues(t, 1, quota.queryCalls.Load())
		require.Equal(t, ZhipuAutoResetStatusPausedRisk, zhipuAutoResetStateFromExtra(repo.account.Extra).Status)
	})

	t.Run("scheduling threshold defers pause only with fresh matching card", func(t *testing.T) {
		now := time.Now().UTC()
		reset5h := now.Add(2 * time.Hour).Format(time.RFC3339)
		reset7d := now.Add(72 * time.Hour).Format(time.RFC3339)
		thresholds := map[string]int{PlatformZhipu: 90}

		makeAcc := func(used5h, used7d float64, state *ZhipuAutoResetState, extraMods ...func(map[string]any)) *Account {
			extra := map[string]any{
				ZhipuAutoResetEnabledExtraKey:     true,
				ZhipuAutoReset5hThresholdExtraKey: 1.0,
				ZhipuAutoReset7dThresholdExtraKey: 1.0,
				"zhipu_5h_used_percent":           used5h,
				"zhipu_5h_reset_at":               reset5h,
				"zhipu_weekly_used_percent":       used7d,
				"zhipu_weekly_reset_at":           reset7d,
				"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
				"zhipu_5h_reset_count":            1,
				"zhipu_week_reset_count":          1,
				"zhipu_5h_reset_expire_at":        now.Add(24 * time.Hour).Format(time.RFC3339),
				"zhipu_week_reset_expire_at":      now.Add(48 * time.Hour).Format(time.RFC3339),
			}
			if state != nil {
				extra[ZhipuAutoResetStateExtraKey] = *state
			}
			for _, mod := range extraMods {
				mod(extra)
			}
			return newTestZhipuCodingAccount(82, extra)
		}

		// 5h at 95% deferred when fresh non-expired 5h card exists.
		acc := makeAcc(95, 10, &ZhipuAutoResetState{Status: ZhipuAutoResetStatusAvailable, FiveHourAvailable: 1, CheckedAt: now.Format(time.RFC3339)})
		require.False(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)

		// Weekly at 95% deferred when fresh non-expired weekly card exists.
		acc = makeAcc(10, 95, &ZhipuAutoResetState{Status: ZhipuAutoResetStatusSuccess, WeekAvailable: 1, CheckedAt: now.Format(time.RFC3339)})
		require.False(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)

		// 5h at 95% NOT deferred when compact 5h count is 0 even if state still claims FiveHourAvailable=1.
		acc = makeAcc(95, 10, &ZhipuAutoResetState{Status: ZhipuAutoResetStatusAvailable, WeekAvailable: 2, FiveHourAvailable: 1, CheckedAt: now.Format(time.RFC3339)}, func(e map[string]any) {
			e["zhipu_5h_reset_count"] = 0
		})
		require.True(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)

		// NOT deferred when earliest card expiry is in the past or card snapshot is stale.
		acc = makeAcc(95, 10, &ZhipuAutoResetState{Status: ZhipuAutoResetStatusAvailable, FiveHourAvailable: 1, CheckedAt: now.Format(time.RFC3339)}, func(e map[string]any) {
			e["zhipu_5h_reset_expire_at"] = now.Add(-time.Minute).Format(time.RFC3339)
		})
		require.True(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)
		acc = makeAcc(95, 10, &ZhipuAutoResetState{Status: ZhipuAutoResetStatusAvailable, FiveHourAvailable: 1, CheckedAt: now.Format(time.RFC3339)}, func(e map[string]any) {
			e["zhipu_reset_cards_updated_at"] = now.Add(-zhipuAutoResetSnapshotTTL - time.Minute).Format(time.RFC3339)
		})
		require.True(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)

		// NOT deferred when 1313 paused.
		acc = makeAcc(95, 10, &ZhipuAutoResetState{Status: ZhipuAutoResetStatusAvailable, FiveHourAvailable: 1, CheckedAt: now.Format(time.RFC3339)}, func(e map[string]any) {
			e[ZhipuFairUseLimitedAtExtraKey] = now.Add(-time.Hour).Format(time.RFC3339)
		})
		require.True(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)

		// NOT deferred when state is paused_risk, no_credit, or failed.
		acc = makeAcc(95, 10, &ZhipuAutoResetState{Status: ZhipuAutoResetStatusPausedRisk, FiveHourAvailable: 1, CheckedAt: now.Format(time.RFC3339)})
		require.True(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)
		acc = makeAcc(95, 10, &ZhipuAutoResetState{Status: ZhipuAutoResetStatusNoCredit, FiveHourAvailable: 1, CheckedAt: now.Format(time.RFC3339)})
		require.True(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)
		acc = makeAcc(95, 10, &ZhipuAutoResetState{Status: ZhipuAutoResetStatusFailed, FiveHourAvailable: 1, CheckedAt: now.Format(time.RFC3339)})
		require.True(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)

		// NOT deferred when 5h auto-reset disabled.
		acc = makeAcc(95, 10, &ZhipuAutoResetState{Status: ZhipuAutoResetStatusAvailable, FiveHourAvailable: 1, CheckedAt: now.Format(time.RFC3339)}, func(e map[string]any) {
			e[ZhipuAutoReset5hDisabledExtraKey] = true
		})
		require.True(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)

		// NOT deferred once usage reaches auto-reset threshold (100%).
		acc = makeAcc(100, 10, &ZhipuAutoResetState{Status: ZhipuAutoResetStatusAvailable, FiveHourAvailable: 1, CheckedAt: now.Format(time.RFC3339)})
		require.True(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)

		// NOT deferred when a newer auto-reset success/available state reports 0 matching cards remaining.
		acc = makeAcc(10, 95, &ZhipuAutoResetState{
			Status:            ZhipuAutoResetStatusSuccess,
			WeekAvailable:     0,
			FiveHourAvailable: 1,
			CheckedAt:         now.Format(time.RFC3339),
			LastResultAt:      now.Add(time.Second).Format(time.RFC3339),
		})
		require.True(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)
		acc = makeAcc(95, 10, &ZhipuAutoResetState{
			Status:            ZhipuAutoResetStatusAvailable,
			WeekAvailable:     1,
			FiveHourAvailable: 0,
			CheckedAt:         now.Format(time.RFC3339),
		})
		require.True(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)

		// Still deferred when compact card snapshot is strictly newer than an older zero-count state.
		acc = makeAcc(10, 95, &ZhipuAutoResetState{
			Status:        ZhipuAutoResetStatusSuccess,
			WeekAvailable: 0,
			CheckedAt:     now.Add(-time.Minute).Format(time.RFC3339),
			LastResultAt:  now.Add(-time.Minute).Format(time.RFC3339),
		})
		require.False(t, EvaluateAccountSchedulingThreshold(acc, thresholds, now).ShouldPause)
	})

	t.Run("ApplyAccountSchedulingThreshold notifies zhipu auto-reset worker", func(t *testing.T) {
		accountSchedulingThresholdsSF.Forget(SettingKeyAccountSchedulingThresholds)
		accountSchedulingThresholdsCache.Store(&cachedAccountSchedulingThresholds{})

		settingsRepo := &zhipuSettingRepoStub{data: map[string]string{
			SettingKeyAccountSchedulingThresholds: `{"zhipu":90}`,
		}}
		accountRepo := &zhipuRateLimitTestRepo{}
		rl := NewRateLimitService(accountRepo, nil, &config.Config{}, nil, nil)
		rl.SetSettingService(NewSettingService(settingsRepo, &config.Config{}))

		svc := &ZhipuQuotaAutoResetService{ctx: context.Background(), queue: make(chan int64, 4)}
		setZhipuAutoResetNotifier(svc)
		t.Cleanup(func() {
			clearZhipuAutoResetNotifier(svc)
			zhipuAutoResetSchedulerNotifiedAt.Delete(int64(83))
		})

		acc := newTestZhipuCodingAccount(83, map[string]any{
			ZhipuAutoResetEnabledExtraKey: true,
			"zhipu_5h_used_percent":       95.0,
			"zhipu_5h_reset_at":           time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339),
		})
		require.True(t, rl.ApplyAccountSchedulingThreshold(t.Context(), acc))
		select {
		case gotID := <-svc.queue:
			require.Equal(t, acc.ID, gotID)
		default:
			t.Fatal("expected ApplyAccountSchedulingThreshold to notify zhipu auto-reset worker")
		}
	})
}

func TestZhipuAutoResetRaceCleanup(t *testing.T) {
	now := time.Now().UTC()
	baseExtra := func() map[string]any {
		return map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset5hThresholdExtraKey: 1.0,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       100.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
		}
	}

	t.Run("toggle off during probing transitions out of checking", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(91, baseExtra())
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100}},
			},
			cards: &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 1, Available: true}}},
			onList: func() {
				repo.setExtraForTest(ZhipuAutoResetEnabledExtraKey, false)
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.NotNil(t, st)
		require.Equal(t, ZhipuAutoResetStatusAvailable, st.Status)
		require.Zero(t, quota.useCalls.Load())
	})

	t.Run("unschedulable at final gate clears resetting without failed audit", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(92, baseExtra())
		repo := &zhipuFinalGateAccountRepo{
			zhipuCountingAccountRepo: zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}},
			onThirdGet: func(a *Account) {
				a.Schedulable = false
			},
		}
		audit := NewAuditLogService(nil, nil)
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100}},
			},
			cards: &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 1, Available: true}}},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), audit, nil)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.NotNil(t, st)
		require.Equal(t, ZhipuAutoResetStatusAvailable, st.Status)
		require.Empty(t, drainZhipuAuditLogs(audit))
		require.Zero(t, quota.useCalls.Load())
	})

	t.Run("ZHIPU_AUTO_RESET_DISABLED from targeted use finalizes idle without failed audit", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(93, baseExtra())
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		audit := NewAuditLogService(nil, nil)
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100}},
			},
			cards: &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 1, Available: true}}},
			onUse: func(int32, string, int64, string) (*ZhipuResetCardUseResult, error) {
				repo.setExtraForTest(ZhipuAutoResetEnabledExtraKey, false)
				return nil, infraerrors.Conflict("ZHIPU_AUTO_RESET_DISABLED", "disabled")
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), audit, nil)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.NotNil(t, st)
		require.Equal(t, ZhipuAutoResetStatusAvailable, st.Status)
		require.Empty(t, drainZhipuAuditLogs(audit))
	})

	t.Run("ZHIPU_FAIR_USE_1313 from targeted use routes to paused_risk without failed audit", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(94, baseExtra())
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		audit := NewAuditLogService(nil, nil)
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100}},
			},
			cards: &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 1, Available: true}}},
			onUse: func(int32, string, int64, string) (*ZhipuResetCardUseResult, error) {
				return nil, infraerrors.Conflict("ZHIPU_FAIR_USE_1313", "fair use")
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), audit, nil)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.NotNil(t, st)
		require.Equal(t, ZhipuAutoResetStatusPausedRisk, st.Status)
		require.Equal(t, "ZHIPU_FAIR_USE_1313", st.ErrorCode)
		logs := drainZhipuAuditLogs(audit)
		require.Len(t, logs, 1)
		require.Equal(t, "paused_risk", logs[0].Extra["result_code"])
	})
}

type zhipuFinalGateAccountRepo struct {
	zhipuCountingAccountRepo
	gets       atomic.Int32
	onThirdGet func(*Account)
}

func (r *zhipuFinalGateAccountRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	n := r.gets.Add(1)
	if n == 3 && r.onThirdGet != nil {
		r.mu.Lock()
		r.onThirdGet(r.account)
		r.mu.Unlock()
	}
	return r.zhipuCountingAccountRepo.GetByID(ctx, id)
}

func TestZhipuAutoResetFairUse1313SkipsRedundantWrites(t *testing.T) {
	now := time.Now().UTC()
	episode1 := now.Add(-time.Hour).Format(time.RFC3339)
	acc := newTestZhipuCodingAccount(95, map[string]any{
		ZhipuAutoResetEnabledExtraKey: true,
		ZhipuFairUseLimitedAtExtraKey: episode1,
		"zhipu_weekly_used_percent":   100.0,
	})
	repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
	audit := NewAuditLogService(nil, nil)
	quota := &zhipuAutoResetTestQuota{
		probe: &CNProviderQuotaProbeResult{Provider: PlatformZhipu, Success: true},
		cards: &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 1, Available: true}}},
	}
	svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), audit, nil)
	for range 3 {
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
	}
	require.EqualValues(t, 1, repo.updateExtraCalls.Load())
	logs := drainZhipuAuditLogs(audit)
	require.Len(t, logs, 1)
	require.Equal(t, "paused_risk", logs[0].Extra["result_code"])
	require.Equal(t, episode1, zhipuAutoResetStateFromExtra(repo.account.Extra).FairUseLimitedAt)

	// A newer 1313 pause episode refreshes state and emits a new paused_risk audit once.
	episode2 := now.Add(-time.Minute).Format(time.RFC3339)
	repo.setExtraForTest(ZhipuFairUseLimitedAtExtraKey, episode2)
	require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
	require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
	require.EqualValues(t, 2, repo.updateExtraCalls.Load())
	logs = drainZhipuAuditLogs(audit)
	require.Len(t, logs, 1)
	require.Equal(t, "paused_risk", logs[0].Extra["result_code"])
	require.Equal(t, episode2, zhipuAutoResetStateFromExtra(repo.account.Extra).FairUseLimitedAt)
}

type zhipuScanTestRepo struct {
	AccountRepository
	byStatus map[string][]Account
}

func (r *zhipuScanTestRepo) ListWithFilters(_ context.Context, _ pagination.PaginationParams, _, _, status, _ string, _ int64, _ string) ([]Account, *pagination.PaginationResult, error) {
	items := r.byStatus[status]
	return items, &pagination.PaginationResult{Pages: 1, Total: int64(len(items))}, nil
}

func TestZhipuAutoResetDetachedPersistenceAndProcessingTTL(t *testing.T) {
	now := time.Now().UTC()

	t.Run("cancelled caller context still persists final state and completes idempotency claim", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(96, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       100.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
		})
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		idemRepo := newInMemoryIdempotencyRepo()
		cfg := DefaultIdempotencyConfig()
		cfg.ObserveOnly = false
		coord := NewIdempotencyCoordinator(idemRepo, cfg)

		evalCtx, cancelEval := context.WithCancel(t.Context())
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100}},
			},
			cards: &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 101, Available: true}}},
			onUse: func(_ int32, resetType string, recordID int64, _ string) (*ZhipuResetCardUseResult, error) {
				cancelEval()
				return &ZhipuResetCardUseResult{
					Provider:              PlatformZhipu,
					Success:               true,
					ResetType:             resetType,
					Window:                zhipuResetWindow(resetType),
					RecordID:              recordID,
					AccountStateRecovered: true,
				}, nil
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, coord, nil, nil)
		require.NoError(t, svc.evaluateAccount(evalCtx, acc.ID))
		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.NotNil(t, st)
		require.Equal(t, ZhipuAutoResetStatusSuccess, st.Status)
		idemRepo.mu.Lock()
		for _, rec := range idemRepo.data {
			require.Equal(t, IdempotencyStatusSucceeded, rec.Status)
		}
		idemRepo.mu.Unlock()
	})

	t.Run("ProcessingTTL bounds abandoned processing claim and in-flight backoff stops spin loop", func(t *testing.T) {
		idemRepo := newInMemoryIdempotencyRepo()
		cfg := DefaultIdempotencyConfig()
		cfg.ObserveOnly = false
		cfg.ProcessingTimeout = 5 * time.Second
		coord := NewIdempotencyCoordinator(idemRepo, cfg)

		opts := IdempotencyExecuteOptions{
			Scope:            "zhipu_auto_reset_card",
			ActorScope:       "account:97",
			Method:           http.MethodPost,
			Route:            "/system/zhipu/reset-card/auto",
			IdempotencyKey:   "zarc:97:card:cycle",
			Payload:          map[string]any{"account_id": 97},
			TTL:              zhipuAutoResetAttemptTTL,
			ProcessingTTL:    40 * time.Millisecond,
			ExecutionTimeout: time.Second,
			RequireKey:       true,
		}
		keyHash := HashIdempotencyKey(opts.IdempotencyKey)
		fp, err := BuildIdempotencyFingerprint(opts.Method, opts.Route, opts.ActorScope, opts.Payload)
		require.NoError(t, err)
		expired := time.Now().Add(-time.Second)
		_, err = idemRepo.CreateProcessing(t.Context(), &IdempotencyRecord{
			Scope:              opts.Scope,
			IdempotencyKeyHash: keyHash,
			RequestFingerprint: fp,
			Status:             IdempotencyStatusProcessing,
			LockedUntil:        &expired,
			ExpiresAt:          expired,
		})
		require.NoError(t, err)

		res, err := coord.Execute(t.Context(), opts, func(context.Context) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		require.NoError(t, err)
		require.False(t, res.Replayed)

		acc := newTestZhipuCodingAccount(97, map[string]any{
			ZhipuAutoResetEnabledExtraKey: true,
			"zhipu_weekly_used_percent":   100.0,
			ZhipuAutoResetStateExtraKey: ZhipuAutoResetState{
				Status:    ZhipuAutoResetStatusResetting,
				CheckedAt: now.Format(time.RFC3339),
			},
		})
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		quota := &zhipuAutoResetTestQuota{probe: &CNProviderQuotaProbeResult{Provider: PlatformZhipu, Success: true}}
		svc := NewZhipuQuotaAutoResetService(repo, quota, coord, nil, nil)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.Zero(t, quota.queryCalls.Load())
	})
}

func TestZhipuAutoResetPinRetentionAndPreSendRollback(t *testing.T) {
	now := time.Now().UTC()

	t.Run("partial 5h-only probe and newly populated 7d resetAt keep WEEK pin until 7d recovers", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(98, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       100.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
		})
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		cfg := DefaultIdempotencyConfig()
		cfg.ObserveOnly = false
		cfg.FailedRetryBackoff = 0
		coord := NewIdempotencyCoordinator(newInMemoryIdempotencyRepo(), cfg)
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100, ResetAt: ""}},
			},
			cards:        &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 101, ExpireTime: "2026-12-29 23:59:59", Available: true}}},
			failFirstUse: true,
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, coord, nil, nil)
		require.ErrorIs(t, svc.evaluateAccount(t.Context(), acc.ID), context.DeadlineExceeded)
		pinned := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.Equal(t, ZhipuResetTypeWeek, pinned.AttemptResetType)
		require.Empty(t, pinned.AttemptResetAt)

		// Partial 5h-only low-usage probe must NOT clear the WEEK pin.
		pinned.LastResultAt = now.Add(-zhipuAutoResetRedeemFailureRetryAfter - time.Second).Format(time.RFC3339)
		repo.setExtraForTest(ZhipuAutoResetStateExtraKey, pinned)
		quota.mu.Lock()
		quota.probe.Tiers = []CNQuotaTier{{Window: "5h", UsedPercent: 0}}
		quota.mu.Unlock()
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		afterPartial := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.Equal(t, pinned.AttemptCardHash, afterPartial.AttemptCardHash)
		require.Equal(t, pinned.AttemptCycleHash, afterPartial.AttemptCycleHash)

		// Newly populated 7d resetAt with card 101 gone must refuse card 202.
		quota.mu.Lock()
		quota.probe.Tiers = []CNQuotaTier{{Window: "weekly", UsedPercent: 100, ResetAt: now.Add(72 * time.Hour).Format(time.RFC3339)}}
		quota.cards.WeekCards = []ZhipuResetCard{{RecordID: 202, ExpireTime: "2026-12-30 23:59:59", Available: true}}
		quota.mu.Unlock()
		err := svc.evaluateAccount(t.Context(), acc.ID)
		require.Equal(t, "ZHIPU_AUTO_RESET_ORIGINAL_CARD_UNAVAILABLE", infraerrors.Reason(err))
		require.EqualValues(t, 1, quota.useCalls.Load())

		// Genuine weekly recovery clears the pin.
		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		st.LastResultAt = now.Add(-zhipuAutoResetTerminalFailureRetryAfter - time.Second).Format(time.RFC3339)
		repo.setExtraForTest(ZhipuAutoResetStateExtraKey, st)
		quota.mu.Lock()
		quota.probe.Tiers = []CNQuotaTier{{Window: "weekly", UsedPercent: 0}}
		quota.mu.Unlock()
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		cleared := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.Empty(t, cleared.AttemptCardHash)
		require.Empty(t, cleared.AttemptCycleHash)
	})

	t.Run("partial high 5h-only probe blocks switching away from unresolved WEEK pin", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(981, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset5hThresholdExtraKey: 1.0,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       100.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
		})
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		cfg := DefaultIdempotencyConfig()
		cfg.ObserveOnly = false
		cfg.FailedRetryBackoff = 0
		coord := NewIdempotencyCoordinator(newInMemoryIdempotencyRepo(), cfg)
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100, ResetAt: ""}},
			},
			cards: &ZhipuResetCards{
				WeekCards:     []ZhipuResetCard{{RecordID: 101, ExpireTime: "2026-12-29 23:59:59", Available: true}},
				FiveHourCards: []ZhipuResetCard{{RecordID: 401, ExpireTime: "2026-12-29 23:59:59", Available: true}},
			},
			failFirstUse: true,
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, coord, nil, nil)
		require.ErrorIs(t, svc.evaluateAccount(t.Context(), acc.ID), context.DeadlineExceeded)
		pinned := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.Equal(t, ZhipuResetTypeWeek, pinned.AttemptResetType)
		require.NotEmpty(t, pinned.AttemptCardHash)

		// Partial 5h-only 100% probe must NOT switch to FIVE_HOUR or send another POST /use.
		pinned.LastResultAt = now.Add(-zhipuAutoResetRedeemFailureRetryAfter - time.Second).Format(time.RFC3339)
		repo.setExtraForTest(ZhipuAutoResetStateExtraKey, pinned)
		quota.mu.Lock()
		quota.probe.Tiers = []CNQuotaTier{{Window: "5h", UsedPercent: 100}}
		quota.mu.Unlock()
		err := svc.evaluateAccount(t.Context(), acc.ID)
		require.Equal(t, "ZHIPU_AUTO_RESET_PINNED_TYPE_UNRESOLVED", infraerrors.Reason(err))
		require.EqualValues(t, 1, quota.useCalls.Load())
		afterHigh5h := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.Equal(t, ZhipuResetTypeWeek, afterHigh5h.AttemptResetType)
		require.Equal(t, pinned.AttemptCardHash, afterHigh5h.AttemptCardHash)
		require.Equal(t, pinned.AttemptCycleHash, afterHigh5h.AttemptCycleHash)

		// Later weekly probe with card 101 gone still refuses replacement card 202.
		afterHigh5h.LastResultAt = now.Add(-zhipuAutoResetRedeemFailureRetryAfter - time.Second).Format(time.RFC3339)
		repo.setExtraForTest(ZhipuAutoResetStateExtraKey, afterHigh5h)
		quota.mu.Lock()
		quota.probe.Tiers = []CNQuotaTier{{Window: "weekly", UsedPercent: 100, ResetAt: ""}}
		quota.cards.WeekCards = []ZhipuResetCard{{RecordID: 202, ExpireTime: "2026-12-30 23:59:59", Available: true}}
		quota.mu.Unlock()
		err = svc.evaluateAccount(t.Context(), acc.ID)
		require.Equal(t, "ZHIPU_AUTO_RESET_ORIGINAL_CARD_UNAVAILABLE", infraerrors.Reason(err))
		require.EqualValues(t, 1, quota.useCalls.Load())
	})

	t.Run("proven pre-send card unavailable rolls back provisional pin", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(99, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       100.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
		})
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100, ResetAt: ""}},
			},
			cards: &ZhipuResetCards{WeekCards: []ZhipuResetCard{{RecordID: 101, ExpireTime: "2026-12-29 23:59:59", Available: true}}},
			onUse: func(callNum int32, resetType string, recordID int64, _ string) (*ZhipuResetCardUseResult, error) {
				if callNum == 1 {
					return &ZhipuResetCardUseResult{
						Provider:       PlatformZhipu,
						Success:        false,
						ResetType:      resetType,
						ErrorCode:      ZhipuResetErrCardNotAvailable,
						Error:          "card disappeared before send",
						PreSendFailure: true,
					}, nil
				}
				return &ZhipuResetCardUseResult{
					Provider:              PlatformZhipu,
					Success:               true,
					ResetType:             resetType,
					Window:                zhipuResetWindow(resetType),
					RecordID:              recordID,
					AccountStateRecovered: true,
				}, nil
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		err := svc.evaluateAccount(t.Context(), acc.ID)
		require.Equal(t, ZhipuResetErrCardNotAvailable, infraerrors.Reason(err))
		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.Empty(t, st.AttemptCardHash)
		require.Empty(t, st.AttemptCycleHash)

		// Next attempt after backoff selects replacement card 202.
		st.LastResultAt = now.Add(-zhipuAutoResetRedeemFailureRetryAfter - time.Second).Format(time.RFC3339)
		repo.setExtraForTest(ZhipuAutoResetStateExtraKey, st)
		quota.mu.Lock()
		quota.cards.WeekCards = []ZhipuResetCard{{RecordID: 202, ExpireTime: "2026-12-30 23:59:59", Available: true}}
		quota.mu.Unlock()
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.Equal(t, int64(202), quota.calls[1].recordID)
	})
}

func TestZhipuAutoResetIdlePinNoOpAndFailedReconciliation(t *testing.T) {
	now := time.Now().UTC()

	t.Run("repeated scans on unchanged idle unresolved pin perform zero writes", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(104, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset5hThresholdExtraKey: 1.0,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_5h_used_percent":           0.0,
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
			ZhipuAutoResetStateExtraKey: ZhipuAutoResetState{
				Status:            ZhipuAutoResetStatusAvailable,
				WeekAvailable:     1,
				FiveHourAvailable: 1,
				CheckedAt:         now.Add(-time.Minute).Format(time.RFC3339),
				AttemptCycleHash:  "cycle-week",
				AttemptCardHash:   "card-101",
				AttemptResetType:  ZhipuResetTypeWeek,
			},
		})
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{Provider: PlatformZhipu, Success: true},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		for range 3 {
			require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		}
		require.Zero(t, quota.queryCalls.Load())
		require.Zero(t, repo.updateExtraCalls.Load())
		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.Equal(t, "card-101", st.AttemptCardHash)
		require.Equal(t, ZhipuResetTypeWeek, st.AttemptResetType)
	})

	t.Run("newer confirmed-low periodic snapshot reconciles failed pin with unchanged reset time", func(t *testing.T) {
		failedAt := now.Add(-30 * time.Second).Truncate(time.Second)
		acc := newTestZhipuCodingAccount(105, map[string]any{
			ZhipuAutoResetEnabledExtraKey:     true,
			ZhipuAutoReset7dThresholdExtraKey: 1.0,
			"zhipu_weekly_used_percent":       0.0,
			"zhipu_weekly_reset_at":           "",
			"zhipu_usage_updated_at":          now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at":    now.Format(time.RFC3339),
			ZhipuAutoResetStateExtraKey: ZhipuAutoResetState{
				Status:            ZhipuAutoResetStatusFailed,
				TriggerWindow:     "7d",
				SelectedResetType: ZhipuResetTypeWeek,
				WeekAvailable:     1,
				ErrorCode:         ZhipuResetErrRequestFailed,
				CheckedAt:         failedAt.Format(time.RFC3339),
				LastResultAt:      failedAt.Format(time.RFC3339),
				AttemptCycleHash:  shortZhipuAutoResetHash(zhipuAutoResetCycleSeed(ZhipuResetTypeWeek, "", "")),
				AttemptCardHash:   shortZhipuAutoResetHash("WEEK:101"),
				AttemptResetType:  ZhipuResetTypeWeek,
			},
		})
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		quota := &zhipuAutoResetTestQuota{
			probe: &CNProviderQuotaProbeResult{
				Provider: PlatformZhipu, Success: true,
				Tiers: []CNQuotaTier{{Window: "weekly", UsedPercent: 100, ResetAt: ""}},
			},
			cards: &ZhipuResetCards{
				WeekCards: []ZhipuResetCard{{RecordID: 202, ExpireTime: "2026-12-30 23:59:59", Available: true}},
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), nil, nil)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		reconciled := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.Equal(t, ZhipuAutoResetStatusAvailable, reconciled.Status)
		require.Empty(t, reconciled.ErrorCode)
		require.Empty(t, reconciled.AttemptCardHash)
		require.Empty(t, reconciled.AttemptCycleHash)
		require.Zero(t, quota.queryCalls.Load())

		// Next legitimate 100% cycle can redeem replacement card 202.
		repo.setExtraForTest("zhipu_weekly_used_percent", 100.0)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		require.EqualValues(t, 1, quota.useCalls.Load())
		require.Equal(t, int64(202), quota.calls[0].recordID)
	})
}

func TestZhipuAutoResetList1313AndScannerCooldownStatuses(t *testing.T) {
	now := time.Now().UTC()

	t.Run("list-stage 1313 routes to paused_risk without failed audit", func(t *testing.T) {
		acc := newTestZhipuCodingAccount(100, map[string]any{
			ZhipuAutoResetEnabledExtraKey:  true,
			"zhipu_weekly_used_percent":    100.0,
			"zhipu_usage_updated_at":       now.Format(time.RFC3339),
			"zhipu_reset_cards_updated_at": now.Format(time.RFC3339),
		})
		repo := &zhipuCountingAccountRepo{autoResetTestAccountRepo: autoResetTestAccountRepo{account: acc}}
		audit := NewAuditLogService(nil, nil)
		quota := &zhipuAutoResetTestQuota{
			probe:   &CNProviderQuotaProbeResult{Provider: PlatformZhipu, Success: true},
			listErr: infraerrors.Conflict("ZHIPU_FAIR_USE_1313", "fair use"),
		}
		svc := NewZhipuQuotaAutoResetService(repo, quota, newTestZhipuAutoResetCoordinator(), audit, nil)
		require.NoError(t, svc.evaluateAccount(t.Context(), acc.ID))
		st := zhipuAutoResetStateFromExtra(repo.account.Extra)
		require.Equal(t, ZhipuAutoResetStatusPausedRisk, st.Status)
		require.Equal(t, "ZHIPU_FAIR_USE_1313", st.ErrorCode)
		logs := drainZhipuAuditLogs(audit)
		require.Len(t, logs, 1)
		require.Equal(t, "paused_risk", logs[0].Extra["result_code"])
	})

	t.Run("scanner covers active, rate_limited, and temp_unschedulable accounts", func(t *testing.T) {
		enabledExtra := map[string]any{ZhipuAutoResetEnabledExtraKey: true}
		repo := &zhipuScanTestRepo{
			byStatus: map[string][]Account{
				StatusActive:         {*newTestZhipuCodingAccount(101, enabledExtra)},
				"rate_limited":       {*newTestZhipuCodingAccount(102, enabledExtra)},
				"temp_unschedulable": {*newTestZhipuCodingAccount(103, enabledExtra)},
			},
		}
		svc := NewZhipuQuotaAutoResetService(repo, nil, nil, nil, nil)
		svc.scanEnabledAccounts(t.Context())
		var got []int64
		for {
			select {
			case id := <-svc.queue:
				svc.pending.Delete(id)
				got = append(got, id)
			default:
				require.Equal(t, []int64{101, 102, 103}, got)
				return
			}
		}
	})
}
