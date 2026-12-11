package service

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
)

// 渠道监控的「平台大类 + 每模型专属探针」这一块。
//
// 这里只放跟这两个新字段相关的逻辑，尽量不改动 channel_monitor_service.go 原有的
// CRUD 主干，避免牵连正在跑的其他功能（探活、配额、复制、幂等等）。

// 每模型探针的几个长度上限，与迁移 257 的列宽一一对应。
// 之所以在这里再卡一次：数据库层报错是 500，而用户看到的是「保存失败」，
// 在 service 层拦下来能给出「哪一项太长」的 400。
const (
	maxModelProbeModelLen    = 200
	maxModelProbeProviderLen = 50
	maxModelProbeEndpointLen = 500
)

// MonitorModelHealthDefaultWindow 模型健康接口没给窗口时用的默认值（一天），
// 与前端「近 24 小时」的文案对齐。
const MonitorModelHealthDefaultWindow = 24 * time.Hour

// defaultPlatformForProvider 没填平台时用 provider 当平台名。
// 与迁移 257 回填口径一致：空串一律按 provider 处理。
func defaultPlatformForProvider(provider, platform string) string {
	platform = strings.TrimSpace(platform)
	if platform != "" {
		return platform
	}
	return provider
}

// normalizeModelProbes 清洗一批专属探针（不改加密状态），只做：
//   - 去空白、丢掉空模型名
//   - 同一模型只保留第一条（前面那条是用户最后改的，前端按列表顺序提交）
//   - 卡长度
//
// 不校验 endpoint 能不能连通：那是 validateEndpoint 的事，调用方按需再调。
func normalizeModelProbes(in []ModelProbe) []ModelProbe {
	if len(in) == 0 {
		return []ModelProbe{}
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]ModelProbe, 0, len(in))
	for _, p := range in {
		p.Model = strings.TrimSpace(p.Model)
		if p.Model == "" {
			continue
		}
		if _, ok := seen[p.Model]; ok {
			continue
		}
		seen[p.Model] = struct{}{}
		p.Provider = strings.TrimSpace(p.Provider)
		p.Endpoint = normalizeEndpoint(p.Endpoint)
		p.BodyOverrideMode = strings.TrimSpace(p.BodyOverrideMode)
		// 2026-12-11 线上问题：「把专属模型的请求体处理改回跟随渠道，探测却还是用旧请求体」。
		// 根因是这行还留着上一次的 body_override JSON，而探测侧只认 mode 决定要不要用它 ——
		// 两边一错位就出现「mode 说跟随、body 还是旧的」。这里直接把它清掉：
		// 跟随（空串）和「默认（off）」两种语义下，这个模型都不该带着自己的 JSON。
		if p.BodyOverrideMode == "" || p.BodyOverrideMode == MonitorBodyOverrideModeOff {
			p.BodyOverride = nil
		}
		out = append(out, p)
	}
	return out
}

// validateModelProbes 校验一批专属探针：
//   - 长度不超列宽
//   - 模型必须在这条渠道的 primary_model / extra_models 里
//   - 平台留空或必须是已知 provider 名
//   - endpoint 留空或格式合法（https + 不能是内网）
//
// 为什么要求模型必须在渠道的模型列表里：探针本身是按「渠道里有哪些模型」去跑的，
// 一个不在列表里的模型永远不会被探到，留着只会让「模型健康」页面上多出一行永远灰色的
// 幽灵数据，用户还以为在探。
func validateModelProbes(provider, primaryModel string, extraModels []string, probes []ModelProbe) error {
	if len(probes) == 0 {
		return nil
	}
	known := make(map[string]struct{}, len(extraModels)+1)
	if primaryModel != "" {
		known[primaryModel] = struct{}{}
	}
	for _, m := range extraModels {
		known[strings.TrimSpace(m)] = struct{}{}
	}
	for _, p := range probes {
		if len([]rune(p.Model)) > maxModelProbeModelLen {
			return ErrChannelMonitorModelProbeInvalidModel
		}
		if _, ok := known[p.Model]; !ok {
			return ErrChannelMonitorModelProbeUnknownModel
		}
		if p.Provider != "" {
			if len(p.Provider) > maxModelProbeProviderLen {
				return ErrChannelMonitorModelProbeInvalidProvider
			}
			if err := validateProvider(p.Provider); err != nil {
				return ErrChannelMonitorModelProbeInvalidProvider
			}
		}
		if p.Endpoint != "" {
			// 只做格式校验，不做 SSRF/域名解析校验（validateEndpoint 会去解析 hostname）。
			// 原因：渠道自己建的时候早就校验过一次了，这里只是给「某个模型换个上游地址」
			// 留的覆盖项；而 validateEndpoint 会真的做一次 DNS 解析 —— 解析失败就 400，
			// 意味着客户填一个内网 DNS 里才有的域名（或当前出网 DNS 抖一下）就保存不了。
			// 运行期真正发请求前，探针走的仍是那把带 SSRF 检查的通道。
			if err := validateModelProbeEndpointShape(p.Endpoint); err != nil {
				return err
			}
		}
	}
	_ = provider
	return nil
}

// validateModelProbeEndpointShape 只校验「形状」：必须是 https、有 host、
// 不带动 query/fragment。不解析域名（理由见上面调用处）。
func validateModelProbeEndpointShape(ep string) error {
	ep = strings.TrimSpace(ep)
	if len(ep) > maxModelProbeEndpointLen {
		return ErrChannelMonitorModelProbeInvalidEndpoint
	}
	u, err := url.Parse(ep)
	if err != nil || u.Host == "" {
		return ErrChannelMonitorModelProbeInvalidEndpoint
	}
	if u.Scheme != "https" {
		return ErrChannelMonitorModelProbeEndpointScheme
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return ErrChannelMonitorModelProbeInvalidEndpoint
	}
	return nil
}

// encryptModelProbes 把探针里的明文 key 加密成密文（准备给 repo 落库）。
//
// 空 key 加密空串，而不是跳过：这跟渠道自己的 api_key_encrypted 保持同一个做法
// （走同一套 SecretEncryptor），读出来的语义是「这个模型跟随渠道的 key」。
func (s *ChannelMonitorService) encryptModelProbes(probes []ModelProbe) ([]ModelProbe, error) {
	out := make([]ModelProbe, 0, len(probes))
	for _, p := range probes {
		encrypted, err := s.encryptor.Encrypt(strings.TrimSpace(p.APIKey))
		if err != nil {
			return nil, fmt.Errorf("encrypt model probe api key: %w", err)
		}
		p.APIKey = encrypted
		p.APIKeyDecryptFailed = false
		out = append(out, p)
	}
	return out, nil
}

// decryptModelProbesInPlace 把一批探针的 key 从密文解成明文。
//
// 解密失败不报错、不中断列表渲染，只把该行标上 APIKeyDecryptFailed ——
// 与渠道级 decryptInPlace 的处理完全一致：一条坏数据不该让整页打不开。
func (s *ChannelMonitorService) decryptModelProbesInPlace(probes []ModelProbe) {
	for i := range probes {
		if probes[i].APIKey == "" {
			continue
		}
		plain, err := s.encryptor.Decrypt(probes[i].APIKey)
		if err != nil {
			slog.Warn("channel_monitor: decrypt model probe api key failed",
				"model", probes[i].Model, "error", err)
			probes[i].APIKey = ""
			probes[i].APIKeyDecryptFailed = true
			continue
		}
		probes[i].APIKey = plain
	}
}

// attachModelProbes 给一批已解密的监控挂上各自的专属探针（key 解成明文）。
//
// 一次批量查询带出所有渠道的探针，避免列表页里每个渠道查一次。
// 查询失败只记日志、不报错：模型探针是附加信息，取不到时页面按「没有专属探针」展示，
// 比整个渠道列表打不开要好得多。
func (s *ChannelMonitorService) attachModelProbes(ctx context.Context, monitors []*ChannelMonitor) {
	if len(monitors) == 0 {
		return
	}
	ids := make([]int64, 0, len(monitors))
	for _, m := range monitors {
		if m != nil {
			ids = append(ids, m.ID)
		}
	}
	byMonitor, err := s.repo.ListModelProbes(ctx, ids)
	if err != nil {
		slog.Warn("channel_monitor: batch load model probes failed", "error", err)
		return
	}
	for _, m := range monitors {
		if m == nil {
			continue
		}
		probes := byMonitor[m.ID]
		if probes == nil {
			probes = []ModelProbe{}
		}
		s.decryptModelProbesInPlace(probes)
		// 历史垃圾行清理（2026-12-10 之前的老数据）：三个字段全空 = 语义上就是「跟随渠道」，
		// 这种行是以前切回「跟随渠道」时误插的（那时候后端没接 follow_channel）。
		// 读的时候直接不认它 —— 不删库、不改数据，只是别让它冒充「专属探针」。
		kept := make([]ModelProbe, 0, len(probes))
		for _, p := range probes {
			if strings.TrimSpace(p.Provider) == "" &&
				strings.TrimSpace(p.Endpoint) == "" &&
				strings.TrimSpace(p.APIKey) == "" &&
				!p.APIKeyDecryptFailed {
				continue
			}
			kept = append(kept, p)
		}
		m.ModelProbes = kept
	}
}

// saveModelProbesForUpdate 处理 Update 里的 ModelProbes。
//
// nil 表示这次更新不动探针（比如只改个名字），非 nil（含空切片）表示整体替换。
// 替换时用「更新后的渠道模型列表」做校验，所以调用方必须先写好 primary/extra 再调这里。
func (s *ChannelMonitorService) saveModelProbesForUpdate(ctx context.Context, existing *ChannelMonitor, raw *[]ModelProbe) error {
	if raw == nil {
		return nil
	}
	probes := normalizeModelProbes(*raw)
	if err := validateModelProbes(existing.Provider, existing.PrimaryModel, existing.ExtraModels, probes); err != nil {
		return err
	}
	encrypted, err := s.encryptModelProbes(probes)
	if err != nil {
		return err
	}
	if err := s.repo.ReplaceModelProbes(ctx, existing.ID, encrypted); err != nil {
		return fmt.Errorf("replace model probes: %w", err)
	}
	// 返回给 handler 的必须是明文（handler 只拿它脱敏），所以把明文版本挂回去。
	existing.ModelProbes = probes
	return nil
}

// ---------- 模型健康 ----------

// ModelProbeStatuses 返回每个渠道下「每个模型」在窗口内的健康状态。
//
// 模型清单来自三处的并集：primary_model、extra_models、专属探针里出现的模型。
// 为什么要把三处并起来：
//   - 只看 primary/extra 会漏掉「历史里有、但现在配置里删掉」的模型数据；
//   - 只看历史会漏掉「刚配好还没探过的模型」，用户就看不到这一行，
//     以为配置没生效。
//
// 并集之后每个模型至少有一行，没历史的那行 status 给空串（前端显示「未采集」）。
//
// 数据只查一次（repo 的一条批量 SQL），不会按模型逐个查询。
// 查询失败直接返回错误：这是这个接口的唯一数据源，拿不到就没有任何意义，
// 不像列表页那样可以降级。
func (s *ChannelMonitorService) ModelProbeStatuses(
	ctx context.Context,
	monitorIDs []int64,
	window time.Duration,
) (map[int64][]ModelProbeHealth, error) {
	out := make(map[int64][]ModelProbeHealth, len(monitorIDs))
	if len(monitorIDs) == 0 {
		return out, nil
	}
	if window <= 0 {
		window = MonitorModelHealthDefaultWindow
	}
	monitors, err := s.loadMonitorsByIDs(ctx, monitorIDs)
	if err != nil {
		return nil, err
	}
	// 专属探针也要一起读：has_custom_probe 属于「配置」，不在历史表里。
	// 这一步必须放在聚合之前之后都行，但一定要在调用方遍历 monitors 之前完成，
	// 否则每条记录的 has_custom_probe 都会是 false（曾因此踩过：健康页上
	// 明明配了专属探针的模型显示成「跟随渠道」）。
	probeByMonitor, err := s.repo.ListModelProbes(ctx, monitorIDs)
	if err != nil {
		slog.Warn("channel_monitor: load model probes for health failed", "error", err)
		probeByMonitor = nil
	}
	// 按渠道分组的聚合结果：map[渠道ID] 该渠道每个模型的统计。
	aggregates, err := s.repo.AggregateModelHealth(ctx, monitorIDs, window)
	if err != nil {
		return nil, fmt.Errorf("aggregate model health: %w", err)
	}
	for _, m := range monitors {
		// 把专属探针挂到这条监控上，buildModelProbeHealth 才有得比。
		probes := probeByMonitor[m.ID]
		if probes == nil {
			probes = []ModelProbe{}
		}
		m.ModelProbes = probes
		out[m.ID] = buildModelProbeHealth(m, aggregates[m.ID])
	}
	return out, nil
}

// loadMonitorsByIDs 逐个取监控（数量是当前页的渠道数，几十条量级）。
// 没取到的 id 直接跳过，不让一条已被删掉的渠道把整次查询打挂。
func (s *ChannelMonitorService) loadMonitorsByIDs(ctx context.Context, monitorIDs []int64) ([]*ChannelMonitor, error) {
	out := make([]*ChannelMonitor, 0, len(monitorIDs))
	for _, id := range monitorIDs {
		m, err := s.repo.GetByID(ctx, id)
		if err != nil {
			if isNotFoundError(err) {
				continue
			}
			return nil, fmt.Errorf("load monitor %d: %w", id, err)
		}
		out = append(out, m)
	}
	return out, nil
}

// isNotFoundError 判断是不是「找不到」这类错误。
// repository 会把 ent 的 NotFound 翻成 ErrChannelMonitorNotFound，这里只认它。
func isNotFoundError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "channel monitor not found")
}

// buildModelProbeHealth 把一个渠道的配置和 SQL 聚合结果拼成每模型健康列表（纯函数，无 IO）。
func buildModelProbeHealth(m *ChannelMonitor, aggregates []ModelHealthAggregate) []ModelProbeHealth {
	byModel := make(map[string]ModelHealthAggregate, len(aggregates))
	for _, a := range aggregates {
		byModel[a.Model] = a
	}
	probeByModel := make(map[string]struct{}, len(m.ModelProbes))
	for _, p := range m.ModelProbes {
		probeByModel[p.Model] = struct{}{}
	}

	models := unionMonitorModels(m)
	out := make([]ModelProbeHealth, 0, len(models))
	for _, model := range models {
		item := ModelProbeHealth{Model: model}
		_, item.HasCustomProbe = probeByModel[model]
		if agg, ok := byModel[model]; ok {
			item.Status = agg.Status
			item.LatencyMs = agg.LatencyMs
			item.SampleCount = agg.Total
			rate := successRatePercent(agg.OK, agg.Total)
			item.SuccessRate = rate
			checkedAt := agg.CheckedAt
			item.CheckedAt = &checkedAt
		}
		// 没有历史的模型：Status 保持空串（未知）、SuccessRate 保持 nil（不是 0）。
		// 这一行仍然是需要的：用户刚加完模型时会想看到「还没开始采集」。
		out = append(out, item)
	}
	return out
}

// unionMonitorModels 把 primary、extra、专属探针里的模型去重合并，保持配置顺序。
func unionMonitorModels(m *ChannelMonitor) []string {
	seen := make(map[string]struct{}, len(m.ExtraModels)+len(m.ModelProbes)+1)
	out := make([]string, 0, len(m.ExtraModels)+len(m.ModelProbes)+1)
	appendModel := func(model string) {
		model = strings.TrimSpace(model)
		if model == "" {
			return
		}
		if _, ok := seen[model]; ok {
			return
		}
		seen[model] = struct{}{}
		out = append(out, model)
	}
	appendModel(m.PrimaryModel)
	for _, model := range m.ExtraModels {
		appendModel(model)
	}
	for _, p := range m.ModelProbes {
		appendModel(p.Model)
	}
	return out
}

// successRatePercent 把「成功次数 / 总次数」换成 0-100 的百分比。
// 总次数为 0 时返回 nil（表示没有样本），而不是 0 ——
// 前端要靠这个 null 区分「一次没探过」和「探了但全挂」。
func successRatePercent(ok, total int) *float64 {
	if total <= 0 {
		return nil
	}
	if ok < 0 {
		ok = 0
	}
	if ok > total {
		ok = total
	}
	rate := float64(ok) * 100.0 / float64(total)
	return &rate
}

// monitorIDsFromList 从监控列表里抽出 ID（保持顺序）。
func monitorIDsFromList(monitors []*ChannelMonitor) []int64 {
	ids := make([]int64, 0, len(monitors))
	for _, m := range monitors {
		if m != nil {
			ids = append(ids, m.ID)
		}
	}
	return ids
}
