package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
)

const (
	// ModelMappingAutoExtendExtraKey is the per-account opt-in flag in extra.
	ModelMappingAutoExtendExtraKey = "model_mapping_auto_extend"
	// ModelMappingAutoExtendStateExtraKey holds the job's bookkeeping in extra:
	// when the account was last checked, what was added, and per-model backoff.
	ModelMappingAutoExtendStateExtraKey = "model_mapping_auto_extend_state"

	modelMappingAutoExtendLeaderLockKey = "model_mapping:auto_extend:leader"
	modelMappingAutoExtendMaxTick       = time.Hour
	modelMappingAutoExtendStartDelay    = 2 * time.Minute
	modelMappingAutoExtendErrorMaxLen   = 300
)

// ModelMappingEntryAdder merges entries into an account's model_mapping without
// touching any other credential key. Implemented by the account repository.
type ModelMappingEntryAdder interface {
	AddModelMappingEntries(ctx context.Context, id int64, entries map[string]string) (bool, error)
}

// modelMappingAutoExtendProber is the subset of AccountTestService the job uses.
type modelMappingAutoExtendProber interface {
	SyncUpstreamModelCatalog(ctx context.Context, account *Account) (*UpstreamModelCatalog, error)
	RunTestBackground(ctx context.Context, accountID int64, modelID string) (*ScheduledTestResult, error)
}

// ModelMappingAutoExtendState is stored in extra under
// ModelMappingAutoExtendStateExtraKey.
type ModelMappingAutoExtendState struct {
	CheckedAt *time.Time                                  `json:"checked_at,omitempty"`
	LastAdded []string                                    `json:"last_added,omitempty"`
	AddedAt   *time.Time                                  `json:"added_at,omitempty"`
	Models    map[string]ModelMappingAutoExtendModelState `json:"models,omitempty"`
}

// ModelMappingAutoExtendModelState records a failed probe and when to retry.
type ModelMappingAutoExtendModelState struct {
	RetryAfter time.Time `json:"retry_after"`
	Error      string    `json:"error,omitempty"`
}

// ModelMappingAutoExtendService keeps whitelist-mode accounts in step with new
// upstream models. For every opted-in account it collects candidate models (the
// account's live upstream catalog, plus identity mappings already present on
// other accounts of the same platform and type), probes each missing candidate
// on that account, and adds an identity mapping only when the probe succeeds.
//
// The upstream catalog alone is not trusted: it lists models an account cannot
// serve (per-account rollout, plan gating) and omits models it can serve.
//
// Probes use AccountTestService.RunTestBackground, which, unlike the admin
// "test" endpoint, does not call RecoverAccountState. A background probe must
// never clear an account's legitimate rate limits or model cooldowns.
type ModelMappingAutoExtendService struct {
	accountRepo AccountRepository
	writer      ModelMappingEntryAdder
	prober      modelMappingAutoExtendProber
	cfg         config.ModelMappingAutoExtendConfig

	lockCache  LeaderLockCache
	db         *sql.DB
	instanceID string
	now        func() time.Time

	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// NewModelMappingAutoExtendService creates the service. writer may be nil, in
// which case the service never starts.
func NewModelMappingAutoExtendService(
	accountRepo AccountRepository,
	writer ModelMappingEntryAdder,
	prober modelMappingAutoExtendProber,
	cfg config.ModelMappingAutoExtendConfig,
) *ModelMappingAutoExtendService {
	return &ModelMappingAutoExtendService{
		accountRepo: accountRepo,
		writer:      writer,
		prober:      prober,
		cfg:         cfg,
		instanceID:  uuid.NewString(),
		now:         time.Now,
		stopCh:      make(chan struct{}),
	}
}

// SetLeaderLock injects the cross-instance lock so only one instance probes.
func (s *ModelMappingAutoExtendService) SetLeaderLock(lockCache LeaderLockCache, db *sql.DB) {
	if s == nil {
		return
	}
	s.lockCache = lockCache
	s.db = db
}

func (s *ModelMappingAutoExtendService) interval() time.Duration {
	if s.cfg.IntervalMinutes <= 0 {
		return 24 * time.Hour
	}
	return time.Duration(s.cfg.IntervalMinutes) * time.Minute
}

// Start runs the job in the background. Ticks are at most hourly; an account is
// only re-checked once its own interval has elapsed, so restarts and short
// ticks never re-probe an account early.
func (s *ModelMappingAutoExtendService) Start() {
	if s == nil || !s.cfg.Enabled || s.accountRepo == nil || s.writer == nil || s.prober == nil {
		return
	}
	tick := s.interval()
	if tick > modelMappingAutoExtendMaxTick {
		tick = modelMappingAutoExtendMaxTick
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		select {
		case <-time.After(modelMappingAutoExtendStartDelay):
		case <-s.stopCh:
			return
		}
		ticker := time.NewTicker(tick)
		defer ticker.Stop()
		s.runOnce()
		for {
			select {
			case <-ticker.C:
				s.runOnce()
			case <-s.stopCh:
				return
			}
		}
	}()
}

// Stop stops the background loop and waits for an in-flight run.
func (s *ModelMappingAutoExtendService) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.wg.Wait()
}

func (s *ModelMappingAutoExtendService) probeTimeout() time.Duration {
	if s.cfg.ProbeTimeoutSeconds <= 0 {
		return 2 * time.Minute
	}
	return time.Duration(s.cfg.ProbeTimeoutSeconds) * time.Second
}

func (s *ModelMappingAutoExtendService) maxProbes() int {
	if s.cfg.MaxProbesPerRun <= 0 {
		return 50
	}
	return s.cfg.MaxProbesPerRun
}

func (s *ModelMappingAutoExtendService) runOnce() {
	budget := time.Duration(s.maxProbes())*s.probeTimeout() + 10*time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()

	release, ok := tryAcquireSingletonLeaderLock(ctx, s.lockCache, s.db, modelMappingAutoExtendLeaderLockKey, s.instanceID, budget)
	if !ok {
		return
	}
	defer release()

	summary := s.RunOnce(ctx)
	if summary.Probes > 0 || summary.Added > 0 {
		logger.LegacyPrintf("service.model_mapping_auto_extend",
			"[ModelMappingAutoExtend] accounts=%d probes=%d added=%d", summary.Accounts, summary.Probes, summary.Added)
	}
}

// ModelMappingAutoExtendSummary reports one run.
type ModelMappingAutoExtendSummary struct {
	Accounts int
	Probes   int
	Added    int
}

// RunOnce performs a single pass. Exported for tests and manual triggering.
func (s *ModelMappingAutoExtendService) RunOnce(ctx context.Context) ModelMappingAutoExtendSummary {
	var summary ModelMappingAutoExtendSummary
	accounts, err := s.accountRepo.ListSchedulable(ctx)
	if err != nil {
		logger.LegacyPrintf("service.model_mapping_auto_extend", "[ModelMappingAutoExtend] list accounts failed: %v", err)
		return summary
	}

	now := s.now()
	peers := modelMappingAutoExtendPeerModels(accounts)
	probesLeft := s.maxProbes()

	for i := range accounts {
		account := &accounts[i]
		if probesLeft <= 0 || ctx.Err() != nil {
			break
		}
		state := modelMappingAutoExtendStateOf(account)
		if !modelMappingAutoExtendEligible(account) || !modelMappingAutoExtendDue(state, now, s.interval()) {
			continue
		}
		summary.Accounts++

		candidates := s.candidates(ctx, account, peers[modelMappingAutoExtendPeerKey(account)], state, now)
		added := make(map[string]string)
		complete := true
		for _, model := range candidates {
			if probesLeft <= 0 || ctx.Err() != nil {
				complete = false
				break
			}
			probesLeft--
			summary.Probes++
			ok, errMsg := s.probe(ctx, account.ID, model)
			if ok {
				added[model] = model
				delete(state.Models, model)
				continue
			}
			if state.Models == nil {
				state.Models = make(map[string]ModelMappingAutoExtendModelState)
			}
			state.Models[model] = ModelMappingAutoExtendModelState{
				RetryAfter: now.Add(s.backoffFor(errMsg)),
				Error:      truncateModelMappingAutoExtendError(errMsg),
			}
		}

		if len(added) > 0 {
			applied, err := s.writer.AddModelMappingEntries(ctx, account.ID, added)
			switch {
			case err != nil:
				logger.LegacyPrintf("service.model_mapping_auto_extend", "[ModelMappingAutoExtend] account=%d write mapping failed: %v", account.ID, err)
				continue // keep the old state so the next run retries
			case !applied:
				logger.LegacyPrintf("service.model_mapping_auto_extend", "[ModelMappingAutoExtend] account=%d skipped: no longer in whitelist mode", account.ID)
			default:
				names := sortedModelMappingKeys(added)
				state.LastAdded = names
				addedAt := now
				state.AddedAt = &addedAt
				summary.Added += len(names)
				logger.LegacyPrintf("service.model_mapping_auto_extend", "[ModelMappingAutoExtend] account=%d added %v", account.ID, names)
			}
		}
		if complete {
			checkedAt := now
			state.CheckedAt = &checkedAt
		}
		state.pruneExpired(now)
		if err := s.accountRepo.UpdateExtra(ctx, account.ID, map[string]any{
			ModelMappingAutoExtendStateExtraKey: state.toExtraValue(),
		}); err != nil {
			logger.LegacyPrintf("service.model_mapping_auto_extend", "[ModelMappingAutoExtend] account=%d save state failed: %v", account.ID, err)
		}
	}
	return summary
}

func (s *ModelMappingAutoExtendService) candidates(
	ctx context.Context,
	account *Account,
	peerModels []string,
	state ModelMappingAutoExtendState,
	now time.Time,
) []string {
	seen := make(map[string]struct{})
	for _, model := range peerModels {
		seen[model] = struct{}{}
	}
	catalog, err := s.prober.SyncUpstreamModelCatalog(ctx, account)
	if err != nil {
		logger.LegacyPrintf("service.model_mapping_auto_extend", "[ModelMappingAutoExtend] account=%d upstream catalog failed: %v", account.ID, err)
	} else if catalog != nil {
		for _, model := range catalog.Models {
			seen[strings.TrimSpace(model)] = struct{}{}
		}
	}

	mapping := account.GetModelMapping()
	out := make([]string, 0, len(seen))
	for model := range seen {
		if model == "" || strings.Contains(model, "*") {
			continue
		}
		if mappingSupportsRequestedModel(mapping, model) {
			continue
		}
		if s.excluded(model) {
			continue
		}
		if account.IsOpenAIOAuth() && !isOpenAIOAuthServableModel(model) {
			continue
		}
		if st, ok := state.Models[model]; ok && now.Before(st.RetryAfter) {
			continue
		}
		out = append(out, model)
	}
	sort.Strings(out)
	return out
}

func (s *ModelMappingAutoExtendService) excluded(model string) bool {
	for _, pattern := range s.cfg.ExcludeModels {
		if pattern = strings.TrimSpace(pattern); pattern != "" && matchModelPattern(pattern, model) {
			return true
		}
	}
	return false
}

func (s *ModelMappingAutoExtendService) probe(ctx context.Context, accountID int64, model string) (bool, string) {
	probeCtx, cancel := context.WithTimeout(ctx, s.probeTimeout())
	defer cancel()
	result, err := s.prober.RunTestBackground(probeCtx, accountID, model)
	if err != nil {
		return false, err.Error()
	}
	if result == nil {
		return false, "empty probe result"
	}
	if result.Status == "success" {
		return true, ""
	}
	return false, result.ErrorMessage
}

var modelMappingAutoExtendStatusPattern = regexp.MustCompile(`(?:API returned|status(?: code)?:?)\s*(\d{3})`)

// backoffFor returns the long backoff when the upstream rejected the model for
// this account (400/404), and the short one for anything that may clear on its
// own (429, 5xx, timeouts).
func (s *ModelMappingAutoExtendService) backoffFor(errMsg string) time.Duration {
	rejected := time.Duration(s.cfg.RejectedBackoffHours) * time.Hour
	if rejected <= 0 {
		rejected = 14 * 24 * time.Hour
	}
	failed := time.Duration(s.cfg.FailedBackoffHours) * time.Hour
	if failed <= 0 {
		failed = 12 * time.Hour
	}
	if m := modelMappingAutoExtendStatusPattern.FindStringSubmatch(errMsg); m != nil {
		if code, _ := strconv.Atoi(m[1]); code == 400 || code == 404 {
			return rejected
		}
	}
	return failed
}

// modelMappingAutoExtendEligible reports whether the job may touch the account.
// Only opted-in, currently schedulable accounts whose stored model_mapping is a
// non-empty whitelist qualify. Passthrough OpenAI accounts ignore the mapping
// for admission, and ollama_cloud uses its own allowlist.
func modelMappingAutoExtendEligible(account *Account) bool {
	if account == nil || !modelMappingAutoExtendOptedIn(account) || !account.IsSchedulable() {
		return false
	}
	if account.IsOllamaCloud() {
		return false
	}
	if account.Platform == PlatformOpenAI && account.IsOpenAIPassthroughEnabled() {
		return false
	}
	raw, _ := account.Credentials["model_mapping"].(map[string]any)
	return len(raw) > 0
}

func modelMappingAutoExtendOptedIn(account *Account) bool {
	if account == nil || account.Extra == nil {
		return false
	}
	switch v := account.Extra[ModelMappingAutoExtendExtraKey].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	}
	return false
}

func modelMappingAutoExtendDue(state ModelMappingAutoExtendState, now time.Time, interval time.Duration) bool {
	return state.CheckedAt == nil || !now.Before(state.CheckedAt.Add(interval))
}

func modelMappingAutoExtendPeerKey(account *Account) string {
	return account.Platform + "/" + account.Type
}

// modelMappingAutoExtendPeerModels collects identity mappings (m -> m) per
// platform/type. A model that an admin, or this job, already mapped on one
// account is a strong candidate for the others, even when their upstream
// catalog does not list it.
func modelMappingAutoExtendPeerModels(accounts []Account) map[string][]string {
	sets := make(map[string]map[string]struct{})
	for i := range accounts {
		raw, _ := accounts[i].Credentials["model_mapping"].(map[string]any)
		for from, to := range raw {
			target, _ := to.(string)
			if from == "" || from != target || strings.Contains(from, "*") {
				continue
			}
			key := modelMappingAutoExtendPeerKey(&accounts[i])
			if sets[key] == nil {
				sets[key] = make(map[string]struct{})
			}
			sets[key][from] = struct{}{}
		}
	}
	out := make(map[string][]string, len(sets))
	for key, set := range sets {
		out[key] = sortedModelMappingKeys(set)
	}
	return out
}

func modelMappingAutoExtendStateOf(account *Account) ModelMappingAutoExtendState {
	var state ModelMappingAutoExtendState
	if account == nil || account.Extra == nil {
		return state
	}
	raw, ok := account.Extra[ModelMappingAutoExtendStateExtraKey]
	if !ok || raw == nil {
		return state
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return state
	}
	_ = json.Unmarshal(data, &state)
	return state
}

func (st *ModelMappingAutoExtendState) pruneExpired(now time.Time) {
	for model, entry := range st.Models {
		if !now.Before(entry.RetryAfter) {
			delete(st.Models, model)
		}
	}
}

func (st ModelMappingAutoExtendState) toExtraValue() map[string]any {
	data, err := json.Marshal(st)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return map[string]any{}
	}
	return out
}

func truncateModelMappingAutoExtendError(msg string) string {
	msg = strings.TrimSpace(msg)
	if len(msg) <= modelMappingAutoExtendErrorMaxLen {
		return msg
	}
	return msg[:modelMappingAutoExtendErrorMaxLen]
}

func sortedModelMappingKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
