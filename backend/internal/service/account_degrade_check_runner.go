package service

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// ErrDegradeCheckRunnerUnavailable 在自动检测调度器不可用时返回。
var ErrDegradeCheckRunnerUnavailable = infraerrors.ServiceUnavailable(
	"DEGRADE_CHECK_RUNNER_UNAVAILABLE", "automatic degrade check runner is unavailable",
)

const (
	// degradeCheckAutoCycleInterval 是调度器的心跳间隔；是否到期由每账号的下次运行时间决定。
	degradeCheckAutoCycleInterval = time.Minute
	// degradeCheckAutoMaxPerCycle 限制单个心跳最多检测的账号数，避免一次性打爆上游。
	degradeCheckAutoMaxPerCycle = 5
	// degradeCheckAutoAccountTimeout 单个账号一轮检测的总时限（3 条样本并行，每条最长 120s）。
	degradeCheckAutoAccountTimeout = 6 * time.Minute
	// degradeCheckAutoMarkTimeout 写标记与停调度的时限。
	degradeCheckAutoMarkTimeout = 30 * time.Second
)

// AccountDegradeCheckRunnerService 按全局配置周期性对账号执行降智检测。
//
// 规则（与手动检测保持一致）：
//   - 只检测支持降智检测的账号（API Key / 上游透传 / OpenAI OAuth），且跳过已标记疑似降智的账号；
//   - 判定为疑似降智时写 extra 标记并停调度，只能手动解除；
//   - 每账号的下次运行时间只保存在内存里，进程重启后重新排期。
type AccountDegradeCheckRunnerService struct {
	accountRepo    AccountRepository
	degradeCheck   *AccountDegradeCheckService
	settingService *SettingService

	parentCtx    context.Context
	parentCancel context.CancelFunc
	wg           sync.WaitGroup
	mu           sync.Mutex
	started      bool
	stopped      bool
	cycleMu      sync.Mutex
	nextRunMu    sync.Mutex
	nextRun      map[int64]time.Time
	now          func() time.Time
}

func NewAccountDegradeCheckRunnerService(
	accountRepo AccountRepository,
	degradeCheck *AccountDegradeCheckService,
	settingService *SettingService,
) *AccountDegradeCheckRunnerService {
	ctx, cancel := context.WithCancel(context.Background())
	return &AccountDegradeCheckRunnerService{
		accountRepo:    accountRepo,
		degradeCheck:   degradeCheck,
		settingService: settingService,
		parentCtx:      ctx,
		parentCancel:   cancel,
		nextRun:        make(map[int64]time.Time),
		now:            time.Now,
	}
}

// ProvideAccountDegradeCheckRunnerService 创建并启动进程级自动检测调度器。
func ProvideAccountDegradeCheckRunnerService(
	accountRepo AccountRepository,
	degradeCheck *AccountDegradeCheckService,
	settingService *SettingService,
) *AccountDegradeCheckRunnerService {
	svc := NewAccountDegradeCheckRunnerService(accountRepo, degradeCheck, settingService)
	svc.Start()
	return svc
}

func (s *AccountDegradeCheckRunnerService) Start() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.started || s.stopped {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.wg.Add(1)
	s.mu.Unlock()
	logger.LegacyPrintf("service.degrade_check_runner", "[DegradeCheckRunner] started (tick=every minute)")
	go s.runLoop()
}

func (s *AccountDegradeCheckRunnerService) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.parentCancel()
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *AccountDegradeCheckRunnerService) runLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(degradeCheckAutoCycleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.parentCtx.Done():
			return
		case <-ticker.C:
			if err := s.RunDue(s.parentCtx); err != nil {
				logger.LegacyPrintf("service.degrade_check_runner", "run_due_failed: err=%v", err)
			}
		}
	}
}

func (s *AccountDegradeCheckRunnerService) getSettings(ctx context.Context) (*DegradeCheckAutoSettings, error) {
	if s == nil || s.settingService == nil {
		return defaultDegradeCheckAutoSettings(), nil
	}
	return s.settingService.GetDegradeCheckAutoSettings(ctx)
}

func (s *AccountDegradeCheckRunnerService) GetSettings(ctx context.Context) (*DegradeCheckAutoSettings, error) {
	return s.getSettings(ctx)
}

func (s *AccountDegradeCheckRunnerService) UpdateSettings(ctx context.Context, settings *DegradeCheckAutoSettings) error {
	if s == nil || s.settingService == nil {
		return ErrDegradeCheckRunnerUnavailable
	}
	return s.settingService.SetDegradeCheckAutoSettings(ctx, settings)
}

func (s *AccountDegradeCheckRunnerService) nextRunAt(accountID int64) (time.Time, bool) {
	s.nextRunMu.Lock()
	defer s.nextRunMu.Unlock()
	next, ok := s.nextRun[accountID]
	return next, ok
}

func (s *AccountDegradeCheckRunnerService) setNextRun(accountID int64, at time.Time) {
	s.nextRunMu.Lock()
	defer s.nextRunMu.Unlock()
	s.nextRun[accountID] = at
}

// RunDue 执行一个心跳内到期的账号检测。
func (s *AccountDegradeCheckRunnerService) RunDue(ctx context.Context) error {
	if s == nil || s.accountRepo == nil || s.degradeCheck == nil {
		return nil
	}
	s.cycleMu.Lock()
	defer s.cycleMu.Unlock()

	settings, err := s.getSettings(ctx)
	if err != nil {
		return err
	}
	if !settings.Enabled || strings.TrimSpace(settings.Model) == "" {
		return nil
	}

	accounts, err := s.accountRepo.ListActive(ctx)
	if err != nil {
		return err
	}

	now := s.now()
	due := make([]Account, 0, len(accounts))
	skipped := 0
	for i := range accounts {
		account := accounts[i]
		if !SupportsDegradeCheck(&account) || IsDegradeSuspectAccount(&account) {
			skipped++
			continue
		}
		if next, ok := s.nextRunAt(account.ID); ok && now.Before(next) {
			continue
		}
		due = append(due, account)
	}
	if len(due) == 0 {
		return nil
	}
	sort.SliceStable(due, func(i, j int) bool { return due[i].ID < due[j].ID })
	if len(due) > degradeCheckAutoMaxPerCycle {
		due = due[:degradeCheckAutoMaxPerCycle]
	}
	slog.Info("degrade_check_auto_cycle",
		"active_accounts", len(accounts),
		"skipped", skipped,
		"due", len(due),
		"model", settings.Model,
	)

	interval := time.Duration(settings.IntervalMinutes) * time.Minute
	for i := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		account := due[i]
		// 无论成功与否都排到下一个周期，避免失败账号在每个心跳里被反复重试。
		s.setNextRun(account.ID, s.now().Add(interval))
		s.runAccount(ctx, account, settings.Model)
	}
	return nil
}

func (s *AccountDegradeCheckRunnerService) runAccount(ctx context.Context, account Account, model string) {
	runCtx, cancel := context.WithTimeout(ctx, degradeCheckAutoAccountTimeout)
	defer cancel()

	result, err := s.degradeCheck.Check(runCtx, &account, DegradeCheckRequest{Model: model, Count: 3})
	if err != nil {
		slog.Warn("degrade_check_auto_failed", "account_id", account.ID, "model", model, "error", err)
		return
	}
	if !result.DegradeSuspect {
		slog.Info("degrade_check_auto_ok", "account_id", account.ID, "model", model, "prediction", result.Prediction)
		return
	}

	markCtx, markCancel := context.WithTimeout(ctx, degradeCheckAutoMarkTimeout)
	defer markCancel()
	if err := s.markSuspect(markCtx, &account, result); err != nil {
		slog.Error("degrade_check_auto_mark_failed", "account_id", account.ID, "error", err)
		return
	}
	slog.Warn("degrade_check_auto_suspect",
		"account_id", account.ID,
		"requested_model", result.EffectiveModel,
		"prediction", result.Prediction,
	)
}

func (s *AccountDegradeCheckRunnerService) markSuspect(ctx context.Context, account *Account, result *DegradeCheckResult) error {
	if err := s.accountRepo.UpdateExtra(ctx, account.ID, map[string]any{
		DegradeCheckSuspectExtraKey: BuildDegradeSuspectMarker(account, result),
	}); err != nil {
		return err
	}
	if account.Schedulable {
		if err := s.accountRepo.SetSchedulable(ctx, account.ID, false); err != nil {
			return err
		}
	}
	return nil
}
