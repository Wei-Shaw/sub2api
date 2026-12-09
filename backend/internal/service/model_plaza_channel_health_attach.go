package service

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"time"
)

// 这个文件负责把渠道健康「贴」到广场模型上：先查缓存快照，再按 (分组, 模型) 查表。
//
// 单独一个文件是为了让 model_plaza_service.go 的主流程只多一行调用，
// 出错也不影响定价展示。

// attachChannelHealth 给每个分组的每个模型填上渠道健康。
//
// 这里故意做成「尽力而为」：
//   - 拿不到数据源（没注入 / 单测场景）→ 什么都不填，接口里这个字段直接省略；
//   - 快照里没这个模型 → 填 unknown（State=unknown、成功率 nil），前端画灰色「—」；
//   - 任何一步都不会 panic：ChannelHealthSnapshot 永不返回 nil。
func (s *ModelPlazaService) attachChannelHealth(ctx context.Context, groups []PlazaGroup) {
	if s == nil || len(groups) == 0 {
		return
	}
	snapshot := s.ChannelHealthSnapshot(ctx)
	for gi := range groups {
		g := &groups[gi]
		for mi := range g.Models {
			health := snapshot.Lookup(g.ID, g.Models[mi].Name)
			g.Models[mi].ChannelHealth = &health
		}
	}
}

// stampObservedPlatforms 给快照里的每个模型记下「它实际看到过的平台」。
//
// 为什么要这一步：监控侧的行是按 (分组, 模型) 出的，同一分组里同一个模型名
// 理论上只会属于一个平台；但为了以后接别名/跨平台同名模型时不误配，
// 这里按平台再核一次，对不上的行直接丢，不让 openai 的监控给 anthropic 模型背书。
func stampObservedPlatforms(rows []PlazaChannelHealthSourceRow, platformByGroupModel map[plazaChannelHealthKey]string) []PlazaChannelHealthSourceRow {
	if len(platformByGroupModel) == 0 {
		return rows
	}
	out := make([]PlazaChannelHealthSourceRow, 0, len(rows))
	for _, row := range rows {
		if row.GroupID == nil {
			out = append(out, row)
			continue
		}
		key := plazaChannelHealthKey{GroupID: *row.GroupID, Model: strings.TrimSpace(row.Model)}
		modelPlatform, ok := platformByGroupModel[key]
		if !ok {
			// 广场上没有这个 (分组, 模型)，留着也没用。
			continue
		}
		if !plazaChannelHealthPlatformMatches(row.Platform, modelPlatform) {
			continue
		}
		out = append(out, row)
	}
	return out
}

// collectGroupModelPlatforms 把广场当前展示的 (分组, 模型) 收成一张表：值是该模型的平台。
func collectGroupModelPlatforms(groups []PlazaGroup) map[plazaChannelHealthKey]string {
	out := make(map[plazaChannelHealthKey]string)
	for gi := range groups {
		g := &groups[gi]
		for mi := range g.Models {
			out[plazaChannelHealthKey{GroupID: g.ID, Model: g.Models[mi].Name}] = g.Models[mi].Platform
		}
	}
	return out
}

// sortedChannelHealthKeys 把快照里的键排序（日志和排查用，保证输出稳定）。
func sortedChannelHealthKeys(items map[plazaChannelHealthKey]PlazaChannelHealth) []plazaChannelHealthKey {
	keys := make([]plazaChannelHealthKey, 0, len(items))
	for k := range items {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].GroupID != keys[j].GroupID {
			return keys[i].GroupID < keys[j].GroupID
		}
		return keys[i].Model < keys[j].Model
	})
	return keys
}

// logChannelHealthRefresh 刷新成功后打一条 info，便于线上确认「广场健康条到底有没有数据」。
func logChannelHealthRefresh(snapshot *PlazaChannelHealthSnapshot, rows int) {
	if snapshot == nil {
		return
	}
	known := 0
	for _, h := range snapshot.items {
		if h.State != PlazaChannelHealthStateUnknown {
			known++
		}
	}
	slog.Info("model_plaza_channel_health_refreshed",
		"rows", rows,
		"entries", len(snapshot.items),
		"with_samples", known,
		"loaded_at", snapshot.LoadedAt.Format(time.RFC3339),
	)
}

// plazaChannelHealthProbeTargets 从整理好的快照里挑出「需要取脉冲序列的 (监控, 模型)」。
//
// 为什么键要用快照的这条监控而不是只按模型名去查：快照里每个 (分组, 模型) 只有一条赢家
// （见 buildPlazaChannelHealthSnapshot 的择优规则），脉冲条必须画**赢家那条监控**的历史，
// 不然会出现「健康条写着 99% 绿、旁边脉冲全是红的」这种自相矛盾的画面。
//
// 一个模型只查一条监控的历史，所以本数就是「广场上带健康条的模型数」，不会随监控总数膨胀。
// 排序（monitor_id 升序，同监控内按模型名）是为了让发给数据库的参数每次顺序一致，
// 便于对照日志排查、也避免执行计划因为参数顺序抖动。
func plazaChannelHealthProbeTargets(items map[plazaChannelHealthKey]PlazaChannelHealth) []ModelPlazaChannelHealthProbeKey {
	targets := make([]ModelPlazaChannelHealthProbeKey, 0, len(items))
	for key, health := range items {
		if health.sourceMonitorID <= 0 {
			continue
		}
		targets = append(targets, ModelPlazaChannelHealthProbeKey{
			MonitorID: health.sourceMonitorID,
			Model:     key.Model,
		})
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].MonitorID != targets[j].MonitorID {
			return targets[i].MonitorID < targets[j].MonitorID
		}
		return targets[i].Model < targets[j].Model
	})
	return targets
}

// attachPlazaChannelHealthProbes 把查回来的探测序列贴到快照对应条目上。
//
// 三件必须守住的事：
//  1. **绝不把 probes 变回 nil**：查不到历史的条目不赋值，保持 build 阶段摆好的空切片，
//     这样 JSON 里永远是 []（前端用 length 判断，不用写 null 分支）。
//  2. 只认「监控自己那一条」：行上的 MonitorID 必须等于该键在快照里对应的监控 id，
//     对不上就跳过（防御 SQL 侧将来不小心漏了 model 分区）。
//  3. 原地改 map：PlazaChannelHealth 是值类型，改完直接写回 items，不用再建一张表。
func attachPlazaChannelHealthProbes(
	items map[plazaChannelHealthKey]PlazaChannelHealth,
	rows map[ModelPlazaChannelHealthProbeKey][]string,
) {
	if len(items) == 0 || len(rows) == 0 {
		return
	}
	for key := range items {
		health := items[key]
		if health.sourceMonitorID <= 0 {
			continue
		}
		// 空切片也要当成「有这一行的历史」吗？不。SQL 侧只返回真的查到了历史的分区，
		// 所以空切片理论上不会出现；但即便出现，赋空切片和不赋值效果一样，都输出 []。
		probes, ok := rows[ModelPlazaChannelHealthProbeKey{MonitorID: health.sourceMonitorID, Model: key.Model}]
		if !ok {
			continue
		}
		health.Probes = probes
		items[key] = health
	}
}

// channelHealthEnabled 是「这个请求要不要贴健康条」的单一判定。
//
// 两个条件都满足才贴：① 后台开关 model_plaza_channel_health_enabled 为 true；
// ② 注入过数据源（没数据源贴不了，也别白占字段）。
// 两者任一不满足就返回 false，广场响应里干脆不带这个字段，前端的判断最简单：
// 「有 channel_health 就画，没有就不画」。
func (s *ModelPlazaService) channelHealthEnabled(ctx context.Context) bool {
	if s == nil {
		return false
	}
	s.channelHealthMu.RLock()
	hasSource := s.channelHealthSource != nil
	s.channelHealthMu.RUnlock()
	if !hasSource {
		return false
	}
	return s.ModelPlazaChannelHealthEnabled(ctx)
}
