//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 这个文件专测「广场脉冲条」（channel_health.probes）这条新链路：
//   - 取数口径：最近 60 条、升序、按 (监控, 模型) 分区，而不是按监控混在一起；
//   - 兜底口径：一条历史都没有 → 空数组（JSON 里是 [] 而不是 null）；
//   - 开销口径：一次刷新只发一次批量查询，且只查「赢家那条监控」。
//
// 真实 SQL 需要 PostgreSQL，这里不跑（任务书要求不连库）；SQL 文本本身用字符串断言兜住关键词。

// fakeProbeSource 同时实现 ModelPlazaChannelHealthSource 和 ModelPlazaChannelHealthProbeSource，
// 顺便数一数探测序列那一路被调了几次、每次要了哪些键。
type fakeProbeSource struct {
	fakeChannelHealthSource
	probes     map[ModelPlazaChannelHealthProbeKey][]string
	probeErr   error
	probeCalls int
	lastKeys   []ModelPlazaChannelHealthProbeKey
	lastLimit  int
}

func (f *fakeProbeSource) LoadModelPlazaChannelHealthProbes(
	ctx context.Context,
	keys []ModelPlazaChannelHealthProbeKey,
	limit int,
) (map[ModelPlazaChannelHealthProbeKey][]string, error) {
	f.probeCalls++
	f.lastKeys = append([]ModelPlazaChannelHealthProbeKey(nil), keys...)
	f.lastLimit = limit
	if f.probeErr != nil {
		return nil, f.probeErr
	}
	return f.probes, nil
}

// probeSeriesFromOldest 造一串「最旧 → 最新」的状态，第 i 条是 s(i)。
func probeSeriesFromOldest(n int, s func(i int) string) []string {
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, s(i))
	}
	return out
}

// probesHealthy 造 n 条全 operational 的序列。
func probesHealthy(n int) []string {
	return probeSeriesFromOldest(n, func(int) string { return "operational" })
}

// probesForJSON 只用于把字段摆成和 handler DTO 一样的 JSON 形状，专看 probes 是 [] 还是 null。
type probesForJSON struct {
	State       string   `json:"state"`
	SuccessRate *float64 `json:"success_rate"`
	SampleCount int      `json:"sample_count"`
	ChannelName string   `json:"channel_name"`
	Upstream    string   `json:"upstream"`
	Probes      []string `json:"probes"`
}

func buildProbeHealth(rows []PlazaChannelHealthSourceRow, probes map[ModelPlazaChannelHealthProbeKey][]string) PlazaChannelHealth {
	items := buildPlazaChannelHealthSnapshot(rows)
	attachPlazaChannelHealthProbes(items, probes)
	for _, h := range items {
		return h
	}
	return PlazaChannelHealth{State: PlazaChannelHealthStateUnknown}
}

// ① 某模型有 100 条历史 → 服务层拿到的就是「最近 60 条、最旧在前」。
func TestPlazaChannelHealthProbes_KeepsRecentSixtyInAscendingOrder(t *testing.T) {
	full := probeSeriesFromOldest(100, func(i int) string { return fmt.Sprintf("p%02d", i) })
	// SQL 侧保证「最近 60 条、升序」；这里喂最近 60 条（p40..p99，最旧在前）。
	recent := full[40:]
	require.Len(t, recent, 60)

	gid := int64(10)
	rows := []PlazaChannelHealthSourceRow{
		{MonitorID: 42, MonitorName: "openai-主力", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Total: 100, Succeeded: 99},
	}
	keys := map[ModelPlazaChannelHealthProbeKey][]string{
		{MonitorID: 42, Model: "gpt-5.4"}: recent,
	}
	health := buildProbeHealth(rows, keys)

	require.Len(t, health.Probes, 60, "最多 60 根，多了前端一行放不下")
	require.Equal(t, "p40", health.Probes[0], "最旧的一根在最前面")
	require.Equal(t, "p99", health.Probes[59], "最新的一根在最后面")
}

// ② 只有 3 条 → 有几条给几条，不补齐、不省略。
func TestPlazaChannelHealthProbes_ShortHistoryKeepsAll(t *testing.T) {
	gid := int64(10)
	rows := []PlazaChannelHealthSourceRow{
		{MonitorID: 7, MonitorName: "claude-备用", Platform: "anthropic", GroupID: &gid, Model: "claude-sonnet", Total: 3, Succeeded: 2},
	}
	keys := map[ModelPlazaChannelHealthProbeKey][]string{
		{MonitorID: 7, Model: "claude-sonnet"}: {"degraded", "operational", "operational"},
	}
	health := buildProbeHealth(rows, keys)
	require.Equal(t, []string{"degraded", "operational", "operational"}, health.Probes)
}

// ③ 没有历史 → 空数组（不是 nil，更不是省略字段）。
func TestPlazaChannelHealthProbes_NoHistoryGivesEmptyArray(t *testing.T) {
	gid := int64(10)
	rows := []PlazaChannelHealthSourceRow{
		{MonitorID: 8, MonitorName: "openai-新上线", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Total: 1, Succeeded: 1},
	}
	// SQL 侧查不到历史的键根本不出现在 map 里。
	health := buildProbeHealth(rows, map[ModelPlazaChannelHealthProbeKey][]string{})
	require.NotNil(t, health.Probes, "必须是空切片而不是 nil —— 前端才不用写 null 分支")
	require.Empty(t, health.Probes)

	encoded, err := json.Marshal(probesForJSON{
		State:       health.State,
		SuccessRate: health.SuccessRate,
		SampleCount: health.SampleCount,
		ChannelName: health.ChannelName,
		Upstream:    health.Upstream,
		Probes:      health.Probes,
	})
	require.NoError(t, err)
	require.Contains(t, string(encoded), "\"probes\":[]", "JSON 里必须是 []，不能是 null")
	require.NotContains(t, string(encoded), "\"probes\":null")
}

// 分区键必须带 model：同一条监控下 claude 的历史不能串到 gpt 上。
func TestPlazaChannelHealthProbes_PartitionByMonitorAndModel(t *testing.T) {
	gid := int64(10)
	rows := []PlazaChannelHealthSourceRow{
		{MonitorID: 9, MonitorName: "多模型监控", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Total: 2, Succeeded: 2},
		{MonitorID: 9, MonitorName: "多模型监控", Platform: "openai", GroupID: &gid, Model: "gpt-5.4-mini", Total: 2, Succeeded: 0},
	}
	probes := map[ModelPlazaChannelHealthProbeKey][]string{
		{MonitorID: 9, Model: "gpt-5.4"}:      {"operational", "operational"},
		{MonitorID: 9, Model: "gpt-5.4-mini"}: {"error", "failed"},
	}
	items := buildPlazaChannelHealthSnapshot(rows)
	attachPlazaChannelHealthProbes(items, probes)

	require.Equal(t, []string{"operational", "operational"}, items[plazaChannelHealthKey{GroupID: gid, Model: "gpt-5.4"}].Probes)
	require.Equal(t, []string{"error", "failed"}, items[plazaChannelHealthKey{GroupID: gid, Model: "gpt-5.4-mini"}].Probes)
}

// 同分组同模型被两条监控覆盖时，脉冲条必须来自「赢的那条监控」——不然会出现绿条配红脉冲。
func TestPlazaChannelHealthProbes_FollowWinnerMonitor(t *testing.T) {
	gid := int64(10)
	rows := []PlazaChannelHealthSourceRow{
		{MonitorID: 1, MonitorName: "备用-常挂", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Total: 100, Succeeded: 50},
		{MonitorID: 2, MonitorName: "主力", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Total: 100, Succeeded: 99},
	}
	targets := plazaChannelHealthProbeTargets(buildPlazaChannelHealthSnapshot(rows))
	require.Equal(t, []ModelPlazaChannelHealthProbeKey{{MonitorID: 2, Model: "gpt-5.4"}}, targets,
		"只查成功率最高的那条监控（MonitorID 2）的历史")
}

// ④ 开关关着 → 整个 channel_health 不出现，且连库都不查（既有用例也覆盖，这里再钉一次）。
func TestPlazaChannelHealthProbes_DisabledHidesEverything(t *testing.T) {
	source := &fakeProbeSource{probes: map[ModelPlazaChannelHealthProbeKey][]string{
		{MonitorID: 5, Model: "gpt-5.4"}: {"operational"},
	}}
	svc := newPlazaServiceWithHealth(t, source, false)
	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	for _, g := range out {
		for _, m := range g.Models {
			require.Nil(t, m.ChannelHealth, "开关关着时整段 channel_health 都不该有")
		}
	}
	require.Zero(t, source.probeCalls, "开关关着连探测序列都不该查")
}

// 开关打开：脉冲条贴到对应模型上；没监控的模型给空数组。
func TestPlazaChannelHealthProbes_AttachedThroughListGroups(t *testing.T) {
	gid := int64(10)
	source := &fakeProbeSource{
		fakeChannelHealthSource: fakeChannelHealthSource{rows: []PlazaChannelHealthSourceRow{
			{MonitorID: 5, MonitorName: "openai-主力", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Total: 100, Succeeded: 99},
		}},
		probes: map[ModelPlazaChannelHealthProbeKey][]string{
			{MonitorID: 5, Model: "gpt-5.4"}: {"operational", "degraded", "operational"},
		},
	}
	svc := newPlazaServiceWithHealth(t, source, true)
	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 1)
	byName := plazaModelsByName(out[0].Models)

	require.Equal(t, []string{"operational", "degraded", "operational"}, byName["gpt-5.4"].ChannelHealth.Probes)
	require.Equal(t, 60, source.lastLimit, "每个 (监控, 模型) 最多 60 条")
	require.Equal(t, []ModelPlazaChannelHealthProbeKey{{MonitorID: 5, Model: "gpt-5.4"}}, source.lastKeys)

	// 没匹配到监控的模型：既有行为是 state=unknown 且各统计字段为 null/0（前端画灰条）。
	// 这种模型也必须带空数组的 probes，不能是 null。
	unknown := byName["gpt-5.4-mini"].ChannelHealth
	require.NotNil(t, unknown)
	require.Equal(t, PlazaChannelHealthStateUnknown, unknown.State)
	require.NotNil(t, unknown.Probes, "没监控的模型也要给空数组而不是 null")
	require.Empty(t, unknown.Probes)
}

// 开销：跟着 60 秒缓存走 —— 5 次请求只查一次还是那两次（成功率 + 脉冲）。
func TestPlazaChannelHealthProbes_FollowsExistingCache(t *testing.T) {
	gid := int64(10)
	source := &fakeProbeSource{
		fakeChannelHealthSource: fakeChannelHealthSource{rows: []PlazaChannelHealthSourceRow{
			{MonitorID: 5, MonitorName: "openai-主力", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Total: 10, Succeeded: 10},
		}},
		probes: map[ModelPlazaChannelHealthProbeKey][]string{
			{MonitorID: 5, Model: "gpt-5.4"}: probesHealthy(10),
		},
	}
	svc := newPlazaServiceWithHealth(t, source, true)
	for i := 0; i < 5; i++ {
		_, err := svc.ListGroups(context.Background())
		require.NoError(t, err)
	}
	require.Equal(t, 1, source.callCount(), "缓存内成功率那一路只查一次")
	require.Equal(t, 1, source.probeCalls, "缓存内脉冲那一路也只查一次（不新增独立缓存）")
}

// 脉冲查询失败：整次刷新照样成功，只是这一轮没有脉冲（健康条本身还在）。
func TestPlazaChannelHealthProbes_QueryErrorDegradesToEmpty(t *testing.T) {
	gid := int64(10)
	source := &fakeProbeSource{
		fakeChannelHealthSource: fakeChannelHealthSource{rows: []PlazaChannelHealthSourceRow{
			{MonitorID: 5, MonitorName: "openai-主力", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Total: 10, Succeeded: 10},
		}},
		probeErr: errors.New("probes query boom"),
	}
	svc := newPlazaServiceWithHealth(t, source, true)
	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err, "脉冲掉链子不该让广场整页失败")
	health := plazaModelsByName(out[0].Models)["gpt-5.4"].ChannelHealth
	require.NotNil(t, health)
	require.Equal(t, PlazaChannelHealthStateHealthy, health.State, "成功率那一路不受影响")
	require.NotNil(t, health.Probes)
	require.Empty(t, health.Probes)
}

// 数据源没实现探测序列接口（老实现 / 老假体）：不能 panic，probes 是空数组。
func TestPlazaChannelHealthProbes_SourceWithoutProbeSupport(t *testing.T) {
	gid := int64(10)
	source := &fakeChannelHealthSource{rows: []PlazaChannelHealthSourceRow{
		{MonitorID: 5, MonitorName: "openai-主力", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Total: 10, Succeeded: 10},
	}}
	svc := newPlazaServiceWithHealth(t, source, true)
	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	health := plazaModelsByName(out[0].Models)["gpt-5.4"].ChannelHealth
	require.NotNil(t, health)
	require.NotNil(t, health.Probes)
	require.Empty(t, health.Probes)
}

// SQL 文本本身的口径断言（不跑库，但把「不能改错的几个词」钉住）。
func TestPlazaChannelHealthProbesSQL_Shape(t *testing.T) {
	sql := plazaChannelHealthProbesSQL
	require.Contains(t, sql, "PARTITION BY h.monitor_id, h.model", "分区键必须带 model，否则多模型历史会串")
	require.Contains(t, sql, "ORDER BY h.checked_at DESC, h.id DESC", "同秒并列用 id 兜底，最近才是确定的")
	require.Contains(t, sql, "rn <= $2", "每个 (监控, 模型) 只留最近 N 条（$2 = 60）")
	require.Contains(t, sql, "monitor_id = ANY($1)", "一次批量查，不许 N+1")
	require.Contains(t, sql, "array_agg(r.status ORDER BY r.checked_at ASC, r.id ASC)", "聚合后是「最旧 → 最新」")
	require.NotContains(t, sql, "checked_at >=", "脉冲条不许被时间窗口截断（与 Pro 页口径一致）")
}

// 探测序列取数边界：没键 / limit<=0 / nil db 都返回空 map，不发 SQL、不报错。
func TestLoadModelPlazaChannelHealthProbes_NoWorkCases(t *testing.T) {
	var nilSource *plazaChannelHealthSource
	out, err := nilSource.LoadModelPlazaChannelHealthProbes(context.Background(), nil, 60)
	require.NoError(t, err)
	require.Empty(t, out)

	source := &plazaChannelHealthSource{}
	out, err = source.LoadModelPlazaChannelHealthProbes(context.Background(), []ModelPlazaChannelHealthProbeKey{{MonitorID: 1, Model: "gpt-5.4"}}, 60)
	require.NoError(t, err, "没接数据库时不该报错")
	require.Empty(t, out)

	out, err = source.LoadModelPlazaChannelHealthProbes(context.Background(), []ModelPlazaChannelHealthProbeKey{{MonitorID: 0, Model: "gpt-5.4"}}, 60)
	require.NoError(t, err)
	require.Empty(t, out)
}

// 时间上界：limit 传进来的就是 service 常量，别被人改小改乱。
func TestPlazaChannelHealthProbeLimitConstant(t *testing.T) {
	require.Equal(t, 60, plazaChannelHealthProbeLimit, "卡片一行约 60 根，改这个数要同步前端")
	require.Equal(t, 60*time.Second, plazaChannelHealthCacheTTL, "跟着现有 60 秒缓存走，别另开一套")
}
