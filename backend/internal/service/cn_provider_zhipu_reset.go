package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

// Zhipu GLM Coding Plan usage reset card listing and manual redemption.
//
// Shares CNProviderQuotaService outbound transport (URL policy validation, proxy,
// account header overrides, and httpUpstream), while keeping endpoints, extra
// snapshot keys, and singleflight keys separate from quota probes:
//
//   - list: GET  /api/biz/customer-package-reset/list?targetType=PERSONAL|TEAM
//   - use : POST /api/biz/customer-package-reset/use
//
// Authentication matches quota probing: Authorization carries the raw API key
// without a Bearer prefix. Team Coding Plan accounts (with zhipu_organization
// set) send targetType=TEAM along with bigmodel-organization and optional
// bigmodel-project headers.
//
// Each card has its own expiry time; redeeming a weekly card also resets the
// 5-hour window. By default, the earliest-expiring available card is chosen.
// Only the China site (open.bigmodel.cn) is supported; international (z.ai)
// and custom relay accounts are rejected before sending any upstream request.
//
// Because redemption is irreversible, list -> use -> refresh cards -> forced
// quota probe -> recover account state all execute sequentially inside the
// singleflight closure on a background context so client disconnects do not
// leave a consumed card without refreshed snapshots or state recovery.

const (
	ZhipuResetTypeWeek     = "WEEK"
	ZhipuResetTypeFiveHour = "FIVE_HOUR"

	zhipuResetTargetPersonal = "PERSONAL"
	zhipuResetTargetTeam     = "TEAM"
	zhipuResetListPathPrefix = "/api/biz/customer-package-reset/list?targetType="
	zhipuResetUsePath        = "/api/biz/customer-package-reset/use"
	zhipuResetSupportedHost  = "https://open.bigmodel.cn"

	// Total budget for pre-use list + use + post-use list (each bounded by cnQuotaUpstreamTimeout).
	zhipuResetUseFlightTimeout = 3*cnQuotaUpstreamTimeout + 5*time.Second
	// Separate budget for post-redemption quota probe and account recovery so
	// a slow use phase cannot skip recovery of an already-consumed card.
	zhipuResetPostProcessTimeout = cnQuotaUpstreamTimeout + 15*time.Second
	// Wait budget for acquiring the per-account reset lock.
	zhipuResetUseLockTimeout = 30 * time.Second

	// Extra snapshot key suffixes (prefixed with "zhipu_").
	zhipuExtraSuffixWeekResetAvailable       = "week_reset_available"
	zhipuExtraSuffixWeekResetExpireAt        = "week_reset_expire_at"
	zhipuExtraSuffixWeekResetCount           = "week_reset_count"
	zhipuExtraSuffix5hResetAvailable         = "5h_reset_available"
	zhipuExtraSuffix5hResetExpireAt          = "5h_reset_expire_at"
	zhipuExtraSuffix5hResetCount             = "5h_reset_count"
	zhipuExtraSuffixResetCardsUpdated        = "reset_cards_updated_at"
	zhipuExtraSuffixResetCardsSnapshot       = "reset_cards_snapshot"
	zhipuExtraSuffixResetCardsLastUsedAt     = "reset_cards_last_used_at"
	zhipuExtraSuffixResetCardsRefreshPending = "reset_cards_refresh_pending"
)

// Machine-readable error codes for Zhipu reset card operations.
const (
	ZhipuResetErrUnsupported       = "CN_QUOTA_RESET_UNSUPPORTED"
	ZhipuResetErrRegionUnsupported = "CN_QUOTA_RESET_REGION_UNSUPPORTED"
	ZhipuResetErrInvalidType       = "CN_QUOTA_RESET_INVALID_TYPE"
	ZhipuResetErrInvalidRecord     = "CN_QUOTA_RESET_INVALID_RECORD"
	ZhipuResetErrNoCard            = "CN_QUOTA_RESET_NO_CARD"
	ZhipuResetErrCardNotAvailable  = "CN_QUOTA_RESET_CARD_NOT_AVAILABLE"
	ZhipuResetErrRequestFailed     = "CN_QUOTA_RESET_REQUEST_FAILED"
	ZhipuResetErrAuthFailed        = "CN_QUOTA_RESET_AUTH_FAILED"
	ZhipuResetErrUpstream          = "CN_QUOTA_RESET_UPSTREAM_ERROR"
	ZhipuResetErrRejected          = "CN_QUOTA_RESET_REJECTED"
	ZhipuResetErrInvalidResponse   = "CN_QUOTA_RESET_INVALID_RESPONSE"
)

// Warning codes returned when redemption succeeded upstream but local post-processing partially failed.
const (
	ZhipuResetWarningAccountRecoveryFailed = "account_state_recovery_failed"
	ZhipuResetWarningQuotaRefreshFailed    = "quota_refresh_failed"
)

// ZhipuResetCard represents a single available reset card.
// ExpireTime preserves the upstream string verbatim (Beijing time format in console responses);
// numeric timestamps are normalized to RFC3339.
type ZhipuResetCard struct {
	RecordID   int64  `json:"record_id"`
	GrantType  string `json:"grant_type"`
	ExpireTime string `json:"expire_time,omitempty"`
	Available  bool   `json:"available"`
}

// ZhipuResetCards holds the parsed result of a reset card list response.
// WeekCards and FiveHourCards contain only available=true cards sorted earliest-expiry first.
type ZhipuResetCards struct {
	WeekCards             []ZhipuResetCard `json:"week_cards"`
	FiveHourCards         []ZhipuResetCard `json:"five_hour_cards"`
	LastWeekResetTime     string           `json:"last_week_reset_time,omitempty"`
	LastFiveHourResetTime string           `json:"last_five_hour_reset_time,omitempty"`
	FetchedAt             int64            `json:"fetched_at"`
	// Persisted reports whether the snapshot was written to account.Extra.
	Persisted bool `json:"persisted"`
}

// ZhipuResetCardUseRequest specifies which reset card to consume.
// ResetType defaults to WEEK; RecordID 0 selects the earliest-expiring available card.
type ZhipuResetCardUseRequest struct {
	ResetType string `json:"reset_type"`
	RecordID  int64  `json:"record_id"`
}

// ZhipuResetCardUseResult describes the outcome of a manual reset card redemption.
// Upstream rejections, auth failures, and missing cards return Success=false with ErrorCode/Error.
type ZhipuResetCardUseResult struct {
	Provider  string `json:"provider"`
	Success   bool   `json:"success"`
	ResetType string `json:"reset_type"`
	// Window is "weekly" (also resets 5h) or "5h".
	Window             string           `json:"window"`
	RecordID           int64            `json:"record_id,omitempty"`
	ExpireTime         string           `json:"expire_time,omitempty"`
	WeekResetsLeft     int              `json:"week_resets_left"`
	FiveHourResetsLeft int              `json:"five_hour_resets_left"`
	StatusCode         int              `json:"status_code,omitempty"`
	ErrorCode          string           `json:"error_code,omitempty"`
	Error              string           `json:"error,omitempty"`
	FetchedAt          int64            `json:"fetched_at"`
	Cards              *ZhipuResetCards `json:"cards,omitempty"`

	// Post-redemption results (zero-valued when redemption fails).
	AccountStateRecovered bool                        `json:"account_state_recovered"`
	Probe                 *CNProviderQuotaProbeResult `json:"probe,omitempty"`
	WarningCode           string                      `json:"warning_code,omitempty"`
	// PreSendFailure marks failures proven to occur before POST /use was sent.
	PreSendFailure bool `json:"-"`
}

// ZhipuResetAccountRecoverer is the minimal RateLimitService dependency for post-reset recovery.
type ZhipuResetAccountRecoverer interface {
	RecoverAccountState(ctx context.Context, accountID int64, options AccountRecoveryOptions) (*SuccessfulTestRecoveryResult, error)
}

type zhipuResetUsageRefresher interface {
	RefreshUsageAfterReset(ctx context.Context, accountID int64) (*CNProviderQuotaProbeResult, error)
}

// SetZhipuResetRecoverer injects the runtime state recoverer (RateLimitService in production).
func (s *CNProviderQuotaService) SetZhipuResetRecoverer(recoverer ZhipuResetAccountRecoverer) {
	if s == nil {
		return
	}
	s.zhipuResetRecoverer = recoverer
}

type zhipuResetFailure struct {
	Code       string
	Message    string
	StatusCode int
}

// zhipuResetTargetAndHeaders resolves personal vs team target type and normalized BigModel headers.
func zhipuResetTargetAndHeaders(account *Account) (targetType, orgID, projectID string) {
	if account == nil {
		return zhipuResetTargetPersonal, "", ""
	}
	orgID = normalizeZhipuOrganizationID(account.GetCredential("zhipu_organization"))
	if orgID == "" {
		return zhipuResetTargetPersonal, "", ""
	}
	projectID = normalizeZhipuProjectID(account.GetCredential("zhipu_project"))
	return zhipuResetTargetTeam, orgID, projectID
}

// ListZhipuResetCards fetches reset cards for a Zhipu Coding Plan account (personal or team)
// and persists a redacted summary snapshot to account.Extra.
func (s *CNProviderQuotaService) ListZhipuResetCards(ctx context.Context, accountID int64) (*ZhipuResetCards, error) {
	if s == nil || s.accountRepo == nil || s.httpUpstream == nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "CN_QUOTA_NOT_CONFIGURED", "cn provider quota service is not configured")
	}
	account, err := s.loadCodingPlanAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if err := validateZhipuResetAccount(account); err != nil {
		return nil, err
	}
	key := "zhipu_reset_cards:" + strconv.FormatInt(account.ID, 10) + ":" + strconv.FormatUint(s.zhipuRedemptionGeneration(account.ID), 10)
	resultCh := s.flight.DoChan(key, func() (any, error) {
		listCtx, cancel := context.WithTimeout(context.Background(), cnQuotaUpstreamTimeout+5*time.Second)
		defer cancel()
		cards, failure, err := s.listAndPersistZhipuResetCards(listCtx, account)
		if err != nil {
			return nil, err
		}
		if failure != nil {
			return nil, infraerrors.New(http.StatusBadGateway, failure.Code, failure.Message)
		}
		return cards, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case flightResult := <-resultCh:
		if flightResult.Err != nil {
			return nil, flightResult.Err
		}
		cards, ok := flightResult.Val.(*ZhipuResetCards)
		if !ok || cards == nil {
			return nil, infraerrors.New(http.StatusInternalServerError, "CN_QUOTA_RESET_RESULT_INVALID", "invalid zhipu reset card list result")
		}
		return cloneZhipuResetCards(cards), nil
	}
}

type zhipuResetUseAccountLock struct {
	sem  chan struct{}
	refs int
}

type zhipuResetPostStatus struct {
	persistMu         sync.Mutex
	redemptionGen     uint64
	usedAt            time.Time
	refreshPending    bool
	usagePersistedGen uint64
	usagePersistedAt  time.Time
}

// Lock ordering invariant: zhipuResetUseLocks[accountID] -> st.persistMu -> s.zhipuResetUseMu.
// Never acquire st.persistMu while holding s.zhipuResetUseMu.
func (s *CNProviderQuotaService) getOrCreateZhipuPostStatus(accountID int64) *zhipuResetPostStatus {
	s.zhipuResetUseMu.Lock()
	defer s.zhipuResetUseMu.Unlock()
	if s.zhipuLastResetStatus == nil {
		s.zhipuLastResetStatus = make(map[int64]*zhipuResetPostStatus)
	}
	st := s.zhipuLastResetStatus[accountID]
	if st == nil {
		st = &zhipuResetPostStatus{}
		s.zhipuLastResetStatus[accountID] = st
	}
	return st
}

func (s *CNProviderQuotaService) zhipuRedemptionGeneration(accountID int64) uint64 {
	s.zhipuResetUseMu.Lock()
	defer s.zhipuResetUseMu.Unlock()
	st := s.zhipuLastResetStatus[accountID]
	if st == nil {
		return 0
	}
	return st.redemptionGen
}

func (s *CNProviderQuotaService) advanceZhipuRedemptionGeneration(accountID int64, usedAt time.Time) uint64 {
	st := s.getOrCreateZhipuPostStatus(accountID)
	st.persistMu.Lock()
	defer st.persistMu.Unlock()
	s.zhipuResetUseMu.Lock()
	defer s.zhipuResetUseMu.Unlock()
	st.redemptionGen++
	st.usedAt = usedAt
	st.refreshPending = true
	return st.redemptionGen
}

func (s *CNProviderQuotaService) markZhipuPostSendRefreshPending(ctx context.Context, accountID int64, usedAt time.Time) {
	st := s.getOrCreateZhipuPostStatus(accountID)
	st.persistMu.Lock()
	defer st.persistMu.Unlock()
	s.zhipuResetUseMu.Lock()
	st.usedAt = usedAt
	st.refreshPending = true
	s.zhipuResetUseMu.Unlock()

	persistCtx, cancel := zhipuAutoResetPersistContext(ctx)
	defer cancel()
	updates := map[string]any{
		cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsLastUsedAt):     usedAt.UTC().Format(time.RFC3339Nano),
		cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsRefreshPending): true,
	}
	if err := s.accountRepo.UpdateExtra(persistCtx, accountID, updates); err != nil {
		slog.Warn("zhipu_reset_cards_persist_failed", "account_id", accountID, "error", err)
	}
}

func (s *CNProviderQuotaService) persistZhipuExtraIfGenerationUnchanged(
	ctx context.Context,
	accountID int64,
	startGen uint64,
	updates map[string]any,
	markUsagePersisted bool,
	persistedAt time.Time,
) (persisted bool, skipped bool, err error) {
	st := s.getOrCreateZhipuPostStatus(accountID)
	st.persistMu.Lock()
	defer st.persistMu.Unlock()

	s.zhipuResetUseMu.Lock()
	currGen := st.redemptionGen
	s.zhipuResetUseMu.Unlock()
	if currGen != startGen {
		return false, true, nil
	}
	if err := s.accountRepo.UpdateExtra(ctx, accountID, updates); err != nil {
		return false, false, err
	}
	if markUsagePersisted {
		s.zhipuResetUseMu.Lock()
		if st.redemptionGen == startGen {
			st.usagePersistedGen = startGen
			if persistedAt.After(st.usagePersistedAt) {
				st.usagePersistedAt = persistedAt
			}
			st.refreshPending = false
		}
		s.zhipuResetUseMu.Unlock()
	}
	return true, false, nil
}

func (s *CNProviderQuotaService) recordZhipuResetPostProcess(accountID int64, expectedGen uint64, usedAt time.Time, refreshOK bool) {
	st := s.getOrCreateZhipuPostStatus(accountID)
	st.persistMu.Lock()
	defer st.persistMu.Unlock()
	s.zhipuResetUseMu.Lock()
	defer s.zhipuResetUseMu.Unlock()
	if expectedGen != 0 && st.redemptionGen != expectedGen {
		return
	}
	st.usedAt = usedAt
	st.refreshPending = !refreshOK
	if refreshOK {
		st.usagePersistedGen = st.redemptionGen
		if !usedAt.Before(st.usagePersistedAt) {
			st.usagePersistedAt = usedAt
		}
	}
}

func (s *CNProviderQuotaService) isZhipuPostResetQuotaStaleInMemory(accountID int64) bool {
	s.zhipuResetUseMu.Lock()
	defer s.zhipuResetUseMu.Unlock()
	st := s.zhipuLastResetStatus[accountID]
	if st == nil || st.redemptionGen == 0 {
		return false
	}
	return st.refreshPending || st.usagePersistedGen < st.redemptionGen
}

func (s *CNProviderQuotaService) acquireZhipuResetUseLock(ctx context.Context, accountID int64) (func(), error) {
	s.zhipuResetUseMu.Lock()
	if s.zhipuResetUseLocks == nil {
		s.zhipuResetUseLocks = make(map[int64]*zhipuResetUseAccountLock)
	}
	entry := s.zhipuResetUseLocks[accountID]
	if entry == nil {
		entry = &zhipuResetUseAccountLock{sem: make(chan struct{}, 1)}
		s.zhipuResetUseLocks[accountID] = entry
	}
	entry.refs++
	s.zhipuResetUseMu.Unlock()

	releaseRef := func() {
		s.zhipuResetUseMu.Lock()
		entry.refs--
		if entry.refs == 0 && s.zhipuResetUseLocks[accountID] == entry {
			delete(s.zhipuResetUseLocks, accountID)
		}
		s.zhipuResetUseMu.Unlock()
	}

	select {
	case entry.sem <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-entry.sem
				releaseRef()
			})
		}, nil
	case <-ctx.Done():
		releaseRef()
		return nil, ctx.Err()
	}
}

func (s *CNProviderQuotaService) checkZhipuTargetedPreconditions(ctx context.Context, accountID int64, resetType string) error {
	latest, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("recheck automatic reset configuration: %w", err)
	}
	if latest == nil || !ResolveZhipuAutoResetConfig(latest).Enabled || !latest.IsActive() || !latest.Schedulable {
		return infraerrors.Conflict("ZHIPU_AUTO_RESET_DISABLED", "automatic reset card is no longer enabled for this account")
	}
	now := time.Now().UTC()
	if isZhipuFairUsePaused(latest, now) {
		return infraerrors.Conflict("ZHIPU_FAIR_USE_1313", "automatic reset card is paused due to fair-use restriction")
	}
	if s.isZhipuPostResetQuotaStaleInMemory(accountID) {
		return infraerrors.Conflict("ZHIPU_AUTO_RESET_QUOTA_STALE", "quota snapshot has not refreshed after the latest reset card redemption")
	}
	if resolveAccountExtraBool(latest.Extra, cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsRefreshPending)) {
		return infraerrors.Conflict("ZHIPU_AUTO_RESET_QUOTA_STALE", "quota snapshot refresh is pending after the latest reset card redemption")
	}
	rawUsageUpdated, hasUsageUpdated := latest.Extra[cnExtraKey(PlatformZhipu, cnExtraSuffixUsageUpdated)]
	if !hasUsageUpdated || rawUsageUpdated == nil {
		return infraerrors.Conflict("ZHIPU_AUTO_RESET_QUOTA_STALE", "quota snapshot timestamp is missing")
	}
	usageUpdatedAt, err := parseTime(fmt.Sprint(rawUsageUpdated))
	if err != nil || now.Sub(usageUpdatedAt) >= zhipuAutoResetSnapshotTTL {
		return infraerrors.Conflict("ZHIPU_AUTO_RESET_QUOTA_STALE", "quota snapshot is stale")
	}
	if rawLastUsed, ok := latest.Extra[cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsLastUsedAt)]; ok && rawLastUsed != nil {
		if lastUsedAt, parseErr := parseTime(fmt.Sprint(rawLastUsed)); parseErr == nil {
			// Compare at second precision because cnQuotaExtraUpdates formats RFC3339 seconds.
			if usageUpdatedAt.Before(lastUsedAt.Truncate(time.Second)) {
				return infraerrors.Conflict("ZHIPU_AUTO_RESET_QUOTA_STALE", "quota snapshot predates the latest reset card redemption")
			}
		}
	}
	config := ResolveZhipuAutoResetConfig(latest)
	assessment := assessZhipuAutoResetExtra(latest.Extra, config)
	switch resetType {
	case ZhipuResetTypeFiveHour:
		if config.Disabled5h || (assessment.has5h && assessment.utilization5h < config.Threshold5h) {
			return infraerrors.Conflict("ZHIPU_AUTO_RESET_QUOTA_RECOVERED", "5h quota is already below automatic reset threshold")
		}
		if !assessment.has5h {
			return infraerrors.Conflict("ZHIPU_AUTO_RESET_QUOTA_STALE", "5h quota window is missing from the latest snapshot")
		}
	case ZhipuResetTypeWeek:
		if config.Disabled7d || (assessment.has7d && assessment.utilization7d < config.Threshold7d) {
			return infraerrors.Conflict("ZHIPU_AUTO_RESET_QUOTA_RECOVERED", "weekly quota is already below automatic reset threshold")
		}
		if !assessment.has7d {
			return infraerrors.Conflict("ZHIPU_AUTO_RESET_QUOTA_STALE", "weekly quota window is missing from the latest snapshot")
		}
	}
	return nil
}

// UseZhipuResetCard redeems one reset card for a personal or team Zhipu Coding Plan account.
// Flow: validate -> list -> select card -> POST use -> refresh list -> forced quota probe -> recover state.
// Concurrent requests with the same account, reset type, and record ID coalesce via singleflight,
// while a per-account lock serializes distinct redemptions across manual and automatic callers.
// Execution runs on a background context so client disconnects cannot skip post-processing.
func (s *CNProviderQuotaService) UseZhipuResetCard(ctx context.Context, accountID int64, req ZhipuResetCardUseRequest) (*ZhipuResetCardUseResult, error) {
	return s.useZhipuResetCardWithRequestID(ctx, accountID, req.ResetType, req.RecordID, "", false)
}

// UseZhipuResetCardTargeted redeems a specific reset card with a caller-supplied
// deterministic requestId for automatic reset idempotency.
func (s *CNProviderQuotaService) UseZhipuResetCardTargeted(ctx context.Context, accountID int64, resetType string, recordID int64, requestID string) (*ZhipuResetCardUseResult, error) {
	return s.useZhipuResetCardWithRequestID(ctx, accountID, resetType, recordID, strings.TrimSpace(requestID), true)
}

func (s *CNProviderQuotaService) useZhipuResetCardWithRequestID(ctx context.Context, accountID int64, rawResetType string, recordID int64, requestID string, targeted bool) (*ZhipuResetCardUseResult, error) {
	if s == nil || s.accountRepo == nil || s.httpUpstream == nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "CN_QUOTA_NOT_CONFIGURED", "cn provider quota service is not configured")
	}
	resetType, err := normalizeZhipuResetType(rawResetType)
	if err != nil {
		return nil, err
	}
	if recordID < 0 {
		return nil, infraerrors.New(http.StatusBadRequest, ZhipuResetErrInvalidRecord, "record_id must be a positive integer")
	}
	account, err := s.loadCodingPlanAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if err := validateZhipuResetAccount(account); err != nil {
		return nil, err
	}

	key := fmt.Sprintf("zhipu_reset_use:%d:%s:%d", account.ID, resetType, recordID)
	resultCh := s.flight.DoChan(key, func() (any, error) {
		lockCtx, cancelLock := context.WithTimeout(context.Background(), zhipuResetUseLockTimeout)
		unlock, lockErr := s.acquireZhipuResetUseLock(lockCtx, account.ID)
		cancelLock()
		if lockErr != nil {
			return nil, infraerrors.New(http.StatusGatewayTimeout, "CN_QUOTA_RESET_LOCK_TIMEOUT", "timed out waiting for account reset lock")
		}
		defer unlock()

		useCtx, cancelUse := context.WithTimeout(context.Background(), zhipuResetUseFlightTimeout)
		result, err := s.useZhipuResetCard(useCtx, account, resetType, recordID, requestID, targeted)
		cancelUse()
		if err != nil || result == nil || !result.Success {
			return result, err
		}
		useGen := s.zhipuRedemptionGeneration(account.ID)
		usedAt := time.Now().UTC()
		postCtx, cancelPost := context.WithTimeout(context.Background(), zhipuResetPostProcessTimeout)
		defer cancelPost()
		post := runZhipuResetCardPostProcess(postCtx, account.ID, s, s.zhipuResetRecoverer)
		refreshOK := post.Probe != nil && post.Probe.Success && post.Probe.Persisted
		s.recordZhipuResetPostProcess(account.ID, useGen, usedAt, refreshOK)
		result.AccountStateRecovered = post.AccountStateRecovered
		result.Probe = post.Probe
		result.WarningCode = post.WarningCode
		return result, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case flightResult := <-resultCh:
		if flightResult.Err != nil {
			return nil, flightResult.Err
		}
		result, ok := flightResult.Val.(*ZhipuResetCardUseResult)
		if !ok || result == nil {
			return nil, infraerrors.New(http.StatusInternalServerError, "CN_QUOTA_RESET_RESULT_INVALID", "invalid zhipu reset card use result")
		}
		cloned := *result
		cloned.Cards = cloneZhipuResetCards(result.Cards)
		if result.Probe != nil {
			probe := *result.Probe
			cloned.Probe = &probe
		}
		return &cloned, nil
	}
}

func (s *CNProviderQuotaService) useZhipuResetCard(ctx context.Context, account *Account, resetType string, recordID int64, requestID string, targeted bool) (*ZhipuResetCardUseResult, error) {
	result := &ZhipuResetCardUseResult{
		Provider:  PlatformZhipu,
		ResetType: resetType,
		Window:    zhipuResetWindow(resetType),
		FetchedAt: time.Now().UTC().Unix(),
	}
	fail := func(f *zhipuResetFailure) (*ZhipuResetCardUseResult, error) {
		result.ErrorCode = f.Code
		result.Error = f.Message
		if f.StatusCode != 0 {
			result.StatusCode = f.StatusCode
		}
		return result, nil
	}

	if targeted {
		if err := s.checkZhipuTargetedPreconditions(ctx, account.ID, resetType); err != nil {
			return nil, err
		}
	}

	before, failure, err := s.listAndPersistZhipuResetCards(ctx, account)
	if err != nil {
		return nil, err
	}
	if failure != nil {
		result.PreSendFailure = true
		return fail(failure)
	}
	result.Cards = before
	result.WeekResetsLeft = len(before.WeekCards)
	result.FiveHourResetsLeft = len(before.FiveHourCards)

	card, failure := selectZhipuResetCard(before, resetType, recordID)
	if failure != nil {
		result.PreSendFailure = true
		return fail(failure)
	}
	result.RecordID = card.RecordID
	result.ExpireTime = card.ExpireTime

	targetType, _, _ := zhipuResetTargetAndHeaders(account)
	effectiveRequestID := strings.TrimSpace(requestID)
	if effectiveRequestID == "" {
		effectiveRequestID = uuid.NewString()
	}
	payload, err := json.Marshal(map[string]any{
		"targetType": targetType,
		"resetType":  resetType,
		"recordId":   card.RecordID,
		"grantType":  card.GrantType,
		"requestId":  effectiveRequestID,
	})
	if err != nil {
		return nil, infraerrors.Newf(http.StatusInternalServerError, "CN_QUOTA_REQUEST_BUILD_FAILED", "build request body: %v", err)
	}
	if targeted {
		// Recheck automatic opt-in, account status, fair-use pause, and quota
		// thresholds after the pre-use card list request and immediately before POST /use.
		if err := s.checkZhipuTargetedPreconditions(ctx, account.ID, resetType); err != nil {
			return nil, err
		}
	}
	status, body, failure, err := s.doZhipuResetRequest(ctx, account, http.MethodPost, zhipuResetUsePath, payload)
	if err != nil {
		return nil, err
	}
	if targeted && isZhipuFairUseErrorBody(body) {
		nowUTC := time.Now().UTC()
		st := s.getOrCreateZhipuPostStatus(account.ID)
		st.persistMu.Lock()
		s.zhipuResetUseMu.Lock()
		st.usedAt = nowUTC
		st.refreshPending = true
		s.zhipuResetUseMu.Unlock()
		persistCtx, cancel := zhipuAutoResetPersistContext(ctx)
		if persistErr := s.accountRepo.UpdateExtra(persistCtx, account.ID, map[string]any{
			ZhipuFairUseLimitedAtExtraKey:                                       nowUTC.Format(time.RFC3339),
			cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsLastUsedAt):     nowUTC.Format(time.RFC3339Nano),
			cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsRefreshPending): true,
		}); persistErr != nil {
			slog.Warn("zhipu_fair_use_mark_failed", "account_id", account.ID, "error", persistErr)
		}
		cancel()
		st.persistMu.Unlock()
		return nil, infraerrors.Conflict("ZHIPU_FAIR_USE_1313", "automatic reset card is paused due to fair-use restriction")
	}
	result.StatusCode = status
	if failure == nil {
		failure = zhipuResetUseResponseFailure(body)
	}

	// Always refresh the card list once a use request has been sent, even on
	// error/timeout, so the snapshot stays aligned with upstream reality.
	after, refreshFailure, refreshErr := s.listAndPersistZhipuResetCards(ctx, account)
	if refreshErr == nil && refreshFailure == nil {
		result.Cards = after
		result.WeekResetsLeft = len(after.WeekCards)
		result.FiveHourResetsLeft = len(after.FiveHourCards)
	} else {
		slog.Warn("zhipu_reset_cards_refresh_after_use_failed",
			"account_id", account.ID, "reset_type", resetType, "use_succeeded", failure == nil,
			"error", zhipuResetRefreshErrorText(refreshFailure, refreshErr))
	}

	if failure != nil {
		// Install both in-memory and persisted pending-refresh guards before unlocking
		// so a queued automatic redemption cannot fire against a stale snapshot after an
		// ambiguous POST /use outcome (for example, a timeout that succeeded upstream).
		s.markZhipuPostSendRefreshPending(ctx, account.ID, time.Now().UTC())
		slog.Warn("zhipu_reset_card_use_failed",
			"account_id", account.ID, "reset_type", resetType, "record_id", card.RecordID,
			"status", status, "error_code", failure.Code)
		return fail(failure)
	}

	result.Success = true
	result.StatusCode = status
	usedAt := time.Now().UTC()
	lastUsedStamp := usedAt.Format(time.RFC3339Nano)
	useGen := s.zhipuRedemptionGeneration(account.ID)
	persistCtx, cancelPersist := zhipuAutoResetPersistContext(ctx)
	defer cancelPersist()
	if refreshErr != nil || refreshFailure != nil {
		// Fall back to removing the consumed card from the pre-use list so the UI
		// does not keep showing an already-redeemed card.
		derived := zhipuResetCardsWithout(before, resetType, card.RecordID, usedAt)
		updates := zhipuResetCardsExtraUpdates(derived)
		updates[cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsLastUsedAt)] = lastUsedStamp
		updates[cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsRefreshPending)] = true
		if persisted, _, err := s.persistZhipuExtraIfGenerationUnchanged(persistCtx, account.ID, useGen, updates, false, time.Time{}); err != nil {
			slog.Warn("zhipu_reset_cards_persist_failed", "account_id", account.ID, "error", err)
		} else if persisted {
			derived.Persisted = true
		}
		result.Cards = derived
		result.WeekResetsLeft = len(derived.WeekCards)
		result.FiveHourResetsLeft = len(derived.FiveHourCards)
	} else if _, _, err := s.persistZhipuExtraIfGenerationUnchanged(persistCtx, account.ID, useGen, map[string]any{
		cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsLastUsedAt):     lastUsedStamp,
		cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsRefreshPending): true,
	}, false, time.Time{}); err != nil {
		slog.Warn("zhipu_reset_cards_persist_failed", "account_id", account.ID, "error", err)
	}
	slog.Info("zhipu_reset_card_used",
		"account_id", account.ID, "target_type", targetType, "reset_type", resetType, "record_id", card.RecordID,
		"week_left", result.WeekResetsLeft, "five_hour_left", result.FiveHourResetsLeft)
	return result, nil
}

func (s *CNProviderQuotaService) listAndPersistZhipuResetCards(ctx context.Context, account *Account) (*ZhipuResetCards, *zhipuResetFailure, error) {
	startGen := s.zhipuRedemptionGeneration(account.ID)
	targetType, _, _ := zhipuResetTargetAndHeaders(account)
	status, body, failure, err := s.doZhipuResetRequest(ctx, account, http.MethodGet, zhipuResetListPathPrefix+targetType, nil)
	if err != nil {
		return nil, nil, err
	}
	if isZhipuFairUseErrorBody(body) {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), zhipuAutoResetPersistTimeout)
		defer cancel()
		if persistErr := s.accountRepo.UpdateExtra(persistCtx, account.ID, map[string]any{
			ZhipuFairUseLimitedAtExtraKey: time.Now().UTC().Format(time.RFC3339),
		}); persistErr != nil {
			slog.Warn("zhipu_fair_use_mark_failed", "account_id", account.ID, "error", persistErr)
		}
		return nil, nil, infraerrors.Conflict("ZHIPU_FAIR_USE_1313", "automatic reset card is paused due to fair-use restriction")
	}
	if failure != nil {
		return nil, failure, nil
	}
	cards, failure := parseZhipuResetCards(body, time.Now().UTC())
	if failure != nil {
		failure.StatusCode = status
		return nil, failure, nil
	}
	if persisted, _, err := s.persistZhipuExtraIfGenerationUnchanged(ctx, account.ID, startGen, zhipuResetCardsExtraUpdates(cards), false, time.Time{}); err != nil {
		slog.Warn("zhipu_reset_cards_persist_failed", "account_id", account.ID, "error", err)
	} else if persisted {
		cards.Persisted = true
	}
	return cards, nil, nil
}

func (s *CNProviderQuotaService) doZhipuResetRequest(ctx context.Context, account *Account, method, path string, payload []byte) (int, []byte, *zhipuResetFailure, error) {
	apiKey := strings.TrimSpace(account.GetCNAPIKey())
	if apiKey == "" {
		return 0, nil, nil, infraerrors.New(http.StatusBadRequest, "CN_QUOTA_NO_APIKEY", "account api_key is empty")
	}
	targetURL, err := cnValidateProbeURL(s.cfg, zhipuResetSupportedHost+path)
	if err != nil {
		return 0, nil, nil, infraerrors.New(http.StatusForbidden, "CN_QUOTA_URL_REJECTED", err.Error())
	}

	proxyURL := s.resolveProxyURL(ctx, account)
	callCtx, cancel := context.WithTimeout(ctx, cnQuotaUpstreamTimeout)
	defer cancel()
	var reqBody io.Reader
	if payload != nil {
		reqBody = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(callCtx, method, targetURL, reqBody)
	if err != nil {
		return 0, nil, nil, infraerrors.Newf(http.StatusInternalServerError, "CN_QUOTA_REQUEST_BUILD_FAILED", "build request: %v", err)
	}
	req.Header.Set("Authorization", apiKey) // Zhipu data-plane auth omits the Bearer prefix.
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", "en-US,en")
	if _, orgID, projectID := zhipuResetTargetAndHeaders(account); orgID != "" {
		req.Header.Set("bigmodel-organization", orgID)
		if projectID != "" {
			req.Header.Set("bigmodel-project", projectID)
		}
	}
	account.ApplyHeaderOverrides(req.Context(), req.Header)

	if method == http.MethodPost && path == zhipuResetUsePath {
		// Advance generation before sending POST /use (fencing reads started before
		// the request) and again on completion/error (fencing reads started while
		// POST /use was in flight, before post-use refreshes or pending guards run).
		s.advanceZhipuRedemptionGeneration(account.ID, time.Now().UTC())
		defer func() {
			s.advanceZhipuRedemptionGeneration(account.ID, time.Now().UTC())
		}()
	}
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, maxInt(account.Concurrency, 1))
	if err != nil {
		return 0, nil, &zhipuResetFailure{
			Code:    ZhipuResetErrRequestFailed,
			Message: fmt.Sprintf("upstream request failed: %v", err),
		}, nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, cnQuotaMaxBodyBytes))

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return resp.StatusCode, body, &zhipuResetFailure{
			Code:       ZhipuResetErrAuthFailed,
			Message:    fmt.Sprintf("Authentication failed (HTTP %d)", resp.StatusCode),
			StatusCode: resp.StatusCode,
		}, nil
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return resp.StatusCode, body, &zhipuResetFailure{
			Code:       ZhipuResetErrUpstream,
			Message:    fmt.Sprintf("API error (HTTP %d): %s", resp.StatusCode, truncate(strings.TrimSpace(string(body)), 240)),
			StatusCode: resp.StatusCode,
		}, nil
	case !gjson.ValidBytes(body):
		return resp.StatusCode, body, &zhipuResetFailure{
			Code:       ZhipuResetErrInvalidResponse,
			Message:    zhipuResetInvalidResponseError("response body is not valid JSON"),
			StatusCode: resp.StatusCode,
		}, nil
	}
	return resp.StatusCode, body, nil, nil
}

// parseZhipuResetCards parses the upstream card list payload.
// Business errors and untrusted shapes return a failure so callers preserve any prior snapshot.
func parseZhipuResetCards(body []byte, now time.Time) (*ZhipuResetCards, *zhipuResetFailure) {
	if failure := zhipuResetBusinessFailure(body); failure != nil {
		return nil, failure
	}
	data := gjson.GetBytes(body, "data")
	if !data.IsObject() {
		return nil, &zhipuResetFailure{Code: ZhipuResetErrInvalidResponse, Message: zhipuResetInvalidResponseError(`missing "data" object`)}
	}
	weekNode, weekIssue := zhipuResetListNode(data, "weekResets")
	fiveHourNode, fiveHourIssue := zhipuResetListNode(data, "fiveHourResets")
	for _, issue := range []string{weekIssue, fiveHourIssue} {
		if issue != "" {
			return nil, &zhipuResetFailure{Code: ZhipuResetErrInvalidResponse, Message: zhipuResetInvalidResponseError(issue)}
		}
	}
	if !weekNode.IsArray() && !fiveHourNode.IsArray() {
		return nil, &zhipuResetFailure{Code: ZhipuResetErrInvalidResponse, Message: zhipuResetInvalidResponseError(`missing "weekResets" and "fiveHourResets" arrays`)}
	}
	return &ZhipuResetCards{
		WeekCards:             parseZhipuResetCardList(weekNode),
		FiveHourCards:         parseZhipuResetCardList(fiveHourNode),
		LastWeekResetTime:     zhipuResetTimeString(data.Get("lastWeekResetTime")),
		LastFiveHourResetTime: zhipuResetTimeString(data.Get("lastFiveHourResetTime")),
		FetchedAt:             now.Unix(),
	}, nil
}

func zhipuResetListNode(data gjson.Result, field string) (gjson.Result, string) {
	node := data.Get(field)
	if !node.Exists() || node.Type == gjson.Null {
		return gjson.Result{}, ""
	}
	if !node.IsArray() {
		return gjson.Result{}, fmt.Sprintf("%q is not an array", field)
	}
	return node, ""
}

func parseZhipuResetCardList(node gjson.Result) []ZhipuResetCard {
	cards := make([]ZhipuResetCard, 0)
	if !node.IsArray() {
		return cards
	}
	node.ForEach(func(_, item gjson.Result) bool {
		if !item.Get("available").Bool() {
			return true
		}
		recordID := item.Get("recordId").Int()
		if recordID <= 0 {
			slog.Warn("zhipu_reset_card_missing_record_id", "raw", truncate(item.Raw, 200))
			return true
		}
		cards = append(cards, ZhipuResetCard{
			RecordID:   recordID,
			GrantType:  strings.TrimSpace(item.Get("grantType").String()),
			ExpireTime: zhipuResetTimeString(item.Get("expireTime")),
			Available:  true,
		})
		return true
	})
	sortZhipuResetCards(cards)
	return cards
}

func zhipuResetBusinessFailure(body []byte) *zhipuResetFailure {
	success := gjson.GetBytes(body, "success")
	code := gjson.GetBytes(body, "code")
	if (success.Exists() && !success.Bool()) || (code.Exists() && code.Int() != http.StatusOK) {
		msg := strings.TrimSpace(gjson.GetBytes(body, "msg").String())
		if msg == "" {
			msg = "unknown zhipu reset error"
		}
		return &zhipuResetFailure{Code: ZhipuResetErrRejected, Message: "API error: " + msg}
	}
	return nil
}

func zhipuResetUseResponseFailure(body []byte) *zhipuResetFailure {
	if failure := zhipuResetBusinessFailure(body); failure != nil {
		return failure
	}
	if gjson.GetBytes(body, "code").Int() != http.StatusOK || !gjson.GetBytes(body, "success").Bool() {
		return &zhipuResetFailure{Code: ZhipuResetErrInvalidResponse, Message: zhipuResetInvalidResponseError(`missing "code":200 / "success":true`)}
	}
	return nil
}

func zhipuResetInvalidResponseError(detail string) string {
	return ZhipuResetErrInvalidResponse + ": unexpected upstream payload (" + detail + ")"
}

func zhipuResetTimeString(node gjson.Result) string {
	switch node.Type {
	case gjson.String:
		return strings.TrimSpace(node.String())
	case gjson.Number:
		return cnMillisToRFC3339(node.Int())
	default:
		return ""
	}
}

// zhipuResetExpireLocation interprets un-zoned console expiry strings as Beijing time (UTC+8).
var zhipuResetExpireLocation = time.FixedZone("CST", 8*3600)

func parseZhipuResetExpireTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if ts, err := parseSchedulingTime(raw); err == nil {
		return ts, true
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
		"2006/01/02 15:04:05",
	} {
		if ts, err := time.ParseInLocation(layout, raw, zhipuResetExpireLocation); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

// sortZhipuResetCards orders cards earliest-expiry first.
// Parseable timestamps precede unparseable ones; ties break by string then RecordID.
func sortZhipuResetCards(cards []ZhipuResetCard) {
	sort.SliceStable(cards, func(i, j int) bool {
		ti, okI := parseZhipuResetExpireTime(cards[i].ExpireTime)
		tj, okJ := parseZhipuResetExpireTime(cards[j].ExpireTime)
		if okI != okJ {
			return okI
		}
		if okI && !ti.Equal(tj) {
			return ti.Before(tj)
		}
		if cards[i].ExpireTime != cards[j].ExpireTime {
			return cards[i].ExpireTime < cards[j].ExpireTime
		}
		return cards[i].RecordID < cards[j].RecordID
	})
}

func selectZhipuResetCard(cards *ZhipuResetCards, resetType string, recordID int64) (ZhipuResetCard, *zhipuResetFailure) {
	var pool []ZhipuResetCard
	if cards != nil {
		if resetType == ZhipuResetTypeFiveHour {
			pool = cards.FiveHourCards
		} else {
			pool = cards.WeekCards
		}
	}
	if recordID > 0 {
		for _, card := range pool {
			if card.RecordID == recordID {
				return card, nil
			}
		}
		return ZhipuResetCard{}, &zhipuResetFailure{
			Code:    ZhipuResetErrCardNotAvailable,
			Message: fmt.Sprintf("reset card %d is not an available %s card; refresh the card list and retry", recordID, resetType),
		}
	}
	if len(pool) == 0 {
		return ZhipuResetCard{}, &zhipuResetFailure{
			Code:    ZhipuResetErrNoCard,
			Message: fmt.Sprintf("no available %s reset card", resetType),
		}
	}
	sorted := append([]ZhipuResetCard(nil), pool...)
	sortZhipuResetCards(sorted)
	return sorted[0], nil
}

func zhipuResetSnapshotExpiries(cards []ZhipuResetCard) []map[string]any {
	entries := make([]map[string]any, 0, len(cards))
	for _, card := range cards {
		entries = append(entries, map[string]any{"expire_time": card.ExpireTime})
	}
	return entries
}

// zhipuResetCardsExtraUpdates builds the extra snapshot map for reset cards.
// Absent expirations are explicitly set to nil because UpdateExtra merges with JSONB `||`.
// Upstream card record IDs and grant types are omitted from zhipu_reset_cards_snapshot.
func zhipuResetCardsExtraUpdates(cards *ZhipuResetCards) map[string]any {
	updates := map[string]any{
		cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsUpdated): time.Unix(cards.FetchedAt, 0).UTC().Format(time.RFC3339),
		cnExtraKey(PlatformZhipu, zhipuExtraSuffixResetCardsSnapshot): map[string]any{
			"week_cards":      zhipuResetSnapshotExpiries(cards.WeekCards),
			"five_hour_cards": zhipuResetSnapshotExpiries(cards.FiveHourCards),
		},
	}
	put := func(list []ZhipuResetCard, availableSuffix, expireSuffix, countSuffix string) {
		updates[cnExtraKey(PlatformZhipu, availableSuffix)] = len(list) > 0
		updates[cnExtraKey(PlatformZhipu, countSuffix)] = len(list)
		if len(list) > 0 && list[0].ExpireTime != "" {
			updates[cnExtraKey(PlatformZhipu, expireSuffix)] = list[0].ExpireTime
		} else {
			updates[cnExtraKey(PlatformZhipu, expireSuffix)] = nil
		}
	}
	put(cards.WeekCards, zhipuExtraSuffixWeekResetAvailable, zhipuExtraSuffixWeekResetExpireAt, zhipuExtraSuffixWeekResetCount)
	put(cards.FiveHourCards, zhipuExtraSuffix5hResetAvailable, zhipuExtraSuffix5hResetExpireAt, zhipuExtraSuffix5hResetCount)
	return updates
}

func zhipuResetCardsWithout(cards *ZhipuResetCards, resetType string, recordID int64, now time.Time) *ZhipuResetCards {
	out := cloneZhipuResetCards(cards)
	if out == nil {
		out = &ZhipuResetCards{WeekCards: []ZhipuResetCard{}, FiveHourCards: []ZhipuResetCard{}}
	}
	remove := func(list []ZhipuResetCard) []ZhipuResetCard {
		kept := make([]ZhipuResetCard, 0, len(list))
		for _, card := range list {
			if card.RecordID != recordID {
				kept = append(kept, card)
			}
		}
		return kept
	}
	if resetType == ZhipuResetTypeFiveHour {
		out.FiveHourCards = remove(out.FiveHourCards)
	} else {
		out.WeekCards = remove(out.WeekCards)
	}
	out.FetchedAt = now.Unix()
	out.Persisted = false
	return out
}

func cloneZhipuResetCards(cards *ZhipuResetCards) *ZhipuResetCards {
	if cards == nil {
		return nil
	}
	cloned := *cards
	cloned.WeekCards = append(make([]ZhipuResetCard, 0, len(cards.WeekCards)), cards.WeekCards...)
	cloned.FiveHourCards = append(make([]ZhipuResetCard, 0, len(cards.FiveHourCards)), cards.FiveHourCards...)
	return &cloned
}

func zhipuResetRefreshErrorText(failure *zhipuResetFailure, err error) string {
	if err != nil {
		return err.Error()
	}
	if failure != nil {
		return failure.Code + ": " + failure.Message
	}
	return ""
}

func normalizeZhipuResetType(raw string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "", ZhipuResetTypeWeek:
		return ZhipuResetTypeWeek, nil
	case ZhipuResetTypeFiveHour:
		return ZhipuResetTypeFiveHour, nil
	default:
		return "", infraerrors.New(http.StatusBadRequest, ZhipuResetErrInvalidType, `reset_type must be "WEEK" or "FIVE_HOUR"`)
	}
}

func zhipuResetWindow(resetType string) string {
	if resetType == ZhipuResetTypeFiveHour {
		return "5h"
	}
	return "weekly"
}

func isZhipuOfficialChinaBaseURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.User != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "bigmodel.cn" || strings.HasSuffix(host, ".bigmodel.cn")
}

func validateZhipuConfiguredURLs(account *Account) error {
	check := func(raw string) error {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || isZhipuOfficialChinaBaseURL(trimmed) {
			return nil
		}
		lower := strings.ToLower(trimmed)
		if strings.Contains(lower, "z.ai") || strings.Contains(lower, "bigmodel.cn") {
			return infraerrors.New(http.StatusBadRequest, ZhipuResetErrRegionUnsupported, "reset cards are only supported for zhipu accounts on open.bigmodel.cn")
		}
		return infraerrors.New(http.StatusBadRequest, ZhipuResetErrUnsupported, "reset cards are only supported for zhipu GLM coding plan accounts")
	}
	if err := check(account.GetCredential("base_url")); err != nil {
		return err
	}
	if err := check(account.GetAnthropicProtocolBaseURL()); err != nil {
		return err
	}
	if baseURLs, ok := account.Credentials["api_base_urls"].(map[string]any); ok {
		for _, raw := range baseURLs {
			if urlStr, ok := raw.(string); ok {
				if err := check(urlStr); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// validateZhipuResetAccount enforces Zhipu Coding Plan on open.bigmodel.cn.
// Both personal and team plans are permitted.
func validateZhipuResetAccount(account *Account) error {
	if err := validateCodingPlanAccount(account); err != nil {
		return err
	}
	if account.Platform != PlatformZhipu || account.GetCodingPlanProvider() != PlatformZhipu {
		return infraerrors.New(http.StatusBadRequest, ZhipuResetErrUnsupported, "reset cards are only supported for zhipu GLM coding plan accounts")
	}
	if err := validateZhipuConfiguredURLs(account); err != nil {
		return err
	}
	if !isZhipuOfficialChinaBaseURL(account.GetOpenAIBaseURL()) {
		return infraerrors.New(http.StatusBadRequest, ZhipuResetErrRegionUnsupported, "reset cards are only supported for zhipu accounts on open.bigmodel.cn")
	}
	return nil
}

// RefreshUsageAfterReset runs a forced quota probe on its own singleflight key so it
// cannot coalesce with an in-flight probe started before the card was redeemed.
func (s *CNProviderQuotaService) RefreshUsageAfterReset(ctx context.Context, accountID int64) (*CNProviderQuotaProbeResult, error) {
	if s == nil || s.accountRepo == nil || s.httpUpstream == nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "CN_QUOTA_NOT_CONFIGURED", "cn provider quota service is not configured")
	}
	account, err := s.loadCodingPlanAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	key := "cn_quota_post_reset:" + strconv.FormatInt(account.ID, 10) + ":" + strconv.FormatUint(s.zhipuRedemptionGeneration(account.ID), 10)
	resultCh := s.flight.DoChan(key, func() (any, error) {
		probeCtx, cancel := context.WithTimeout(context.Background(), cnQuotaUpstreamTimeout+5*time.Second)
		defer cancel()
		return s.queryUsageForAccount(probeCtx, account)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case flightResult := <-resultCh:
		if flightResult.Err != nil {
			return nil, flightResult.Err
		}
		result, ok := flightResult.Val.(*CNProviderQuotaProbeResult)
		if !ok || result == nil {
			return nil, infraerrors.New(http.StatusInternalServerError, "CN_QUOTA_PROBE_RESULT_INVALID", "invalid cn provider quota probe result")
		}
		cloned := *result
		return &cloned, nil
	}
}

type zhipuResetPostProcessResult struct {
	AccountStateRecovered bool
	Probe                 *CNProviderQuotaProbeResult
	WarningCode           string
}

// runZhipuResetCardPostProcess runs post-redemption steps in fixed order:
//  1. Refresh and persist the quota snapshot before recovering state so incoming
//     requests cannot pause the account again from a stale high-usage snapshot.
//  2. Recover runtime account state (clearing cooldown and temp-unschedulable flags).
//
// A quota refresh failure does not block recovery.
func runZhipuResetCardPostProcess(
	ctx context.Context,
	accountID int64,
	refresher zhipuResetUsageRefresher,
	recoverer ZhipuResetAccountRecoverer,
) zhipuResetPostProcessResult {
	result := zhipuResetPostProcessResult{}

	quotaWarning := ""
	probe, err := refresher.RefreshUsageAfterReset(ctx, accountID)
	switch {
	case err != nil || probe == nil:
		slog.Warn("zhipu_reset_quota_refresh_failed", "account_id", accountID, "error_code", infraerrors.Reason(err), "error", err)
		quotaWarning = ZhipuResetWarningQuotaRefreshFailed
	default:
		result.Probe = probe
		if !probe.Success || !probe.Persisted {
			quotaWarning = ZhipuResetWarningQuotaRefreshFailed
		}
	}

	if recoverer == nil {
		result.WarningCode = ZhipuResetWarningAccountRecoveryFailed
		return result
	}
	if _, err := recoverer.RecoverAccountState(ctx, accountID, AccountRecoveryOptions{}); err != nil {
		slog.Warn("zhipu_reset_account_recovery_failed", "account_id", accountID, "error_code", infraerrors.Reason(err), "error", err)
		result.WarningCode = ZhipuResetWarningAccountRecoveryFailed
		return result
	}
	result.AccountStateRecovered = true
	result.WarningCode = quotaWarning
	return result
}
