package service

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
)

const (
	openAITokenRefreshSkew    = 3 * time.Minute
	openAITokenCacheSkew      = 5 * time.Minute
	openAILockInitialWait     = 20 * time.Millisecond
	openAILockMaxWait         = 120 * time.Millisecond
	openAILockMaxAttempts     = 5
	openAILockJitterRatio     = 0.2
	openAILockWarnThresholdMs = 250
)

// OpenAITokenRuntimeMetrics is a snapshot of refresh and lock contention metrics.
type OpenAITokenRuntimeMetrics struct {
	RefreshRequests    int64
	RefreshSuccess     int64
	RefreshFailure     int64
	LockAcquireFailure int64
	LockContention     int64
	LockWaitSamples    int64
	LockWaitTotalMs    int64
	LockWaitHit        int64
	LockWaitMiss       int64
	LastObservedUnixMs int64
}

type openAITokenRuntimeMetricsStore struct {
	refreshRequests    atomic.Int64
	refreshSuccess     atomic.Int64
	refreshFailure     atomic.Int64
	lockAcquireFailure atomic.Int64
	lockContention     atomic.Int64
	lockWaitSamples    atomic.Int64
	lockWaitTotalMs    atomic.Int64
	lockWaitHit        atomic.Int64
	lockWaitMiss       atomic.Int64
	lastObservedUnixMs atomic.Int64
}

func (m *openAITokenRuntimeMetricsStore) snapshot() OpenAITokenRuntimeMetrics {
	if m == nil {
		return OpenAITokenRuntimeMetrics{}
	}
	return OpenAITokenRuntimeMetrics{
		RefreshRequests:    m.refreshRequests.Load(),
		RefreshSuccess:     m.refreshSuccess.Load(),
		RefreshFailure:     m.refreshFailure.Load(),
		LockAcquireFailure: m.lockAcquireFailure.Load(),
		LockContention:     m.lockContention.Load(),
		LockWaitSamples:    m.lockWaitSamples.Load(),
		LockWaitTotalMs:    m.lockWaitTotalMs.Load(),
		LockWaitHit:        m.lockWaitHit.Load(),
		LockWaitMiss:       m.lockWaitMiss.Load(),
		LastObservedUnixMs: m.lastObservedUnixMs.Load(),
	}
}

func (m *openAITokenRuntimeMetricsStore) touchNow() {
	if m == nil {
		return
	}
	m.lastObservedUnixMs.Store(time.Now().UnixMilli())
}

// OpenAITokenCache token cache interface.
type OpenAITokenCache = GeminiTokenCache

// OpenAITokenProvider manages access_token for OpenAI OAuth accounts.
type OpenAITokenProvider struct {
	accountRepo        AccountRepository
	tokenCache         OpenAITokenCache
	openAIOAuthService *OpenAIOAuthService
	runtimeBlocker     AccountRuntimeBlocker
	metrics            *openAITokenRuntimeMetricsStore
	refreshAPI         *OAuthRefreshAPI
	executor           OAuthRefreshExecutor
	refreshPolicy      ProviderRefreshPolicy
}

func NewOpenAITokenProvider(
	accountRepo AccountRepository,
	tokenCache OpenAITokenCache,
	openAIOAuthService *OpenAIOAuthService,
) *OpenAITokenProvider {
	return &OpenAITokenProvider{
		accountRepo:        accountRepo,
		tokenCache:         tokenCache,
		openAIOAuthService: openAIOAuthService,
		metrics:            &openAITokenRuntimeMetricsStore{},
		refreshPolicy:      OpenAIProviderRefreshPolicy(),
	}
}

// SetRefreshAPI injects unified OAuth refresh API and executor.
func (p *OpenAITokenProvider) SetRefreshAPI(api *OAuthRefreshAPI, executor OAuthRefreshExecutor) {
	p.refreshAPI = api
	p.executor = executor
}

// SetRefreshPolicy injects caller-side refresh policy.
func (p *OpenAITokenProvider) SetRefreshPolicy(policy ProviderRefreshPolicy) {
	p.refreshPolicy = policy
}

func (p *OpenAITokenProvider) SetAccountRuntimeBlocker(blocker AccountRuntimeBlocker) {
	p.runtimeBlocker = blocker
}

func (p *OpenAITokenProvider) SnapshotRuntimeMetrics() OpenAITokenRuntimeMetrics {
	if p == nil {
		return OpenAITokenRuntimeMetrics{}
	}
	p.ensureMetrics()
	return p.metrics.snapshot()
}

func (p *OpenAITokenProvider) ensureMetrics() {
	if p != nil && p.metrics == nil {
		p.metrics = &openAITokenRuntimeMetricsStore{}
	}
}

// GetAccessToken returns a valid access_token.
func (p *OpenAITokenProvider) GetAccessToken(ctx context.Context, account *Account) (string, error) {
	p.ensureMetrics()
	if account == nil {
		return "", errors.New("account is nil")
	}
	if account.Platform != PlatformOpenAI || account.Type != AccountTypeOAuth {
		return "", errors.New("not an openai oauth account")
	}

	cacheKey := OpenAITokenCacheKey(account)

	// 1) Try cache first.
	if p.tokenCache != nil {
		if token, err := p.tokenCache.GetAccessToken(ctx, cacheKey); err == nil && strings.TrimSpace(token) != "" {
			// Cached tokens must still satisfy the shared expiry rule.
			if !needsOpenAIOAuthTokenRefresh(account, openAITokenRefreshSkew) ||
				(account.GetOpenAITokenExpiresAt() == nil && strings.TrimSpace(account.GetOpenAIRefreshToken()) == "") {
				slog.Debug("openai_token_cache_hit", "account_id", account.ID)
				return token, nil
			}
		} else if err != nil {
			slog.Warn("openai_token_cache_get_failed", "account_id", account.ID, "error", err)
		}
	}

	slog.Debug("openai_token_cache_miss", "account_id", account.ID)

	// 2) Refresh if needed (pre-expiry skew).
	expiresAt := account.GetOpenAITokenExpiresAt()
	needsRefresh := needsOpenAIOAuthTokenRefresh(account, openAITokenRefreshSkew)
	if needsRefresh && strings.TrimSpace(account.GetOpenAIRefreshToken()) == "" {
		if expiresAt != nil && !time.Now().Before(*expiresAt) {
			const reason = "openai access_token expired and refresh_token is missing"
			// 永久故障：缺失 refresh_token 时账号无法自愈，必须立即从调度池剔除，
			// 否则会被反复选中、每次都在 token 阶段直接返回错误，对用户呈现持续 502。
			p.disableAccountMissingRefreshToken(account, reason)
			return "", errors.New(reason)
		}
		needsRefresh = false
	}
	refreshFailed := false

	if needsRefresh && p.refreshAPI != nil && p.executor != nil {
		p.metrics.refreshRequests.Add(1)
		p.metrics.touchNow()

		result, err := p.refreshAPI.RefreshIfNeeded(ctx, account, p.executor, openAITokenRefreshSkew)
		if err != nil {
			if p.refreshPolicy.OnRefreshError == ProviderRefreshErrorReturn {
				return "", err
			}
			slog.Warn("openai_token_refresh_failed", "account_id", account.ID, "error", err)
			p.metrics.refreshFailure.Add(1)
			refreshFailed = true
		} else if result.LockHeld {
			if p.refreshPolicy.OnLockHeld == ProviderLockHeldWaitForCache {
				p.metrics.lockContention.Add(1)
				p.metrics.touchNow()
				token, waitErr := p.waitForTokenAfterLockRace(ctx, cacheKey)
				if waitErr != nil {
					return "", waitErr
				}
				if strings.TrimSpace(token) != "" {
					slog.Debug("openai_token_cache_hit_after_wait", "account_id", account.ID)
					return token, nil
				}
			}
		} else if result.Refreshed {
			p.metrics.refreshSuccess.Add(1)
			account = result.Account
			expiresAt = account.GetOpenAITokenExpiresAt()
		} else {
			account = result.Account
			expiresAt = account.GetOpenAITokenExpiresAt()
		}
	} else if needsRefresh && p.tokenCache != nil {
		// Backward-compatible test path when refreshAPI is not injected.
		p.metrics.refreshRequests.Add(1)
		p.metrics.touchNow()
		locked, lockErr := p.tokenCache.AcquireRefreshLock(ctx, cacheKey, 30*time.Second)
		if lockErr == nil && locked {
			defer func() { _ = p.tokenCache.ReleaseRefreshLock(ctx, cacheKey) }()
		} else if lockErr != nil {
			p.metrics.lockAcquireFailure.Add(1)
			p.metrics.touchNow()
			slog.Warn("openai_token_lock_failed", "account_id", account.ID, "error", lockErr)
		} else {
			p.metrics.lockContention.Add(1)
			p.metrics.touchNow()
			token, waitErr := p.waitForTokenAfterLockRace(ctx, cacheKey)
			if waitErr != nil {
				return "", waitErr
			}
			if strings.TrimSpace(token) != "" {
				slog.Debug("openai_token_cache_hit_after_wait", "account_id", account.ID)
				return token, nil
			}
		}
	}

	accessToken := account.GetCredential("access_token")
	if strings.TrimSpace(accessToken) == "" {
		return "", errors.New("access_token not found in credentials")
	}

	// 3) Populate cache with TTL.
	if p.tokenCache != nil {
		latestAccount, isStale := CheckTokenVersion(ctx, account, p.accountRepo)
		if isStale && latestAccount != nil {
			slog.Debug("openai_token_version_stale_use_latest", "account_id", account.ID)
			accessToken = latestAccount.GetOpenAIAccessToken()
			if strings.TrimSpace(accessToken) == "" {
				return "", errors.New("access_token not found after version check")
			}
		} else {
			ttl := 30 * time.Minute
			if refreshFailed {
				if p.refreshPolicy.FailureTTL > 0 {
					ttl = p.refreshPolicy.FailureTTL
				} else {
					ttl = time.Minute
				}
				slog.Debug("openai_token_cache_short_ttl", "account_id", account.ID, "reason", "refresh_failed")
			} else if expiresAt != nil {
				until := time.Until(*expiresAt)
				switch {
				case until > openAITokenCacheSkew:
					ttl = until - openAITokenCacheSkew
				case until > 0:
					ttl = until
				default:
					ttl = time.Minute
				}
			}
			if err := p.tokenCache.SetAccessToken(ctx, cacheKey, accessToken, ttl); err != nil {
				slog.Warn("openai_token_cache_set_failed", "account_id", account.ID, "error", err)
			}
		}
	}

	return accessToken, nil
}

// disableAccountMissingRefreshToken 在请求路径上发现 OpenAI OAuth 账号
// 凭证已过期且 refresh_token 缺失时，将账号标记为 error 状态。
// 这是一种永久性故障：仅靠后续请求或 TokenRefreshService 不会自愈
// （NeedsRefresh 也会因 refresh_token 为空直接跳过），
// 必须主动剔除以避免账号被持续选中导致用户端反复 502。
// 使用 background context 是因为请求 context 可能很快结束。
func (p *OpenAITokenProvider) disableAccountMissingRefreshToken(account *Account, reason string) {
	if p == nil || p.accountRepo == nil || account == nil {
		return
	}
	p.blockAccountScheduling(account, "missing_refresh_token")
	bgCtx := context.Background()
	if err := p.accountRepo.SetError(bgCtx, account.ID, reason); err != nil {
		slog.Warn("openai_token_provider.set_error_failed",
			"account_id", account.ID,
			"error", err,
		)
		return
	}
	p.evictAccessToken(bgCtx, account)
	slog.Warn("openai_token_provider.account_disabled_missing_refresh_token",
		"account_id", account.ID,
		"reason", reason,
	)
}

func (p *OpenAITokenProvider) blockAccountScheduling(account *Account, reason string) {
	if p.runtimeBlocker != nil {
		p.runtimeBlocker.BlockAccountScheduling(account, time.Time{}, reason)
	}
}

func (p *OpenAITokenProvider) evictAccessToken(ctx context.Context, account *Account) {
	if p.tokenCache != nil {
		if err := p.tokenCache.DeleteAccessToken(ctx, OpenAITokenCacheKey(account)); err != nil {
			slog.Warn("openai_token_provider.cache_delete_failed", "account_id", account.ID, "error", err)
		}
	}
}

type openAIRejectedTokenExecutor struct {
	OAuthRefreshExecutor
	expected      *Account
	rejectedToken string
}

func (e openAIRejectedTokenExecutor) CanRefresh(account *Account) bool {
	return sameOpenAIOAuthRecoveryAccount(account, e.expected) && e.OAuthRefreshExecutor.CanRefresh(account)
}

func (e openAIRejectedTokenExecutor) NeedsRefresh(account *Account, _ time.Duration) bool {
	// A late 401 must reuse the durable winner rather than rotate it again.
	return strings.TrimSpace(account.GetOpenAIAccessToken()) == e.rejectedToken
}

func sameOpenAIOAuthRecoveryAccount(account, expected *Account) bool {
	if account == nil || expected == nil || account.ID != expected.ID ||
		!account.IsActive() || !account.IsOpenAIOAuth() || account.IsOpenAIPersonalAccessToken() ||
		account.IsOpenAIAgentIdentity() || strings.TrimSpace(account.GetOpenAIRefreshToken()) == "" {
		return false
	}
	if account.ProxyID == nil || expected.ProxyID == nil {
		return account.ProxyID == nil && expected.ProxyID == nil
	}
	return *account.ProxyID == *expected.ProxyID
}

func (p *OpenAITokenProvider) refreshRejectedAccessToken(ctx context.Context, account *Account, rejectedToken string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	rejectedToken = strings.TrimSpace(rejectedToken)
	if p == nil || p.refreshAPI == nil || p.executor == nil || p.accountRepo == nil ||
		rejectedToken == "" || !sameOpenAIOAuthRecoveryAccount(account, account) {
		return "", errors.New("openai oauth 401 recovery is unavailable")
	}
	expected := snapshotOAuthRefreshAccount(account)
	executor := openAIRejectedTokenExecutor{OAuthRefreshExecutor: p.executor, expected: expected, rejectedToken: rejectedToken}
	p.ensureMetrics()
	p.metrics.refreshRequests.Add(1)
	p.metrics.touchNow()
	result, err := p.refreshAPI.RefreshIfNeeded(withOAuthRefreshRequestPath(ctx), account, executor, 0)
	if err != nil {
		p.metrics.refreshFailure.Add(1)
		p.disableAccountRejectedRefreshToken(ctx, expected, err)
		return "", err
	}
	// A reused winner may bypass the executor's cancellation check.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	fresh := result.Account
	if result.LockHeld {
		p.metrics.lockContention.Add(1)
		// Never accept the rejected token still in cache as the lock winner.
		fresh, err = p.waitForOpenAI401Rotation(ctx, expected, rejectedToken)
		if err != nil {
			return "", err
		}
	} else if result.Refreshed {
		p.metrics.refreshSuccess.Add(1)
	}
	if !sameOpenAIOAuthRecoveryAccount(fresh, expected) {
		return "", errors.New("openai oauth account changed during 401 recovery")
	}
	token := strings.TrimSpace(fresh.GetOpenAIAccessToken())
	if token == "" || token == rejectedToken {
		return "", errors.New("openai oauth refresh did not replace the rejected token")
	}
	if p.tokenCache != nil {
		if err := p.tokenCache.DeleteAccessToken(ctx, OpenAITokenCacheKey(expected)); err != nil {
			return "", errors.New("openai oauth cache invalidation failed after 401 recovery")
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return token, nil
}

// disableAccountRejectedRefreshToken stops scheduling an account whose access
// token and refresh token were both rejected. The background refresher applies
// the same policy but only runs near the stored expiry, which can be days away.
func (p *OpenAITokenProvider) disableAccountRejectedRefreshToken(ctx context.Context, expected *Account, refreshErr error) {
	if !isOpenAIRefreshTokenRejected(refreshErr) {
		return
	}
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	// A concurrent refresh or reauthorization makes this rejection obsolete.
	fresh, err := p.accountRepo.GetByID(stateCtx, expected.ID)
	if err != nil || fresh == nil || fresh.GetOpenAIRefreshToken() != expected.GetOpenAIRefreshToken() {
		return
	}
	p.blockAccountScheduling(fresh, "token_refresh_non_retryable")
	reason := "Token refresh failed (non-retryable): " + logredact.RedactText(refreshErr.Error())
	if err := p.accountRepo.SetError(stateCtx, fresh.ID, reason); err != nil {
		slog.Warn("openai_token_provider.set_error_failed", "account_id", fresh.ID, "error", err)
	}
}

func (p *OpenAITokenProvider) waitForOpenAI401Rotation(ctx context.Context, expected *Account, rejectedToken string) (*Account, error) {
	wait := openAILockInitialWait
	for i := 0; i < openAILockMaxAttempts; i++ {
		fresh, err := p.accountRepo.GetByID(ctx, expected.ID)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !sameOpenAIOAuthRecoveryAccount(fresh, expected) {
			return nil, errors.New("openai oauth account changed while waiting for refresh")
		}
		if token := strings.TrimSpace(fresh.GetOpenAIAccessToken()); token != "" && token != rejectedToken {
			return fresh, nil
		}
		if i == openAILockMaxAttempts-1 {
			break
		}
		timer := time.NewTimer(jitterLockWait(wait))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		wait *= 2
		if wait > openAILockMaxWait {
			wait = openAILockMaxWait
		}
	}
	return nil, errors.New("openai oauth refresh lock winner has not replaced the rejected token")
}

func (p *OpenAITokenProvider) waitForTokenAfterLockRace(ctx context.Context, cacheKey string) (string, error) {
	wait := openAILockInitialWait
	totalWaitMs := int64(0)
	for i := 0; i < openAILockMaxAttempts; i++ {
		actualWait := jitterLockWait(wait)
		timer := time.NewTimer(actualWait)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return "", ctx.Err()
		case <-timer.C:
		}

		waitMs := actualWait.Milliseconds()
		if waitMs < 0 {
			waitMs = 0
		}
		totalWaitMs += waitMs
		p.metrics.lockWaitSamples.Add(1)
		p.metrics.lockWaitTotalMs.Add(waitMs)
		p.metrics.touchNow()

		token, err := p.tokenCache.GetAccessToken(ctx, cacheKey)
		if err == nil && strings.TrimSpace(token) != "" {
			p.metrics.lockWaitHit.Add(1)
			if totalWaitMs >= openAILockWarnThresholdMs {
				slog.Warn("openai_token_lock_wait_high", "wait_ms", totalWaitMs, "attempts", i+1)
			}
			return token, nil
		}

		if wait < openAILockMaxWait {
			wait *= 2
			if wait > openAILockMaxWait {
				wait = openAILockMaxWait
			}
		}
	}

	p.metrics.lockWaitMiss.Add(1)
	if totalWaitMs >= openAILockWarnThresholdMs {
		slog.Warn("openai_token_lock_wait_high", "wait_ms", totalWaitMs, "attempts", openAILockMaxAttempts)
	}
	return "", nil
}

func jitterLockWait(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	minFactor := 1 - openAILockJitterRatio
	maxFactor := 1 + openAILockJitterRatio
	factor := minFactor + rand.Float64()*(maxFactor-minFactor)
	return time.Duration(float64(base) * factor)
}
