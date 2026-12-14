package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// 飞书群机器人告警：把「请求错误」及时发到运营群。
//
// 为什么不直接每条错误发一条消息：线上一次上游抖动就能刷出几十条一模一样的
// 503（见使用记录 → 错误请求）。所以这里做两件事：
//  1. 按「签名」把窗口内相同的错误合并成一条，消息里带累计次数；
//  2. 再叠一层每小时条数上限，防止异常放大时把群刷爆。
//
// 另外：Webhook 地址是凭据，只存在 settings 表里，不写进代码仓库。
const (
	opsFeishuWebhookTimeout       = 5 * time.Second
	opsFeishuConfigCacheTTL       = 30 * time.Second
	opsFeishuFlushInterval        = time.Second
	opsFeishuPendingMaxEntries    = 200
	opsFeishuPendingMaxAge        = 15 * time.Minute
	opsFeishuSignatureMsgMaxRunes = 120
	opsFeishuErrorDetailMaxRunes  = 300

	// opsFeishuMessageMaxRunes 是单条飞书消息的字数上限。
	//
	// 之前是 1500。2026-11-23 主人反馈「信息太多卡不过来」：一条消息糊满手机一屏，
	// 真正要知道的「哪里出问题」反而要翻半天。压到 600 字，够写清 原因 + 时间 +
	// 影响 + 上游 + 请求ID，超出的部分由 opsFeishuTruncate 截断（原因那句在
	// 第一行，绝不会被截掉）。
	opsFeishuMessageMaxRunes = 600

	// ==== 探针超时风暴 ====
	//
	// 为什么单独做这套：渠道监控探针失败（probe_failed）最近 7 天有 332 条，是飞书里
	// 条数最多的一类。单条探针失败只说明「某个渠道这一下没通」，天天报只会让群变成
	// 噪音；但短时间内**整片**探针都失败，那就不是渠道的事，是上游整体出了问题，
	// 这种情况必须让主人知道。所以单条不报，攒够了合并报一条。

	// opsFeishuProbeStormWindow 是统计窗口：只看最近 5 分钟内的失败。
	//
	// 取 5 分钟的理由：探针的检测周期在一两分钟这个量级，5 分钟足够攒出「这一波」
	// 的失败样本；窗口再长就会把上午的抖动和下午的抖动算成同一波。
	opsFeishuProbeStormWindow = 5 * time.Minute

	// opsFeishuProbeStormMinFailures 是「算不算大批」的门槛：窗口内至少 5 次探针失败。
	//
	// 取 5 的理由：一次探针轮询会同时检查多个渠道/模型，只有 1~2 个失败更像单个渠道
	// 抽风；到 5 次基本可以确定是一片在失败。
	// **主人嫌吵就调大这个数**（例如改成 10），调大只会让汇总更少、更安静，不会漏报
	// 已经报过的故障（报过就会一直跟到恢复为止）。
	opsFeishuProbeStormMinFailures = 5

	// ==== 「平台卖不出去的模型」 ====
	//
	// 为什么单独一条（2026-12-11 主人待办）：`No available accounts ... supporting model: X`
	// 意味着**这个模型现在没有任何账号能服务**，客户一来就 503。它只在有人来调时才留下一条错误，
	// 没人调就永远静默 —— 等客户投诉才发现，太晚。这里改成「一旦出现就主动报一次」。
	//
	// 冷却期取 30 分钟：这类问题修好之前会一直复现，报太勤就是刷屏。
	opsFeishuModelUnavailableCooldown = 30 * time.Minute

	// opsFeishuProbeStormCooldown 是「同一波故障最多多久报一次」。
	//
	// 取 10 分钟的理由：一次上游故障通常要十几分钟到几十分钟才恢复，按窗口长度报会
	// 变成每 5 分钟一条，还是刷屏。10 分钟一条既能让你知道「还没好」，又不会糊屏。
	opsFeishuProbeStormCooldown = 10 * time.Minute
)

// opsFeishuProbeFailedErrorType 是渠道监控探针失败的错误类型，与
// channel_monitor_error_log.go 里的 channelMonitorProbeFailedErrorType 必须是同一个值。
//
// 单独再写一份而不是去引用那个常量，是因为那个常量带「改它会让整批探针失败在页面上
// 静默消失」的强约束、属于错误日志的写入口径；飞书这边只是**读**这个字符串来分类，
// 两边绑成一个常量反而会让「改日志口径」和「改告警口径」互相牵连。
const opsFeishuProbeFailedErrorType = "probe_failed"

// opsFeishuMutedErrorTypes 是**永远不推飞书**的错误类型清单。
//
// 为什么要有它，而且不能再靠 min_severity：这两类在 classifyOpsSeverity 里本来就是
// P3（客户自己的问题 —— 余额不足、订阅/额度用尽），但线上 min_severity 被设成了空串，
// 空串在老逻辑里等于「什么级别都发」，于是客户的余额不足也往主人手机上推。
// 用类型清单做硬拦截，跟级别配置怎么设无关。
//
// **以后要再禁哪一类，往这里加一行就行**（写错误日志的 error_type 值）。
// 注意：这里只影响飞书推送 —— 错误日志照常落库，运维页照常能看到。
var opsFeishuMutedErrorTypes = []string{
	"billing_error",      // 客户余额不足
	"subscription_error", // 客户订阅到期 / 额度用尽
}

// opsFeishuIsMutedErrorType 判断某个错误类型是不是在「不推飞书」清单里。
func opsFeishuIsMutedErrorType(errorType string) bool {
	value := strings.TrimSpace(errorType)
	if value == "" {
		return false
	}
	for _, muted := range opsFeishuMutedErrorTypes {
		if value == muted {
			return true
		}
	}
	return false
}

// opsFeishuIsProbeFailure 判断一条错误日志是不是「探针判定失败」。
//
// 同时看阶段和类型：光看 probe_failed 这个名字，以后别处万一也用同一个词就会误判。
func opsFeishuIsProbeFailure(entry *OpsInsertErrorLogInput) bool {
	if entry == nil {
		return false
	}
	return strings.TrimSpace(entry.ErrorPhase) == "upstream" &&
		strings.TrimSpace(entry.ErrorType) == opsFeishuProbeFailedErrorType
}

var opsFeishuHTTPClient = &http.Client{Timeout: opsFeishuWebhookTimeout}

// =========================
// 配置读写
// =========================

func (s *OpsService) GetFeishuNotificationConfig(ctx context.Context) (*OpsFeishuNotificationConfig, error) {
	defaultCfg := defaultOpsFeishuNotificationConfig()
	if s == nil || s.settingRepo == nil {
		return defaultCfg, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	raw, err := s.settingRepo.GetValue(ctx, SettingKeyOpsFeishuNotificationConfig)
	if err != nil {
		if errors.Is(err, ErrSettingNotFound) {
			if b, mErr := json.Marshal(defaultCfg); mErr == nil {
				_ = s.settingRepo.Set(ctx, SettingKeyOpsFeishuNotificationConfig, string(b))
			}
			return defaultCfg, nil
		}
		return nil, err
	}

	cfg := &OpsFeishuNotificationConfig{}
	if err := json.Unmarshal([]byte(raw), cfg); err != nil {
		// 配置坏了不能让运维页打不开，退回默认值（默认是关闭的）。
		return defaultCfg, nil
	}
	normalizeOpsFeishuNotificationConfig(cfg)
	return cfg, nil
}

func (s *OpsService) UpdateFeishuNotificationConfig(ctx context.Context, req *OpsFeishuNotificationConfigUpdateRequest) (*OpsFeishuNotificationConfig, error) {
	if s == nil || s.settingRepo == nil {
		return nil, errors.New("setting repository not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if req == nil {
		return nil, errors.New("invalid request")
	}

	cfg, err := s.GetFeishuNotificationConfig(ctx)
	if err != nil {
		return nil, err
	}
	if req.Enabled != nil {
		cfg.Enabled = *req.Enabled
	}
	if req.WebhookURL != nil {
		cfg.WebhookURL = *req.WebhookURL
	}
	if req.MinSeverity != nil {
		cfg.MinSeverity = *req.MinSeverity
	}
	if req.RateLimitPerHour != nil {
		cfg.RateLimitPerHour = *req.RateLimitPerHour
	}
	if req.BatchingWindowSeconds != nil {
		cfg.BatchingWindowSeconds = *req.BatchingWindowSeconds
	}

	if err := validateOpsFeishuNotificationConfig(cfg); err != nil {
		return nil, err
	}
	normalizeOpsFeishuNotificationConfig(cfg)

	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	if err := s.settingRepo.Set(ctx, SettingKeyOpsFeishuNotificationConfig, string(raw)); err != nil {
		return nil, err
	}
	// 立即生效，不用等 30 秒缓存过期。
	s.applyFeishuNotificationConfig(cfg)
	return cfg, nil
}

// SendFeishuTestNotification 用当前保存的 Webhook 发一条测试消息。
// 注意：即使开关是关的也允许测试，否则「先填地址、点测试、再打开」这个顺序走不通。
func (s *OpsService) SendFeishuTestNotification(ctx context.Context) error {
	cfg, err := s.GetFeishuNotificationConfig(ctx)
	if err != nil {
		return err
	}
	url := strings.TrimSpace(cfg.WebhookURL)
	if url == "" {
		return errors.New("feishu webhook url is required")
	}
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return errors.New("feishu webhook url must start with http:// or https://")
	}
	text := fmt.Sprintf("【辰数告警】飞书通知测试\n时间：%s\n说明：能看到这条消息，说明 Webhook 已经配好；网站出现请求错误时会自动发到这里。",
		time.Now().Format("2006-01-02 15:04:05"))
	return sendFeishuWebhookText(ctx, url, text)
}

func defaultOpsFeishuNotificationConfig() *OpsFeishuNotificationConfig {
	return &OpsFeishuNotificationConfig{
		Enabled:    false,
		WebhookURL: "",
		// P1 = 5xx / 429，也就是「平台自己出问题」；4xx 多是客户自己传错，默认不打扰。
		MinSeverity:           "P1",
		RateLimitPerHour:      60,
		BatchingWindowSeconds: 60,
	}
}

func normalizeOpsFeishuNotificationConfig(cfg *OpsFeishuNotificationConfig) {
	if cfg == nil {
		return
	}
	cfg.WebhookURL = strings.TrimSpace(cfg.WebhookURL)
	cfg.MinSeverity = normalizeOpsFeishuSeverity(cfg.MinSeverity)
	if cfg.RateLimitPerHour < 0 {
		cfg.RateLimitPerHour = 0
	}
	if cfg.BatchingWindowSeconds < 0 {
		cfg.BatchingWindowSeconds = 0
	}
}

func normalizeOpsFeishuSeverity(value string) string {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "P1":
		return "P1"
	case "P2":
		return "P2"
	case "P3":
		return "P3"
	default:
		return ""
	}
}

func validateOpsFeishuNotificationConfig(cfg *OpsFeishuNotificationConfig) error {
	if cfg == nil {
		return errors.New("invalid config")
	}
	url := strings.TrimSpace(cfg.WebhookURL)
	if cfg.Enabled && url == "" {
		return errors.New("feishu.webhook_url is required when enabled")
	}
	if url != "" && !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return errors.New("feishu.webhook_url must start with http:// or https://")
	}
	switch strings.ToUpper(strings.TrimSpace(cfg.MinSeverity)) {
	case "", "P1", "P2", "P3":
	default:
		return errors.New("feishu.min_severity must be one of: P1, P2, P3, or empty")
	}
	if cfg.RateLimitPerHour < 0 || cfg.RateLimitPerHour > 100000 {
		return errors.New("feishu.rate_limit_per_hour must be between 0 and 100000")
	}
	if cfg.BatchingWindowSeconds < 0 || cfg.BatchingWindowSeconds > 86400 {
		return errors.New("feishu.batching_window_seconds must be between 0 and 86400")
	}
	return nil
}

// =========================
// 通知器
// =========================

// opsFeishuSeverityRank 数字越小越严重：P1（5xx/429）> P2（4xx）> P3（其余）。
func opsFeishuSeverityRank(severity string) int {
	switch strings.ToUpper(strings.TrimSpace(severity)) {
	case "P1":
		return 1
	case "P2":
		return 2
	case "P3":
		return 3
	default:
		// 没有级别的按最低处理：只有「全部级别」时才发。
		return 4
	}
}

func opsFeishuShouldNotify(minSeverity, severity string) bool {
	min := strings.ToUpper(strings.TrimSpace(minSeverity))
	if min == "" {
		return true
	}
	return opsFeishuSeverityRank(severity) <= opsFeishuSeverityRank(min)
}

type opsFeishuPendingError struct {
	signature string
	sample    OpsInsertErrorLogInput
	count     int
	firstSeen time.Time
	dueAt     time.Time
}

// opsFeishuProbeStorm 是「探针超时风暴」的累积状态。
//
// 它和 pending（按签名合并同一条错误）是两件事：pending 管的是「同样的错误别发几遍」，
// 这里管的是「一大堆**不同渠道**的探针同时失败，要合成一条说上游出问题了」。
type opsFeishuProbeStorm struct {
	// failures 是最近一个窗口内的失败时间点；带时间是为了窗口滑动时能淘汰旧点。
	// 只留时间点，不留完整 entry —— entry 里有 ErrorBody 之类的重字段，攒着占内存。
	failures []time.Time
	// platforms / models 是这一波故障**碰到的**平台和模型（去重）。
	// 汇总消息里「涉及哪些平台、几个模型」就靠它们；只存名字，不存整条记录。
	// 报过一次就清空，所以下一波报的是「这一波影响面」，不是从早到晚的累计。
	platforms map[string]struct{}
	models    map[string]struct{}
	// latestFailureAt 是最近一次失败的时间；判断「已经一个窗口没再失败」全靠它。
	latestFailureAt time.Time
	// lastAlertAt 是上次发汇总的时间（零值代表还没报过）；冷却期按它推算。
	lastAlertAt time.Time
}

type opsFeishuNotifier struct {
	loadConfig func(ctx context.Context) (*OpsFeishuNotificationConfig, error)

	mu       sync.Mutex
	cfg      *OpsFeishuNotificationConfig
	loadedAt time.Time
	pending  map[string]*opsFeishuPendingError
	storm    opsFeishuProbeStorm
	// modelUnavailable 记录「哪些模型当前没有账号可用」以及各自的首次出现时间。
	modelUnavailable map[string]time.Time
	// modelUnavailableLastSent 上一次发这类告警的时间（冷却期用）。
	modelUnavailableLastSent time.Time

	limiter       *slidingWindowLimiter
	flushOnce     sync.Once
	stormLoopOnce sync.Once
}

func newOpsFeishuNotifier(loadConfig func(ctx context.Context) (*OpsFeishuNotificationConfig, error)) *opsFeishuNotifier {
	return &opsFeishuNotifier{
		loadConfig: loadConfig,
		pending:    make(map[string]*opsFeishuPendingError),
		limiter:    newSlidingWindowLimiter(0, time.Hour),
	}
}

func (s *OpsService) applyFeishuNotificationConfig(cfg *OpsFeishuNotificationConfig) {
	if s == nil || s.feishuNotifier == nil || cfg == nil {
		return
	}
	s.feishuNotifier.setConfig(cfg)
}

func (n *opsFeishuNotifier) setConfig(cfg *OpsFeishuNotificationConfig) {
	if n == nil || cfg == nil {
		return
	}
	copied := *cfg
	n.mu.Lock()
	n.cfg = &copied
	n.loadedAt = time.Now()
	n.mu.Unlock()
	n.limiter.SetLimit(copied.RateLimitPerHour)
}

func (n *opsFeishuNotifier) currentConfig(ctx context.Context, now time.Time) *OpsFeishuNotificationConfig {
	n.mu.Lock()
	cfg := n.cfg
	fresh := cfg != nil && now.Sub(n.loadedAt) <= opsFeishuConfigCacheTTL
	n.mu.Unlock()

	if !fresh && n.loadConfig != nil {
		if loaded, err := n.loadConfig(ctx); err == nil && loaded != nil {
			n.setConfig(loaded)
			n.mu.Lock()
			cfg = n.cfg
			n.mu.Unlock()
		}
	}
	if cfg == nil {
		return nil
	}
	copied := *cfg
	return &copied
}

// enqueue 把一批刚落库的错误交给通知器。这里只做内存操作，不做网络请求，
// 保证不影响错误日志写入本身。
func (n *opsFeishuNotifier) enqueue(ctx context.Context, entries []*OpsInsertErrorLogInput, now time.Time) {
	if n == nil || len(entries) == 0 {
		return
	}
	cfg := n.currentConfig(ctx, now)
	if cfg == nil || !cfg.Enabled {
		return
	}
	url := strings.TrimSpace(cfg.WebhookURL)
	if url == "" {
		return
	}
	window := time.Duration(cfg.BatchingWindowSeconds) * time.Second

	// 探针失败先单独挑出来：单条不推飞书，攒够了由下面的风暴聚合器合并成一条。
	var probeFailures []*OpsInsertErrorLogInput
	// 「模型没有账号可服务」单独收集：它意味着客户一定会 503，必须主动报（见常量处的说明）。
	var modelUnavailable []*OpsInsertErrorLogInput

	immediate := make([]string, 0, len(entries))
	n.mu.Lock()
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		if opsFeishuIsMutedErrorType(entry.ErrorType) {
			// 客户自己的问题（余额不足、订阅到期），不打扰主人；错误日志照常落库。
			continue
		}
		if opsFeishuIsProbeFailure(entry) {
			if entry.CreatedAt.IsZero() {
				entry.CreatedAt = now
			}
			probeFailures = append(probeFailures, entry)
			continue
		}
		if opsFeishuIsModelUnavailable(entry) {
			modelUnavailable = append(modelUnavailable, entry)
			continue
		}
		if !opsFeishuShouldNotify(cfg.MinSeverity, entry.Severity) {
			continue
		}
		signature := opsFeishuErrorSignature(entry)
		if signature == "" {
			continue
		}
		firstSeen := entry.CreatedAt
		if firstSeen.IsZero() {
			firstSeen = now
		}
		if pending, ok := n.pending[signature]; ok {
			pending.count++
			continue
		}
		if window <= 0 {
			immediate = append(immediate, buildFeishuErrorText(entry, 1, firstSeen))
			continue
		}
		if len(n.pending) >= opsFeishuPendingMaxEntries {
			// 兜底：签名太多（例如被扫）时不再累积，避免内存被刷爆。
			continue
		}
		sample := *entry
		// 只留拼消息要用的字段：ErrorBody 最多 20KB，留在内存里等窗口没有意义。
		sample.ErrorBody = ""
		sample.UpstreamErrors = nil
		sample.UpstreamErrorsJSON = nil
		sample.UserAgent = ""
		n.pending[signature] = &opsFeishuPendingError{
			signature: signature,
			sample:    sample,
			count:     1,
			firstSeen: firstSeen,
			dueAt:     now.Add(window),
		}
	}

	// 探针失败进风暴聚合器：够门槛就立刻发一条汇总（受冷却期限制），不够就只累加。
	stormText := ""
	if len(probeFailures) > 0 {
		stormText = n.recordProbeFailuresLocked(probeFailures, now)
	}
	unavailableText := ""
	if len(modelUnavailable) > 0 {
		unavailableText = n.recordModelUnavailableLocked(modelUnavailable, now)
	}
	n.mu.Unlock()

	for _, text := range immediate {
		go n.deliver(url, text, time.Now())
	}
	if stormText != "" {
		go n.deliver(url, stormText, time.Now())
	}
	if unavailableText != "" {
		go n.deliver(url, unavailableText, time.Now())
	}
	if window > 0 || len(probeFailures) > 0 {
		n.ensureFlusher()
	}
	if len(probeFailures) > 0 {
		n.ensureProbeStormRecovery()
	}
}

// opsFeishuIsModelUnavailable 判断这条错误是不是「这个模型没有任何账号能服务」。
//
// 两种文案都算（它们由不同代码路径产生）：
//
//	No available accounts: no available accounts supporting model: xxx   ← 派单时没有账号
//	All available accounts exhausted                                     ← 有账号但全部失败
//
// 后者严格说是「都试过且失败」，但对管理员是同一件事：这个模型现在卖不出去。
func opsFeishuIsModelUnavailable(entry *OpsInsertErrorLogInput) bool {
	if entry == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(entry.ErrorMessage))
	if msg == "" && entry.UpstreamErrorMessage != nil {
		msg = strings.ToLower(strings.TrimSpace(*entry.UpstreamErrorMessage))
	}
	if msg == "" {
		return false
	}
	return strings.Contains(msg, "no available accounts") || strings.Contains(msg, "all available accounts exhausted")
}

// recordModelUnavailableLocked 累积「哪些模型没有账号」，冷却期内最多报一次。
//
// 必须在 n.mu 已加锁的情况下调用：判冷却和置「已发」之间不能有空档。
func (n *opsFeishuNotifier) recordModelUnavailableLocked(entries []*OpsInsertErrorLogInput, now time.Time) string {
	if len(entries) == 0 {
		return ""
	}
	if n.modelUnavailable == nil {
		n.modelUnavailable = make(map[string]time.Time)
	}
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		model := strings.TrimSpace(opsFeishuFirstNonEmpty(entry.Model, entry.RequestedModel))
		if model == "" {
			model = "(未知模型)"
		}
		if _, ok := n.modelUnavailable[model]; !ok {
			n.modelUnavailable[model] = entry.CreatedAt
		}
	}
	if now.Sub(n.modelUnavailableLastSent) < opsFeishuModelUnavailableCooldown {
		return ""
	}
	models := make([]string, 0, len(n.modelUnavailable))
	for model := range n.modelUnavailable {
		models = append(models, model)
	}
	sort.Strings(models)
	n.modelUnavailableLastSent = now
	n.modelUnavailable = make(map[string]time.Time)

	var sb strings.Builder
	_, _ = sb.WriteString("⚠️ 有模型当前没有账号能服务（客户调用会直接 503）\n")
	_, _ = sb.WriteString("涉及模型：")
	_, _ = sb.WriteString(opsFeishuTruncate(strings.Join(models, "、"), opsFeishuErrorDetailMaxRunes))
	_, _ = sb.WriteString("\n常见原因：该模型没挂到任何账号上、账号被分组/渠道定价限制挡住、或账号全部被限流禁用。\n")
	_, _ = sb.WriteString("处理：到「分组管理」确认该模型已加到有账号的分组；账号侧看是否被禁用/余额不足。")
	return sb.String()
}

// recordProbeFailuresLocked 把这一批探针失败记进风暴状态，够门槛时返回要发的汇总文案。
//
// 必须在 n.mu 已加锁的情况下调用（和 enqueue 共用一把锁）：「是否该发」和「记上已发」
// 之间不能有空档，否则同一批会各发一条。
func (n *opsFeishuNotifier) recordProbeFailuresLocked(entries []*OpsInsertErrorLogInput, now time.Time) string {
	if len(entries) == 0 {
		return ""
	}
	storm := &n.storm
	if storm.platforms == nil {
		storm.platforms = make(map[string]struct{})
	}
	if storm.models == nil {
		storm.models = make(map[string]struct{})
	}

	newTimes := make([]time.Time, 0, len(entries))
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		newTimes = append(newTimes, entry.CreatedAt)
		// 平台取 entry.Platform，模型取 Model（空的话退回客户端请求的模型名）。
		if platform := strings.TrimSpace(entry.Platform); platform != "" {
			storm.platforms[platform] = struct{}{}
		}
		if model := strings.TrimSpace(opsFeishuFirstNonEmpty(entry.Model, entry.RequestedModel)); model != "" {
			storm.models[model] = struct{}{}
		}
	}
	if len(newTimes) == 0 {
		return ""
	}

	storm.failures = append(storm.failures, newTimes...)
	// 丢掉滑出窗口的旧时间点：留着它们会让失败次数虚高，也会让状态无限长大。
	storm.failures = opsFeishuStormTrim(storm.failures, now)
	if now.After(storm.latestFailureAt) {
		storm.latestFailureAt = now
	}

	if len(storm.failures) < opsFeishuProbeStormMinFailures {
		return ""
	}
	if !storm.lastAlertAt.IsZero() && now.Sub(storm.lastAlertAt) < opsFeishuProbeStormCooldown {
		// 冷却期内：这一波已经报过了，不重复刷屏，等冷却结束再说。
		// 注意这里**不清空** platforms/models：冷却过后那条汇总要把这一波的影响面一起交代清楚。
		return ""
	}

	// 报「窗口内的次数」而不是「上次报过之后的累计」：消息里写的是
	// 「最近 5 分钟」，写的数和那个时间范围必须对得上。攒在冷却期里、已经滑出窗口的
	// 那些失败不能再算进来（否则会报出一个比窗口还大的数，自己都解释不通）。
	inWindow := len(storm.failures)
	earliest := storm.failures[0]
	latest := storm.failures[len(storm.failures)-1]
	platforms := opsFeishuStormNames(storm.platforms, opsFeishuStormNameMaxEntries)
	models := opsFeishuStormNames(storm.models, opsFeishuStormNameMaxEntries)
	storm.lastAlertAt = now
	// 平台/模型只在「报出去那一刻」清空：这样报的是这一波的影响面，不会越滚越长。
	storm.platforms = make(map[string]struct{})
	storm.models = make(map[string]struct{})
	return buildFeishuProbeStormText(inWindow, platforms, models, earliest, latest)
}

// opsFeishuStormNameMaxEntries 是消息里最多列几个平台/模型名。
//
// 只列 5 个是因为消息要短：列满了会被 opsFeishuTruncate 从尾巴截掉，
// 反而把「时间」那几行挤没了；超过 5 个就写成「等 N 个」。
const opsFeishuStormNameMaxEntries = 5

// opsFeishuStormNames 把去重后的名字排好序、裁到上限，供消息直接拼。
//
// 排序是为了消息稳定（map 遍历顺序是随机的，不排序每次发出来都不一样，
// 测试也没法断言语义）。
func opsFeishuStormNames(set map[string]struct{}, max int) []string {
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	if max <= 0 || len(names) <= max {
		return names
	}
	kept := make([]string, 0, max+1)
	kept = append(kept, names[:max]...)
	kept = append(kept, fmt.Sprintf("等 %d 个", len(names)))
	return kept
}

// opsFeishuStormTrim 只留下 now 往前一个窗口内的失败时间点。
func opsFeishuStormTrim(times []time.Time, now time.Time) []time.Time {
	cutoff := now.Add(-opsFeishuProbeStormWindow)
	kept := make([]time.Time, 0, len(times))
	for _, at := range times {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	return kept
}

// checkProbeStormRecovery 在「报过风暴」且「连续一个窗口没再失败」时给出恢复文案。
//
// 为什么要发恢复：群里的汇总消息本身没有「已过期」的标记，不补一条，主人会一直以为
// 上游还坏着。恢复后状态清空，下一波故障可以重新报。
// now 由调用方传入（可注入），单测就不用真等 5 分钟。
func (n *opsFeishuNotifier) checkProbeStormRecovery(now time.Time) (string, string, bool) {
	if n == nil {
		return "", "", false
	}
	n.mu.Lock()
	storm := &n.storm
	silentFor := now.Sub(storm.latestFailureAt)
	// 只在「确实报过一次」且「已经安静了一整个窗口」时才发恢复。
	if storm.lastAlertAt.IsZero() || silentFor < opsFeishuProbeStormWindow {
		n.mu.Unlock()
		return "", "", false
	}
	text := buildFeishuProbeStormRecoveredText(silentFor)
	url := ""
	if n.cfg != nil && n.cfg.Enabled {
		url = strings.TrimSpace(n.cfg.WebhookURL)
	}
	n.storm = opsFeishuProbeStorm{}
	n.mu.Unlock()
	return text, url, true
}

// ensureProbeStormRecovery 在恢复时刻到了以后叫醒一次自己。
//
// 没用「每秒轮询」是因为恢复时刻可以算出来：最后一次失败 + 一个窗口。
// 一次性睡眠只在那一刻醒来，平时不占 CPU。
func (n *opsFeishuNotifier) ensureProbeStormRecovery() {
	n.stormLoopOnce.Do(func() {
		go func() {
			for {
				n.mu.Lock()
				wait := opsFeishuProbeStormWindow
				if !n.storm.latestFailureAt.IsZero() {
					wait = time.Until(n.storm.latestFailureAt.Add(opsFeishuProbeStormWindow))
				}
				n.mu.Unlock()
				if wait < time.Second {
					wait = time.Second
				}
				// 每分钟最多醒一次；失败还在来时每次都会把等待重置回去。
				if wait > time.Minute {
					wait = time.Minute
				}
				time.Sleep(wait)
				if text, url, ok := n.checkProbeStormRecovery(time.Now()); ok {
					n.deliver(url, text, time.Now())
				}
			}
		}()
	})
}

func (n *opsFeishuNotifier) ensureFlusher() {
	n.flushOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(opsFeishuFlushInterval)
			defer ticker.Stop()
			for range ticker.C {
				n.flush(time.Now())
			}
		}()
	})
}

// flush 把到期（或等太久）的合并项发出去，返回实际发出去的文案。
// now 可注入，方便单测不依赖真实时间。
func (n *opsFeishuNotifier) flush(now time.Time) []string {
	n.mu.Lock()
	due := make([]*opsFeishuPendingError, 0, len(n.pending))
	for signature, pending := range n.pending {
		if !pending.dueAt.After(now) || now.Sub(pending.firstSeen) > opsFeishuPendingMaxAge {
			due = append(due, pending)
			delete(n.pending, signature)
		}
	}
	cfg := n.cfg
	n.mu.Unlock()

	sent := make([]string, 0, len(due)+1)

	// 恢复通知要走这里发：报过风暴之后如果一直没再失败，得有人把「已恢复」补上，
	// 不然群里那条告警会一直挂着，变成假警报。
	if text, url, ok := n.checkProbeStormRecovery(now); ok {
		if n.send(url, text, now) {
			sent = append(sent, text)
		}
	}

	if len(due) == 0 || cfg == nil || !cfg.Enabled {
		return sent
	}
	url := strings.TrimSpace(cfg.WebhookURL)
	if url == "" {
		return sent
	}

	for _, pending := range due {
		text := buildFeishuErrorText(&pending.sample, pending.count, pending.firstSeen)
		if n.send(url, text, now) {
			sent = append(sent, text)
		}
	}
	return sent
}

func (n *opsFeishuNotifier) deliver(url, text string, now time.Time) bool {
	if n == nil {
		return false
	}
	return n.send(url, text, now)
}

func (n *opsFeishuNotifier) send(url, text string, now time.Time) bool {
	if !n.limiter.Allow(now) {
		log.Printf("[OpsFeishu] hourly rate limit reached, dropping alert")
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), opsFeishuWebhookTimeout)
	defer cancel()
	if err := sendFeishuWebhookText(ctx, url, text); err != nil {
		log.Printf("[OpsFeishu] send failed: %v", err)
		return false
	}
	return true
}

// notifyFeishuErrors 是错误日志落库之后的旁路动作：只把数据交给通知器，
// 真正的 HTTP 推送由通知器自己的 goroutine 完成。任何异常都不允许影响落库。
func (s *OpsService) notifyFeishuErrors(ctx context.Context, entries []*OpsInsertErrorLogInput) {
	if s == nil || s.feishuNotifier == nil || len(entries) == 0 {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[OpsFeishu] notify panic: %v", r)
		}
	}()
	s.feishuNotifier.enqueue(ctx, entries, time.Now())
}

// =========================
// 消息拼装 / 发送
// =========================

func opsFeishuErrorSignature(entry *OpsInsertErrorLogInput) string {
	if entry == nil {
		return ""
	}
	message := strings.TrimSpace(entry.ErrorMessage)
	if message == "" && entry.UpstreamErrorMessage != nil {
		message = strings.TrimSpace(*entry.UpstreamErrorMessage)
	}
	message = strings.ToLower(opsFeishuTruncate(opsFeishuOneLine(message), opsFeishuSignatureMsgMaxRunes))
	return fmt.Sprintf("%s|%s|%d|%s|%s|%s",
		strings.TrimSpace(entry.ErrorPhase),
		strings.TrimSpace(entry.ErrorType),
		entry.StatusCode,
		strings.TrimSpace(entry.Platform),
		strings.TrimSpace(entry.Model),
		message,
	)
}

// opsFeishuReason 是一条告警的「一句话原因」。
type opsFeishuReason struct {
	// short 是第一行的短句，主人一眼要看到的就是它。
	short string
	// cause 是第二行的解释，说清「谁的问题、大概因为什么」。
	cause string
}

// opsFeishuReasonTable 把内部的 阶段 + 类型 + 状态码 翻译成大白话。
//
// 为什么要这张表：以前消息里直接打 "upstream_error"、打 "P1"，主人看不懂还得回来问。
// 表里查不到的走 opsFeishuReasonFallback，**绝不允许把 error_type 原样吐出去**。
//
// 以后要加一种错误：照着上面的样子加一行，short 用「什么地方出了什么事」的短句。
var opsFeishuReasonTable = map[string]opsFeishuReason{
	// cause 为空 = 不额外补一行「说明」。
	//
	// 标题已经把问题说清楚了（「上游返回错误」），再补一句「是上游的问题、不是我们的」
	// 属于废话 —— 主人 2026-11-23 原话：「直接说问题，不需要澄清责任界限」。
	// 只有**能告诉他下一步看哪**的说明才留（例如「检查账号池」），其余一律留空。
	"upstream|upstream_error": {
		short: "上游返回错误",
	},
	"upstream|probe_failed": {
		short: "上游探测超时",
	},
	"upstream|api_error": {
		short: "上游响应异常",
		cause: "上游回了内容但不符合预期。",
	},
	"routing|api_error": {
		short: "没有可用账号",
		cause: "检查账号池与分组配置。",
	},
	"internal|api_error": {
		short: "平台内部出错",
		cause: "看服务日志定位。",
	},
	"request|rate_limit_error": {
		short: "触发限流",
		cause: "请求太密集，稍后自动恢复。",
	},
	"request|invalid_request_error": {
		short: "客户请求参数有误",
	},
	"auth|authentication_error": {
		short: "客户密钥无效",
	},
	"request|billing_error": {
		short: "客户余额不足",
	},
	"request|subscription_error": {
		short: "客户订阅已到期",
	},
}

// opsFeishuReasonFallback 是查不到对应行时的兜底。
//
// 兜底也要说人话：以前的做法是直接把 error_type（比如 xxx_error）拼进消息，
// 主人看到的是一串英文代码。这里只分「上游侧 / 我们自己的平台 / 客户侧」三种说法。
func opsFeishuReasonFallback(phase string) opsFeishuReason {
	switch phase {
	case "upstream", "network":
		return opsFeishuReason{short: "上游服务出错"}
	case "auth", "account_auth", "request":
		return opsFeishuReason{short: "客户请求被拒"}
	default:
		return opsFeishuReason{
			short: "平台内部出现问题",
			cause: "看服务日志定位。",
		}
	}
}

// opsFeishuErrorReason 决定这条错误该说哪句人话。
//
// 先按「阶段 + 类型」精确查表，查不到再退回按类型查（阶段有时分类得不准，
// 但类型是准的），最后才是兜底。状态码只用来微调措辞。
func opsFeishuErrorReason(entry *OpsInsertErrorLogInput) opsFeishuReason {
	if entry == nil {
		return opsFeishuReasonFallback("")
	}
	phase := strings.TrimSpace(entry.ErrorPhase)
	errType := strings.TrimSpace(entry.ErrorType)

	if reason, ok := opsFeishuReasonTable[phase+"|"+errType]; ok {
		if phase == "upstream" && errType == "upstream_error" {
			// 上游错误带上真实状态码，「上游返回 503」比「上游返回错误」有用得多。
			code := entry.StatusCode
			if code == 0 && entry.UpstreamStatusCode != nil {
				code = *entry.UpstreamStatusCode
			}
			if code > 0 {
				reason.short = fmt.Sprintf("上游返回 %d", code)
			}
		}
		return reason
	}

	for key, reason := range opsFeishuReasonTable {
		if strings.HasSuffix(key, "|"+errType) {
			return reason
		}
	}
	return opsFeishuReasonFallback(phase)
}

// buildFeishuErrorText 拼一条给人看的告警。
//
// 三条规矩：
//  1. **第一行就是原因**（「上游返回 503」这种），主人扫一眼就知道出什么事；
//  2. 只留中文标签的有用信息（时间 / 影响 / 上游 / 说明 / 请求ID），
//     不再打印 error_type、error_phase、P1/P2/P3 这些代码串；
//  3. 不含客户的 Key / 密码 / 请求体（保持原有行为）。
func buildFeishuErrorText(entry *OpsInsertErrorLogInput, count int, firstSeen time.Time) string {
	if entry == nil {
		return ""
	}
	ts := entry.CreatedAt
	if ts.IsZero() {
		ts = firstSeen
	}
	if ts.IsZero() {
		ts = time.Now()
	}

	reason := opsFeishuErrorReason(entry)
	// 标题只用「原因」这一句，级别标签（P1/P2/P3）不再出现。
	lines := []string{"【辰数告警】" + reason.short}

	platformModel := make([]string, 0, 2)
	if platform := strings.TrimSpace(entry.Platform); platform != "" {
		platformModel = append(platformModel, "平台："+platform)
	}
	if model := strings.TrimSpace(opsFeishuFirstNonEmpty(entry.Model, entry.RequestedModel)); model != "" {
		platformModel = append(platformModel, "模型："+model)
	}

	lines = append(lines, "时间："+ts.Format("2006-01-02 15:04:05"))
	if len(platformModel) > 0 {
		lines = append(lines, "影响："+strings.Join(platformModel, "　"))
	}

	if upstream := opsFeishuUpstreamLine(entry); upstream != "" {
		lines = append(lines, "上游："+upstream)
	}
	// 说明只在「能告诉你下一步看哪」时才出现；标题已经把问题说完的就不补废话。
	if strings.TrimSpace(reason.cause) != "" {
		lines = append(lines, "说明："+reason.cause)
	}

	ids := make([]string, 0, 3)
	if entry.UserID != nil {
		ids = append(ids, fmt.Sprintf("用户ID：%d", *entry.UserID))
	}
	if entry.AccountID != nil {
		ids = append(ids, fmt.Sprintf("账号ID：%d", *entry.AccountID))
	}
	if requestID := strings.TrimSpace(opsFeishuFirstNonEmpty(entry.RequestID, entry.ClientRequestID)); requestID != "" {
		ids = append(ids, "请求ID："+requestID)
	}
	if len(ids) > 0 {
		lines = append(lines, strings.Join(ids, "　"))
	}

	if count > 1 {
		lines = append(lines, fmt.Sprintf("次数：%d（窗口内相同错误已合并，首次 %s）", count, firstSeen.Format("15:04:05")))
	}
	return opsFeishuTruncate(strings.Join(lines, "\n"), opsFeishuMessageMaxRunes)
}

// opsFeishuUpstreamLine 拼「上游：」那一行：域名优先（一眼看出是哪家），
// 其次是入站/上游端点，最后才是上游自己回的那句话。
func opsFeishuUpstreamLine(entry *OpsInsertErrorLogInput) string {
	if entry == nil {
		return ""
	}
	parts := make([]string, 0, 3)
	if host := opsFeishuUpstreamHost(entry.UpstreamEndpoint); host != "" {
		parts = append(parts, host)
	}
	if endpoint := opsFeishuEndpointLine(entry); endpoint != "" {
		parts = append(parts, endpoint)
	}
	if entry.UpstreamStatusCode != nil {
		parts = append(parts, fmt.Sprintf("上游状态码：%d", *entry.UpstreamStatusCode))
	}
	if entry.UpstreamErrorMessage != nil {
		if msg := opsFeishuTruncate(opsFeishuOneLine(*entry.UpstreamErrorMessage), opsFeishuErrorDetailMaxRunes); msg != "" {
			parts = append(parts, msg)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "　")
}

// opsFeishuUpstreamHost 从上游地址里抠出主机名。
//
// 上游字段有时是完整 URL（https://api.xxx.com/v1/chat/completions），有时是相对路径
// （/v1/chat/completions）。相对路径没有域名，就返回空，不去瞎猜。
func opsFeishuUpstreamHost(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return ""
	}
	return parsed.Host
}

// opsFeishuClockTime 只显示时分秒：同一天内的告警，写日期是多余的。
func opsFeishuClockTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.Format("15:04:05")
}

// buildFeishuProbeStormText 拼「探针超时风暴」的汇总消息。
//
// 这条要回答五个问题：失败了多少次、最近多久内、影响几个模型、哪些平台、
// 从什么时候到什么时候。最后给一句结论 —— 主人要的是「是不是上游出事了」，
// 不是一串代码。
func buildFeishuProbeStormText(failures int, platforms, models []string, earliest, latest time.Time) string {
	lines := []string{"【辰数告警】上游疑似出问题"}
	// 只报一个次数（窗口内的），窗口长度和模型个数放括号里当背景。
	// 之前窗口次数和累计次数并排写，门槛刚到时两个数一样，读起来像复制粘贴。
	lines = append(lines, fmt.Sprintf("探测失败 %d 次（最近 %s，涉及 %d 个模型）",
		failures, opsFeishuDurationWords(opsFeishuProbeStormWindow), len(models)))

	// 只列名字，不加「平台：」前缀；这一行本来就是「哪些平台」。
	if len(platforms) > 0 {
		lines = append(lines, "平台："+strings.Join(platforms, "、"))
	}
	if len(models) > 0 {
		lines = append(lines, "模型："+strings.Join(models, "、"))
	}

	span := opsFeishuClockTime(earliest) + " ~ " + opsFeishuClockTime(latest)
	lines = append(lines, "时间："+span)
	// 这里原先还有一句「多半是上游不稳定、不是单个渠道的问题」——属于替主人下结论 + 划责任，
	// 2026-11-23 主人要求去掉：标题「上游疑似出问题」加上次数/平台/模型，问题本身已经说完了。
	return opsFeishuTruncate(strings.Join(lines, "\n"), opsFeishuMessageMaxRunes)
}

// buildFeishuProbeStormRecoveredText 拼「上游已恢复」的短消息。
func buildFeishuProbeStormRecoveredText(silentFor time.Duration) string {
	lines := []string{
		"【辰数告警】上游已恢复",
		// 措辞和风暴消息一致：时长直接由 opsFeishuDurationWords 带出单位，
		// 不要在格式串里再手写「分钟」，否则会拼出「5 分钟 分钟」这种重复。
		"已连续 " + opsFeishuDurationWords(silentFor) + "没有出现探测失败。",
	}
	return opsFeishuTruncate(strings.Join(lines, "\n"), opsFeishuMessageMaxRunes)
}

// opsFeishuDurationWords 把时长说成「5 分钟」这种人话，而不是「5m0s」。
func opsFeishuDurationWords(d time.Duration) string {
	if d <= 0 {
		return "刚刚"
	}
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	}
	return fmt.Sprintf("%d 小时", int(d.Hours()))
}

func opsFeishuEndpointLine(entry *OpsInsertErrorLogInput) string {
	inbound := strings.TrimSpace(opsFeishuFirstNonEmpty(entry.InboundEndpoint, entry.RequestPath))
	upstream := strings.TrimSpace(entry.UpstreamEndpoint)
	switch {
	case inbound != "" && upstream != "" && inbound != upstream:
		return "端点：入站 " + inbound + " → 上游 " + upstream
	case inbound != "":
		return "端点：入站 " + inbound
	case upstream != "":
		return "端点：上游 " + upstream
	default:
		return ""
	}
}

// sendFeishuWebhookText 发一条 text 类型的群消息。
// 判定成功的依据不止 HTTP 200：飞书失败时也回 200，靠 body 里的 code/StatusCode 区分。
func sendFeishuWebhookText(ctx context.Context, webhookURL, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	payload := map[string]any{
		"msg_type": "text",
		"content":  map[string]string{"text": opsFeishuTruncate(text, opsFeishuMessageMaxRunes)},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := opsFeishuHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("feishu webhook http %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var parsed struct {
		Code          *int   `json:"code"`
		Msg           string `json:"msg"`
		StatusCode    *int   `json:"StatusCode"`
		StatusMessage string `json:"StatusMessage"`
	}
	if err := json.Unmarshal(raw, &parsed); err == nil {
		if parsed.Code != nil && *parsed.Code != 0 {
			return fmt.Errorf("feishu webhook error code=%d msg=%s", *parsed.Code, parsed.Msg)
		}
		if parsed.StatusCode != nil && *parsed.StatusCode != 0 {
			return fmt.Errorf("feishu webhook error status=%d msg=%s", *parsed.StatusCode, parsed.StatusMessage)
		}
	}
	return nil
}

// opsFeishuOneLine 把多行文本压成一行：告警里每个字段占一行，字段内部不该再换行。
func opsFeishuOneLine(value string) string {
	replacer := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ")
	return strings.TrimSpace(replacer.Replace(value))
}

func opsFeishuTruncate(value string, maxRunes int) string {
	value = strings.TrimSpace(value)
	if maxRunes <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	return string(runes[:maxRunes]) + "…"
}

func opsFeishuFirstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
