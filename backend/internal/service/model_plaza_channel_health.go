package service

import (
	"context"
	"log/slog"
	"math"
	"net/url"
	"strings"
	"time"
)

// 这个文件是「模型广场 → 每个模型带一条渠道健康条」的数据来源。
//
// 一句话说明白它干什么：把渠道监控那边已经跑出来的探测结果，按「分组 + 模型」
// 折算成一条健康状态，挂到广场每个模型上，让前端在价格上面画一条彩色健康条。
//
// 三条硬规矩（改之前先看）：
//  1. 广场主路径不许被监控拖慢：所有查询都走内存缓存（默认 60 秒），而且同一时刻
//     只有一个请求真的去查库（singleflight 那种效果），其它请求直接拿旧数据。
//  2. 只读、不写、不新增依赖：SQL 全部写在 service 层（接口 ModelPlazaChannelHealthSource），
//     走的是已注入的 *sql.DB；不碰 ent 生成代码、不碰迁移。
//  3. 出错就降级成 unknown，绝不把广场接口整页打挂。

// ---- 健康档位阈值 ----
//
// 成功率（0~100）落到哪一档，全平台只有这一处定义，前端只认字符串不自己算。
// 取值理由：>=95 是「基本没坏过」；80~95 属于偶尔失败、还能用；<80 说明
// 五次里要坏一次以上，用户能明显感觉到，直接标红。窗口内一次探测都没有
// （或者压根没有对应监控）就是 unknown，前端画灰色「—」。
// 想调档位就改这三个数，别在前端另写一套判定。
const (
	// PlazaChannelHealthHealthyMin 成功率 >= 这个值算 healthy（绿）。
	PlazaChannelHealthHealthyMin = 95.0
	// PlazaChannelHealthWarningMin 成功率 >= 这个值算 warning（黄）；低于它算 critical（红）。
	PlazaChannelHealthWarningMin = 80.0
)

// 健康档位字符串（与前端三档颜色 + 灰色一一对应）。
const (
	PlazaChannelHealthStateHealthy  = "healthy"
	PlazaChannelHealthStateWarning  = "warning"
	PlazaChannelHealthStateCritical = "critical"
	PlazaChannelHealthStateUnknown  = "unknown"
)

// 健康条的内部调参（不对接口暴露）。
const (
	// plazaChannelHealthCacheTTL 缓存多久重新查一次库。
	// 60 秒的理由：监控本身最快 15 秒探一次，放大到 60 秒用户几乎看不出延迟，
	// 但数据库压力能降到 1/60。
	plazaChannelHealthCacheTTL = 60 * time.Second
	// plazaChannelHealthStaleTTL 数据库查失败时，旧数据还能继续用多久。
	// 超过这个时间就拿不出来了，全部降级成 unknown（宁可显示灰色，也不显示陈年数据）。
	plazaChannelHealthStaleTTL = 10 * time.Minute
	// plazaChannelHealthWindowDays 成功率统计窗口（天）。
	plazaChannelHealthWindowDays = 7
	// plazaChannelHealthQueryTimeout 单次刷新的上限，超时就当这次刷新失败。
	plazaChannelHealthQueryTimeout = 5 * time.Second
	// plazaChannelHealthProbeLimit 每个 (监控, 模型) 最多带多少根脉冲。
	// 60 的理由：广场卡片上那排竖条一行大概就放得下 60 根，再多前端要么压缩到看不清、
	// 要么横向滚动；同时 60 条也就是「近 1 小时的 15 秒探测」，正好覆盖用户关心的时段。
	plazaChannelHealthProbeLimit = 60
	// plazaChannelHealthProbeQueryTimeout 探测序列那一路查询自己的上限。
	// 单独掐 2 秒（比主查询的 5 秒短）：成功率那一路才是健康条的主信息，
	// 脉冲条只是装饰，宁可这次不画，也不能让它把整个广场请求拖住。
	plazaChannelHealthProbeQueryTimeout = 2 * time.Second
)

// ---- 对外的数据结构 ----

// PlazaChannelHealth 广场模型上挂的那条渠道健康信息。
//
// 注意 SuccessRate / SampleCount / CheckedAt 用指针：查不到监控时它们要是 JSON null
// （前端显示灰色「—」），不能是 0（0 会被读成「成功率 0，全坏」）。
type PlazaChannelHealth struct {
	// State 健康档位：healthy | warning | critical | unknown。
	State string
	// SuccessRate 窗口内成功率，0~100；无样本为 nil。
	SuccessRate *float64
	// SampleCount 窗口内样本数（探测次数）；无样本为 0。
	SampleCount int
	// CheckedAt 最近一次探测时间；无样本为 nil。
	CheckedAt *time.Time
	// ChannelName 这条数据来自哪个渠道监控。
	ChannelName string
	// Upstream 上游站点域名，例如 api.anthropic.com（只有主机名，不含路径和参数）。
	Upstream string
	// Probes 最近若干次真实探测的状态序列，**最旧 → 最新**（前端左旧右新），
	// 元素就是 channel_monitor_histories.status 原值（operational | degraded | failed | error），
	// 这一层不做二次归类，免得前端画的颜色和监控后台对不上。
	//
	// 硬约定：这个切片**永远不是 nil** —— 一条历史都没有时是长度为 0 的切片（JSON 里就是 []）。
	// 原因：广场响应里 probes 必须始终存在（前端用 probes.length 判断画不画脉冲条），
	// 一旦这里退化成 nil，DTO 就会输出 null，前端得额外写「null 或空数组」两套判断。
	// 每个 (监控, 模型) 最多 plazaChannelHealthProbeLimit 根（卡片一行放得下的宽度）。
	Probes []string

	// sourceMonitorID 这条健康数据是哪条渠道监控给的（择优规则里的赢家）。
	// 只在 service 内部用（对外 JSON 不给这个 id），脉冲序列要靠它定位到「同一条监控」的历史。
	sourceMonitorID int64
}

// plazaChannelHealthKey 缓存表的键：同一个模型在不同分组里可能来自不同渠道，
// 所以必须按「分组 + 模型」查，不能只按模型名。
type plazaChannelHealthKey struct {
	GroupID int64
	Model   string
}

// PlazaChannelHealthSnapshot 渠道健康数据快照。
//
// 只有 service 自己往里填（Handler 只读），所以字段用 map 也够，但这里仍然
// 给了一个取数方法，避免调用方自己处理空 map / 空快照。
type PlazaChannelHealthSnapshot struct {
	items     map[plazaChannelHealthKey]PlazaChannelHealth
	LoadedAt  time.Time
	Refreshed bool // 是不是刚查完库的（测试和日志用）
}

// Lookup 按 (分组, 模型) 取一条健康信息；没有就返回 unknown（而不是零值，
// 免得前端拿到空字符串）。
//
// 兜底的 unknown 也把 Probes 摆成长度为 0 的切片（不是 nil）：Lookup 是唯一出口，
// 这里守住「Probes 永不为 nil」，上面各处就不必再各写一遍兜底。
func (s *PlazaChannelHealthSnapshot) Lookup(groupID int64, model string) PlazaChannelHealth {
	if s == nil || s.items == nil {
		return PlazaChannelHealth{State: PlazaChannelHealthStateUnknown, Probes: []string{}}
	}
	if h, ok := s.items[plazaChannelHealthKey{GroupID: groupID, Model: model}]; ok {
		return h
	}
	return PlazaChannelHealth{State: PlazaChannelHealthStateUnknown, Probes: []string{}}
}

// Size 快照里有多少条（日志 / 测试用）。
func (s *PlazaChannelHealthSnapshot) Size() int {
	if s == nil {
		return 0
	}
	return len(s.items)
}

// ModelPlazaChannelHealthSource 查渠道健康原始数据用的接口。
//
// 放在 service 包里而不是 repository 包里，是因为：查询只有一条只读 SQL，
// 又需要 *sql.DB 这个依赖；把它写成接口后，ModelPlazaService 的单测可以直接
// 塞假数据，不用起数据库。真正干活的是 repository 包里那个很小的实现。
//
// 这个接口只承诺「成功率那一路」，**唯一实现**（plazaChannelHealthSource）另外还实现了
// ModelPlazaChannelHealthProbeSource 取探测序列（画脉冲条用）。为什么不把两个方法并进
// 同一个接口：实现类型藏在 NewPlazaChannelHealthSource 的函数签名里，加方法就得同步改
// 那条构造链；而探测序列是「可有可无的增强」，单独一个小接口用类型断言探一下就行 ——
// 探不到就退化成空序列，广场照常出数（也方便老的单测假体继续跑）。
type ModelPlazaChannelHealthSource interface {
	// LoadModelPlazaChannelHealth 一次批量查出所有渠道监控 + 窗口内成功率，
	// 返回的结果是**还没按模型/分组整理**的原始行。
	LoadModelPlazaChannelHealth(ctx context.Context, windowStart time.Time, now time.Time) ([]PlazaChannelHealthSourceRow, error)
}

// ModelPlazaChannelHealthProbeSource 取「最近若干次探测状态」的窄接口（脉冲条专用）。
//
// 语义与 Pro 页脉冲条完全一致（见 repository/channel_monitor_v1_matrix_repo.go 里
// 「每个监控取最新 N 条」那段注释）：**没有时间窗口**，就是该 (监控, 模型) 最近 N 次真实探测，
// 与任何档位无关，也不做时间分桶 —— 有几次探测就画几根。
type ModelPlazaChannelHealthProbeSource interface {
	// LoadModelPlazaChannelHealthProbes 一次批量查完所有目标 (监控, 模型) 的最近探测状态，
	// 每个元素按 checked_at 升序（最旧 → 最新）。没有任何历史的键**不会出现在 map 里**
	// （调用方按空序列兜底）。
	LoadModelPlazaChannelHealthProbes(ctx context.Context, keys []ModelPlazaChannelHealthProbeKey, limit int) (map[ModelPlazaChannelHealthProbeKey][]string, error)
}

// ModelPlazaChannelHealthProbeKey 探测序列的定位键。
//
// 为什么分区键必须带上 model：histories 表是「一个监控 × 一个模型 = 一行一次探测」，
// 同一条监控挂了 3 个模型，只按 monitor_id 分组会把 3 个模型的历史混成一串，
// 那根脉冲条就成了假数据 —— 这条是本次改动最容易错的地方。
type ModelPlazaChannelHealthProbeKey struct {
	MonitorID int64
	Model     string
}

// PlazaChannelHealthSourceRow 原始行：一条「渠道监控 × 探测模型」的窗口统计。
type PlazaChannelHealthSourceRow struct {
	MonitorID   int64
	MonitorName string
	// Platform 平台大类：监控上自己的 platform 列已经上线时优先用它，
	// 还没上线（空串）就用 provider 兜底。
	Platform string
	// GroupID 该监控在广场里代表哪个分组；nil 表示还没指定。
	GroupID   *int64
	Model     string
	Upstream  string
	Total     int64
	Succeeded int64
	CheckedAt *time.Time
}

// ---- 结果换算 ----

// plazaChannelHealthRate 由窗口内的成功数/总数算成功率（0~100）；没有样本返回 nil。
func plazaChannelHealthRate(total, succeeded int64) *float64 {
	if total <= 0 {
		return nil
	}
	// 防御一下：万一 SQL 侧把成功数算多了，别让前端看到 103% 这种东西。
	if succeeded < 0 {
		succeeded = 0
	}
	if succeeded > total {
		succeeded = total
	}
	// 保留一位小数就够了，前端只用来显示；保留原始精度反而会出现 99.999% 这种看着别扭的数。
	rate := math.Round(float64(succeeded)/float64(total)*1000) / 10
	return &rate
}

// plazaChannelHealthState 把成功率换成档位；rate 为 nil（无样本）就是 unknown。
// 这个函数就是「阈值判定」的唯一入口，单测直接打它。
func plazaChannelHealthState(rate *float64) string {
	if rate == nil {
		return PlazaChannelHealthStateUnknown
	}
	switch {
	case *rate >= PlazaChannelHealthHealthyMin:
		return PlazaChannelHealthStateHealthy
	case *rate >= PlazaChannelHealthWarningMin:
		return PlazaChannelHealthStateWarning
	default:
		return PlazaChannelHealthStateCritical
	}
}

// plazaChannelHealthUpstream 把监控里存的 endpoint 削成「主机名」，只留域名。
//
// 为什么要削：endpoint 里可能带 path、query（有些人会把 key 拼在 query 上），
// 广场是给所有用户看的公开页面，直接透出完整地址等于把上游信息送出去。
// 所以这里只保留 host；连端口都不带（端口用来区分部署，没必要给用户看）。
// 解析不出来（比如填的是内网别名、缺协议头）就返回空串，前端不显示。
func plazaChannelHealthUpstream(endpoint string) string {
	raw := strings.TrimSpace(endpoint)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		// 没写协议的（比如 api.example.com）补一个再解析，不然 url.Parse 会把它当成路径。
		raw = "https://" + strings.TrimPrefix(raw, "//")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return ""
	}
	// 去掉常见的 www. 前缀：用户看到的应该是 api.anthropic.com，不是 www.api.anthropic.com。
	host = strings.TrimPrefix(host, "www.")
	return host
}

// plazaChannelHealthModels 把一条监控「管哪些模型」列出来：primary_model + extra_models。
//
// 返回值去重并保持原顺序；空名字直接丢掉（历史数据里有手滑存空串的）。
func plazaChannelHealthModels(primary string, extra []string) []string {
	seen := make(map[string]struct{}, len(extra)+1)
	out := make([]string, 0, len(extra)+1)
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	add(primary)
	for _, m := range extra {
		add(m)
	}
	return out
}

// buildPlazaChannelHealthSnapshot 把原始行按「分组 + 模型」折成一张表。
//
// 匹配规则（与任务书的约定一致）：
//  1. 一条监控管到某个模型 = 它的 primary_model / extra_models 里有这个模型，
//     或者渠道监控里给它单独配了探针（model_probes，由 SQL 侧并进来 —— 并为一行）。
//  2. 同一个分组下、同一个模型如果被多条监控覆盖，取成功率最高的那条。
//     理由：广场是「橱窗」，要回答的是「这个模型在我们这儿，用户多半能不能用上」；
//     几条监控里但凡有一条稳定，用户就有得选（调度会避开坏的那条），
//     取平均反而会把一条常年挂的备用监控的坏运气算到用户头上。
//  3. 成功率一样时按监控 ID 小的优先，保证每次刷新结果稳定（不然前端会看到名字乱跳）。
//  4. 平台对不上（监控的 platform 和模型所在平台不同）的行直接丢掉，免得
//     openai 的监控去给 anthropic 模型背书。
func buildPlazaChannelHealthSnapshot(rows []PlazaChannelHealthSourceRow) map[plazaChannelHealthKey]PlazaChannelHealth {
	out := make(map[plazaChannelHealthKey]PlazaChannelHealth, len(rows))
	for _, row := range rows {
		if row.GroupID == nil {
			// 没在广场里指定分组 = 这条监控只给后台看，不参与广场展示。
			continue
		}
		model := strings.TrimSpace(row.Model)
		if model == "" {
			continue
		}
		rate := plazaChannelHealthRate(row.Total, row.Succeeded)
		candidate := PlazaChannelHealth{
			State:       plazaChannelHealthState(rate),
			SuccessRate: rate,
			SampleCount: int(row.Total),
			CheckedAt:   row.CheckedAt,
			ChannelName: strings.TrimSpace(row.MonitorName),
			Upstream:    plazaChannelHealthUpstream(row.Upstream),
			// 先摆一个长度为 0 的切片（不是 nil）：脉冲序列默认「没有」就是空数组。
			// 真正有历史的模型，随后由 attachPlazaChannelHealthProbes 填进来。
			Probes:          []string{},
			sourceMonitorID: row.MonitorID,
		}
		key := plazaChannelHealthKey{GroupID: *row.GroupID, Model: model}
		if existing, ok := out[key]; ok && !plazaChannelHealthCandidateBetter(candidate, existing, row.MonitorID, existing.sourceMonitorID) {
			continue
		}
		out[key] = candidate
	}
	return out
}

// plazaChannelHealthCandidateBetter 判断新来的候选要不要顶掉已存的。
// 规则见 buildPlazaChannelHealthSnapshot 注释第 2、3 条：成功率高的赢；
// 都没样本时比样本数（有样本的优先）；完全打平按 monitorID 小的赢。
//
// candidateID / existingID 是两条候选各自的监控 id，只用来打破平局；
// 平局必须有个确定的赢家 —— 否则同一份数据每次刷新可能换条监控，
// 前端会看到渠道名和脉冲条一起乱跳（脉冲序列是按赢家那条监控取的）。
func plazaChannelHealthCandidateBetter(candidate, existing PlazaChannelHealth, candidateID, existingID int64) bool {
	// 有样本的优先于没样本的：unknown 不该盖掉一个真实的健康度。
	if candidate.SuccessRate == nil && existing.SuccessRate != nil {
		return false
	}
	if candidate.SuccessRate != nil && existing.SuccessRate == nil {
		return true
	}
	if candidate.SuccessRate != nil && existing.SuccessRate != nil {
		if *candidate.SuccessRate > *existing.SuccessRate {
			return true
		}
		if *candidate.SuccessRate < *existing.SuccessRate {
			return false
		}
	}
	if candidate.SampleCount != existing.SampleCount {
		return candidate.SampleCount > existing.SampleCount
	}
	// 到这里两边打平；由于遍历顺序不保证，用 monitorID 兜一个确定性（越小越优先）。
	return candidateID < existingID
}

// plazaChannelHealthPlatformMatches 判断监控平台和模型平台算不算同一个。
//
// 监控侧（迁移 257）用的是「平台大类」写法（openai / anthropic / google / xai …），
// 广场侧沿用渠道自己的平台枚举（gemini / grok …），两边对不上名。这里只做最小映射，
// 不认识的平台一律放行（宁可多显示一条，也不要因为改写名字把健康条整条弄丢）。
func plazaChannelHealthPlatformMatches(monitorPlatform, modelPlatform string) bool {
	monitorPlatform = strings.ToLower(strings.TrimSpace(monitorPlatform))
	modelPlatform = strings.ToLower(strings.TrimSpace(modelPlatform))
	if monitorPlatform == "" || modelPlatform == "" {
		return true
	}
	if monitorPlatform == modelPlatform {
		return true
	}
	switch monitorPlatform {
	case "google":
		return modelPlatform == PlatformGemini
	case "xai":
		return modelPlatform == PlatformGrok
	case PlatformGrok:
		return modelPlatform == "xai"
	case PlatformGemini:
		return modelPlatform == "google"
	}
	return false
}

// ---- 缓存与刷新 ----

// ChannelHealthSnapshot 取「当前能用的」渠道健康快照。
//
// 流程（每次广场请求都会走一遍）：
//  1. 拿读锁看缓存还新不新（60 秒内），新就直接返回 —— 99% 的请求停在这一步，
//     不碰数据库。
//  2. 缓存过期或还没有：先抢刷新锁。抢到的人去查库；没抢到的人不排队，
//     直接拿手上那份旧数据先返回（先让页面出来，下次再新）。
//  3. 查库失败：旧数据还在 10 分钟保质期内就继续用，同时记一条 warn；
//     超出保质期就返回空快照（所有模型显示 unknown）。
//
// 返回值永远不是 nil，调用方不需要判空。
func (s *ModelPlazaService) ChannelHealthSnapshot(ctx context.Context) *PlazaChannelHealthSnapshot {
	now := time.Now()

	s.channelHealthMu.RLock()
	cached := s.channelHealthCache
	source := s.channelHealthSource
	s.channelHealthMu.RUnlock()

	if source == nil {
		return &PlazaChannelHealthSnapshot{items: map[plazaChannelHealthKey]PlazaChannelHealth{}, LoadedAt: now}
	}
	if cached != nil && now.Sub(cached.LoadedAt) < plazaChannelHealthCacheTTL {
		return cached
	}

	// 抢刷新权：抢不到说明别人正在查，别重复查库（也别让请求卡住）。
	if !s.channelHealthRefreshMu.TryLock() {
		if cached != nil && now.Sub(cached.LoadedAt) < plazaChannelHealthStaleTTL {
			return cached
		}
		return &PlazaChannelHealthSnapshot{items: map[plazaChannelHealthKey]PlazaChannelHealth{}, LoadedAt: now}
	}
	defer s.channelHealthRefreshMu.Unlock()

	// 抢到锁之前别人可能已经刷完了，再看一眼，避免连着查两次库。
	s.channelHealthMu.RLock()
	cached = s.channelHealthCache
	s.channelHealthMu.RUnlock()
	if cached != nil && time.Since(cached.LoadedAt) < plazaChannelHealthCacheTTL {
		return cached
	}

	fresh, err := s.refreshChannelHealth(ctx, source)
	if err != nil {
		slog.Warn("model_plaza_channel_health_refresh_failed", "error", err)
		if cached != nil && time.Since(cached.LoadedAt) < plazaChannelHealthStaleTTL {
			return cached
		}
		return &PlazaChannelHealthSnapshot{items: map[plazaChannelHealthKey]PlazaChannelHealth{}, LoadedAt: now}
	}
	return fresh
}

// refreshChannelHealth 真正去查库并整理成快照。
//
// 一次刷新最多两条 SQL：① 批量取成功率（必须有）；② 批量取脉冲序列（可选，见下）。
// 没有任何循环里发 SQL 的地方，所以广场再怎么加监控也不会退化成 N+1。
func (s *ModelPlazaService) refreshChannelHealth(ctx context.Context, source ModelPlazaChannelHealthSource) (*PlazaChannelHealthSnapshot, error) {
	now := time.Now().UTC()
	windowStart := now.AddDate(0, 0, -plazaChannelHealthWindowDays)

	// 刷新超时要自己掐：广场是用户点开就看，不能让监控查询把它拖住。
	queryCtx, cancel := context.WithTimeout(ctx, plazaChannelHealthQueryTimeout)
	defer cancel()

	rows, err := source.LoadModelPlazaChannelHealth(queryCtx, windowStart, now)
	if err != nil {
		return nil, err
	}
	items := buildPlazaChannelHealthSnapshot(rows)

	// 脉冲序列属于「有更好、没有也能用」的增强数据：
	//   - 数据源没实现这个窄接口（老的实现 / 单测假体）→ 跳过，probes 保持空序列；
	//   - 查失败或超时 → 只记一条 warn，不让整次刷新失败（成功率那一路已经拿到了，
	//     ChannelHealthSnapshot 的降级逻辑只认识「整次刷新失败」，不该被装饰品触发）。
	// 注意：这一路查的是**已经匹配到监控的那些 (monitor_id, model)**，不是全表 ——
	// 广场上一个模型只展示「赢的那条监控」，没赢的监控没必要取历史。
	if probeSource, ok := source.(ModelPlazaChannelHealthProbeSource); ok {
		targets := plazaChannelHealthProbeTargets(items)
		if len(targets) > 0 {
			probeCtx, probeCancel := context.WithTimeout(ctx, plazaChannelHealthProbeQueryTimeout)
			probeRows, probeErr := probeSource.LoadModelPlazaChannelHealthProbes(probeCtx, targets, plazaChannelHealthProbeLimit)
			probeCancel()
			if probeErr != nil {
				slog.Warn("model_plaza_channel_health_probes_failed", "error", probeErr, "targets", len(targets))
			} else {
				attachPlazaChannelHealthProbes(items, probeRows)
			}
		}
	}

	snapshot := &PlazaChannelHealthSnapshot{
		items:     items,
		LoadedAt:  now,
		Refreshed: true,
	}

	s.channelHealthMu.Lock()
	s.channelHealthCache = snapshot
	s.channelHealthMu.Unlock()
	return snapshot, nil
}

// ModelPlazaChannelHealthEnabled 读开关：模型广场上要不要显示这条渠道健康。
//
// 默认关（只有设置表里存着字面量 "true" 才算开）。读设置本身出错、或者
// settingService 没注入（单测场景）一律按「关」处理：这是上线初期的新功能，
// 出问题宁可不显示，也不要给用户看半截数据。
func (s *ModelPlazaService) ModelPlazaChannelHealthEnabled(ctx context.Context) bool {
	if s == nil || s.settingService == nil {
		return false
	}
	return s.settingService.GetModelPlazaChannelHealthRuntime(ctx).Enabled
}

// ModelPlazaChannelHealthRuntime 是「广场渠道健康」开关的运行期视图，
// 跟 ModelPlazaRuntime 一个风格：只读、fail-closed。
type ModelPlazaChannelHealthRuntime struct {
	Enabled bool
}

// GetModelPlazaChannelHealthRuntime 直接读设置表。读失败 / 值不是 "true" 都算关。
func (s *SettingService) GetModelPlazaChannelHealthRuntime(ctx context.Context) ModelPlazaChannelHealthRuntime {
	if s == nil || s.settingRepo == nil {
		return ModelPlazaChannelHealthRuntime{Enabled: false}
	}
	values, err := s.settingRepo.GetMultiple(ctx, []string{SettingKeyModelPlazaChannelHealthEnabled})
	if err != nil {
		slog.Warn("failed to get model_plaza_channel_health_enabled setting, defaulting to false", "error", err)
		return ModelPlazaChannelHealthRuntime{Enabled: false}
	}
	return ModelPlazaChannelHealthRuntime{
		Enabled: strings.TrimSpace(values[SettingKeyModelPlazaChannelHealthEnabled]) == "true",
	}
}
