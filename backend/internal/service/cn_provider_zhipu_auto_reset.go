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
	"sort"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/google/uuid"
)

const (
	zhipuAutoResetScanInterval  = time.Minute
	zhipuAutoResetSnapshotTTL   = 10 * time.Minute
	zhipuAutoResetBatchSize     = 100
	zhipuAutoResetWorkerCount   = 2
	zhipuAutoResetQueueCapacity = 512
	zhipuAutoResetAttemptTTL    = 8 * 24 * time.Hour
	zhipuAutoResetLeaderLockKey = "jobs:zhipu-auto-reset-card"
	// Backoff durations for failed evaluations (all strictly greater than the
	// 1-minute scan interval so RFC3339 second truncation cannot trigger spin loops).
	zhipuAutoResetQueryFailureRetryAfter    = 2 * time.Minute
	zhipuAutoResetRedeemFailureRetryAfter   = 3 * time.Minute
	zhipuAutoResetTerminalFailureRetryAfter = zhipuAutoResetSnapshotTTL
	zhipuAutoResetSchedulerNotifyCooldown   = 30 * time.Second
	zhipuAutoResetWorkerTimeout             = 150 * time.Second
	zhipuAutoResetIdempotencyExecTimeout    = 115 * time.Second
	zhipuAutoResetProcessingTTL             = 2 * time.Minute
	zhipuAutoResetInFlightRetryAfter        = 2 * time.Minute
	zhipuAutoResetPersistTimeout            = 10 * time.Second
)

const (
	ZhipuAutoResetStatusChecking   = "checking"
	ZhipuAutoResetStatusAvailable  = "available"
	ZhipuAutoResetStatusResetting  = "resetting"
	ZhipuAutoResetStatusSuccess    = "success"
	ZhipuAutoResetStatusNoCredit   = "no_credit"
	ZhipuAutoResetStatusPausedRisk = "paused_risk"
	ZhipuAutoResetStatusFailed     = "failed"
)

// ZhipuAutoResetState is the redacted runtime state returned to the admin UI.
// Attempt* fields store irreversible fingerprints only, never raw card IDs.
type ZhipuAutoResetState struct {
	Status                  string `json:"status"`
	TriggerWindow           string `json:"trigger_window,omitempty"`
	SelectedResetType       string `json:"selected_reset_type,omitempty"`
	WeekAvailable           int    `json:"week_available"`
	FiveHourAvailable       int    `json:"five_hour_available"`
	CheckedAt               string `json:"checked_at,omitempty"`
	LastResultAt            string `json:"last_result_at,omitempty"`
	ErrorCode               string `json:"error_code,omitempty"`
	AttemptCycleHash        string `json:"attempt_cycle_hash,omitempty"`
	AttemptCardHash         string `json:"attempt_card_hash,omitempty"`
	AttemptResetType        string `json:"attempt_reset_type,omitempty"`
	AttemptResetAt          string `json:"attempt_reset_at,omitempty"`
	CheckedRateLimitResetAt string `json:"checked_rate_limit_reset_at,omitempty"`
	FairUseLimitedAt        string `json:"fair_use_limited_at,omitempty"`
}

type zhipuAutoResetQuota interface {
	QueryUsage(ctx context.Context, accountID int64) (*CNProviderQuotaProbeResult, error)
	ListZhipuResetCards(ctx context.Context, accountID int64) (*ZhipuResetCards, error)
	UseZhipuResetCardTargeted(ctx context.Context, accountID int64, resetType string, recordID int64, requestID string) (*ZhipuResetCardUseResult, error)
}

// ZhipuQuotaAutoResetService runs a bounded dedup queue and a 1-minute leader-locked
// compensation scan for Zhipu GLM Coding Plan accounts with auto-reset enabled.
// Redemption uniqueness is enforced by PostgreSQL idempotency records.
type ZhipuQuotaAutoResetService struct {
	accountRepo AccountRepository
	quota       zhipuAutoResetQuota
	idempotency *IdempotencyCoordinator
	audit       *AuditLogService
	leaderLock  LeaderLockCache

	ctx        context.Context
	cancel     context.CancelFunc
	queue      chan int64
	pending    sync.Map
	forceProbe sync.Map
	owner      string
	start      sync.Once
	stop       sync.Once
	wg         sync.WaitGroup
}

func NewZhipuQuotaAutoResetService(
	accountRepo AccountRepository,
	quota zhipuAutoResetQuota,
	idempotency *IdempotencyCoordinator,
	audit *AuditLogService,
	leaderLock LeaderLockCache,
) *ZhipuQuotaAutoResetService {
	ctx, cancel := context.WithCancel(context.Background())
	return &ZhipuQuotaAutoResetService{
		accountRepo: accountRepo,
		quota:       quota,
		idempotency: idempotency,
		audit:       audit,
		leaderLock:  leaderLock,
		ctx:         ctx,
		cancel:      cancel,
		queue:       make(chan int64, zhipuAutoResetQueueCapacity),
		owner:       uuid.NewString(),
	}
}

// ProvideZhipuQuotaAutoResetService constructs and starts the Zhipu auto-reset worker.
func ProvideZhipuQuotaAutoResetService(
	accountRepo AccountRepository,
	quotaService *CNProviderQuotaService,
	idempotency *IdempotencyCoordinator,
	audit *AuditLogService,
	leaderLock LeaderLockCache,
) *ZhipuQuotaAutoResetService {
	svc := NewZhipuQuotaAutoResetService(accountRepo, quotaService, idempotency, audit, leaderLock)
	svc.Start()
	return svc
}

func (s *ZhipuQuotaAutoResetService) Start() {
	if s == nil || s.accountRepo == nil || s.quota == nil || s.idempotency == nil {
		return
	}
	s.start.Do(func() {
		setZhipuAutoResetNotifier(s)
		for range zhipuAutoResetWorkerCount {
			s.wg.Add(1)
			go s.runWorker()
		}
		s.wg.Add(1)
		go s.runScanner()
	})
}

func (s *ZhipuQuotaAutoResetService) Stop() {
	if s == nil {
		return
	}
	s.stop.Do(func() {
		clearZhipuAutoResetNotifier(s)
		s.cancel()
		s.wg.Wait()
	})
}

// Notify enqueues an account for asynchronous auto-reset evaluation without
// blocking request paths or duplicating already-queued accounts.
func (s *ZhipuQuotaAutoResetService) Notify(accountID int64) {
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
		slog.Warn("zhipu_auto_reset_queue_full", "account_id", accountID)
	}
}

// NotifyForceProbe marks an account as needing a fresh quota probe even when
// cached usage is still within TTL, then enqueues it for evaluation.
func (s *ZhipuQuotaAutoResetService) NotifyForceProbe(accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	s.forceProbe.Store(accountID, struct{}{})
	s.Notify(accountID)
}

func (s *ZhipuQuotaAutoResetService) runWorker() {
	defer s.wg.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case accountID := <-s.queue:
			ctx, cancel := context.WithTimeout(s.ctx, zhipuAutoResetWorkerTimeout)
			if err := s.evaluateAccount(ctx, accountID); err != nil && !errors.Is(err, context.Canceled) {
				slog.Warn("zhipu_auto_reset_evaluate_failed", "account_id", accountID, "error_code", infraerrors.Reason(err))
			}
			cancel()
			s.pending.Delete(accountID)
			if _, forceAgain := s.forceProbe.Load(accountID); forceAgain {
				s.Notify(accountID)
			}
		}
	}
}

func (s *ZhipuQuotaAutoResetService) runScanner() {
	defer s.wg.Done()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		return
	case <-timer.C:
		s.scanEnabledAccounts(s.ctx)
	}
	ticker := time.NewTicker(zhipuAutoResetScanInterval)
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

func (s *ZhipuQuotaAutoResetService) scanEnabledAccounts(ctx context.Context) {
	release, scan := s.tryAcquireScanLock(ctx)
	if !scan {
		return
	}
	if release != nil {
		defer release()
	}
	for _, statusFilter := range []string{StatusActive, "rate_limited", "temp_unschedulable"} {
		for page := 1; ; page++ {
			accounts, pageInfo, err := s.accountRepo.ListWithFilters(ctx, pagination.PaginationParams{
				Page: page, PageSize: zhipuAutoResetBatchSize,
			}, PlatformZhipu, AccountTypeAPIKey, statusFilter, "", 0, "")
			if err != nil {
				slog.Warn("zhipu_auto_reset_scan_failed", "status", statusFilter, "page", page, "error", err)
				return
			}
			for i := range accounts {
				account := &accounts[i]
				if account.IsActive() && account.Schedulable && ResolveZhipuAutoResetConfig(account).Enabled {
					s.Notify(account.ID)
				}
			}
			if len(accounts) < zhipuAutoResetBatchSize || pageInfo == nil || page >= pageInfo.Pages {
				break
			}
		}
	}
}

// Allow duplicate scans when Redis leader locking is unavailable; database
// idempotency enforces single consumption.
func (s *ZhipuQuotaAutoResetService) tryAcquireScanLock(ctx context.Context) (func(), bool) {
	if s.leaderLock == nil {
		return func() {}, true
	}
	ok, err := s.leaderLock.TryAcquireLeaderLock(ctx, zhipuAutoResetLeaderLockKey, s.owner, 55*time.Second)
	if err != nil {
		slog.Warn("zhipu_auto_reset_leader_lock_unavailable", "error", err)
		return func() {}, true
	}
	if !ok {
		return nil, false
	}
	return func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.leaderLock.ReleaseLeaderLock(releaseCtx, zhipuAutoResetLeaderLockKey, s.owner)
	}, true
}

type zhipuAutoResetAssessment struct {
	triggerWindow     string
	selectedResetType string
	resetReached      bool
	utilization5h     float64
	utilization7d     float64
	has5h             bool
	has7d             bool
	resetAt5h         string
	resetAt7d         string
	threshold5h       float64
	threshold7d       float64
}

type zhipuAutoResetConsumeResult struct {
	Success        bool   `json:"success"`
	ErrorCode      string `json:"error_code,omitempty"`
	WeekLeft       int    `json:"week_left"`
	FiveHourLeft   int    `json:"five_hour_left"`
	Recovered      bool   `json:"recovered"`
	WarningCode    string `json:"warning_code,omitempty"`
	BelowThreshold bool   `json:"below_threshold,omitempty"`
}

func (s *ZhipuQuotaAutoResetService) evaluateAccount(ctx context.Context, accountID int64) error {
	_, forceProbe := s.forceProbe.LoadAndDelete(accountID)
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil || account == nil {
		return err
	}
	if !account.IsActive() || !account.Schedulable || !isZhipuAutoResetAccount(account) {
		return nil
	}
	config := ResolveZhipuAutoResetConfig(account)
	if !config.Enabled {
		return nil
	}

	now := time.Now()
	state := zhipuAutoResetStateFromExtra(account.Extra)
	if isZhipuFairUsePaused(account, now) {
		return s.pauseForFairUse(ctx, accountID, state, zhipuFairUseEpisodeKey(account), now)
	}

	activeRLKey := activeRateLimitResetKey(account, now)
	cached := assessZhipuAutoResetExtra(account.Extra, config)
	needsQuery := forceProbe ||
		state == nil ||
		state.Status == ZhipuAutoResetStatusPausedRisk ||
		zhipuAutoResetSnapshotStale(account.Extra, now) ||
		zhipuAutoResetRateLimitNeedsProbe(account, state, now) ||
		(cached.resetReached && !zhipuAutoResetNoCreditConfirmed(state, cached.selectedResetType, now))
	if needsQuery && (zhipuAutoResetFailureBackoffActive(state, now) || zhipuAutoResetInFlightBackoffActive(state, now)) {
		needsQuery = false
	}
	if !needsQuery {
		if !cached.resetReached && state != nil &&
			(state.Status == ZhipuAutoResetStatusFailed || state.TriggerWindow != "" || state.SelectedResetType != "" || state.ErrorCode != "" || state.AttemptCycleHash != "" || state.AttemptCardHash != "") {
			switch state.Status {
			case ZhipuAutoResetStatusAvailable, ZhipuAutoResetStatusNoCredit, ZhipuAutoResetStatusSuccess:
				next := &ZhipuAutoResetState{
					Status:                  zhipuIdleStatus(state.WeekAvailable, state.FiveHourAvailable),
					WeekAvailable:           state.WeekAvailable,
					FiveHourAvailable:       state.FiveHourAvailable,
					CheckedAt:               now.UTC().Format(time.RFC3339),
					CheckedRateLimitResetAt: activeRLKey,
				}
				if !zhipuAutoResetAttemptResolved(state, cached, config) {
					copyZhipuAutoResetAttempt(next, state)
				}
				if zhipuAutoResetIdleStateUnchanged(state, next) {
					return nil
				}
				return s.persistState(ctx, accountID, next)
			case ZhipuAutoResetStatusFailed:
				if zhipuUsageSnapshotNewerThanState(account.Extra, state) && zhipuAutoResetAttemptResolved(state, cached, config) {
					next := &ZhipuAutoResetState{
						Status:                  zhipuIdleStatus(state.WeekAvailable, state.FiveHourAvailable),
						WeekAvailable:           state.WeekAvailable,
						FiveHourAvailable:       state.FiveHourAvailable,
						CheckedAt:               now.UTC().Format(time.RFC3339),
						CheckedRateLimitResetAt: activeRLKey,
					}
					return s.persistState(ctx, accountID, next)
				}
			}
		}
		return nil
	}

	checking := &ZhipuAutoResetState{
		Status:                  ZhipuAutoResetStatusChecking,
		TriggerWindow:           cached.triggerWindow,
		SelectedResetType:       cached.selectedResetType,
		WeekAvailable:           zhipuStateWeekAvailable(state),
		FiveHourAvailable:       zhipuStateFiveHourAvailable(state),
		CheckedAt:               now.UTC().Format(time.RFC3339),
		CheckedRateLimitResetAt: activeRLKey,
	}
	copyZhipuAutoResetAttempt(checking, state)
	if err := s.persistState(ctx, accountID, checking); err != nil {
		return err
	}

	probe, err := s.quota.QueryUsage(ctx, accountID)
	if err != nil || probe == nil || !probe.Success {
		return s.failState(ctx, accountID, checking, "ZHIPU_AUTO_RESET_QUERY_FAILED", err)
	}
	cards, err := s.quota.ListZhipuResetCards(ctx, accountID)
	if err != nil {
		if infraerrors.Reason(err) == "ZHIPU_FAIR_USE_1313" {
			return s.pauseForFairUse(ctx, accountID, checking, s.resolveFairUseEpisodeKey(ctx, accountID, account), time.Now())
		}
		return s.failState(ctx, accountID, checking, "ZHIPU_AUTO_RESET_CARD_LIST_FAILED", err)
	}
	if cards == nil {
		return s.failState(ctx, accountID, checking, "ZHIPU_AUTO_RESET_CARD_LIST_FAILED", nil)
	}

	weekAvailable := len(cards.WeekCards)
	fiveHourAvailable := len(cards.FiveHourCards)
	checkedAt := time.Now().UTC().Format(time.RFC3339)

	// Re-read the account so disabling auto-reset or recording a 1313 event during
	// probing cancels any redemption before POST /use is sent.
	account, err = s.accountRepo.GetByID(ctx, accountID)
	if err != nil || account == nil {
		return err
	}
	latestState := zhipuAutoResetStateFromExtra(account.Extra)
	attemptState := latestState
	if !hasZhipuAutoResetAttempt(attemptState) {
		attemptState = state
	}
	if key := activeRateLimitResetKey(account, time.Now()); key != "" {
		activeRLKey = key
	} else {
		activeRLKey = ""
	}
	if !isZhipuAutoResetAccount(account) {
		if latestState != nil && (latestState.Status == ZhipuAutoResetStatusChecking || latestState.Status == ZhipuAutoResetStatusResetting) {
			return s.clearState(ctx, accountID)
		}
		return nil
	}
	config = ResolveZhipuAutoResetConfig(account)
	if !account.IsActive() || !account.Schedulable || !config.Enabled {
		return s.finalizeWithoutRedeem(ctx, accountID, latestState, attemptState, weekAvailable, fiveHourAvailable, checkedAt, activeRLKey, false)
	}
	if isZhipuFairUsePaused(account, time.Now()) {
		fairUsePrev := &ZhipuAutoResetState{
			Status:            ZhipuAutoResetStatusChecking,
			WeekAvailable:     weekAvailable,
			FiveHourAvailable: fiveHourAvailable,
		}
		if latestState != nil {
			fairUsePrev.Status = latestState.Status
			fairUsePrev.ErrorCode = latestState.ErrorCode
			fairUsePrev.FairUseLimitedAt = latestState.FairUseLimitedAt
		}
		copyZhipuAutoResetAttempt(fairUsePrev, attemptState)
		return s.pauseForFairUse(ctx, accountID, fairUsePrev, zhipuFairUseEpisodeKey(account), time.Now())
	}
	if latestState != nil && latestState.Status == ZhipuAutoResetStatusSuccess && latestState.LastResultAt != "" {
		if lastResultAt, parseErr := time.Parse(time.RFC3339, latestState.LastResultAt); parseErr == nil && !lastResultAt.Before(now.Truncate(time.Second)) {
			return nil
		}
	}

	assessment := assessZhipuAutoResetProbe(probe, config)
	if !assessment.resetReached {
		next := &ZhipuAutoResetState{
			Status:                  zhipuIdleStatus(weekAvailable, fiveHourAvailable),
			WeekAvailable:           weekAvailable,
			FiveHourAvailable:       fiveHourAvailable,
			CheckedAt:               checkedAt,
			CheckedRateLimitResetAt: activeRLKey,
		}
		if !zhipuAutoResetAttemptResolved(attemptState, assessment, config) {
			copyZhipuAutoResetAttempt(next, attemptState)
		}
		return s.persistState(ctx, accountID, next)
	}

	freshCycleHash := shortZhipuAutoResetHash(zhipuAutoResetCycleSeed(assessment.selectedResetType, assessment.resetAt5h, assessment.resetAt7d))
	if hasZhipuAutoResetAttempt(attemptState) && !zhipuAutoResetAttemptResolved(attemptState, assessment, config) {
		pinnedType := zhipuAttemptResetType(attemptState)
		if (pinnedType != "" && pinnedType != assessment.selectedResetType) ||
			(pinnedType == "" && attemptState.AttemptCycleHash != freshCycleHash) {
			blocked := &ZhipuAutoResetState{
				TriggerWindow:           assessment.triggerWindow,
				SelectedResetType:       pinnedType,
				WeekAvailable:           weekAvailable,
				FiveHourAvailable:       fiveHourAvailable,
				CheckedAt:               checkedAt,
				CheckedRateLimitResetAt: activeRLKey,
			}
			copyZhipuAutoResetAttempt(blocked, attemptState)
			return s.failState(ctx, accountID, blocked, "ZHIPU_AUTO_RESET_PINNED_TYPE_UNRESOLVED", nil)
		}
	}

	// Weekly reset also resets the 5h window:
	//   - 7d hit (or 5h+7d hit) requires a weekly card (never burns a 5h card).
	//   - 5h-only hit requires a 5h card (never burns a weekly card).
	pool := cards.FiveHourCards
	noCardErrCode := "NO_5H_RESET_CARD"
	if assessment.selectedResetType == ZhipuResetTypeWeek {
		pool = cards.WeekCards
		noCardErrCode = "NO_WEEK_RESET_CARD"
	}
	if len(pool) == 0 {
		noCredit := &ZhipuAutoResetState{
			Status:                  ZhipuAutoResetStatusNoCredit,
			TriggerWindow:           assessment.triggerWindow,
			SelectedResetType:       assessment.selectedResetType,
			WeekAvailable:           weekAvailable,
			FiveHourAvailable:       fiveHourAvailable,
			CheckedAt:               checkedAt,
			LastResultAt:            checkedAt,
			ErrorCode:               noCardErrCode,
			CheckedRateLimitResetAt: activeRLKey,
		}
		copyZhipuAutoResetAttempt(noCredit, attemptState)
		s.recordAudit(accountID, assessment, weekAvailable, fiveHourAvailable, "no_credit", noCardErrCode)
		return s.persistState(ctx, accountID, noCredit)
	}

	currentResetAt := assessment.resetAt5h
	if assessment.selectedResetType == ZhipuResetTypeWeek {
		currentResetAt = assessment.resetAt7d
	}
	cycleHash := freshCycleHash
	attemptResetAt := currentResetAt
	if zhipuAutoResetActiveAttemptPin(attemptState, assessment.selectedResetType, currentResetAt, freshCycleHash) {
		cycleHash = attemptState.AttemptCycleHash
		attemptResetAt = attemptState.AttemptResetAt
	}
	candidate, selectErr := selectZhipuAutoResetCandidate(pool, assessment.selectedResetType, attemptState, cycleHash)
	if selectErr != nil {
		failed := &ZhipuAutoResetState{
			TriggerWindow:           assessment.triggerWindow,
			SelectedResetType:       assessment.selectedResetType,
			WeekAvailable:           weekAvailable,
			FiveHourAvailable:       fiveHourAvailable,
			CheckedAt:               checkedAt,
			CheckedRateLimitResetAt: activeRLKey,
		}
		copyZhipuAutoResetAttempt(failed, attemptState)
		return s.failState(ctx, accountID, failed, infraerrors.Reason(selectErr), selectErr)
	}

	cardHash := shortZhipuAutoResetHash(fmt.Sprintf("%s:%d", assessment.selectedResetType, candidate.RecordID))
	stableKey := fmt.Sprintf("zarc:%d:%s:%s", accountID, cardHash, cycleHash)
	redeemRequestID := uuid.NewSHA1(uuid.NameSpaceURL, []byte(stableKey)).String()

	resetting := &ZhipuAutoResetState{
		Status:                  ZhipuAutoResetStatusResetting,
		TriggerWindow:           assessment.triggerWindow,
		SelectedResetType:       assessment.selectedResetType,
		WeekAvailable:           weekAvailable,
		FiveHourAvailable:       fiveHourAvailable,
		CheckedAt:               checkedAt,
		AttemptCycleHash:        cycleHash,
		AttemptCardHash:         cardHash,
		AttemptResetType:        assessment.selectedResetType,
		AttemptResetAt:          attemptResetAt,
		CheckedRateLimitResetAt: activeRLKey,
	}
	if err := s.persistState(ctx, accountID, resetting); err != nil {
		return err
	}

	// Final gate immediately before executing the irreversible redemption.
	account, err = s.accountRepo.GetByID(ctx, accountID)
	if err != nil || account == nil {
		return err
	}
	if key := activeRateLimitResetKey(account, time.Now()); key != "" {
		activeRLKey = key
	} else {
		activeRLKey = ""
	}
	preResetState := &ZhipuAutoResetState{
		Status:                  ZhipuAutoResetStatusResetting,
		WeekAvailable:           weekAvailable,
		FiveHourAvailable:       fiveHourAvailable,
		CheckedAt:               checkedAt,
		CheckedRateLimitResetAt: activeRLKey,
	}
	copyZhipuAutoResetAttempt(preResetState, attemptState)
	if !isZhipuAutoResetAccount(account) {
		return s.clearState(ctx, accountID)
	}
	config = ResolveZhipuAutoResetConfig(account)
	if !account.IsActive() || !account.Schedulable || !config.Enabled {
		return s.finalizeWithoutRedeem(ctx, accountID, zhipuAutoResetStateFromExtra(account.Extra), attemptState, weekAvailable, fiveHourAvailable, checkedAt, activeRLKey, true)
	}
	if isZhipuFairUsePaused(account, time.Now()) {
		return s.pauseForFairUse(ctx, accountID, preResetState, zhipuFairUseEpisodeKey(account), time.Now())
	}

	var lastUseResult *ZhipuResetCardUseResult
	var preSendFailure bool
	result, err := s.idempotency.Execute(ctx, IdempotencyExecuteOptions{
		Scope:            "zhipu_auto_reset_card",
		ActorScope:       fmt.Sprintf("account:%d", accountID),
		Method:           http.MethodPost,
		Route:            "/system/zhipu/reset-card/auto",
		IdempotencyKey:   stableKey,
		Payload:          map[string]any{"account_id": accountID, "reset_type": assessment.selectedResetType, "card_hash": cardHash, "cycle_hash": cycleHash},
		TTL:              zhipuAutoResetAttemptTTL,
		ProcessingTTL:    zhipuAutoResetProcessingTTL,
		ExecutionTimeout: zhipuAutoResetIdempotencyExecTimeout,
		RequireKey:       true,
	}, func(execCtx context.Context) (any, error) {
		resetResult, resetErr := s.quota.UseZhipuResetCardTargeted(execCtx, accountID, assessment.selectedResetType, candidate.RecordID, redeemRequestID)
		if resetErr != nil {
			switch infraerrors.Reason(resetErr) {
			case "CN_QUOTA_RESET_LOCK_TIMEOUT", "CN_QUOTA_NO_APIKEY", "CN_QUOTA_URL_REJECTED",
				"ZHIPU_AUTO_RESET_QUOTA_STALE", "ZHIPU_AUTO_RESET_QUOTA_RECOVERED", "ZHIPU_AUTO_RESET_DISABLED":
				preSendFailure = true
			}
			return nil, resetErr
		}
		if resetResult == nil {
			return nil, infraerrors.InternalServer("ZHIPU_AUTO_RESET_EMPTY_RESULT", "automatic reset returned an empty result")
		}
		lastUseResult = resetResult
		if !resetResult.Success {
			preSendFailure = resetResult.PreSendFailure
			return nil, zhipuAutoResetUseFailureError(resetResult)
		}
		belowThreshold := resetResult.AccountStateRecovered && resetResult.WarningCode == ""
		if resetResult.Probe != nil {
			postAssessment := assessZhipuAutoResetProbe(resetResult.Probe, config)
			if assessment.selectedResetType == ZhipuResetTypeWeek {
				belowThreshold = resetResult.Probe.Success && postAssessment.has7d && postAssessment.utilization7d < config.Threshold7d
			} else {
				belowThreshold = resetResult.Probe.Success && postAssessment.has5h && postAssessment.utilization5h < config.Threshold5h
			}
		}
		// Persist only redacted outcome fields in the idempotency table.
		return zhipuAutoResetConsumeResult{
			Success:        true,
			WeekLeft:       resetResult.WeekResetsLeft,
			FiveHourLeft:   resetResult.FiveHourResetsLeft,
			Recovered:      resetResult.AccountStateRecovered,
			WarningCode:    resetResult.WarningCode,
			BelowThreshold: belowThreshold,
		}, nil
	})
	if err != nil {
		reason := infraerrors.Reason(err)
		if reason == infraerrors.Reason(ErrIdempotencyInProgress) || reason == infraerrors.Reason(ErrIdempotencyRetryBackoff) {
			return nil
		}
		if reason == "ZHIPU_FAIR_USE_1313" {
			return s.pauseForFairUse(ctx, accountID, preResetState, s.resolveFairUseEpisodeKey(ctx, accountID, account), time.Now())
		}
		if reason == "ZHIPU_AUTO_RESET_DISABLED" {
			readCtx, cancel := zhipuAutoResetPersistContext(ctx)
			latest, _ := s.accountRepo.GetByID(readCtx, accountID)
			cancel()
			if latest != nil && !isZhipuAutoResetAccount(latest) {
				return s.clearState(ctx, accountID)
			}
			var latestExtra map[string]any
			if latest != nil {
				latestExtra = latest.Extra
			}
			nowStr := time.Now().UTC().Format(time.RFC3339)
			return s.finalizeWithoutRedeem(ctx, accountID, zhipuAutoResetStateFromExtra(latestExtra), attemptState, weekAvailable, fiveHourAvailable, nowStr, activeRLKey, true)
		}
		if reason == "ZHIPU_AUTO_RESET_QUOTA_STALE" {
			nowStr := time.Now().UTC().Format(time.RFC3339)
			return s.finalizeWithoutRedeem(ctx, accountID, preResetState, attemptState, weekAvailable, fiveHourAvailable, nowStr, activeRLKey, true)
		}
		if reason == "ZHIPU_AUTO_RESET_QUOTA_RECOVERED" {
			readCtx, cancel := zhipuAutoResetPersistContext(ctx)
			latest, _ := s.accountRepo.GetByID(readCtx, accountID)
			cancel()
			doneAt := time.Now().UTC().Format(time.RFC3339)
			next := &ZhipuAutoResetState{
				Status:                  zhipuIdleStatus(weekAvailable, fiveHourAvailable),
				WeekAvailable:           weekAvailable,
				FiveHourAvailable:       fiveHourAvailable,
				CheckedAt:               doneAt,
				CheckedRateLimitResetAt: activeRLKey,
			}
			if latest == nil || !zhipuAutoResetAttemptResolved(attemptState, assessZhipuAutoResetExtra(latest.Extra, config), config) {
				copyZhipuAutoResetAttempt(next, attemptState)
			}
			return s.persistState(ctx, accountID, next)
		}
		if reason == ZhipuResetErrNoCard {
			weekLeft, fiveHourLeft := weekAvailable, fiveHourAvailable
			if lastUseResult != nil && lastUseResult.Cards != nil {
				weekLeft = lastUseResult.WeekResetsLeft
				fiveHourLeft = lastUseResult.FiveHourResetsLeft
			} else if assessment.selectedResetType == ZhipuResetTypeWeek {
				weekLeft = 0
			} else {
				fiveHourLeft = 0
			}
			doneAt := time.Now().UTC().Format(time.RFC3339)
			noCredit := &ZhipuAutoResetState{
				Status:                  ZhipuAutoResetStatusNoCredit,
				TriggerWindow:           assessment.triggerWindow,
				SelectedResetType:       assessment.selectedResetType,
				WeekAvailable:           weekLeft,
				FiveHourAvailable:       fiveHourLeft,
				CheckedAt:               doneAt,
				LastResultAt:            doneAt,
				ErrorCode:               noCardErrCode,
				CheckedRateLimitResetAt: activeRLKey,
			}
			if preSendFailure {
				copyZhipuAutoResetAttempt(noCredit, attemptState)
			} else {
				noCredit.AttemptCycleHash = cycleHash
				noCredit.AttemptCardHash = cardHash
				noCredit.AttemptResetType = assessment.selectedResetType
				noCredit.AttemptResetAt = attemptResetAt
			}
			s.recordAudit(accountID, assessment, weekLeft, fiveHourLeft, "no_credit", noCardErrCode)
			return s.persistState(ctx, accountID, noCredit)
		}
		weekLeft, fiveHourLeft := weekAvailable, fiveHourAvailable
		if lastUseResult != nil && lastUseResult.Cards != nil {
			weekLeft = lastUseResult.WeekResetsLeft
			fiveHourLeft = lastUseResult.FiveHourResetsLeft
		}
		failedAt := time.Now().UTC().Format(time.RFC3339)
		failedState := &ZhipuAutoResetState{
			TriggerWindow:           assessment.triggerWindow,
			SelectedResetType:       assessment.selectedResetType,
			WeekAvailable:           weekLeft,
			FiveHourAvailable:       fiveHourLeft,
			CheckedAt:               failedAt,
			CheckedRateLimitResetAt: activeRLKey,
		}
		if preSendFailure {
			copyZhipuAutoResetAttempt(failedState, attemptState)
		} else {
			failedState.AttemptCycleHash = cycleHash
			failedState.AttemptCardHash = cardHash
			failedState.AttemptResetType = assessment.selectedResetType
			failedState.AttemptResetAt = attemptResetAt
		}
		s.recordAudit(accountID, assessment, weekLeft, fiveHourLeft, "failed", reason)
		return s.failState(ctx, accountID, failedState, reason, err)
	}

	consume := decodeZhipuAutoResetConsumeResult(result.Data)
	doneAt := time.Now().UTC().Format(time.RFC3339)
	if !consume.Success {
		errCode := consume.ErrorCode
		if errCode == "" {
			errCode = "ZHIPU_AUTO_RESET_FAILED"
		}
		s.recordAudit(accountID, assessment, consume.WeekLeft, consume.FiveHourLeft, "failed", errCode)
		return s.failState(ctx, accountID, &ZhipuAutoResetState{
			TriggerWindow:           assessment.triggerWindow,
			SelectedResetType:       assessment.selectedResetType,
			WeekAvailable:           consume.WeekLeft,
			FiveHourAvailable:       consume.FiveHourLeft,
			CheckedAt:               doneAt,
			AttemptCycleHash:        cycleHash,
			AttemptCardHash:         cardHash,
			AttemptResetType:        assessment.selectedResetType,
			AttemptResetAt:          attemptResetAt,
			CheckedRateLimitResetAt: activeRLKey,
		}, errCode, nil)
	}
	if !consume.Recovered || consume.WarningCode != "" {
		errCode := consume.WarningCode
		if errCode == "" {
			errCode = ZhipuResetWarningAccountRecoveryFailed
		}
		s.recordAudit(accountID, assessment, consume.WeekLeft, consume.FiveHourLeft, "recovery_failed", errCode)
		return s.failState(ctx, accountID, &ZhipuAutoResetState{
			TriggerWindow:           assessment.triggerWindow,
			SelectedResetType:       assessment.selectedResetType,
			WeekAvailable:           consume.WeekLeft,
			FiveHourAvailable:       consume.FiveHourLeft,
			CheckedAt:               doneAt,
			AttemptCycleHash:        cycleHash,
			AttemptCardHash:         cardHash,
			AttemptResetType:        assessment.selectedResetType,
			AttemptResetAt:          attemptResetAt,
			CheckedRateLimitResetAt: activeRLKey,
		}, errCode, nil)
	}

	success := &ZhipuAutoResetState{
		Status:                  ZhipuAutoResetStatusSuccess,
		TriggerWindow:           assessment.triggerWindow,
		SelectedResetType:       assessment.selectedResetType,
		WeekAvailable:           consume.WeekLeft,
		FiveHourAvailable:       consume.FiveHourLeft,
		CheckedAt:               doneAt,
		LastResultAt:            doneAt,
		CheckedRateLimitResetAt: activeRLKey,
	}
	if !consume.BelowThreshold {
		success.AttemptCycleHash = cycleHash
		success.AttemptCardHash = cardHash
		success.AttemptResetType = assessment.selectedResetType
		success.AttemptResetAt = attemptResetAt
	}
	if err := s.persistState(ctx, accountID, success); err != nil {
		return err
	}
	s.recordAudit(accountID, assessment, consume.WeekLeft, consume.FiveHourLeft, "success", "")
	slog.Info("zhipu_auto_reset_card_success",
		"account_id", accountID,
		"trigger_window", assessment.triggerWindow,
		"reset_type", assessment.selectedResetType,
		"week_left", consume.WeekLeft,
		"five_hour_left", consume.FiveHourLeft,
	)
	return nil
}

func (s *ZhipuQuotaAutoResetService) pauseForFairUse(ctx context.Context, accountID int64, previous *ZhipuAutoResetState, episodeKey string, now time.Time) error {
	episodeKey = strings.TrimSpace(episodeKey)
	if previous != nil &&
		previous.Status == ZhipuAutoResetStatusPausedRisk &&
		previous.ErrorCode == "ZHIPU_FAIR_USE_1313" &&
		episodeKey != "" &&
		previous.FairUseLimitedAt == episodeKey {
		return nil
	}
	nowStr := now.UTC().Format(time.RFC3339)
	if episodeKey == "" {
		episodeKey = nowStr
	}
	paused := &ZhipuAutoResetState{
		Status:            ZhipuAutoResetStatusPausedRisk,
		WeekAvailable:     zhipuStateWeekAvailable(previous),
		FiveHourAvailable: zhipuStateFiveHourAvailable(previous),
		CheckedAt:         nowStr,
		LastResultAt:      nowStr,
		ErrorCode:         "ZHIPU_FAIR_USE_1313",
		FairUseLimitedAt:  episodeKey,
	}
	copyZhipuAutoResetAttempt(paused, previous)
	if err := s.persistState(ctx, accountID, paused); err != nil {
		return err
	}
	s.recordAudit(accountID, zhipuAutoResetAssessment{}, paused.WeekAvailable, paused.FiveHourAvailable, "paused_risk", paused.ErrorCode)
	slog.Warn("zhipu_auto_reset_paused_fair_use", "account_id", accountID, "error_code", paused.ErrorCode)
	return nil
}

func zhipuFairUseEpisodeKey(account *Account) string {
	if account == nil {
		return ""
	}
	if account.Extra != nil {
		if raw, ok := account.Extra[ZhipuFairUseLimitedAtExtraKey].(string); ok && strings.TrimSpace(raw) != "" {
			return strings.TrimSpace(raw)
		}
	}
	if account.TempUnschedulableUntil != nil && strings.Contains(account.TempUnschedulableReason, "1313") {
		return "temp:" + account.TempUnschedulableUntil.UTC().Format(time.RFC3339)
	}
	if account.RateLimitResetAt != nil && strings.Contains(account.ErrorMessage, "1313") {
		return "rl:" + account.RateLimitResetAt.UTC().Format(time.RFC3339)
	}
	return ""
}

func (s *ZhipuQuotaAutoResetService) resolveFairUseEpisodeKey(ctx context.Context, accountID int64, fallback *Account) string {
	readCtx, cancel := zhipuAutoResetPersistContext(ctx)
	latest, err := s.accountRepo.GetByID(readCtx, accountID)
	cancel()
	if err == nil && latest != nil {
		if key := zhipuFairUseEpisodeKey(latest); key != "" {
			return key
		}
	}
	return zhipuFairUseEpisodeKey(fallback)
}

func zhipuAutoResetPersistContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), zhipuAutoResetPersistTimeout)
}

func (s *ZhipuQuotaAutoResetService) clearState(ctx context.Context, accountID int64) error {
	persistCtx, cancel := zhipuAutoResetPersistContext(ctx)
	defer cancel()
	return s.accountRepo.UpdateExtra(persistCtx, accountID, map[string]any{ZhipuAutoResetStateExtraKey: nil})
}

func hasZhipuAutoResetAttempt(state *ZhipuAutoResetState) bool {
	return state != nil && state.AttemptCycleHash != "" && state.AttemptCardHash != ""
}

func zhipuAttemptResetType(state *ZhipuAutoResetState) string {
	if state == nil {
		return ""
	}
	if state.AttemptResetType != "" {
		return state.AttemptResetType
	}
	return state.SelectedResetType
}

func zhipuResetTimestampAdvanced(prevRaw, currRaw string) bool {
	prev := strings.TrimSpace(prevRaw)
	curr := strings.TrimSpace(currRaw)
	if prev == "" || curr == "" {
		return false
	}
	prevTS, prevErr := parseSchedulingTime(prev)
	currTS, currErr := parseSchedulingTime(curr)
	if prevErr == nil && currErr == nil {
		return currTS.After(prevTS)
	}
	return curr != prev
}

func zhipuAutoResetAttemptResolved(attempt *ZhipuAutoResetState, assessment zhipuAutoResetAssessment, config ZhipuAutoResetConfig) bool {
	if !hasZhipuAutoResetAttempt(attempt) {
		return true
	}
	switch zhipuAttemptResetType(attempt) {
	case ZhipuResetTypeWeek:
		if !assessment.has7d {
			return false
		}
		return assessment.utilization7d < config.Threshold7d || zhipuResetTimestampAdvanced(attempt.AttemptResetAt, assessment.resetAt7d)
	case ZhipuResetTypeFiveHour:
		if !assessment.has5h {
			return false
		}
		return assessment.utilization5h < config.Threshold5h || zhipuResetTimestampAdvanced(attempt.AttemptResetAt, assessment.resetAt5h)
	default:
		return assessment.has5h && assessment.utilization5h < config.Threshold5h && assessment.has7d && assessment.utilization7d < config.Threshold7d
	}
}

func zhipuAutoResetActiveAttemptPin(attempt *ZhipuAutoResetState, selectedResetType, currentResetAt, freshCycleHash string) bool {
	if !hasZhipuAutoResetAttempt(attempt) {
		return false
	}
	if attempt.AttemptCycleHash == freshCycleHash {
		return true
	}
	if zhipuAttemptResetType(attempt) != selectedResetType {
		return false
	}
	if strings.TrimSpace(attempt.AttemptResetAt) == "" || strings.TrimSpace(currentResetAt) == "" {
		return true
	}
	return !zhipuResetTimestampAdvanced(attempt.AttemptResetAt, currentResetAt)
}

func zhipuAutoResetInFlightBackoffActive(state *ZhipuAutoResetState, now time.Time) bool {
	if state == nil || state.Status != ZhipuAutoResetStatusResetting {
		return false
	}
	tsRaw := state.CheckedAt
	if tsRaw == "" {
		tsRaw = state.LastResultAt
	}
	startedAt, err := time.Parse(time.RFC3339, tsRaw)
	if err != nil {
		return false
	}
	elapsed := now.Sub(startedAt)
	return elapsed >= 0 && elapsed < zhipuAutoResetInFlightRetryAfter
}

func (s *ZhipuQuotaAutoResetService) finalizeWithoutRedeem(
	ctx context.Context,
	accountID int64,
	latestState *ZhipuAutoResetState,
	priorAttemptState *ZhipuAutoResetState,
	weekAvailable int,
	fiveHourAvailable int,
	checkedAt string,
	activeRateLimitKey string,
	overwriteResetting bool,
) error {
	if latestState != nil {
		if latestState.Status == ZhipuAutoResetStatusSuccess || latestState.Status == ZhipuAutoResetStatusPausedRisk {
			return nil
		}
		if !overwriteResetting && latestState.Status == ZhipuAutoResetStatusResetting {
			return nil
		}
	}
	next := &ZhipuAutoResetState{
		Status:                  zhipuIdleStatus(weekAvailable, fiveHourAvailable),
		WeekAvailable:           weekAvailable,
		FiveHourAvailable:       fiveHourAvailable,
		CheckedAt:               checkedAt,
		CheckedRateLimitResetAt: activeRateLimitKey,
	}
	copyZhipuAutoResetAttempt(next, priorAttemptState)
	return s.persistState(ctx, accountID, next)
}

func zhipuAutoResetCycleSeed(resetType, resetAt5h, resetAt7d string) string {
	if resetType == ZhipuResetTypeFiveHour {
		return fmt.Sprintf("type:%s|reset:%s", ZhipuResetTypeFiveHour, strings.TrimSpace(resetAt5h))
	}
	return fmt.Sprintf("type:%s|reset:%s", ZhipuResetTypeWeek, strings.TrimSpace(resetAt7d))
}

func zhipuAutoResetUseFailureError(res *ZhipuResetCardUseResult) error {
	code := strings.TrimSpace(res.ErrorCode)
	if code == "" {
		code = "ZHIPU_AUTO_RESET_FAILED"
	}
	msg := strings.TrimSpace(res.Error)
	if msg == "" {
		msg = "automatic reset card redemption failed"
	}
	status := http.StatusConflict
	switch code {
	case ZhipuResetErrRequestFailed, ZhipuResetErrInvalidResponse:
		status = http.StatusBadGateway
	case ZhipuResetErrUpstream:
		if res.StatusCode >= 400 {
			status = mapUpstreamStatus(res.StatusCode)
		} else {
			status = http.StatusBadGateway
		}
	case ZhipuResetErrAuthFailed:
		if res.StatusCode == http.StatusForbidden {
			status = http.StatusForbidden
		} else {
			status = http.StatusUnauthorized
		}
	}
	return infraerrors.New(status, code, msg)
}

func activeRateLimitResetKey(account *Account, now time.Time) string {
	if account == nil || account.RateLimitResetAt == nil || !account.RateLimitResetAt.After(now) {
		return ""
	}
	return account.RateLimitResetAt.UTC().Format(time.RFC3339)
}

func zhipuAutoResetRateLimitNeedsProbe(account *Account, state *ZhipuAutoResetState, now time.Time) bool {
	resetKey := activeRateLimitResetKey(account, now)
	if resetKey == "" {
		return false
	}
	if state == nil {
		return true
	}
	if state.CheckedRateLimitResetAt == resetKey && !zhipuAutoResetStateStale(state, now) {
		return false
	}
	return true
}

func assessZhipuAutoResetExtra(extra map[string]any, config ZhipuAutoResetConfig) zhipuAutoResetAssessment {
	var used5h, used7d float64
	var has5h, has7d bool
	if value, ok := resolveAccountExtraNumber(extra, cnExtraKey(PlatformZhipu, cnExtraSuffix5hUsed)); ok {
		used5h = value
		has5h = true
	}
	if value, ok := resolveAccountExtraNumber(extra, cnExtraKey(PlatformZhipu, cnExtraSuffixWeeklyUsed)); ok {
		used7d = value
		has7d = true
	}
	reset5h, _ := extra[cnExtraKey(PlatformZhipu, cnExtraSuffix5hReset)].(string)
	reset7d, _ := extra[cnExtraKey(PlatformZhipu, cnExtraSuffixWeeklyReset)].(string)
	return buildZhipuAutoResetAssessment(config, used5h, has5h, reset5h, used7d, has7d, reset7d)
}

func assessZhipuAutoResetProbe(probe *CNProviderQuotaProbeResult, config ZhipuAutoResetConfig) zhipuAutoResetAssessment {
	var used5h, used7d float64
	var has5h, has7d bool
	var reset5h, reset7d string
	if probe != nil {
		for _, tier := range probe.Tiers {
			switch tier.Window {
			case "5h":
				used5h = tier.UsedPercent
				reset5h = tier.ResetAt
				has5h = true
			case "weekly":
				used7d = tier.UsedPercent
				reset7d = tier.ResetAt
				has7d = true
			}
		}
	}
	return buildZhipuAutoResetAssessment(config, used5h, has5h, reset5h, used7d, has7d, reset7d)
}

func buildZhipuAutoResetAssessment(
	config ZhipuAutoResetConfig,
	used5h float64,
	has5h bool,
	resetAt5h string,
	used7d float64,
	has7d bool,
	resetAt7d string,
) zhipuAutoResetAssessment {
	u5 := used5h / 100
	u7 := used7d / 100
	assessment := zhipuAutoResetAssessment{
		utilization5h: u5,
		utilization7d: u7,
		has5h:         has5h,
		has7d:         has7d,
		resetAt5h:     strings.TrimSpace(resetAt5h),
		resetAt7d:     strings.TrimSpace(resetAt7d),
		threshold5h:   config.Threshold5h,
		threshold7d:   config.Threshold7d,
	}
	hit5h := !config.Disabled5h && has5h && u5 >= config.Threshold5h
	hit7d := !config.Disabled7d && has7d && u7 >= config.Threshold7d
	switch {
	case hit5h && hit7d:
		assessment.resetReached = true
		assessment.triggerWindow = "5h+7d"
		assessment.selectedResetType = ZhipuResetTypeWeek
	case hit7d:
		assessment.resetReached = true
		assessment.triggerWindow = "7d"
		assessment.selectedResetType = ZhipuResetTypeWeek
	case hit5h:
		assessment.resetReached = true
		assessment.triggerWindow = "5h"
		assessment.selectedResetType = ZhipuResetTypeFiveHour
	}
	return assessment
}

func selectZhipuAutoResetCandidate(pool []ZhipuResetCard, resetType string, previous *ZhipuAutoResetState, cycleHash string) (ZhipuResetCard, error) {
	if len(pool) == 0 {
		return ZhipuResetCard{}, infraerrors.Conflict("ZHIPU_AUTO_RESET_NO_CARD", "no reset card is available")
	}
	sorted := append([]ZhipuResetCard(nil), pool...)
	sort.SliceStable(sorted, func(i, j int) bool {
		ti, okI := parseZhipuResetExpireTime(sorted[i].ExpireTime)
		tj, okJ := parseZhipuResetExpireTime(sorted[j].ExpireTime)
		if okI != okJ {
			return okI
		}
		if okI && !ti.Equal(tj) {
			return ti.Before(tj)
		}
		if sorted[i].ExpireTime != sorted[j].ExpireTime {
			return sorted[i].ExpireTime < sorted[j].ExpireTime
		}
		return sorted[i].RecordID < sorted[j].RecordID
	})
	if previous != nil && previous.AttemptCycleHash == cycleHash && previous.AttemptCardHash != "" {
		for _, card := range sorted {
			if shortZhipuAutoResetHash(fmt.Sprintf("%s:%d", resetType, card.RecordID)) == previous.AttemptCardHash {
				return card, nil
			}
		}
		return ZhipuResetCard{}, infraerrors.Conflict(
			"ZHIPU_AUTO_RESET_ORIGINAL_CARD_UNAVAILABLE",
			"the original reset card cannot be confirmed; refusing to switch cards",
		)
	}
	if sorted[0].RecordID <= 0 {
		return ZhipuResetCard{}, infraerrors.Conflict("ZHIPU_AUTO_RESET_CARD_ID_MISSING", "the earliest reset card has no valid record id")
	}
	return sorted[0], nil
}

func decodeZhipuAutoResetConsumeResult(value any) zhipuAutoResetConsumeResult {
	if typed, ok := value.(zhipuAutoResetConsumeResult); ok {
		return typed
	}
	raw, _ := json.Marshal(value)
	var decoded zhipuAutoResetConsumeResult
	_ = json.Unmarshal(raw, &decoded)
	return decoded
}

func shortZhipuAutoResetHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:12])
}

func zhipuIdleStatus(weekAvailable, fiveHourAvailable int) string {
	if weekAvailable+fiveHourAvailable > 0 {
		return ZhipuAutoResetStatusAvailable
	}
	return ZhipuAutoResetStatusNoCredit
}

func zhipuAutoResetSnapshotStale(extra map[string]any, now time.Time) bool {
	if len(extra) == 0 {
		return true
	}
	for _, key := range []string{
		cnExtraKey(PlatformZhipu, cnExtraSuffixUsageUpdated),
		cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsUpdated),
	} {
		raw, ok := extra[key]
		if !ok {
			return true
		}
		updatedAt, err := parseTime(fmt.Sprint(raw))
		if err != nil || now.Sub(updatedAt) >= zhipuAutoResetSnapshotTTL {
			return true
		}
	}
	return false
}

func zhipuAutoResetStateFromExtra(extra map[string]any) *ZhipuAutoResetState {
	if len(extra) == 0 {
		return nil
	}
	raw, ok := extra[ZhipuAutoResetStateExtraKey]
	if !ok || raw == nil {
		return nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var state ZhipuAutoResetState
	if err := json.Unmarshal(encoded, &state); err != nil || state.Status == "" {
		return nil
	}
	return &state
}

func zhipuAutoResetNoCreditConfirmed(state *ZhipuAutoResetState, selectedResetType string, now time.Time) bool {
	return state != nil &&
		state.Status == ZhipuAutoResetStatusNoCredit &&
		state.SelectedResetType == selectedResetType &&
		!zhipuAutoResetStateStale(state, now)
}

func zhipuAutoResetFailureRetryAfter(errorCode string) time.Duration {
	switch errorCode {
	case "ZHIPU_AUTO_RESET_QUERY_FAILED", "ZHIPU_AUTO_RESET_CARD_LIST_FAILED":
		return zhipuAutoResetQueryFailureRetryAfter
	case ZhipuResetErrAuthFailed,
		ZhipuResetErrRejected,
		"ZHIPU_AUTO_RESET_ORIGINAL_CARD_UNAVAILABLE",
		"ZHIPU_AUTO_RESET_CARD_ID_MISSING",
		ZhipuResetWarningAccountRecoveryFailed,
		ZhipuResetWarningQuotaRefreshFailed:
		return zhipuAutoResetTerminalFailureRetryAfter
	default:
		return zhipuAutoResetRedeemFailureRetryAfter
	}
}

func zhipuAutoResetFailureBackoffActive(state *ZhipuAutoResetState, now time.Time) bool {
	if state == nil || state.Status != ZhipuAutoResetStatusFailed {
		return false
	}
	tsRaw := state.LastResultAt
	if tsRaw == "" {
		tsRaw = state.CheckedAt
	}
	failedAt, err := time.Parse(time.RFC3339, tsRaw)
	if err != nil {
		return false
	}
	elapsed := now.Sub(failedAt)
	return elapsed >= 0 && elapsed < zhipuAutoResetFailureRetryAfter(state.ErrorCode)
}

func zhipuAutoResetStateStale(state *ZhipuAutoResetState, now time.Time) bool {
	if state == nil || state.CheckedAt == "" {
		return true
	}
	checkedAt, err := time.Parse(time.RFC3339, state.CheckedAt)
	return err != nil || now.Sub(checkedAt) >= zhipuAutoResetSnapshotTTL
}

func zhipuStateWeekAvailable(state *ZhipuAutoResetState) int {
	if state == nil {
		return 0
	}
	return state.WeekAvailable
}

func zhipuStateFiveHourAvailable(state *ZhipuAutoResetState) int {
	if state == nil {
		return 0
	}
	return state.FiveHourAvailable
}

func zhipuAutoResetIdleStateUnchanged(prev, next *ZhipuAutoResetState) bool {
	if prev == nil || next == nil {
		return prev == next
	}
	return prev.Status == next.Status &&
		prev.TriggerWindow == next.TriggerWindow &&
		prev.SelectedResetType == next.SelectedResetType &&
		prev.WeekAvailable == next.WeekAvailable &&
		prev.FiveHourAvailable == next.FiveHourAvailable &&
		prev.ErrorCode == next.ErrorCode &&
		prev.AttemptCycleHash == next.AttemptCycleHash &&
		prev.AttemptCardHash == next.AttemptCardHash &&
		prev.AttemptResetType == next.AttemptResetType &&
		prev.AttemptResetAt == next.AttemptResetAt &&
		prev.CheckedRateLimitResetAt == next.CheckedRateLimitResetAt
}

func zhipuUsageSnapshotNewerThanState(extra map[string]any, state *ZhipuAutoResetState) bool {
	if len(extra) == 0 || state == nil {
		return false
	}
	rawUsage, ok := extra[cnExtraKey(PlatformZhipu, cnExtraSuffixUsageUpdated)]
	if !ok || rawUsage == nil {
		return false
	}
	usageUpdatedAt, err := parseTime(fmt.Sprint(rawUsage))
	if err != nil {
		return false
	}
	stateRaw := state.LastResultAt
	if stateRaw == "" {
		stateRaw = state.CheckedAt
	}
	if stateRaw == "" {
		return false
	}
	stateAt, err := parseTime(stateRaw)
	if err != nil {
		return false
	}
	return usageUpdatedAt.After(stateAt)
}

func copyZhipuAutoResetAttempt(target, source *ZhipuAutoResetState) {
	if target == nil || source == nil {
		return
	}
	target.AttemptCycleHash = source.AttemptCycleHash
	target.AttemptCardHash = source.AttemptCardHash
	target.AttemptResetType = source.AttemptResetType
	target.AttemptResetAt = source.AttemptResetAt
}

func (s *ZhipuQuotaAutoResetService) persistState(ctx context.Context, accountID int64, state *ZhipuAutoResetState) error {
	if state == nil {
		return nil
	}
	persistCtx, cancel := zhipuAutoResetPersistContext(ctx)
	defer cancel()
	return s.accountRepo.UpdateExtra(persistCtx, accountID, map[string]any{ZhipuAutoResetStateExtraKey: state})
}

func (s *ZhipuQuotaAutoResetService) failState(ctx context.Context, accountID int64, state *ZhipuAutoResetState, code string, cause error) error {
	if state == nil {
		state = &ZhipuAutoResetState{}
	}
	if strings.TrimSpace(code) == "" {
		code = "ZHIPU_AUTO_RESET_FAILED"
	}
	state.Status = ZhipuAutoResetStatusFailed
	state.ErrorCode = code
	state.LastResultAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.persistState(ctx, accountID, state); err != nil {
		return err
	}
	slog.Warn("zhipu_auto_reset_card_failed",
		"account_id", accountID,
		"trigger_window", state.TriggerWindow,
		"reset_type", state.SelectedResetType,
		"week_available", state.WeekAvailable,
		"five_hour_available", state.FiveHourAvailable,
		"error_code", code,
	)
	if cause != nil {
		return cause
	}
	return infraerrors.Conflict(code, "automatic reset card operation failed")
}

func (s *ZhipuQuotaAutoResetService) recordAudit(
	accountID int64,
	assessment zhipuAutoResetAssessment,
	weekAvailable int,
	fiveHourAvailable int,
	resultCode string,
	errorCode string,
) {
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
		Action:     "system.zhipu.reset_card.auto",
		Method:     "SYSTEM",
		Path:       fmt.Sprintf("/system/zhipu/accounts/%d/auto-reset-card", accountID),
		StatusCode: statusCode,
		Extra: map[string]any{
			"account_id":          accountID,
			"trigger_window":      assessment.triggerWindow,
			"selected_reset_type": assessment.selectedResetType,
			"threshold_5h":        assessment.threshold5h,
			"threshold_7d":        assessment.threshold7d,
			"utilization_5h":      assessment.utilization5h,
			"utilization_7d":      assessment.utilization7d,
			"week_available":      weekAvailable,
			"five_hour_available": fiveHourAvailable,
			"result_code":         resultCode,
			"error_code":          errorCode,
		},
	})
}

var zhipuAutoResetNotifierRegistry struct {
	sync.RWMutex
	service *ZhipuQuotaAutoResetService
}

func setZhipuAutoResetNotifier(service *ZhipuQuotaAutoResetService) {
	zhipuAutoResetNotifierRegistry.Lock()
	zhipuAutoResetNotifierRegistry.service = service
	zhipuAutoResetNotifierRegistry.Unlock()
}

func clearZhipuAutoResetNotifier(service *ZhipuQuotaAutoResetService) {
	zhipuAutoResetNotifierRegistry.Lock()
	if zhipuAutoResetNotifierRegistry.service == service {
		zhipuAutoResetNotifierRegistry.service = nil
	}
	zhipuAutoResetNotifierRegistry.Unlock()
}

// NotifyZhipuAutoReset signals the background worker from account-lifecycle,
// periodic-probe, quota-exhaustion, or fair-use paths without performing synchronous upstream calls.
func NotifyZhipuAutoReset(accountID int64) {
	zhipuAutoResetNotifierRegistry.RLock()
	service := zhipuAutoResetNotifierRegistry.service
	zhipuAutoResetNotifierRegistry.RUnlock()
	if service != nil {
		service.Notify(accountID)
	}
}

// NotifyZhipuAutoResetForceProbe signals the background worker and marks the
// account for a fresh quota probe even if cached usage is still within TTL.
func NotifyZhipuAutoResetForceProbe(accountID int64) {
	zhipuAutoResetNotifierRegistry.RLock()
	service := zhipuAutoResetNotifierRegistry.service
	zhipuAutoResetNotifierRegistry.RUnlock()
	if service != nil {
		service.NotifyForceProbe(accountID)
	}
}

var zhipuAutoResetSchedulerNotifiedAt sync.Map

func notifyZhipuAutoResetFromScheduler(accountID int64) {
	notifyZhipuAutoResetFromSchedulerAt(accountID, time.Now())
}

func notifyZhipuAutoResetFromSchedulerAt(accountID int64, now time.Time) bool {
	if accountID <= 0 {
		return false
	}
	if last, ok := zhipuAutoResetSchedulerNotifiedAt.Load(accountID); ok {
		if lastAt, ok := last.(time.Time); ok {
			elapsed := now.Sub(lastAt)
			if elapsed >= 0 && elapsed < zhipuAutoResetSchedulerNotifyCooldown {
				return false
			}
		}
	}
	zhipuAutoResetSchedulerNotifiedAt.Store(accountID, now)
	NotifyZhipuAutoReset(accountID)
	return true
}
