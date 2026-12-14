package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"golang.org/x/sync/errgroup"
)

// ChannelMonitorRepository 渠道监控数据访问接口。
// 入参/返回的指针类型均使用 service 包的 ChannelMonitor 模型，
// repository 实现负责与 ent 模型互转，并保持 api_key_encrypted 字段为密文。
type ChannelMonitorRepository interface {
	// CRUD
	Create(ctx context.Context, m *ChannelMonitor) error
	GetByID(ctx context.Context, id int64) (*ChannelMonitor, error)
	Update(ctx context.Context, m *ChannelMonitor) error
	Delete(ctx context.Context, id int64) error
	List(ctx context.Context, params ChannelMonitorListParams) ([]*ChannelMonitor, int64, error)
	FindByDuplicateOperationID(ctx context.Context, operationID string) (*ChannelMonitor, error)

	// 调度器辅助
	ListEnabled(ctx context.Context) ([]*ChannelMonitor, error)
	MarkChecked(ctx context.Context, id int64, checkedAt time.Time) error
	InsertHistoryBatch(ctx context.Context, rows []*ChannelMonitorHistoryRow) error
	DeleteHistoryBefore(ctx context.Context, before time.Time) (int64, error)
	// DeleteHistoryByMonitor / DeleteRollupsByMonitor 清空**单个**监控的全部数据，
	// 供管理端"清除数据"使用（DeleteHistoryBefore / DeleteRollupsBefore 是按时间清全量）。
	DeleteHistoryByMonitor(ctx context.Context, monitorID int64) (int64, error)
	DeleteRollupsByMonitor(ctx context.Context, monitorID int64) (int64, error)

	// 历史记录
	ListHistory(ctx context.Context, monitorID int64, model string, limit int) ([]*ChannelMonitorHistoryEntry, error)

	// 用户视图聚合
	ListLatestPerModel(ctx context.Context, monitorID int64) ([]*ChannelMonitorLatest, error)
	ComputeAvailability(ctx context.Context, monitorID int64, windowDays int) ([]*ChannelMonitorAvailability, error)

	// 批量聚合（admin/user list 用，避免 N+1）
	ListLatestForMonitorIDs(ctx context.Context, ids []int64) (map[int64][]*ChannelMonitorLatest, error)
	ComputeAvailabilityForMonitors(ctx context.Context, ids []int64, windowDays int) (map[int64][]*ChannelMonitorAvailability, error)
	// ListRecentHistoryForMonitors 批量取多个 monitor 各自主模型（primaryModels[monitorID]）最近 perMonitorLimit 条历史。
	// 返回的 entry 已按 checked_at DESC 排序（最新在前），不含 message 字段。
	ListRecentHistoryForMonitors(ctx context.Context, ids []int64, primaryModels map[int64]string, perMonitorLimit int) (map[int64][]*ChannelMonitorHistoryEntry, error)

	// ---------- 平台大类 + 每模型探针 ----------

	// ListModelProbes 批量取多个渠道的专属探针，按 monitor_id 分组。
	// 返回的 ModelProbe.APIKey 是**密文**，解密由 service 负责。
	ListModelProbes(ctx context.Context, monitorIDs []int64) (map[int64][]ModelProbe, error)
	// ReplaceModelProbes 用 probes 整体替换某个渠道的专属探针（一个事务内先删后插）。
	// probes 里的 APIKey 必须是**密文**：加密由 service 负责，repo 只管存取。
	ReplaceModelProbes(ctx context.Context, monitorID int64, probes []ModelProbe) error
	// AggregateModelHealth 一次批量聚合多个渠道「每个模型」在窗口内的最近状态与探测次数。
	// 窗口起点由 repository 侧按 time.Now()-window 算；成功率等派生值由 service 算。
	AggregateModelHealth(ctx context.Context, monitorIDs []int64, window time.Duration) (map[int64][]ModelHealthAggregate, error)

	// ---------- 聚合维护（OpsCleanupService 调用） ----------

	// UpsertDailyRollupsFor 把 targetDate 当天的明细按 (monitor_id, model, bucket_date)
	// 聚合到 channel_monitor_daily_rollups。targetDate 会被截断到日期；
	// 用 ON CONFLICT DO UPDATE 实现幂等回填，返回 upsert 影响的行数。
	UpsertDailyRollupsFor(ctx context.Context, targetDate time.Time) (int64, error)
	// DeleteRollupsBefore 软删 bucket_date < beforeDate 的聚合行，返回删除行数。
	DeleteRollupsBefore(ctx context.Context, beforeDate time.Time) (int64, error)
	// LoadAggregationWatermark 读 watermark（id=1）。
	// 返回 nil 表示从未聚合过；watermark 表本身预期已存在单行（migration 110 写入）。
	LoadAggregationWatermark(ctx context.Context) (*time.Time, error)
	// UpdateAggregationWatermark 写 watermark（UPSERT 到 id=1）。
	UpdateAggregationWatermark(ctx context.Context, date time.Time) error
}

// channelMonitorRuntimeReader is the optional settings view used to gate V1
// active probes by channel_monitor_enabled + channel_monitor_mode.
type channelMonitorRuntimeReader interface {
	GetChannelMonitorRuntime(ctx context.Context) ChannelMonitorRuntime
}

// ChannelMonitorService 渠道监控管理服务。
type ChannelMonitorService struct {
	repo      ChannelMonitorRepository
	encryptor SecretEncryptor
	// settings is optional; when nil, RunCheck fails closed for active probes
	// (mode defaults to v2 / retired) so tests without settings never hit upstream.
	settings channelMonitorRuntimeReader
	// scheduler 由 wire 通过 SetScheduler 注入；CRUD 后调用对应钩子即时同步任务。
	// 测试或未注入场景下保持 nil，所有钩子调用变为 no-op。
	scheduler MonitorScheduler
	// quotaFetcher 由 wire 通过 SetQuotaFetcher 注入（accountUsage/CN 服务在本服务
	// 之后构造，构造参数注入会破坏既有依赖顺序）。nil 时 fail-closed：
	// 配额模式的检测产出「未配置」错误快照，Create/Update 关联账号直接报错。
	quotaFetcher *ChannelMonitorQuotaFetcher
	// usageRecorder 由 wire 通过 SetUsageRecorder 注入：给「直连上游」的探针补记
	// 使用记录（见 channel_monitor_usage.go）。nil 时全部变成空操作，探针照常跑。
	usageRecorder *ChannelMonitorUsageRecorder
	// errorRecorder 由 wire 通过 SetErrorRecorder 注入：把探针的**失败**补记进
	// ops_error_logs，使失败能在「错误请求」页被看到（见 channel_monitor_error_log.go）。
	// nil 时全部变成空操作，探针照常跑。
	errorRecorder *ChannelMonitorErrorRecorder
}

const maxChannelMonitorNameRunes = 100

// ChannelMonitorDuplicateOperationIDMetadataKey is stored in the existing
// extra_headers JSON column to avoid a schema migration. The colon makes it an
// invalid HTTP header name, and repository adapters remove it before exposing
// ExtraHeaders to the service layer.
const ChannelMonitorDuplicateOperationIDMetadataKey = "sub2api:duplicate_operation_id"

// NewChannelMonitorService 创建渠道监控服务实例。
func NewChannelMonitorService(repo ChannelMonitorRepository, encryptor SecretEncryptor) *ChannelMonitorService {
	return &ChannelMonitorService{repo: repo, encryptor: encryptor}
}

// SetRuntimeReader injects the settings reader used to gate active probes.
// Optional: when unset, active probes are treated as mode=v2 (retired).
func (s *ChannelMonitorService) SetRuntimeReader(r channelMonitorRuntimeReader) {
	if s == nil {
		return
	}
	s.settings = r
}

func (s *ChannelMonitorService) probeRuntime(ctx context.Context) ChannelMonitorRuntime {
	if s == nil || s.settings == nil {
		return ChannelMonitorRuntime{Enabled: true, Mode: ChannelMonitorModeV2}
	}
	return s.settings.GetChannelMonitorRuntime(ctx)
}

// ---------- CRUD ----------

// List 列表查询（支持 provider/enabled/search 过滤 + 分页）。
// 返回的 ChannelMonitor.APIKey 已解密为明文，handler 层负责脱敏。
func (s *ChannelMonitorService) List(ctx context.Context, params ChannelMonitorListParams) ([]*ChannelMonitor, int64, error) {
	if params.Page < 1 {
		params.Page = 1
	}
	if params.PageSize < 1 || params.PageSize > 200 {
		params.PageSize = 20
	}
	items, total, err := s.repo.List(ctx, params)
	if err != nil {
		return nil, 0, fmt.Errorf("list channel monitors: %w", err)
	}
	for _, it := range items {
		s.decryptInPlace(it)
	}
	// 专属探针一次批量带出（列表页几十条渠道，逐个查就是 N+1）。
	// 取失败只记日志、按「没有专属探针」展示，不影响渠道列表本身。
	s.attachModelProbes(ctx, items)
	return items, total, nil
}

// Get 查询单个监控（解密 API Key）。
func (s *ChannelMonitorService) Get(ctx context.Context, id int64) (*ChannelMonitor, error) {
	m, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	s.decryptInPlace(m)
	s.attachModelProbes(ctx, []*ChannelMonitor{m})
	return m, nil
}

// Create 创建监控（内部加密 api_key）。
func (s *ChannelMonitorService) Create(ctx context.Context, p ChannelMonitorCreateParams) (*ChannelMonitor, error) {
	if err := validateCreateParams(p); err != nil {
		return nil, err
	}
	if err := validateBodyModeForProtocol(p.Provider, p.APIMode, p.BodyOverrideMode, p.BodyOverride); err != nil {
		return nil, err
	}
	if err := validateExtraHeaders(p.ExtraHeaders); err != nil {
		return nil, err
	}
	if err := s.validateLinkedAccount(ctx, p.Provider, p.AccountID); err != nil {
		return nil, err
	}
	checkMode := defaultCheckMode(p.CheckMode)
	// 每模型探针先清洗再校验：要用「归一化之后的模型列表」去比，
	// 否则用户填了带空格的模型名会被误判成「模型不在这个渠道里」。
	probes := normalizeModelProbes(p.ModelProbes)
	if err := validateModelProbes(p.Provider,
		normalizeMonitorPrimaryModel(p.Provider, checkMode, p.PrimaryModel),
		normalizeModels(p.ExtraModels), probes); err != nil {
		return nil, err
	}
	encrypted, err := s.encryptor.Encrypt(p.APIKey)
	if err != nil {
		return nil, fmt.Errorf("encrypt api key: %w", err)
	}
	encryptedProbes, err := s.encryptModelProbes(probes)
	if err != nil {
		return nil, err
	}
	m := &ChannelMonitor{
		Name:     strings.TrimSpace(p.Name),
		Provider: p.Provider,
		// 平台留空按 provider 走（与迁移 257 回填口径一致）。
		Platform:         defaultPlatformForProvider(p.Provider, p.Platform),
		APIMode:          defaultAPIMode(p.APIMode),
		Endpoint:         normalizeEndpoint(p.Endpoint),
		APIKey:           encrypted, // 注意：传入 repository 时该字段为密文
		PrimaryModel:     normalizeMonitorPrimaryModel(p.Provider, checkMode, p.PrimaryModel),
		ExtraModels:      normalizeModels(p.ExtraModels),
		GroupName:        strings.TrimSpace(p.GroupName),
		SortOrder:        normalizeSortOrder(p.SortOrder),
		Enabled:          p.Enabled,
		IntervalSeconds:  p.IntervalSeconds,
		JitterSeconds:    p.JitterSeconds,
		CreatedBy:        p.CreatedBy,
		TemplateID:       p.TemplateID,
		ExtraHeaders:     emptyHeadersIfNil(p.ExtraHeaders),
		BodyOverrideMode: defaultBodyMode(p.BodyOverrideMode),
		BodyOverride:     p.BodyOverride,
		CheckMode:        checkMode,
		AccountID:        cloneInt64Pointer(p.AccountID),
		GroupID:          normalizeMonitorGroupID(p.GroupID),
		// 探针表挂在渠道 ID 上，只能等 Create 拿到自增 ID 之后再写。
		ModelProbes: encryptedProbes,
	}
	// 广场健康度白名单：与更新走同一个裁剪函数，保证「创建」和「编辑」口径一致。
	m.PlazaHealthModels = normalizePlazaHealthModels(p.PlazaHealthModels, m)
	if err := s.repo.Create(ctx, m); err != nil {
		return nil, fmt.Errorf("create channel monitor: %w", err)
	}
	// 探针写失败时把刚建好的渠道删掉再报错：宁可让用户重试一次，
	// 也不要在库里留一条「渠道建好了但探针全丢」的半成品。
	if len(encryptedProbes) > 0 {
		if err := s.repo.ReplaceModelProbes(ctx, m.ID, encryptedProbes); err != nil {
			if delErr := s.repo.Delete(ctx, m.ID); delErr != nil {
				slog.Error("channel_monitor: rollback create after model probes failure failed",
					"monitor_id", m.ID, "error", delErr)
			}
			return nil, fmt.Errorf("create channel monitor model probes: %w", err)
		}
	}
	// 交给 handler 的探针必须是明文：handler 只拿它做脱敏，绝不原样序列化。
	m.ModelProbes = probes
	// 不再调 s.Get 重走解密链：已知刚加密的明文，直接构造响应。
	// 这样可避免 SecretEncryptor 解密失败时 APIKey 被静默清空的问题（见 Fix 4）。
	m.APIKey = strings.TrimSpace(p.APIKey)
	if s.scheduler != nil {
		s.scheduler.Schedule(m)
	}
	return m, nil
}

// Duplicate creates an independent, disabled copy of an existing monitor.
// The API key stays server-side: it is decrypted only long enough to encrypt a
// fresh ciphertext for the new row. Runtime state and history are not copied.
func (s *ChannelMonitorService) Duplicate(
	ctx context.Context,
	id, createdBy int64,
	actorScope, operationKey string,
) (*ChannelMonitor, error) {
	operationID := duplicateChannelMonitorOperationID(id, actorScope, operationKey)
	existing, err := s.RecoverDuplicate(ctx, id, actorScope, operationKey)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return existing, nil
	}

	source, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}

	plainAPIKey, err := s.decryptAPIKeyForDuplicate(source)
	if err != nil {
		return nil, err
	}
	encryptedAPIKey, err := s.encryptor.Encrypt(plainAPIKey)
	if err != nil {
		return nil, fmt.Errorf("encrypt duplicate channel monitor api key: %w", err)
	}
	bodyOverride, err := cloneChannelMonitorJSONMap(source.BodyOverride)
	if err != nil {
		return nil, fmt.Errorf("clone duplicate channel monitor body override: %w", err)
	}

	duplicate := &ChannelMonitor{
		Name:                 duplicateChannelMonitorName(source.Name),
		Provider:             source.Provider,
		APIMode:              source.APIMode,
		Endpoint:             source.Endpoint,
		APIKey:               encryptedAPIKey,
		PrimaryModel:         source.PrimaryModel,
		ExtraModels:          append([]string{}, source.ExtraModels...),
		GroupName:            source.GroupName,
		Enabled:              false,
		IntervalSeconds:      source.IntervalSeconds,
		JitterSeconds:        source.JitterSeconds,
		CreatedBy:            createdBy,
		TemplateID:           cloneInt64Pointer(source.TemplateID),
		ExtraHeaders:         cloneChannelMonitorHeaders(source.ExtraHeaders),
		BodyOverrideMode:     source.BodyOverrideMode,
		BodyOverride:         bodyOverride,
		CheckMode:            defaultCheckMode(source.CheckMode),
		AccountID:            cloneInt64Pointer(source.AccountID),
		GroupID:              cloneInt64Pointer(source.GroupID),
		DuplicateOperationID: operationID,
	}
	if err := s.repo.Create(ctx, duplicate); err != nil {
		return nil, fmt.Errorf("duplicate channel monitor: %w", err)
	}

	// Match Create/Update response semantics: repository receives ciphertext,
	// while handlers receive plaintext only so they can return the masked form.
	duplicate.APIKey = plainAPIKey
	return duplicate, nil
}

// RecoverDuplicate performs a read-only lookup for a duplicate that was
// already committed for the same actor, source monitor, and idempotency key.
// It deliberately never repeats the create side effect.
func (s *ChannelMonitorService) RecoverDuplicate(
	ctx context.Context,
	id int64,
	actorScope, operationKey string,
) (*ChannelMonitor, error) {
	operationID := duplicateChannelMonitorOperationID(id, actorScope, operationKey)
	if operationID == "" {
		return nil, nil
	}
	monitor, err := s.repo.FindByDuplicateOperationID(ctx, operationID)
	if err != nil {
		return nil, fmt.Errorf("find duplicate channel monitor operation: %w", err)
	}
	if monitor == nil {
		return nil, nil
	}
	s.decryptInPlace(monitor)
	return monitor, nil
}

func duplicateChannelMonitorOperationID(sourceID int64, actorScope, operationKey string) string {
	operationKey = strings.TrimSpace(operationKey)
	if operationKey == "" {
		return ""
	}
	actorScope = strings.TrimSpace(actorScope)
	if actorScope == "" {
		actorScope = "admin:0"
	}
	payload := "admin.channel_monitors.duplicate\x00" + actorScope + "\x00" + strconv.FormatInt(sourceID, 10) + "\x00" + operationKey
	digest := sha256.Sum256([]byte(payload))
	return fmt.Sprintf("%x", digest)
}

func (s *ChannelMonitorService) decryptAPIKeyForDuplicate(source *ChannelMonitor) (string, error) {
	if source == nil || strings.TrimSpace(source.APIKey) == "" {
		return "", ErrChannelMonitorAPIKeyDecryptFailed
	}
	plain, err := s.encryptor.Decrypt(source.APIKey)
	if err != nil {
		slog.Warn("channel_monitor: decrypt api key for duplicate failed",
			"monitor_id", source.ID, "error", err)
		return "", ErrChannelMonitorAPIKeyDecryptFailed
	}
	// quota 模式明文为空串是合法状态（api_key_encrypted 存的是加密空串）：
	// 重加密空串即可。若在此报错，克隆出的配额监控会被 runner 当作
	// 解密失败而 Unschedule，静默停摆。
	if strings.TrimSpace(plain) == "" {
		if monitorCheckModeUsesQuota(defaultCheckMode(source.CheckMode)) {
			return "", nil
		}
		slog.Warn("channel_monitor: decrypted api key for duplicate is empty",
			"monitor_id", source.ID)
		return "", ErrChannelMonitorAPIKeyDecryptFailed
	}
	return plain, nil
}

func duplicateChannelMonitorName(sourceName string) string {
	const suffix = " (Copy)"
	nameRunes := []rune(strings.TrimSpace(sourceName))
	maxBaseRunes := maxChannelMonitorNameRunes - len([]rune(suffix))
	if len(nameRunes) > maxBaseRunes {
		nameRunes = nameRunes[:maxBaseRunes]
	}
	return string(nameRunes) + suffix
}

func cloneInt64Pointer(value *int64) *int64 {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

// normalizeMonitorGroupID 把「未提供」与「<= 0」统一收敛成 nil（= 不绑定分组），
// 只有 > 0 才视为有效绑定。与 ChannelMonitorUpdateParams.GroupID 的三态约定一致：
// nil = 不更新（由调用方提前拦截）、> 0 = 绑定、<= 0 = 清空。
//
// 这里不做「分组是否存在」的校验：存在性由数据库外键保证
// （见 migration 249），而「分组是否已软删除」由读取侧过滤
// （deleted_at IS NULL AND status = 'active'），两层兜底比在 service 层
// 再引一个分组仓储更轻——后者会牵动 wire 装配，扩大改动面。
func normalizeMonitorGroupID(groupID *int64) *int64 {
	if groupID == nil || *groupID <= 0 {
		return nil
	}
	id := *groupID
	return &id
}

func cloneChannelMonitorHeaders(source map[string]string) map[string]string {
	if source == nil {
		return map[string]string{}
	}
	cloned := make(map[string]string, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}

func cloneChannelMonitorJSONMap(source map[string]any) (map[string]any, error) {
	if source == nil {
		return nil, nil
	}
	payload, err := json.Marshal(source)
	if err != nil {
		return nil, err
	}
	cloned := make(map[string]any, len(source))
	if err := json.Unmarshal(payload, &cloned); err != nil {
		return nil, err
	}
	return cloned, nil
}

// validateCreateParams 把 Create 入参的所有校验聚拢为一个函数，避免 Create 主体超过 30 行。
// 按 check_mode 分支：probe 沿用 endpoint+api_key 必填；quota 只需关联账号；
// quota_probe 两者皆需。
func validateCreateParams(p ChannelMonitorCreateParams) error {
	if err := validateProvider(p.Provider); err != nil {
		return err
	}
	checkMode := defaultCheckMode(p.CheckMode)
	if err := validateCheckMode(p.Provider, checkMode); err != nil {
		return err
	}
	if err := validateAPIMode(p.Provider, p.APIMode); err != nil {
		return err
	}
	if err := validateInterval(p.IntervalSeconds); err != nil {
		return err
	}
	if err := validateJitter(p.JitterSeconds, p.IntervalSeconds); err != nil {
		return err
	}
	usesQuota := monitorCheckModeUsesQuota(checkMode)
	// probe 分支（含 quota_probe 的探活部分）仍需 endpoint + api_key；
	// quota 模式 endpoint/api_key 留空，避免要求用户填无意义的占位值。
	if checkMode != MonitorCheckModeQuota {
		if err := validateEndpoint(p.Endpoint); err != nil {
			return err
		}
		if strings.TrimSpace(p.APIKey) == "" {
			return ErrChannelMonitorMissingAPIKey
		}
	}
	if usesQuota && (p.AccountID == nil || *p.AccountID <= 0) {
		return ErrChannelMonitorAccountRequired
	}
	if normalizeMonitorPrimaryModel(p.Provider, checkMode, p.PrimaryModel) == "" {
		return ErrChannelMonitorMissingPrimaryModel
	}
	return nil
}

// validateLinkedAccount 校验关联账号存在、平台与监控 provider 一致、且能充当
// 配额数据源（能力拦截，见 monitorAccountQuotaCapability）。
// fetcher 未注入时 fail-closed（拒绝创建配额监控，而不是创建后静默坏）。
func (s *ChannelMonitorService) validateLinkedAccount(ctx context.Context, provider string, accountID *int64) error {
	if accountID == nil || *accountID <= 0 {
		return nil
	}
	if s.quotaFetcher == nil {
		return ErrChannelMonitorAccountRequired
	}
	account, err := s.quotaFetcher.LoadAccount(ctx, *accountID)
	if err != nil || account == nil {
		return ErrChannelMonitorAccountRequired
	}
	if account.Platform != provider {
		return ErrChannelMonitorProviderIncompatible
	}
	return monitorAccountQuotaCapability(account)
}

// Update 更新监控。APIKey 字段：nil 或空字符串 = 不修改；非空 = 加密后覆盖。
func (s *ChannelMonitorService) Update(ctx context.Context, id int64, p ChannelMonitorUpdateParams) (*ChannelMonitor, error) {
	existing, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	// 「这次是不是把总开关从关打开了」——必须在 applyMonitorUpdate 之前记，之后就被覆盖了。
	enabledTurnedOn := p.Enabled != nil && *p.Enabled && !existing.Enabled
	if err := applyMonitorUpdate(existing, p); err != nil {
		return nil, err
	}

	newPlainAPIKey, apiKeyUpdated, err := s.applyAPIKeyUpdate(existing, p.APIKey)
	if err != nil {
		return nil, err
	}
	if err := s.validateProbeAPIKey(existing, newPlainAPIKey); err != nil {
		return nil, err
	}
	// 探针要在渠道字段（provider / primary_model / extra_models）都应用完之后再校验，
	// 否则「同一个请求里改模型 + 改探针」会被误判成模型不在渠道里。
	// 这一步只校验不落库，渠道本身也还没写，失败时不会留下半更新的数据。
	probesToSave := p.ModelProbes
	if probesToSave != nil {
		normalized := normalizeModelProbes(*probesToSave)
		if err := validateModelProbes(existing.Provider, existing.PrimaryModel, existing.ExtraModels, normalized); err != nil {
			return nil, err
		}
		probesToSave = &normalized
	}
	if p.Provider != nil || p.CheckMode != nil || p.AccountID != nil {
		if err := s.revalidateLinkedAccount(ctx, existing); err != nil {
			return nil, err
		}
	}

	// 广场健康度的模型白名单要在「渠道模型清单 + 每模型探针」都定稿之后再裁剪：
	// 同一次请求里可能既改模型、又改开关，先裁会把新加的模型误判成「不在渠道里」。
	if p.PlazaHealthModels != nil {
		existing.PlazaHealthModels = normalizePlazaHealthModels(*p.PlazaHealthModels, existing)
	}

	// 总开关从「关」变「开」时（2026-12-11 主人要求）：
	// 把**跟随渠道**的模型自动加进「启用」列表（专属探针的模型不自动加 —— 那是单独管的），
	// 然后立刻探一次，省得管理员还要等一个 interval。
	//
	// 为什么放后端：前端可能从别处（表格/批量操作）改这个开关，逻辑只能有一份。
	if enabledTurnedOn && p.PlazaHealthModels == nil {
		existing.PlazaHealthModels = autoEnableFollowChannelModels(existing)
	}

	if err := s.repo.Update(ctx, existing); err != nil {
		return nil, fmt.Errorf("update channel monitor: %w", err)
	}
	// nil = 这次更新不动探针；非 nil（含空切片）= 整体替换。
	if err := s.saveModelProbesForUpdate(ctx, existing, probesToSave); err != nil {
		return nil, fmt.Errorf("update channel monitor model probes: %w", err)
	}

	// 不再调 s.Get 重走解密链：避免二次解密带来的"密文被静默清空"风险（与 Create 一致）。
	if apiKeyUpdated {
		existing.APIKey = newPlainAPIKey
	} else {
		s.decryptInPlace(existing)
	}
	if s.scheduler != nil {
		// Schedule 内部根据 Enabled 自动选择 Unschedule 或重建任务，
		// IntervalSeconds 变化也会被自然吸收（旧 task 取消 + 新 task 用新 interval）。
		s.scheduler.Schedule(existing)
	}
	// 打开总开关时立刻探一轮（2026-12-11 主人要求：「打开之后…发一次探测」）。
	// 异步跑：一次探针可能 30 秒，不能让保存接口等它。
	if enabledTurnedOn {
		go func(id int64) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if _, err := s.RunCheck(ctx, id); err != nil {
				slog.Warn("channel_monitor: probe on enable failed", "monitor_id", id, "error", err)
			}
		}(existing.ID)
	}
	return existing, nil
}

// autoEnableFollowChannelModels 打开渠道总开关时要自动启用的模型清单（2026-12-11）。
//
// 规则（主人原话）：「总按钮打开之后里面的所有模型都自动打开，对于一些设置为专属的模型
// 则不用打开、同样也不会去探测；只有跟随渠道的模型才会去一同打开」。
//
// 所以 = 主模型 + 附加模型 − 配了专属探针的模型，并保留列表里已经有的（可能是管理员
// 之前单独打开过的），顺序按渠道的模型顺序，去重。
func autoEnableFollowChannelModels(m *ChannelMonitor) []string {
	if m == nil {
		return []string{}
	}
	custom := make(map[string]struct{}, len(m.ModelProbes))
	for _, p := range m.ModelProbes {
		custom[strings.TrimSpace(p.Model)] = struct{}{}
	}
	out := make([]string, 0, 2+len(m.ExtraModels))
	seen := make(map[string]struct{}, 2+len(m.ExtraModels))
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if _, ok := custom[name]; ok {
			return // 专属探针的模型不自动开
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	add(m.PrimaryModel)
	for _, name := range m.ExtraModels {
		add(name)
	}
	// 已经在列表里的（管理员手动开过的）也要保留，哪怕它现在配了专属探针。
	for _, name := range m.PlazaHealthModels {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

// normalizePlazaHealthModels 把「广场健康度白名单」裁剪到这条渠道**真的有的模型**上。
//
// 三条规矩：
//  1. 去首尾空格、丢掉空串、去重，保持入参顺序（界面上那排开关的顺序不会乱跳）；
//  2. 不在「主模型 / 附加模型 / 每模型探针」里的名字**直接丢掉**：
//     模型从渠道上删掉之后，白名单里残留的那条不该继续对外展示一份过期健康度，
//     也不该因为一个脏名字让整次保存失败（这个字段只是展示开关，不值得报 400）；
//  3. 一个都不剩就是空数组 = 该渠道不展示任何模型（默认状态）。
//
// 为什么不返回 error：白名单是展示层的开关，脏名字最多是「这一条不生效」，
// 让整次渠道保存失败（用户在弹窗里改的是探针）反而是更糟的体验。
func normalizePlazaHealthModels(models []string, monitor *ChannelMonitor) []string {
	if monitor == nil || len(models) == 0 {
		return []string{}
	}
	allowed := make(map[string]struct{}, 2+len(monitor.ExtraModels)+len(monitor.ModelProbes))
	addAllowed := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		allowed[name] = struct{}{}
	}
	addAllowed(monitor.PrimaryModel)
	for _, name := range monitor.ExtraModels {
		addAllowed(name)
	}
	for _, probe := range monitor.ModelProbes {
		addAllowed(probe.Model)
	}

	out := make([]string, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, raw := range models {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if _, ok := allowed[name]; !ok {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	// 永远返回非 nil：nil 会被 repo 当成「不更新」，语义就变了。
	return out
}

// validateMonitorModeFields 校验 check_mode 与其它字段的组合约束
// （在 provider/check_mode/account_id/endpoint 全部应用后调用）：
//   - quota / quota_probe 必须关联账号
//   - probe / quota_probe 必须持有 endpoint（探活目标）
func validateMonitorModeFields(m *ChannelMonitor) error {
	checkMode := defaultCheckMode(m.CheckMode)
	if monitorCheckModeUsesQuota(checkMode) && m.AccountID == nil {
		return ErrChannelMonitorAccountRequired
	}
	if checkMode != MonitorCheckModeQuota && strings.TrimSpace(m.Endpoint) == "" {
		return ErrChannelMonitorInvalidEndpoint
	}
	return nil
}

// validateProbeAPIKey 探活模式（probe / quota_probe）必须持有可用明文 key：
// 存量密文解密为空串（quota 监控切回探活但未重填 key）时拒绝。
// 密文损坏的情况交给既有 APIKeyDecryptFailed 链路（Get/RunCheck 会显式报错）。
func (s *ChannelMonitorService) validateProbeAPIKey(m *ChannelMonitor, newPlainKey string) error {
	if defaultCheckMode(m.CheckMode) == MonitorCheckModeQuota {
		return nil
	}
	if strings.TrimSpace(newPlainKey) != "" {
		return nil
	}
	if strings.TrimSpace(m.APIKey) == "" {
		return ErrChannelMonitorMissingAPIKey
	}
	plain, err := s.encryptor.Decrypt(m.APIKey)
	if err != nil {
		return nil
	}
	if strings.TrimSpace(plain) == "" {
		return ErrChannelMonitorMissingAPIKey
	}
	return nil
}

// revalidateLinkedAccount 在 provider/check_mode/account_id 任一变化后复核关联账号：
//   - 账号已被删除或平台失配：probe 模式自动解绑（静默修复），
//     quota 模式显式报错（配额监控必须有可用数据源）
func (s *ChannelMonitorService) revalidateLinkedAccount(ctx context.Context, m *ChannelMonitor) error {
	usesQuota := monitorCheckModeUsesQuota(defaultCheckMode(m.CheckMode))
	if m.AccountID == nil {
		if usesQuota {
			return ErrChannelMonitorAccountRequired
		}
		return nil
	}
	if s.quotaFetcher == nil {
		return ErrChannelMonitorAccountRequired
	}
	account, err := s.quotaFetcher.LoadAccount(ctx, *m.AccountID)
	if err != nil || account == nil {
		if usesQuota {
			return ErrChannelMonitorAccountRequired
		}
		m.AccountID = nil
		return nil
	}
	if account.Platform != m.Provider {
		if usesQuota {
			return ErrChannelMonitorProviderIncompatible
		}
		m.AccountID = nil
		return nil
	}
	// 能力失配（如 deepseek coding / zhipu payg / API-Key 型海外账号）：
	// quota 模式显式报错（有该类存量监控时编辑会被拦，出路是换账号或切 probe），
	// probe 模式账号无用途，静默解绑。
	if err := monitorAccountQuotaCapability(account); err != nil {
		if usesQuota {
			return err
		}
		m.AccountID = nil
	}
	return nil
}

// applyAPIKeyUpdate 处理 Update 中的 APIKey 字段：
//   - 入参 raw 为 nil 或空白：不修改 existing.APIKey（仍为密文），返回 updated=false
//   - 非空：加密后写入 existing.APIKey；同时把明文返回给调用方，
//     供写库成功后塞回 existing 避免把密文吐回客户端
func (s *ChannelMonitorService) applyAPIKeyUpdate(existing *ChannelMonitor, raw *string) (plain string, updated bool, err error) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return "", false, nil
	}
	plain = strings.TrimSpace(*raw)
	encrypted, encErr := s.encryptor.Encrypt(plain)
	if encErr != nil {
		return "", false, fmt.Errorf("encrypt api key: %w", encErr)
	}
	existing.APIKey = encrypted
	return plain, true, nil
}

// Delete 删除监控（历史通过外键 CASCADE 自动清理）。
func (s *ChannelMonitorService) Delete(ctx context.Context, id int64) error {
	if err := s.repo.Delete(ctx, id); err != nil {
		return fmt.Errorf("delete channel monitor: %w", err)
	}
	if s.scheduler != nil {
		s.scheduler.Unschedule(id)
	}
	return nil
}

// ClearData 清空某个监控的全部监控数据（探测明细 + 每日聚合），返回各表实际删除行数。
//
// 语义是"把这个渠道重置回刚建好的状态"：7 天可用率、延迟、成功率、近 N 次明细都会归零。
// 只删数据、不动监控自身的配置（endpoint / api_key / interval / enabled 全部保留），
// 所以调度器无需变更，下一次探测会照常写入新数据。
func (s *ChannelMonitorService) ClearData(ctx context.Context, id int64) (*ChannelMonitorClearResult, error) {
	if _, err := s.repo.GetByID(ctx, id); err != nil {
		return nil, err
	}
	// 先聚合后明细：两者是派生关系，这个顺序保证任何中断点上都不会出现
	// "聚合已被清掉、明细还在"之外的中间态，且两次都是幂等的，重试安全。
	rollups, err := s.repo.DeleteRollupsByMonitor(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("clear channel monitor rollups: %w", err)
	}
	history, err := s.repo.DeleteHistoryByMonitor(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("clear channel monitor history: %w", err)
	}
	slog.Info("channel_monitor: cleared data",
		"monitor_id", id, "deleted_history", history, "deleted_rollups", rollups)
	return &ChannelMonitorClearResult{DeletedHistory: history, DeletedRollups: rollups}, nil
}

// ListHistory 列出某个监控最近的检测历史。
// model 为空表示返回所有模型；limit <= 0 时使用默认值，超过上限会被截断。
func (s *ChannelMonitorService) ListHistory(ctx context.Context, id int64, model string, limit int) ([]*ChannelMonitorHistoryEntry, error) {
	if _, err := s.repo.GetByID(ctx, id); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = MonitorHistoryDefaultLimit
	}
	if limit > MonitorHistoryMaxLimit {
		limit = MonitorHistoryMaxLimit
	}
	entries, err := s.repo.ListHistory(ctx, id, strings.TrimSpace(model), limit)
	if err != nil {
		return nil, fmt.Errorf("list history: %w", err)
	}
	return entries, nil
}

// ---------- 业务 ----------

// RunCheck 同步触发对一个监控的检测：并发跑 primary + extra 模型，
// 写历史记录并更新 last_checked_at。返回每个模型的检测结果。
// 仅当 channel_monitor_enabled=true 且 channel_monitor_mode=v1 时真正探测；
// mode=v2 时返回 ErrChannelMonitorActiveProbesRetired，不产生上游流量。
//
// 按 check_mode 分派：probe（默认，现状探活）/ quota（仅查关联账号配额，
// 零 LLM 成本）/ quota_probe（探活 + 配额快照挂主模型行）。
func (s *ChannelMonitorService) RunCheck(ctx context.Context, id int64) ([]*CheckResult, error) {
	rt := s.probeRuntime(ctx)
	if !rt.Enabled {
		return nil, ErrChannelMonitorDisabled
	}
	if !rt.ActiveProbesAllowed() {
		return nil, ErrChannelMonitorActiveProbesRetired
	}
	m, err := s.Get(ctx, id) // 已解密 APIKey
	if err != nil {
		return nil, err
	}
	checkMode := defaultCheckMode(m.CheckMode)
	if checkMode != MonitorCheckModeQuota && m.APIKeyDecryptFailed {
		return nil, ErrChannelMonitorAPIKeyDecryptFailed
	}

	// 直连上游的探针要补记使用记录：先解析归属（本地探针会在这里被判掉，
	// 免得网关刚记过又被记一遍），再把请求头名透给 checker 去抓上游请求 ID。
	probeUsage := s.usageRecorder.prepareProbeUsage(ctx, m)

	var results []*CheckResult
	switch checkMode {
	case MonitorCheckModeQuota:
		results = s.runQuotaOnlyCheck(ctx, m)
	case MonitorCheckModeQuotaProbe:
		results = s.runChecksConcurrent(ctx, m, probeUsage)
		attachQuotaSnapshot(results, s.fetchQuotaSnapshot(ctx, m))
	default:
		results = s.runChecksConcurrent(ctx, m, probeUsage)
	}
	s.persistCheckResults(ctx, m, results)
	// 记账是 best-effort：写失败只记日志，绝不影响探针结果与历史。
	s.usageRecorder.record(ctx, m, results, probeUsage)
	// 失败也要在「错误请求」页可见，同样是 best-effort。
	s.errorRecorder.record(ctx, m, results)
	return results, nil
}

// runQuotaOnlyCheck quota 模式：一次配额抓取 → 单条 CheckResult
// （Model=PrimaryModel，默认 "quota"；无 ping/latency，状态由快照推导）。
func (s *ChannelMonitorService) runQuotaOnlyCheck(ctx context.Context, m *ChannelMonitor) []*CheckResult {
	snapshot := s.fetchQuotaSnapshot(ctx, m)
	res := deriveQuotaCheckResult(snapshot, m.PrimaryModel, time.Now())
	res.Quota = snapshot
	return []*CheckResult{res}
}

// fetchQuotaSnapshot 抓取关联账号配额。未关联账号 / fetcher 未注入时返回
// 显式错误快照（不返回 error，保证检测周期与历史时间线连续）。
func (s *ChannelMonitorService) fetchQuotaSnapshot(ctx context.Context, m *ChannelMonitor) *domain.MonitorQuotaSnapshot {
	if m.AccountID == nil {
		return quotaErrorSnapshot("usage", "linked account not found", time.Now())
	}
	if s.quotaFetcher == nil {
		return quotaErrorSnapshot("usage", "quota fetcher is not configured", time.Now())
	}
	return s.quotaFetcher.Fetch(ctx, *m.AccountID)
}

// attachQuotaSnapshot quota_probe：把配额快照挂到主模型行（results[0]）。
// 配额失败不改变探活状态，仅在探活 message 为空时附注失败原因。
func attachQuotaSnapshot(results []*CheckResult, snapshot *domain.MonitorQuotaSnapshot) {
	if len(results) == 0 || snapshot == nil {
		return
	}
	primary := results[0]
	primary.Quota = snapshot
	if !snapshot.Success && strings.TrimSpace(primary.Message) == "" {
		primary.Message = truncateMessage("quota fetch failed: " + snapshot.Error)
	}
}

// persistCheckResults 写入本次检测的历史记录并更新 last_checked_at。
// 任一写库失败都只记日志，不影响调用方拿到 results（与 MVP 期望一致：宁可漏记历史也要先返回结果）。
func (s *ChannelMonitorService) persistCheckResults(ctx context.Context, m *ChannelMonitor, results []*CheckResult) {
	rows := make([]*ChannelMonitorHistoryRow, 0, len(results))
	for _, r := range results {
		rows = append(rows, &ChannelMonitorHistoryRow{
			MonitorID:     m.ID,
			Model:         r.Model,
			Status:        r.Status,
			LatencyMs:     r.LatencyMs,
			PingLatencyMs: r.PingLatencyMs,
			Message:       r.Message,
			CheckedAt:     r.CheckedAt,
			Quota:         r.Quota,
		})
	}
	if err := s.repo.InsertHistoryBatch(ctx, rows); err != nil {
		slog.Error("channel_monitor: insert history failed",
			"monitor_id", m.ID, "name", m.Name, "error", err)
	}
	if err := s.repo.MarkChecked(ctx, m.ID, time.Now()); err != nil {
		slog.Error("channel_monitor: mark checked failed",
			"monitor_id", m.ID, "error", err)
	}
}

// runChecksConcurrent 对 primary + extra 模型并发执行检测。
// errgroup 仅用于等待，不传播错误（每个 model 失败都已打包进 CheckResult）。
func (s *ChannelMonitorService) runChecksConcurrent(ctx context.Context, m *ChannelMonitor, probeUsage *monitorProbeUsage) []*CheckResult {
	models := append([]string{m.PrimaryModel}, m.ExtraModels...)
	// 「每个模型的启用开关」（2026-12-11 主人要求，列名从「广场健康度」改成「启用」）：
	// 打开＝这个模型参与探测并把结果放到广场；关掉＝不探测也不显示。
	//
	// 两个边界：
	//   · 列表为空 = 老数据/老渠道 → 保持「全部模型都探」的旧行为，不让升级把探测弄停；
	//   · 渠道总开关关着但列表里有模型 → 只探列表里的（这就是「总开关关掉、单独开一个模型」）。
	if len(m.PlazaHealthModels) > 0 {
		enabled := make(map[string]struct{}, len(m.PlazaHealthModels))
		for _, name := range m.PlazaHealthModels {
			enabled[strings.TrimSpace(name)] = struct{}{}
		}
		filtered := make([]string, 0, len(models))
		for _, model := range models {
			if _, ok := enabled[strings.TrimSpace(model)]; ok {
				filtered = append(filtered, model)
			}
		}
		models = filtered
	}
	if len(models) == 0 {
		return []*CheckResult{}
	}
	results := make([]*CheckResult, len(models))

	// ping 共享一次，所有模型记录同一个 ping 延迟。
	pingMs := pingEndpointOrigin(ctx, m.Endpoint)

	// 所有模型共用同一份 CheckOptions（来自监控的快照字段）。
	opts := &CheckOptions{
		APIMode:          m.APIMode,
		ExtraHeaders:     m.ExtraHeaders,
		BodyOverrideMode: m.BodyOverrideMode,
		BodyOverride:     m.BodyOverride,
	}
	if probeUsage != nil {
		opts.UpstreamRequestIDHeader = probeUsage.requestIDHeader
	}

	// 每模型覆盖项（2026-12-11 主人要求）：同一条渠道里允许
	// 「gpt-5.5 用 low + 非流式、gpt-6.1-sol 用 high + 流式」。
	// 没配覆盖的模型继续用渠道那份 body_override（空串 = 跟随）。
	probeOverrides := make(map[string]ModelProbe, len(m.ModelProbes))
	for _, p := range m.ModelProbes {
		if strings.TrimSpace(p.ReasoningEffort) == "" &&
			strings.TrimSpace(p.StreamMode) == "" &&
			strings.TrimSpace(p.BodyOverrideMode) == "" &&
			p.BodyOverride == nil {
			continue
		}
		probeOverrides[strings.TrimSpace(p.Model)] = p
	}

	// 「每条渠道一轮最多同时探几个模型」（2026-12-11 主人要求）。
	//
	// 为什么需要：WorkerConcurrency 管的是「同时跑几条渠道」，管不到渠道内部 ——
	// 一条渠道 14 个模型会同时打上游，把 A6 压出 30 秒超时（gpt-6-sol / 6.1-sol 就是这样全挂的）。
	// 这里用信号量把渠道内部的并发压到配置值，默认 3，可在「探测调优」里改。
	modelConcurrency := ChannelMonitorModelConcurrencyDefault
	if rt := s.probeRuntime(ctx); rt.ModelConcurrency > 0 {
		modelConcurrency = rt.ModelConcurrency
	}
	sem := make(chan struct{}, modelConcurrency)

	var eg errgroup.Group
	var mu sync.Mutex
	for i, model := range models {
		i, model := i, model
		// 先占一个名额再起 goroutine：名额满时这里会阻塞，天然就是「排队」。
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			// ctx 已经结束就别再起新任务了，剩下的模型直接跳过（这一轮会被整体丢弃）。
			continue
		}
		eg.Go(func() error {
			defer func() { <-sem }()
			optsForModel := opts
			if p, ok := probeOverrides[strings.TrimSpace(model)]; ok {
				// 复制一份再改：多个模型共用同一个 opts 指针，直接改会串味。
				clone := *opts
				clone.ReasoningEffort = p.ReasoningEffort
				clone.StreamMode = p.StreamMode
				// 请求体处理方式 / JSON 也按模型覆盖（2026-12-11 主人要求）：
				// 空串 / nil 仍然是「跟随渠道」，只在真的配了才盖。
				// mode 和 body 必须**成对**生效：只改 mode 不改 body（或反过来）会让
				// 「跟随渠道」的模型继续带着上一份 JSON 去探测（2026-12-11 线上问题）。
				if mode := strings.TrimSpace(p.BodyOverrideMode); mode != "" {
					clone.BodyOverrideMode = mode
					if p.BodyOverride != nil {
						clone.BodyOverride = p.BodyOverride
					}
				}
				optsForModel = &clone
			}
			r := runCheckForModel(ctx, m.Provider, m.Endpoint, m.APIKey, model, optsForModel)
			r.PingLatencyMs = pingMs
			mu.Lock()
			results[i] = r
			mu.Unlock()
			return nil
		})
	}
	_ = eg.Wait()
	return results
}

// ---------- 调度器协作 ----------

// SetScheduler 由 wire 在 runner 构造后注入，用于在 CRUD 时即时同步任务表。
// 通过 setter 注入避免 service ↔ runner 的依赖环。
func (s *ChannelMonitorService) SetScheduler(sched MonitorScheduler) {
	s.scheduler = sched
}

// SetQuotaFetcher 由 wire 注入配额抓取器（账号侧用量服务聚合）。
func (s *ChannelMonitorService) SetQuotaFetcher(fetcher *ChannelMonitorQuotaFetcher) {
	if s == nil {
		return
	}
	s.quotaFetcher = fetcher
}

// SetUsageRecorder 由 wire 注入「直连上游探针」的记账器。
// 走 setter 注入的理由与 quotaFetcher 相同：UsageLog/User/APIKey/Account 仓储
// 都在本服务之后才进入 wire 图，构造参数注入会打乱既有依赖顺序。
func (s *ChannelMonitorService) SetUsageRecorder(recorder *ChannelMonitorUsageRecorder) {
	if s == nil {
		return
	}
	s.usageRecorder = recorder
}

// SetErrorRecorder 由 wire 注入「探针失败写错误日志」的记录器。
//
// 走 setter 注入的理由与 usageRecorder 相同：OpsService 虽然在 wire 图中更早构造，
// 但把 runner 的全部依赖一次注入，比让本服务多一个构造参数更容易看清装配关系。
func (s *ChannelMonitorService) SetErrorRecorder(recorder *ChannelMonitorErrorRecorder) {
	if s == nil {
		return
	}
	s.errorRecorder = recorder
}

// ListEnabledMonitors 返回所有 enabled=true 的监控（解密后），供 runner 启动时建立任务表。
func (s *ChannelMonitorService) ListEnabledMonitors(ctx context.Context) ([]*ChannelMonitor, error) {
	all, err := s.repo.ListEnabled(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range all {
		s.decryptInPlace(m)
	}
	return all, nil
}

// cleanupOldHistory 删除 monitorHistoryRetentionDays 天之前的明细历史记录。
// 由 RunDailyMaintenance 调用；SoftDeleteMixin 自动把 DELETE 改为 UPDATE deleted_at。
func (s *ChannelMonitorService) cleanupOldHistory(ctx context.Context) error {
	before := time.Now().UTC().AddDate(0, 0, -monitorHistoryRetentionDays)
	deleted, err := s.repo.DeleteHistoryBefore(ctx, before)
	if err != nil {
		return fmt.Errorf("delete history before %s: %w", before.Format(time.RFC3339), err)
	}
	if deleted > 0 {
		slog.Info("channel_monitor: history cleanup",
			"deleted_rows", deleted, "before", before.Format(time.RFC3339))
	}
	return nil
}

// RunDailyMaintenance 每日维护任务：聚合昨天之前未聚合的明细，软删过期明细和聚合。
// 由 OpsCleanupService 的 cron 调度触发（共享 schedule 和 leader lock）。
//
// 幂等性：
//   - watermark 保证已聚合的日期不会重复处理；
//   - UpsertDailyRollupsFor 内部使用 ON CONFLICT DO UPDATE，同一日重复跑结果一致。
//
// 每一步失败都只记 slog.Warn，整体函数始终返回 nil 让后续步骤能继续跑
// （与 OpsCleanupService.runCleanupOnce 风格一致）。
func (s *ChannelMonitorService) RunDailyMaintenance(ctx context.Context) error {
	now := time.Now().UTC()
	today := now.Truncate(24 * time.Hour)

	if err := s.runDailyAggregation(ctx, today); err != nil {
		slog.Warn("channel_monitor: maintenance step failed",
			"step", "aggregate", "error", err)
	}
	if err := s.cleanupOldHistory(ctx); err != nil {
		slog.Warn("channel_monitor: maintenance step failed",
			"step", "prune_history", "error", err)
	}
	if err := s.cleanupOldRollups(ctx, today); err != nil {
		slog.Warn("channel_monitor: maintenance step failed",
			"step", "prune_rollups", "error", err)
	}
	return nil
}

// runDailyAggregation 从 watermark+1 聚合到昨天（UTC）。
// 首次跑（watermark nil）：从 today-monitorRollupRetentionDays 开始回填。
// 每次最多聚合 monitorMaintenanceMaxDaysPerRun 天，避免长事务。
func (s *ChannelMonitorService) runDailyAggregation(ctx context.Context, today time.Time) error {
	watermark, err := s.repo.LoadAggregationWatermark(ctx)
	if err != nil {
		return fmt.Errorf("load watermark: %w", err)
	}

	start := s.resolveAggregationStart(watermark, today)
	if !start.Before(today) {
		return nil // 没有需要聚合的日期
	}

	iterations := 0
	for d := start; d.Before(today); d = d.Add(24 * time.Hour) {
		if iterations >= monitorMaintenanceMaxDaysPerRun {
			slog.Info("channel_monitor: maintenance aggregation capped",
				"max_days", monitorMaintenanceMaxDaysPerRun,
				"next_resume", d.Format("2006-01-02"))
			break
		}
		affected, upErr := s.repo.UpsertDailyRollupsFor(ctx, d)
		if upErr != nil {
			return fmt.Errorf("upsert rollups for %s: %w", d.Format("2006-01-02"), upErr)
		}
		if err := s.repo.UpdateAggregationWatermark(ctx, d); err != nil {
			return fmt.Errorf("update watermark to %s: %w", d.Format("2006-01-02"), err)
		}
		slog.Info("channel_monitor: rollups upserted",
			"date", d.Format("2006-01-02"), "affected_rows", affected)
		iterations++
	}
	return nil
}

// resolveAggregationStart 计算本次聚合起点：
//   - watermark == nil：today - monitorRollupRetentionDays（首次回填最多 30 天）
//   - watermark != nil：*watermark + 1 day
func (s *ChannelMonitorService) resolveAggregationStart(watermark *time.Time, today time.Time) time.Time {
	if watermark == nil {
		return today.AddDate(0, 0, -monitorRollupRetentionDays)
	}
	return watermark.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
}

// cleanupOldRollups 软删 bucket_date < today - monitorRollupRetentionDays 的日聚合行。
func (s *ChannelMonitorService) cleanupOldRollups(ctx context.Context, today time.Time) error {
	cutoff := today.AddDate(0, 0, -monitorRollupRetentionDays)
	deleted, err := s.repo.DeleteRollupsBefore(ctx, cutoff)
	if err != nil {
		return fmt.Errorf("delete rollups before %s: %w", cutoff.Format("2006-01-02"), err)
	}
	if deleted > 0 {
		slog.Info("channel_monitor: rollups cleanup",
			"deleted_rows", deleted, "before", cutoff.Format("2006-01-02"))
	}
	return nil
}

// ---------- helpers ----------

// decryptInPlace 把 ChannelMonitor.APIKey 从密文解密为明文。
// 解密失败时把字段清空 + 设置 APIKeyDecryptFailed=true（不返回错误，避免阻断列表渲染）。
// runner / RunCheck 必须读取该标志位并拒绝执行检测。
func (s *ChannelMonitorService) decryptInPlace(m *ChannelMonitor) {
	if m == nil || m.APIKey == "" {
		return
	}
	plain, err := s.encryptor.Decrypt(m.APIKey)
	if err != nil {
		slog.Warn("channel_monitor: decrypt api key failed",
			"monitor_id", m.ID, "error", err)
		m.APIKey = ""
		m.APIKeyDecryptFailed = true
		return
	}
	m.APIKey = plain
}

// applyMonitorUpdate 把 update params 中非 nil 的字段应用到 existing 上。
// APIKey 字段在调用方单独处理（涉及加密）。
//
// 行数稍超过 30：这是逐字段平铺的 dispatcher，每个 if 都是 1-3 行的"非 nil 则覆盖"模式，
// 拆分反而会增加跳转噪音、影响可读性，故保留为单函数。
func applyMonitorUpdate(existing *ChannelMonitor, p ChannelMonitorUpdateParams) error {
	providerChanged := false
	if p.Name != nil {
		existing.Name = strings.TrimSpace(*p.Name)
	}
	if p.Provider != nil {
		if err := validateProvider(*p.Provider); err != nil {
			return err
		}
		providerChanged = existing.Provider != *p.Provider
		existing.Provider = *p.Provider
	}
	if p.CheckMode != nil {
		existing.CheckMode = defaultCheckMode(*p.CheckMode)
	}
	// provider 与 check_mode 任一变化后统一复核组合矩阵：provider-only 更新
	// （如把 probe 监控的 provider 改成 antigravity）也不得落库非法组合，否则
	// 运行期恒 error。条件限定避免把存量非法行的 name/enabled-only 更新也判死
	// （否则连改名/停用都无法操作）。
	if p.Provider != nil || p.CheckMode != nil {
		if err := validateCheckMode(existing.Provider, defaultCheckMode(existing.CheckMode)); err != nil {
			return err
		}
	}
	if p.AccountID != nil {
		if *p.AccountID > 0 {
			id := *p.AccountID
			existing.AccountID = &id
		} else {
			existing.AccountID = nil // 0 = 清空关联
		}
	}
	// 与 AccountID 同构的三态：nil = 不更新；> 0 = 绑定；<= 0 = 清空绑定。
	if p.GroupID != nil {
		existing.GroupID = normalizeMonitorGroupID(p.GroupID)
	}
	if p.Endpoint != nil {
		// quota 模式允许清空 endpoint（校验由 validateMonitorModeFields 兜底）。
		if strings.TrimSpace(*p.Endpoint) != "" {
			if err := validateEndpoint(*p.Endpoint); err != nil {
				return err
			}
		}
		existing.Endpoint = normalizeEndpoint(*p.Endpoint)
	}
	// 模式与字段的组合校验（provider/check_mode/account_id/endpoint 全部应用后）。
	if err := validateMonitorModeFields(existing); err != nil {
		return err
	}
	if p.PrimaryModel != nil {
		primaryModel := normalizeMonitorPrimaryModel(existing.Provider, defaultCheckMode(existing.CheckMode), *p.PrimaryModel)
		if primaryModel == "" {
			return ErrChannelMonitorMissingPrimaryModel
		}
		existing.PrimaryModel = primaryModel
	} else if providerChanged && existing.Provider == MonitorProviderGrok {
		existing.PrimaryModel = MonitorDefaultGrokModel
	}
	if p.ExtraModels != nil {
		existing.ExtraModels = normalizeModels(*p.ExtraModels)
	}
	// 平台：nil = 不更新；指向空串 = 退回跟着 provider 走（不是存空串，
	// 存空串会让列表页按平台过滤时落进一个空分组）。
	if p.Platform != nil {
		existing.Platform = defaultPlatformForProvider(existing.Provider, *p.Platform)
	}
	if p.GroupName != nil {
		existing.GroupName = strings.TrimSpace(*p.GroupName)
	}
	if p.SortOrder != nil {
		existing.SortOrder = normalizeSortOrder(*p.SortOrder)
	}
	if p.Enabled != nil {
		existing.Enabled = *p.Enabled
	}
	if p.IntervalSeconds != nil {
		if err := validateInterval(*p.IntervalSeconds); err != nil {
			return err
		}
		existing.IntervalSeconds = *p.IntervalSeconds
	}
	if p.JitterSeconds != nil {
		existing.JitterSeconds = *p.JitterSeconds
	}
	if p.IntervalSeconds != nil || p.JitterSeconds != nil {
		// interval 与 jitter 任一变化都需要重新校验组合约束（interval - jitter >= 下限）。
		if err := validateJitter(existing.JitterSeconds, existing.IntervalSeconds); err != nil {
			return err
		}
	}
	return applyMonitorAdvancedUpdate(existing, p, providerChanged)
}

// applyMonitorAdvancedUpdate 处理自定义请求快照相关字段，从 applyMonitorUpdate 拆出避免过长。
func applyMonitorAdvancedUpdate(existing *ChannelMonitor, p ChannelMonitorUpdateParams, providerChanged bool) error {
	if p.ClearTemplate {
		existing.TemplateID = nil
	} else if p.TemplateID != nil {
		id := *p.TemplateID
		existing.TemplateID = &id
	}
	if p.ExtraHeaders != nil {
		if err := validateExtraHeaders(*p.ExtraHeaders); err != nil {
			return err
		}
		existing.ExtraHeaders = emptyHeadersIfNil(*p.ExtraHeaders)
	}
	newAPIMode := defaultAPIMode(existing.APIMode)
	if p.APIMode != nil {
		newAPIMode = defaultAPIMode(*p.APIMode)
	} else if existing.Provider != MonitorProviderOpenAI {
		newAPIMode = MonitorAPIModeChatCompletions
	}
	if err := validateAPIMode(existing.Provider, newAPIMode); err != nil {
		return err
	}
	// BodyOverrideMode / BodyOverride 联合校验，和模板一致。
	newMode := existing.BodyOverrideMode
	newBody := existing.BodyOverride
	if p.BodyOverrideMode != nil {
		newMode = *p.BodyOverrideMode
	}
	if p.BodyOverride != nil {
		newBody = *p.BodyOverride
	}
	if providerChanged || p.APIMode != nil || p.BodyOverrideMode != nil || p.BodyOverride != nil {
		if err := validateBodyModeForProtocol(existing.Provider, newAPIMode, newMode, newBody); err != nil {
			return err
		}
		existing.BodyOverrideMode = defaultBodyMode(newMode)
		existing.BodyOverride = newBody
	}
	existing.APIMode = newAPIMode
	return nil
}
