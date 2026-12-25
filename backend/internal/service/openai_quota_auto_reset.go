package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/google/uuid"
)

const (
	openAIAutoResetScanInterval  = time.Minute
	openAIAutoResetSnapshotTTL   = openAIProbeCacheTTL
	openAIAutoResetBatchSize     = 100
	openAIAutoResetWorkerCount   = 4
	openAIAutoResetQueueCapacity = 1024
	openAIAutoResetAttemptTTL    = 8 * 24 * time.Hour
	openAIAutoResetLeaderLockKey = "jobs:openai-auto-reset-credit"
	// 查询阶段失败后的最短重试间隔。调度热路径和扫描都会触发评估，不设间隔时上游
	// 故障期间同一账号会被十几秒重查一次；用卡阶段的失败不受此限，超时后仍立即用
	// 同一幂等键重试。
	openAIAutoResetQueryFailureRetryAfter = time.Minute
	// 调度热路径每次过滤候选都会评估暂停，对同一账号的通知按此冷却合并；
	// 后台每分钟全量扫描兜底，冷却不会让账号漏检。
	openAIAutoResetSchedulerNotifyCooldown = 30 * time.Second
)

const (
	OpenAIAutoResetStatusChecking  = "checking"
	OpenAIAutoResetStatusAvailable = "available"
	OpenAIAutoResetStatusResetting = "resetting"
	OpenAIAutoResetStatusSuccess   = "success"
	OpenAIAutoResetStatusNoCredit  = "no_credit"
	OpenAIAutoResetStatusFailed    = "failed"
)

// OpenAIAutoResetCreditState 是可返回管理端的脱敏运行态。仅保存兑换指纹、
// 处理状态和锁定截止时间，避免重启后切换到另一张卡；不保存卡 ID 或兑换 ID。
type OpenAIAutoResetCreditState struct {
	Status            string `json:"status"`
	TriggerWindow     string `json:"trigger_window,omitempty"`
	AvailableCount    int    `json:"available_count"`
	CheckedAt         string `json:"checked_at,omitempty"`
	LastResultAt      string `json:"last_result_at,omitempty"`
	ErrorCode         string `json:"error_code,omitempty"`
	AttemptCycleHash  string `json:"attempt_cycle_hash,omitempty"`
	AttemptCreditHash string `json:"attempt_credit_hash,omitempty"`
	// Keep the last attempt's identity across refreshes without pinning a completed card.
	AttemptSettled bool   `json:"attempt_settled,omitempty"`
	AttemptUntil   string `json:"attempt_until,omitempty"`
	// RecoveryPending means the upstream reset was confirmed, but the local
	// account/runtime cleanup did not finish. It is deliberately independent of
	// the credit fingerprint so the next pass can retry cleanup without asking
	// for the card again or redeeming it a second time.
	RecoveryPending  bool   `json:"recovery_pending,omitempty"`
	ConfirmedResetAt string `json:"confirmed_reset_at,omitempty"`
}

type openAIAutoResetQuota interface {
	QueryUsage(ctx context.Context, accountID int64) (*OpenAIQuotaUsage, error)
	CacheResetCreditsSnapshot(ctx context.Context, accountID int64, credits *OpenAIRateLimitResetCredits) error
	CachePostResetSnapshot(ctx context.Context, accountID int64, usage *OpenAIQuotaUsage) error
	ResetCreditTargeted(ctx context.Context, accountID int64, creditID, redeemRequestID string) (*OpenAIQuotaResetResult, error)
}

type openAIAutoResetContextKey struct{}

var errOpenAIAutoResetCanceled = errors.New("automatic reset no longer due")

type openAIAutoResetGuardKey struct{}

// Revalidate against the same card and usage both after acquiring the claim
// and immediately before the HTTP request, including authentication retries.
type openAIAutoResetGuard struct {
	expiresAt      time.Time
	expiryOnly     bool
	used5h, used7d float64
}

func (g openAIAutoResetGuard) allows(account *Account, now time.Time) bool {
	config := ResolveOpenAIAutoResetCreditConfig(account)
	if !config.Enabled || !account.IsActive() || !account.Schedulable || !g.expiresAt.After(now) {
		return false
	}
	if g.expiryOnly {
		return config.ExpiryEnabled && g.expiresAt.Sub(now) <= time.Duration(config.ExpiryMinutes)*time.Minute
	}
	return (!config.Disabled5h && g.used5h >= config.Threshold5h) ||
		(!config.Disabled7d && g.used7d >= config.Threshold7d)
}

func withOpenAIAutoResetContext(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, openAIAutoResetContextKey{}, true)
}

func isOpenAIAutoResetContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	value, _ := ctx.Value(openAIAutoResetContextKey{}).(bool)
	return value
}

type openAIAutoResetRecovery interface {
	RecoverAccountState(ctx context.Context, accountID int64, options AccountRecoveryOptions) (*SuccessfulTestRecoveryResult, error)
}

// OpenAIQuotaAutoResetService 通过小型去重队列承接实时信号，并用分钟扫描补偿
// 重启、漏事件和多实例读取；真正消费仍由 PostgreSQL 幂等记录串行化。
type OpenAIQuotaAutoResetService struct {
	accountRepo AccountRepository
	quota       openAIAutoResetQuota
	recoverer   openAIAutoResetRecovery
	idempotency *IdempotencyCoordinator
	audit       *AuditLogService
	settings    *SettingService
	leaderLock  LeaderLockCache

	ctx     context.Context
	cancel  context.CancelFunc
	queue   chan int64
	pending sync.Map
	owner   string
	start   sync.Once
	stop    sync.Once
	wg      sync.WaitGroup
}

func NewOpenAIQuotaAutoResetService(
	accountRepo AccountRepository,
	quota openAIAutoResetQuota,
	recoverer openAIAutoResetRecovery,
	idempotency *IdempotencyCoordinator,
	audit *AuditLogService,
	settings *SettingService,
	leaderLock LeaderLockCache,
) *OpenAIQuotaAutoResetService {
	ctx, cancel := context.WithCancel(context.Background())
	return &OpenAIQuotaAutoResetService{
		accountRepo: accountRepo,
		quota:       quota,
		recoverer:   recoverer,
		idempotency: idempotency,
		audit:       audit,
		settings:    settings,
		leaderLock:  leaderLock,
		ctx:         ctx,
		cancel:      cancel,
		queue:       make(chan int64, openAIAutoResetQueueCapacity),
		owner:       uuid.NewString(),
	}
}

func (s *OpenAIQuotaAutoResetService) Start() {
	if s == nil || s.accountRepo == nil || s.quota == nil || s.idempotency == nil {
		return
	}
	s.start.Do(func() {
		setOpenAIAutoResetNotifier(s)
		for range openAIAutoResetWorkerCount {
			s.wg.Add(1)
			go s.runWorker()
		}
		s.wg.Add(1)
		go s.runScanner()
	})
}

func (s *OpenAIQuotaAutoResetService) Stop() {
	if s == nil {
		return
	}
	s.stop.Do(func() {
		clearOpenAIAutoResetNotifier(s)
		s.cancel()
		s.wg.Wait()
	})
}

// Notify 是请求热路径的非阻塞入口。同一账号尚在队列时只保留一个任务；队列
// 满时丢弃本次信号，分钟扫描仍会补偿，因此不会反向拖慢网关请求。
func (s *OpenAIQuotaAutoResetService) Notify(accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	if _, loaded := s.pending.LoadOrStore(accountID, struct{}{}); loaded {
		return
	}
	select {
	case <-s.ctx.Done():
		s.pending.Delete(accountID)
	case s.queue <- accountID:
	default:
		s.pending.Delete(accountID)
		slog.Warn("openai_auto_reset_queue_full", "account_id", accountID)
	}
}

func (s *OpenAIQuotaAutoResetService) runWorker() {
	defer s.wg.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case accountID := <-s.queue:
			ctx, cancel := context.WithTimeout(s.ctx, 50*time.Second)
			if err := s.evaluateAccount(ctx, accountID); err != nil && !errors.Is(err, context.Canceled) {
				slog.Warn("openai_auto_reset_evaluate_failed", "account_id", accountID, "error_code", infraerrors.Reason(err))
			}
			cancel()
			s.pending.Delete(accountID)
		}
	}
}

func (s *OpenAIQuotaAutoResetService) runScanner() {
	defer s.wg.Done()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		return
	case <-timer.C:
		s.scanEnabledAccounts(s.ctx)
	}
	ticker := time.NewTicker(openAIAutoResetScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.scanEnabledAccounts(s.ctx)
		}
	}
}

func (s *OpenAIQuotaAutoResetService) scanEnabledAccounts(ctx context.Context) {
	release, scan := s.tryAcquireScanLock(ctx)
	if !scan {
		return
	}
	if release != nil {
		defer release()
	}
	// StatusActive excludes rows whose persisted RateLimitResetAt is still in
	// the future. Scan that repository-specific status as well so a reset card
	// can recover an account that is already parked by an upstream 429.
	for _, status := range []string{StatusActive, "rate_limited"} {
		for page := 1; ; page++ {
			accounts, pageInfo, err := s.accountRepo.ListWithFilters(ctx, pagination.PaginationParams{
				Page: page, PageSize: openAIAutoResetBatchSize,
			}, PlatformOpenAI, AccountTypeOAuth, status, "", 0, "")
			if err != nil {
				slog.Warn("openai_auto_reset_scan_failed", "page", page, "status", status, "error", err)
				break
			}
			for i := range accounts {
				account := &accounts[i]
				if account.Schedulable && ResolveOpenAIAutoResetCreditConfig(account).Enabled {
					s.Notify(account.ID)
				}
			}
			if len(accounts) < openAIAutoResetBatchSize || pageInfo == nil || page >= pageInfo.Pages {
				break
			}
		}
	}
}

// Redis 锁异常时允许重复扫描，避免协调设施故障导致所有实例同时停止补偿；
// 消费唯一性由数据库幂等记录负责，扫描锁只用于削减重复查询。
func (s *OpenAIQuotaAutoResetService) tryAcquireScanLock(ctx context.Context) (func(), bool) {
	if s.leaderLock == nil {
		return func() {}, true
	}
	ok, err := s.leaderLock.TryAcquireLeaderLock(ctx, openAIAutoResetLeaderLockKey, s.owner, 55*time.Second)
	if err != nil {
		slog.Warn("openai_auto_reset_leader_lock_unavailable", "error", err)
		return func() {}, true
	}
	if !ok {
		return nil, false
	}
	return func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.leaderLock.ReleaseLeaderLock(releaseCtx, openAIAutoResetLeaderLockKey, s.owner)
	}, true
}

type openAIAutoResetAssessment struct {
	triggerWindow string
	resetReached  bool
	pauseReached  bool
	utilization5h float64
	utilization7d float64
	threshold5h   float64
	threshold7d   float64
	expiryReached bool
}

func (s *OpenAIQuotaAutoResetService) evaluateAccount(ctx context.Context, accountID int64) error {
	ctx = withOpenAIAutoResetContext(ctx)
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil || account == nil {
		return err
	}
	if account.IsShadow() {
		if account.ParentAccountID != nil {
			s.Notify(*account.ParentAccountID)
		}
		return nil
	}
	config := ResolveOpenAIAutoResetCreditConfig(account)
	if !config.Enabled || !account.IsActive() {
		return nil
	}

	now := time.Now()
	assessment := s.assessExtra(account, config, now)
	state := openAIAutoResetStateFromExtra(account.Extra)
	// A card can be consumed successfully while the local DB/cache cleanup is
	// temporarily unavailable. Retry that cleanup first, without requiring the
	// card to still be listed upstream and without redeeming another card.
	if state != nil && state.RecoveryPending {
		return s.retryPendingRecovery(ctx, accountID, state)
	}
	if !account.Schedulable {
		return nil
	}
	// 达到用卡阈值本应立即查询以便用卡；但 10 分钟内已确认无卡时，重查不会改变结论，
	// 只会让调度热路径的通知把同一账号的上游额度接口打到十几秒一次。
	needsQuery := openAIAutoResetSnapshotStale(account.Extra, now) ||
		(assessment.resetReached && !openAIAutoResetNoCreditConfirmed(state, now)) || assessment.expiryReached
	if config.ExpiryEnabled && account.Extra[openaiQuotaResetCreditsKey] == nil && !openAIAutoResetNoCreditConfirmed(state, now) {
		needsQuery = true
	}
	if assessment.pauseReached && !assessment.resetReached {
		needsQuery = needsQuery || state == nil || state.Status == OpenAIAutoResetStatusChecking || state.Status == OpenAIAutoResetStatusFailed || openAIAutoResetStateStale(state, now)
	}
	if needsQuery && openAIAutoResetQueryFailureBackoffActive(state, now) {
		needsQuery = false
	}
	if !needsQuery {
		if !assessment.pauseReached && state != nil && state.TriggerWindow != "" {
			switch state.Status {
			case OpenAIAutoResetStatusAvailable, OpenAIAutoResetStatusNoCredit, OpenAIAutoResetStatusSuccess:
				state.TriggerWindow = ""
				state.ErrorCode = ""
				if state.AvailableCount > 0 {
					state.Status = OpenAIAutoResetStatusAvailable
				} else {
					state.Status = OpenAIAutoResetStatusNoCredit
				}
				return s.persistState(ctx, accountID, state)
			}
		}
		return nil
	}

	checking := &OpenAIAutoResetCreditState{
		Status:         OpenAIAutoResetStatusChecking,
		TriggerWindow:  assessment.triggerWindow,
		AvailableCount: stateAvailableCount(state),
		CheckedAt:      now.UTC().Format(time.RFC3339),
	}
	copyOpenAIAutoResetAttempt(checking, state)
	if err := s.persistState(ctx, accountID, checking); err != nil {
		return err
	}

	usage, err := s.quota.QueryUsage(ctx, accountID)
	if err != nil || usage == nil {
		return s.failState(ctx, accountID, checking, "RESET_CREDIT_QUERY_FAILED", err)
	}
	if err := s.persistFreshUsage(ctx, accountID, usage, now); err != nil {
		return s.failState(ctx, accountID, checking, "USAGE_SNAPSHOT_WRITE_FAILED", err)
	}
	if usage.RateLimitResetCredits == nil {
		return s.failState(ctx, accountID, checking, "RESET_CREDIT_DETAILS_UNAVAILABLE", nil)
	}

	// 查询期间管理员可能关闭开关或调整触发窗口；消费前重新读取账号，确保尚未发出的任务可取消。
	account, err = s.accountRepo.GetByID(ctx, accountID)
	if err != nil || account == nil {
		return err
	}
	if !isOpenAIAutoResetCreditAccount(account) {
		return nil
	}
	now = time.Now()
	config = ResolveOpenAIAutoResetCreditConfig(account)
	latestState := openAIAutoResetStateFromExtra(account.Extra)
	available := usage.RateLimitResetCredits.AvailableCount
	finalizeWithoutRedeem := func(triggerWindow string) error {
		if latestState != nil && (latestState.Status == OpenAIAutoResetStatusResetting || latestState.Status == OpenAIAutoResetStatusSuccess) {
			return nil
		}
		status := OpenAIAutoResetStatusNoCredit
		if available > 0 {
			status = OpenAIAutoResetStatusAvailable
		}
		next := &OpenAIAutoResetCreditState{
			Status:         status,
			TriggerWindow:  triggerWindow,
			AvailableCount: available,
			CheckedAt:      now.UTC().Format(time.RFC3339),
		}
		copyOpenAIAutoResetAttempt(next, latestState)
		return s.persistState(ctx, accountID, next)
	}
	if !config.Enabled || !account.IsActive() || !account.Schedulable {
		return finalizeWithoutRedeem("")
	}
	assessment = s.assessUsage(usage, account, config, now)
	if !assessment.resetReached && !assessment.expiryReached {
		return finalizeWithoutRedeem(assessment.triggerWindow)
	}
	if available <= 0 {
		if latestState != nil && (latestState.Status == OpenAIAutoResetStatusResetting || latestState.Status == OpenAIAutoResetStatusSuccess) {
			return nil
		}
		noCredit := &OpenAIAutoResetCreditState{
			Status:         OpenAIAutoResetStatusNoCredit,
			TriggerWindow:  assessment.triggerWindow,
			AvailableCount: 0,
			CheckedAt:      now.UTC().Format(time.RFC3339),
			LastResultAt:   now.UTC().Format(time.RFC3339),
			ErrorCode:      "NO_RESET_CREDIT",
		}
		copyOpenAIAutoResetAttempt(noCredit, latestState)
		return s.persistState(ctx, accountID, noCredit)
	}

	attemptState := latestState
	if attemptState == nil {
		attemptState = state
	}
	candidate, selectErr := selectOpenAIAutoResetCandidate(usage.autoResetCandidates, available, attemptState, now)
	if selectErr != nil {
		if latestState != nil && (latestState.Status == OpenAIAutoResetStatusResetting || latestState.Status == OpenAIAutoResetStatusSuccess) {
			return nil
		}
		failed := &OpenAIAutoResetCreditState{
			TriggerWindow:  assessment.triggerWindow,
			AvailableCount: available,
			CheckedAt:      now.UTC().Format(time.RFC3339),
		}
		copyOpenAIAutoResetAttempt(failed, attemptState)
		return s.failState(ctx, accountID, failed, infraerrors.Reason(selectErr), selectErr)
	}
	creditHash := shortOpenAIAutoResetHash(candidate.ID)
	// A reset can move both quota windows; one card must still have one redemption identity.
	cycleHash := shortOpenAIAutoResetHash("credit:" + candidate.ID)
	if attemptState != nil && attemptState.AttemptCreditHash == creditHash && attemptState.AttemptCycleHash != "" {
		cycleHash = attemptState.AttemptCycleHash // Preserve an in-flight redemption from an older version.
	}
	stableKey := fmt.Sprintf("oarc:%d:%s:%s", accountID, creditHash, cycleHash)
	redeemRequestID := uuid.NewSHA1(uuid.NameSpaceURL, []byte(stableKey)).String()
	if assessment.expiryReached && !assessment.resetReached {
		assessment.triggerWindow = "expiry"
	}
	resetting := &OpenAIAutoResetCreditState{
		Status:            OpenAIAutoResetStatusResetting,
		TriggerWindow:     assessment.triggerWindow,
		AvailableCount:    available,
		CheckedAt:         now.UTC().Format(time.RFC3339),
		AttemptCycleHash:  cycleHash,
		AttemptCreditHash: creditHash,
		AttemptUntil:      candidate.ExpiresAt,
	}
	expiresAt, _ := time.Parse(time.RFC3339, candidate.ExpiresAt) // validated during selection
	guard := openAIAutoResetGuard{
		expiresAt: expiresAt, expiryOnly: !assessment.resetReached,
		used5h: assessment.utilization5h, used7d: assessment.utilization7d,
	}
	attemptTTL := time.Until(expiresAt) + 24*time.Hour
	if attemptTTL < openAIAutoResetAttemptTTL {
		attemptTTL = openAIAutoResetAttemptTTL
	}
	result, err := s.idempotency.Execute(ctx, IdempotencyExecuteOptions{
		Scope:          "openai_auto_reset_credit",
		ActorScope:     fmt.Sprintf("account:%d", accountID),
		Method:         http.MethodPost,
		Route:          "/system/openai/reset-credit/auto",
		IdempotencyKey: stableKey,
		Payload: map[string]any{
			"account_id":  accountID,
			"credit_hash": creditHash,
			"cycle_hash":  cycleHash,
		},
		TTL:        attemptTTL,
		RequireKey: true,
	}, func(execCtx context.Context) (any, error) {
		// The policy or chosen card may have changed while claiming the redemption.
		current, loadErr := s.accountRepo.GetByID(execCtx, accountID)
		if loadErr != nil {
			return nil, loadErr
		}
		if !isOpenAIAutoResetCreditAccount(current) {
			return nil, errOpenAIAutoResetCanceled
		}
		latestState = openAIAutoResetStateFromExtra(current.Extra)
		if openAIAutoResetAttemptPending(latestState) && latestState.AttemptCreditHash != creditHash {
			return nil, errOpenAIAutoResetCanceled
		}
		if !guard.allows(current, time.Now()) {
			return nil, errOpenAIAutoResetCanceled
		}
		if err := s.persistState(execCtx, accountID, resetting); err != nil {
			return nil, err
		}
		execCtx = context.WithValue(execCtx, openAIAutoResetGuardKey{}, guard)
		resetResult, resetErr := s.quota.ResetCreditTargeted(execCtx, accountID, candidate.ID, redeemRequestID)
		if resetErr != nil {
			return nil, resetErr
		}
		if resetResult == nil {
			return nil, infraerrors.InternalServer("OPENAI_AUTO_RESET_EMPTY_RESULT", "automatic reset returned an empty result")
		}
		// The idempotency store redacts "code". Store only a normalized outcome,
		// never the raw upstream response, credit ID or redemption ID.
		return openAIAutoResetConsumeResult{
			Outcome:      autoResetResultError(resetResult.Code, resetResult.WindowsReset),
			WindowsReset: resetResult.WindowsReset,
		}, nil
	})
	if err != nil {
		if errors.Is(err, errOpenAIAutoResetCanceled) {
			// The account can have changed type while credentials were prepared.
			current, readErr := s.accountRepo.GetByID(ctx, accountID)
			if readErr != nil || !isOpenAIAutoResetCreditAccount(current) {
				return readErr
			}
			currentState := openAIAutoResetStateFromExtra(current.Extra)
			if currentState != nil && (currentState.Status == OpenAIAutoResetStatusSuccess ||
				(openAIAutoResetAttemptPending(currentState) && currentState.AttemptCreditHash != creditHash)) {
				return nil
			}
			return finalizeWithoutRedeem("")
		}
		// 另一个实例已持有同一周期的兑换时保持 resetting，等待下一轮读取同一
		// 幂等结果；不能把并发冲突误报成上游消费失败，更不能改选下一张卡。
		reason := infraerrors.Reason(err)
		if reason == infraerrors.Reason(ErrIdempotencyInProgress) || reason == infraerrors.Reason(ErrIdempotencyRetryBackoff) {
			return nil
		}
		s.recordAudit(accountID, assessment, available, "failed", 0, infraerrors.Reason(err))
		return s.failState(ctx, accountID, resetting, infraerrors.Reason(err), err)
	}

	consumeResult := decodeOpenAIAutoResetConsumeResult(result.Data)
	if consumeResult.Outcome == "NO_RESET_CREDIT" {
		noCreditAt := time.Now().UTC().Format(time.RFC3339)
		noCredit := &OpenAIAutoResetCreditState{
			Status:            OpenAIAutoResetStatusNoCredit,
			TriggerWindow:     assessment.triggerWindow,
			AvailableCount:    0,
			CheckedAt:         noCreditAt,
			LastResultAt:      noCreditAt,
			ErrorCode:         "NO_RESET_CREDIT",
			AttemptCycleHash:  cycleHash,
			AttemptCreditHash: creditHash,
			AttemptSettled:    true,
		}
		if !result.Replayed {
			s.recordAudit(accountID, assessment, available, "no_credit", 0, noCredit.ErrorCode)
		}
		return s.persistState(ctx, accountID, noCredit)
	}
	// A successful HTTP response need not mean that a window was reset. Do not
	// recover the account or subtract a credit without a confirmed reset.
	if code := consumeResult.Outcome; code != "" {
		resetting.Status = OpenAIAutoResetStatusFailed
		resetting.ErrorCode = code
		resetting.LastResultAt = time.Now().UTC().Format(time.RFC3339)
		if !result.Replayed {
			s.recordAudit(accountID, assessment, available, "not_reset", consumeResult.WindowsReset, code)
		}
		return s.persistState(ctx, accountID, resetting)
	}
	// A stale credit list can replay a success long after the original reset.
	// Only finish an interrupted recovery; never clear a later 429 on replay.
	if result.Replayed && (!openAIAutoResetAttemptPending(attemptState) || attemptState.AttemptCreditHash != creditHash) {
		return finalizeWithoutRedeem("")
	}
	confirmedAt := time.Now().UTC()
	postCtx, cancelPost := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	postCtx = withOpenAIQuotaResetConfirmedAt(postCtx, confirmedAt)
	post := RunOpenAIQuotaResetPostProcess(postCtx, accountID, s.quota, s.recoverer, s.accountRepo.GetByID)
	cancelPost()
	if !post.AccountStateRecovered || post.WarningCode != "" {
		// The upstream reset is confirmed, so preserve a redacted recovery marker
		// and retry only local cleanup on the next pass. Never redeem another card
		// just because local DB/cache recovery failed.
		resetting.AttemptSettled = post.AccountStateRecovered
		resetting.RecoveryPending = !post.AccountStateRecovered
		if resetting.RecoveryPending {
			resetting.ConfirmedResetAt = confirmedAt.Format(time.RFC3339Nano)
		}
		code := post.WarningCode
		if code == "" {
			code = OpenAIQuotaResetWarningAccountRecoveryFailed
		}
		s.recordAudit(accountID, assessment, available, "recovery_failed", consumeResult.WindowsReset, code)
		return s.failState(ctx, accountID, resetting, code, nil)
	}

	successAt := time.Now().UTC().Format(time.RFC3339)
	success := &OpenAIAutoResetCreditState{
		Status:            OpenAIAutoResetStatusSuccess,
		TriggerWindow:     assessment.triggerWindow,
		AvailableCount:    max(0, available-1),
		CheckedAt:         successAt,
		LastResultAt:      successAt,
		AttemptCycleHash:  cycleHash,
		AttemptCreditHash: creditHash,
		AttemptSettled:    true,
	}
	if post.Quota != nil && post.Quota.RateLimitResetCredits != nil {
		success.AvailableCount = post.Quota.RateLimitResetCredits.AvailableCount
	}
	if err := s.persistState(ctx, accountID, success); err != nil {
		return err
	}
	s.recordAudit(accountID, assessment, available, "success", consumeResult.WindowsReset, "")
	slog.Info("openai_auto_reset_credit_success",
		"account_id", accountID,
		"trigger_window", assessment.triggerWindow,
		"threshold_5h", assessment.threshold5h,
		"threshold_7d", assessment.threshold7d,
		"utilization_5h", assessment.utilization5h,
		"utilization_7d", assessment.utilization7d,
		"windows_reset", consumeResult.WindowsReset,
	)
	return nil
}

func (s *OpenAIQuotaAutoResetService) retryPendingRecovery(ctx context.Context, accountID int64, state *OpenAIAutoResetCreditState) error {
	confirmedAt, err := time.Parse(time.RFC3339Nano, state.ConfirmedResetAt)
	if err != nil || confirmedAt.IsZero() {
		state.RecoveryPending = false
		state.ErrorCode = "OPENAI_AUTO_RESET_CONFIRMED_TIME_INVALID"
		return s.failState(ctx, accountID, state, state.ErrorCode, err)
	}
	// A newer persisted 429 supersedes the old generation. The reset was still
	// confirmed, but clearing this account now would erase the newer cooldown;
	// settle the pending marker without touching the account or runtime block.
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil || account == nil {
		return err
	}
	if account.RateLimitedAt != nil && account.RateLimitedAt.After(confirmedAt) {
		state.Status = OpenAIAutoResetStatusSuccess
		state.AvailableCount = 0
		state.ErrorCode = ""
		state.RecoveryPending = false
		state.LastResultAt = time.Now().UTC().Format(time.RFC3339)
		state.CheckedAt = state.LastResultAt
		state.AttemptSettled = true
		return s.persistState(ctx, accountID, state)
	}
	postCtx, cancelPost := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	postCtx = withOpenAIQuotaResetConfirmedAt(postCtx, confirmedAt)
	post := RunOpenAIQuotaResetPostProcess(postCtx, accountID, s.quota, s.recoverer, s.accountRepo.GetByID)
	cancelPost()
	if !post.AccountStateRecovered || post.WarningCode != "" {
		code := post.WarningCode
		if code == "" {
			code = OpenAIQuotaResetWarningAccountRecoveryFailed
		}
		state.Status = OpenAIAutoResetStatusFailed
		state.ErrorCode = code
		state.LastResultAt = time.Now().UTC().Format(time.RFC3339)
		if post.AccountStateRecovered {
			// Local cleanup is complete; a cache/account refresh warning must not
			// cause the same recovery to run on every scheduler pass.
			state.RecoveryPending = false
			state.AttemptSettled = true
		}
		return s.persistState(ctx, accountID, state)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	state.Status = OpenAIAutoResetStatusSuccess
	state.ErrorCode = ""
	state.RecoveryPending = false
	state.LastResultAt = now
	state.CheckedAt = now
	state.AttemptSettled = true
	if post.Quota != nil && post.Quota.RateLimitResetCredits != nil {
		state.AvailableCount = post.Quota.RateLimitResetCredits.AvailableCount
	}
	if err := s.persistState(ctx, accountID, state); err != nil {
		return err
	}
	slog.Info("openai_auto_reset_credit_recovery_success", "account_id", accountID)
	return nil
}

type openAIAutoResetConsumeResult struct {
	Outcome      string `json:"outcome"`
	WindowsReset int    `json:"windows_reset"`
}

func autoResetResultError(code string, windowsReset int) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "no_credit":
		return "NO_RESET_CREDIT"
	case "nothing_to_reset":
		return "OPENAI_AUTO_RESET_NOTHING_TO_RESET"
	}
	if windowsReset <= 0 {
		return "OPENAI_AUTO_RESET_UNCONFIRMED"
	}
	return ""
}

func decodeOpenAIAutoResetConsumeResult(value any) openAIAutoResetConsumeResult {
	if typed, ok := value.(openAIAutoResetConsumeResult); ok {
		return typed
	}
	raw, _ := json.Marshal(value)
	var decoded openAIAutoResetConsumeResult
	_ = json.Unmarshal(raw, &decoded)
	if decoded.Outcome == "" && decoded.WindowsReset <= 0 {
		// A legacy or incomplete replay cannot prove a successful reset.
		decoded.Outcome = "OPENAI_AUTO_RESET_UNCONFIRMED"
	}
	return decoded
}

func (s *OpenAIQuotaAutoResetService) assessExtra(account *Account, config OpenAIAutoResetCreditConfig, now time.Time) openAIAutoResetAssessment {
	utilization5h, _ := resolveOpenAIQuotaUtilization(account.Extra, "5h", now)
	utilization7d, _ := resolveOpenAIQuotaUtilization(account.Extra, "7d", now)
	assessment := s.buildAssessment(account, config, utilization5h, utilization7d)
	assessment.expiryReached = openAIAutoResetExpiryReachedFromExtra(account.Extra, config, now)
	return assessment
}

func (s *OpenAIQuotaAutoResetService) assessUsage(usage *OpenAIQuotaUsage, account *Account, config OpenAIAutoResetCreditConfig, now time.Time) openAIAutoResetAssessment {
	updates := buildOpenAIAutoResetUsageUpdates(usage, now)
	utilization5h := readOpenAIQuotaUsedPercent(updates, "5h") / 100
	utilization7d := readOpenAIQuotaUsedPercent(updates, "7d") / 100
	assessment := s.buildAssessment(account, config, utilization5h, utilization7d)
	if usage != nil {
		assessment.expiryReached = openAIAutoResetExpiryReached(usage.RateLimitResetCredits, config, now)
	}
	return assessment
}

func (s *OpenAIQuotaAutoResetService) buildAssessment(account *Account, config OpenAIAutoResetCreditConfig, utilization5h, utilization7d float64) openAIAutoResetAssessment {
	assessment := openAIAutoResetAssessment{
		utilization5h: utilization5h,
		utilization7d: utilization7d,
		threshold5h:   config.Threshold5h,
		threshold7d:   config.Threshold7d,
	}
	reset5h := !config.Disabled5h && utilization5h >= config.Threshold5h
	reset7d := !config.Disabled7d && utilization7d >= config.Threshold7d
	assessment.resetReached = reset5h || reset7d
	assessment.triggerWindow = joinOpenAIAutoResetWindows(reset5h, reset7d)

	pause5h, pause7d := resolveOpenAIQuotaAutoPauseThresholds(context.Background(), account)
	if s.settings != nil {
		pause5h, pause7d = resolveOpenAIQuotaAutoPauseThresholds(
			withOpenAIQuotaAutoPauseSettings(context.Background(), s.settings.GetOpenAIQuotaAutoPauseSettings(context.Background())),
			account,
		)
	}
	pauseReached5h := !config.Disabled5h && !resolveAccountExtraBool(account.Extra, "auto_pause_5h_disabled") && pause5h > 0 && utilization5h >= pause5h
	pauseReached7d := !config.Disabled7d && !resolveAccountExtraBool(account.Extra, "auto_pause_7d_disabled") && pause7d > 0 && utilization7d >= pause7d
	assessment.pauseReached = pauseReached5h || pauseReached7d || assessment.resetReached
	if assessment.triggerWindow == "" {
		assessment.triggerWindow = joinOpenAIAutoResetWindows(pauseReached5h, pauseReached7d)
	}
	return assessment
}

func openAIAutoResetExpiryReached(credits *OpenAIRateLimitResetCredits, config OpenAIAutoResetCreditConfig, now time.Time) bool {
	if !config.ExpiryEnabled || credits == nil || credits.AvailableCount <= 0 {
		return false
	}
	for _, credit := range credits.Credits {
		expiresAt, err := time.Parse(time.RFC3339, credit.ExpiresAt)
		if err == nil && expiresAt.After(now) && expiresAt.Sub(now) <= time.Duration(config.ExpiryMinutes)*time.Minute {
			return true
		}
	}
	return false
}

func openAIAutoResetExpiryReachedFromExtra(extra map[string]any, config OpenAIAutoResetCreditConfig, now time.Time) bool {
	if !config.ExpiryEnabled || len(extra) == 0 {
		return false
	}
	raw, ok := extra[openaiQuotaResetCreditsKey]
	if !ok {
		return false
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return false
	}
	var credits OpenAIRateLimitResetCredits
	if err := json.Unmarshal(encoded, &credits); err != nil {
		return false
	}
	return openAIAutoResetExpiryReached(&credits, config, now)
}

func joinOpenAIAutoResetWindows(fiveHour, sevenDay bool) string {
	switch {
	case fiveHour && sevenDay:
		return "5h+7d"
	case fiveHour:
		return "5h"
	case sevenDay:
		return "7d"
	default:
		return ""
	}
}

func buildOpenAIAutoResetUsageUpdates(usage *OpenAIQuotaUsage, now time.Time) map[string]any {
	if usage == nil || usage.RateLimit == nil {
		return nil
	}
	rateLimit := usage.RateLimit
	snapshot := &OpenAICodexUsageSnapshot{UpdatedAt: now.UTC().Format(time.RFC3339)}
	applyWindow := func(window *OpenAIRateLimitWindow, primary bool) {
		if window == nil {
			return
		}
		used := window.UsedPercent
		resetAfter := int(window.ResetAfterSeconds)
		windowMinutes := int(window.LimitWindowSeconds / 60)
		if primary {
			snapshot.PrimaryUsedPercent = &used
			snapshot.PrimaryResetAfterSeconds = &resetAfter
			snapshot.PrimaryWindowMinutes = &windowMinutes
		} else {
			snapshot.SecondaryUsedPercent = &used
			snapshot.SecondaryResetAfterSeconds = &resetAfter
			snapshot.SecondaryWindowMinutes = &windowMinutes
		}
	}
	applyWindow(rateLimit.PrimaryWindow, true)
	applyWindow(rateLimit.SecondaryWindow, false)
	return buildCodexUsageExtraUpdates(snapshot, now)
}

func (s *OpenAIQuotaAutoResetService) persistFreshUsage(ctx context.Context, accountID int64, usage *OpenAIQuotaUsage, now time.Time) error {
	updates := buildOpenAIAutoResetUsageUpdates(usage, now)
	if len(updates) > 0 {
		if err := s.accountRepo.UpdateExtra(ctx, accountID, updates); err != nil {
			return err
		}
	}
	return s.quota.CacheResetCreditsSnapshot(ctx, accountID, usage.RateLimitResetCredits)
}

func selectOpenAIAutoResetCandidate(candidates []openAIAutoResetCreditCandidate, available int, previous *OpenAIAutoResetCreditState, now time.Time) (openAIAutoResetCreditCandidate, error) {
	var selected openAIAutoResetCreditCandidate
	if available <= 0 {
		return selected, infraerrors.Conflict("OPENAI_AUTO_RESET_NO_CREDIT", "no reset credit is available")
	}
	if len(candidates) < available {
		return selected, infraerrors.Conflict("OPENAI_AUTO_RESET_CREDIT_DETAILS_INCOMPLETE", "reset credit details are incomplete")
	}
	pinned := openAIAutoResetAttemptPending(previous)
	var earliest time.Time
	for _, candidate := range candidates {
		expiresAt, err := time.Parse(time.RFC3339, candidate.ExpiresAt)
		if err != nil {
			return openAIAutoResetCreditCandidate{}, infraerrors.Conflict("OPENAI_AUTO_RESET_CREDIT_EXPIRY_INVALID", "reset credit expiration is invalid")
		}
		if !expiresAt.After(now) || (pinned && shortOpenAIAutoResetHash(candidate.ID) != previous.AttemptCreditHash) {
			continue
		}
		// Different workers may receive the same cards in different orders.
		if earliest.IsZero() || expiresAt.Before(earliest) || (expiresAt.Equal(earliest) && candidate.ID < selected.ID) {
			selected, earliest = candidate, expiresAt
		}
	}
	if earliest.IsZero() {
		if pinned {
			return selected, infraerrors.Conflict("OPENAI_AUTO_RESET_ORIGINAL_CREDIT_UNAVAILABLE", "the original reset credit cannot be confirmed; refusing to switch credits")
		}
		return selected, infraerrors.Conflict("OPENAI_AUTO_RESET_NO_CREDIT", "no unexpired reset credit is available")
	}
	if strings.TrimSpace(selected.ID) == "" {
		return openAIAutoResetCreditCandidate{}, infraerrors.Conflict("OPENAI_AUTO_RESET_CREDIT_ID_MISSING", "the earliest reset credit has no official id")
	}
	matches := 0
	for _, candidate := range candidates {
		if candidate.ID == selected.ID {
			matches++
		}
	}
	if matches > 1 {
		return openAIAutoResetCreditCandidate{}, infraerrors.Conflict("OPENAI_AUTO_RESET_CREDIT_DETAILS_INCOMPLETE", "ambiguous reset credit id")
	}
	return selected, nil
}

func shortOpenAIAutoResetHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:12])
}

func openAIAutoResetSnapshotStale(extra map[string]any, now time.Time) bool {
	if len(extra) == 0 {
		return true
	}
	raw, ok := extra["codex_usage_updated_at"]
	if !ok {
		return true
	}
	updatedAt, err := parseTime(fmt.Sprint(raw))
	return err != nil || now.Sub(updatedAt) >= openAIAutoResetSnapshotTTL
}

func openAIAutoResetStateFromExtra(extra map[string]any) *OpenAIAutoResetCreditState {
	if len(extra) == 0 {
		return nil
	}
	raw, ok := extra[OpenAIAutoResetCreditStateExtraKey]
	if !ok || raw == nil {
		return nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var state OpenAIAutoResetCreditState
	if err := json.Unmarshal(encoded, &state); err != nil || state.Status == "" {
		return nil
	}
	return &state
}

// openAIAutoResetNoCreditConfirmed 报告账号在状态有效期内已被确认无卡。
func openAIAutoResetNoCreditConfirmed(state *OpenAIAutoResetCreditState, now time.Time) bool {
	return state != nil && state.Status == OpenAIAutoResetStatusNoCredit && !openAIAutoResetStateStale(state, now)
}

// openAIAutoResetQueryFailureBackoffActive 报告查询阶段刚失败、仍在重试间隔内。
// 只覆盖查询、快照写入、卡明细缺失三类失败；用卡阶段的失败需要立即按原幂等键重试。
func openAIAutoResetQueryFailureBackoffActive(state *OpenAIAutoResetCreditState, now time.Time) bool {
	if state == nil || state.Status != OpenAIAutoResetStatusFailed {
		return false
	}
	switch state.ErrorCode {
	case "RESET_CREDIT_QUERY_FAILED", "USAGE_SNAPSHOT_WRITE_FAILED", "RESET_CREDIT_DETAILS_UNAVAILABLE":
	default:
		return false
	}
	failedAt, err := time.Parse(time.RFC3339, state.LastResultAt)
	if err != nil {
		return false
	}
	elapsed := now.Sub(failedAt)
	return elapsed >= 0 && elapsed < openAIAutoResetQueryFailureRetryAfter
}

func openAIAutoResetStateStale(state *OpenAIAutoResetCreditState, now time.Time) bool {
	if state == nil || state.CheckedAt == "" {
		return true
	}
	checkedAt, err := time.Parse(time.RFC3339, state.CheckedAt)
	return err != nil || now.Sub(checkedAt) >= openAIAutoResetSnapshotTTL
}

func stateAvailableCount(state *OpenAIAutoResetCreditState) int {
	if state == nil {
		return 0
	}
	return state.AvailableCount
}

func openAIAutoResetAttemptPending(state *OpenAIAutoResetCreditState) bool {
	if state == nil || state.AttemptCreditHash == "" || state.AttemptSettled || state.Status == OpenAIAutoResetStatusSuccess {
		return false
	}
	if state.AttemptUntil == "" {
		// Older versions retained completed fingerprints in available/no_credit.
		return state.Status == OpenAIAutoResetStatusChecking || state.Status == OpenAIAutoResetStatusResetting || state.Status == OpenAIAutoResetStatusFailed
	}
	// A refresh may change the visible status without settling a previous attempt.
	expiresAt, err := time.Parse(time.RFC3339, state.AttemptUntil)
	return err != nil || expiresAt.After(time.Now())
}

func copyOpenAIAutoResetAttempt(target, source *OpenAIAutoResetCreditState) {
	if target == nil || source == nil || source.AttemptCreditHash == "" {
		return
	}
	target.AttemptCycleHash = source.AttemptCycleHash
	target.AttemptCreditHash = source.AttemptCreditHash
	target.AttemptSettled = !openAIAutoResetAttemptPending(source)
	target.AttemptUntil = source.AttemptUntil
	if !target.AttemptSettled && target.AttemptUntil == "" {
		// Legacy in-flight attempts have no card expiry. Bound their pin by the
		// original idempotency lifetime, without renewing it on later refreshes.
		start, err := time.Parse(time.RFC3339, source.CheckedAt)
		if err != nil {
			start = time.Now()
		}
		target.AttemptUntil = start.Add(openAIAutoResetAttemptTTL).UTC().Format(time.RFC3339)
	}
}

func (s *OpenAIQuotaAutoResetService) persistState(ctx context.Context, accountID int64, state *OpenAIAutoResetCreditState) error {
	if state == nil {
		return nil
	}
	return s.accountRepo.UpdateExtra(ctx, accountID, map[string]any{OpenAIAutoResetCreditStateExtraKey: state})
}

func (s *OpenAIQuotaAutoResetService) failState(ctx context.Context, accountID int64, state *OpenAIAutoResetCreditState, code string, cause error) error {
	if state == nil {
		state = &OpenAIAutoResetCreditState{}
	}
	if strings.TrimSpace(code) == "" {
		code = "OPENAI_AUTO_RESET_FAILED"
	}
	state.Status = OpenAIAutoResetStatusFailed
	state.ErrorCode = code
	state.LastResultAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.persistState(ctx, accountID, state); err != nil {
		return err
	}
	slog.Warn("openai_auto_reset_credit_failed",
		"account_id", accountID,
		"trigger_window", state.TriggerWindow,
		"available_count", state.AvailableCount,
		"error_code", code,
	)
	if cause != nil {
		return cause
	}
	return infraerrors.Conflict(code, "automatic reset credit operation failed")
}

func (s *OpenAIQuotaAutoResetService) recordAudit(accountID int64, assessment openAIAutoResetAssessment, available int, resultCode string, windowsReset int, errorCode string) {
	if s.audit == nil {
		return
	}
	statusCode := http.StatusOK
	if resultCode != "success" {
		statusCode = http.StatusConflict
	}
	s.audit.Record(&AuditLog{
		ActorEmail: "system",
		ActorRole:  "system",
		AuthMethod: "system",
		Action:     "system.openai.reset_credit.auto",
		Method:     "SYSTEM",
		Path:       fmt.Sprintf("/system/openai/accounts/%d/auto-reset-credit", accountID),
		StatusCode: statusCode,
		Extra: map[string]any{
			"account_id":      accountID,
			"trigger_window":  assessment.triggerWindow,
			"threshold_5h":    assessment.threshold5h,
			"threshold_7d":    assessment.threshold7d,
			"utilization_5h":  assessment.utilization5h,
			"utilization_7d":  assessment.utilization7d,
			"available_count": available,
			"result_code":     resultCode,
			"windows_reset":   windowsReset,
			"error_code":      errorCode,
		},
	})
}

var openAIAutoResetNotifierRegistry struct {
	sync.RWMutex
	service *OpenAIQuotaAutoResetService
}

func setOpenAIAutoResetNotifier(service *OpenAIQuotaAutoResetService) {
	openAIAutoResetNotifierRegistry.Lock()
	openAIAutoResetNotifierRegistry.service = service
	openAIAutoResetNotifierRegistry.Unlock()
}

func clearOpenAIAutoResetNotifier(service *OpenAIQuotaAutoResetService) {
	openAIAutoResetNotifierRegistry.Lock()
	if openAIAutoResetNotifierRegistry.service == service {
		openAIAutoResetNotifierRegistry.service = nil
	}
	openAIAutoResetNotifierRegistry.Unlock()
}

func notifyOpenAIAutoReset(accountID int64) {
	openAIAutoResetNotifierRegistry.RLock()
	service := openAIAutoResetNotifierRegistry.service
	openAIAutoResetNotifierRegistry.RUnlock()
	if service != nil {
		service.Notify(accountID)
	}
}

// openAIAutoResetSchedulerNotifiedAt 记录调度热路径最近一次为某账号发出通知的时间。
var openAIAutoResetSchedulerNotifiedAt sync.Map // accountID(int64) -> time.Time

// notifyOpenAIAutoResetFromScheduler 供调度候选过滤使用。候选过滤按请求逐账号执行，
// 每条通知都会让后台读一次账号，不做冷却时无卡或待用卡的账号会持续占满后台协程。
func notifyOpenAIAutoResetFromScheduler(accountID int64) {
	notifyOpenAIAutoResetFromSchedulerAt(accountID, time.Now())
}

func notifyOpenAIAutoResetFromSchedulerAt(accountID int64, now time.Time) bool {
	if accountID <= 0 {
		return false
	}
	if last, ok := openAIAutoResetSchedulerNotifiedAt.Load(accountID); ok {
		if lastAt, ok := last.(time.Time); ok {
			elapsed := now.Sub(lastAt)
			if elapsed >= 0 && elapsed < openAIAutoResetSchedulerNotifyCooldown {
				return false
			}
		}
	}
	openAIAutoResetSchedulerNotifiedAt.Store(accountID, now)
	notifyOpenAIAutoReset(accountID)
	return true
}
