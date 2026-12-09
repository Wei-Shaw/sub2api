//go:build unit

package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 这里测的是「广场渠道健康」这条链路里不需要数据库的部分：
//   - 成功率 → 健康档位（healthy / warning / critical / unknown）的阈值；
//   - 没有对应监控的模型 → unknown；
//   - 开关关着 → 广场响应里根本不带 channel_health；
//   - 缓存：60 秒内不重复查库，同一时刻只有一个请求去查。
//
// 真实 SQL 需要 PostgreSQL，这里不测（跑集成测试需要数据库，任务书也要求不连库）。

func plazaHealthPtr(v float64) *float64 { return &v }

func TestPlazaChannelHealthState_Thresholds(t *testing.T) {
	tests := []struct {
		name  string
		rate  *float64
		want  string
		label string
	}{
		{"无样本 -> unknown", nil, PlazaChannelHealthStateUnknown, "nil 表示窗口内一次探测都没有"},
		{"100% -> healthy", plazaHealthPtr(100), PlazaChannelHealthStateHealthy, "全成功一定是绿的"},
		{"恰好 95 -> healthy", plazaHealthPtr(PlazaChannelHealthHealthyMin), PlazaChannelHealthStateHealthy, "边界值算绿"},
		{"94.9 -> warning", plazaHealthPtr(94.9), PlazaChannelHealthStateWarning, "差一点就掉出绿"},
		{"恰好 80 -> warning", plazaHealthPtr(PlazaChannelHealthWarningMin), PlazaChannelHealthStateWarning, "边界值算黄"},
		{"79.9 -> critical", plazaHealthPtr(79.9), PlazaChannelHealthStateCritical, "刚跌破 80 就是红"},
		{"0 -> critical", plazaHealthPtr(0), PlazaChannelHealthStateCritical, "有样本但全失败 -> 红"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, plazaChannelHealthState(tc.rate), tc.label)
		})
	}
}

func TestPlazaChannelHealthRate(t *testing.T) {
	require.Nil(t, plazaChannelHealthRate(0, 0), "没有样本时成功率必须是 nil，不能是 0")
	require.Nil(t, plazaChannelHealthRate(0, 5), "总数 0 时不编造成功率")
	rate := plazaChannelHealthRate(200, 199)
	require.NotNil(t, rate)
	require.InDelta(t, 99.5, *rate, 1e-9, "四舍五入到一位小数")
	// 防御：成功数被算多了也不能超过 100%。
	clamped := plazaChannelHealthRate(10, 99)
	require.NotNil(t, clamped)
	require.Equal(t, float64(100), *clamped)
}

func TestPlazaChannelHealthUpstream_OnlyHost(t *testing.T) {
	tests := map[string]string{
		"https://api.anthropic.com/v1/messages":        "api.anthropic.com",
		"https://api.openai.com":                       "api.openai.com",
		"https://api.openai.com:8443/v1?key=sk-secret": "api.openai.com",
		"api.example.com/v1":                           "api.example.com",
		"https://www.api.example.com/":                 "api.example.com",
		"":                                             "",
		"not a url with spaces":                        "",
	}
	for input, want := range tests {
		require.Equal(t, want, plazaChannelHealthUpstream(input), "endpoint %q", input)
	}

	// 最要紧的一条：key 和 query 绝对不能漏出去。
	got := plazaChannelHealthUpstream("https://api.example.com/v1/chat?api_key=sk-123456&token=abc")
	require.Equal(t, "api.example.com", got)
	require.NotContains(t, got, "sk-123456")
	require.NotContains(t, got, "/v1")
}

func TestPlazaChannelHealthPlatformMatches(t *testing.T) {
	require.True(t, plazaChannelHealthPlatformMatches("openai", "openai"))
	require.True(t, plazaChannelHealthPlatformMatches("Google", "gemini"), "监控侧叫 google，广场侧叫 gemini")
	require.True(t, plazaChannelHealthPlatformMatches("xai", "grok"), "监控侧叫 xai，广场侧叫 grok")
	require.True(t, plazaChannelHealthPlatformMatches("", "anthropic"), "平台空着就放行（provider 兜底时可能为空）")
	require.False(t, plazaChannelHealthPlatformMatches("openai", "anthropic"), "不同平台不该互相背书")
}

// buildPlazaChannelHealthSnapshot：多监控覆盖同一模型时取成功率最高的。
func TestBuildPlazaChannelHealthSnapshot_PicksBestSuccessRate(t *testing.T) {
	gid := int64(7)
	checked := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	rows := []PlazaChannelHealthSourceRow{
		{MonitorID: 1, MonitorName: "备用-常挂", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Upstream: "https://api.openai.com", Total: 100, Succeeded: 50, CheckedAt: &checked},
		{MonitorID: 2, MonitorName: "主力", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Upstream: "https://api.openai.com", Total: 100, Succeeded: 99, CheckedAt: &checked},
	}
	snapshot := buildPlazaChannelHealthSnapshot(rows)
	require.Len(t, snapshot, 1)
	health := snapshot[plazaChannelHealthKey{GroupID: gid, Model: "gpt-5.4"}]
	require.Equal(t, PlazaChannelHealthStateHealthy, health.State, "取成功率最高的那条")
	require.Equal(t, "主力", health.ChannelName)
	require.NotNil(t, health.SuccessRate)
	require.Equal(t, float64(99), *health.SuccessRate)
	require.Equal(t, 100, health.SampleCount)
	require.Equal(t, "api.openai.com", health.Upstream)
}

// 没指定广场分组（group_id 为空）的监控不参与广场展示。
func TestBuildPlazaChannelHealthSnapshot_SkipsMonitorsWithoutGroup(t *testing.T) {
	rows := []PlazaChannelHealthSourceRow{
		{MonitorID: 3, MonitorName: "后台自用", Platform: "openai", Model: "gpt-5.4", Total: 10, Succeeded: 10},
	}
	snapshot := buildPlazaChannelHealthSnapshot(rows)
	require.Empty(t, snapshot)
}

// 没样本的监控不该顶掉一个有样本的。
func TestBuildPlazaChannelHealthSnapshot_KeepsSampleOverNoSample(t *testing.T) {
	gid := int64(9)
	rows := []PlazaChannelHealthSourceRow{
		{MonitorID: 1, MonitorName: "有数据", Platform: "anthropic", GroupID: &gid, Model: "claude-sonnet", Total: 4, Succeeded: 2},
		{MonitorID: 2, MonitorName: "没数据", Platform: "anthropic", GroupID: &gid, Model: "claude-sonnet", Total: 0, Succeeded: 0},
	}
	snapshot := buildPlazaChannelHealthSnapshot(rows)
	health := snapshot[plazaChannelHealthKey{GroupID: gid, Model: "claude-sonnet"}]
	require.Equal(t, "有数据", health.ChannelName)
	require.Equal(t, PlazaChannelHealthStateCritical, health.State, "2/4 = 50% < 80 是红")
}

// 快照里没有的模型 → unknown（前端显示灰色「—」）。
func TestPlazaChannelHealthSnapshot_LookupUnknownModel(t *testing.T) {
	items := buildPlazaChannelHealthSnapshot(nil)
	snapshot := &PlazaChannelHealthSnapshot{items: items}
	health := snapshot.Lookup(1, "gpt-not-configured")
	require.Equal(t, PlazaChannelHealthStateUnknown, health.State)
	require.Nil(t, health.SuccessRate, "unknown 必须给 null，前端才好显示破折号")
	require.Zero(t, health.SampleCount)
	require.Nil(t, health.CheckedAt)
	require.Empty(t, health.ChannelName)

	// 空快照（nil）也不能 panic。
	var nilSnapshot *PlazaChannelHealthSnapshot
	require.Equal(t, PlazaChannelHealthStateUnknown, nilSnapshot.Lookup(1, "x").State)
}

// fakeChannelHealthSource 是测试用的假数据源，顺便数一数被调用了几次。
type fakeChannelHealthSource struct {
	rows  []PlazaChannelHealthSourceRow
	err   error
	calls int32
	delay time.Duration
}

func (f *fakeChannelHealthSource) LoadModelPlazaChannelHealth(ctx context.Context, windowStart, now time.Time) ([]PlazaChannelHealthSourceRow, error) {
	atomic.AddInt32(&f.calls, 1)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

func (f *fakeChannelHealthSource) callCount() int { return int(atomic.LoadInt32(&f.calls)) }

// newPlazaServiceWithHealth 造一个「开关打开 + 接了假数据源」的广场服务。
func newPlazaServiceWithHealth(t *testing.T, source ModelPlazaChannelHealthSource, enabled bool) *ModelPlazaService {
	t.Helper()
	channels := []Channel{plazaPricedChannel(1, "chA", []int64{10}, "openai", "gpt-5.4", "gpt-5.4-mini")}
	groups := []Group{{ID: 10, Name: "g-main", Platform: "openai", RateMultiplier: 1}}
	repo := &mockChannelRepository{
		listAllFn: func(ctx context.Context) ([]Channel, error) { return channels, nil },
	}
	settingRepo := &settingRepoStub{values: map[string]string{
		SettingKeyModelPlazaChannelHealthEnabled: map[bool]string{true: "true", false: "false"}[enabled],
	}}
	svc := NewModelPlazaService(repo, &stubGroupRepoForAvailable{activeGroups: groups}, nil, nil, nil, source, NewSettingService(settingRepo, nil))
	return svc
}

// 开关关着：广场响应里不带 ChannelHealth（handler 层据此省略整个 JSON 字段）。
func TestListGroups_ChannelHealthDisabledByDefault(t *testing.T) {
	source := &fakeChannelHealthSource{rows: []PlazaChannelHealthSourceRow{}}
	svc := newPlazaServiceWithHealth(t, source, false)
	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.NotEmpty(t, out[0].Models)
	for _, m := range out[0].Models {
		require.Nil(t, m.ChannelHealth, "开关关着时不该有任何健康数据")
	}
	require.Zero(t, source.callCount(), "开关关着连库都不该查")
}

// 开关打开：每个模型都带上健康信息，没监控的给 unknown。
func TestListGroups_ChannelHealthEnabledAttachesPerModel(t *testing.T) {
	gid := int64(10)
	rows := []PlazaChannelHealthSourceRow{
		{MonitorID: 5, MonitorName: "openai-主力", Platform: "openai", GroupID: &gid, Model: "gpt-5.4", Upstream: "https://api.openai.com/v1", Total: 100, Succeeded: 99},
	}
	source := &fakeChannelHealthSource{rows: rows}
	svc := newPlazaServiceWithHealth(t, source, true)
	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 1)
	byName := plazaModelsByName(out[0].Models)

	healthyModel := byName["gpt-5.4"].ChannelHealth
	require.NotNil(t, healthyModel)
	require.Equal(t, PlazaChannelHealthStateHealthy, healthyModel.State)
	require.Equal(t, "openai-主力", healthyModel.ChannelName)
	require.Equal(t, "api.openai.com", healthyModel.Upstream)
	require.NotNil(t, healthyModel.SuccessRate)

	unknownModel := byName["gpt-5.4-mini"].ChannelHealth
	require.NotNil(t, unknownModel, "没监控的模型也要有健康对象，前端画灰条")
	require.Equal(t, PlazaChannelHealthStateUnknown, unknownModel.State)
	require.Nil(t, unknownModel.SuccessRate)
}

// 60 秒内重复请求只查一次库。
func TestChannelHealthSnapshot_CacheHitWithinTTL(t *testing.T) {
	source := &fakeChannelHealthSource{}
	svc := newPlazaServiceWithHealth(t, source, true)
	for i := 0; i < 5; i++ {
		_, err := svc.ListGroups(context.Background())
		require.NoError(t, err)
	}
	require.Equal(t, 1, source.callCount(), "TTL 内只该查一次库")
}

// 数据源报错：广场不能挂，降级成全 unknown。
func TestChannelHealthSnapshot_SourceErrorDegradesToUnknown(t *testing.T) {
	source := &fakeChannelHealthSource{err: errors.New("db down")}
	svc := newPlazaServiceWithHealth(t, source, true)
	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err, "查健康数据的失败不该让广场整页 500")
	require.Len(t, out, 1)
	for _, m := range out[0].Models {
		require.NotNil(t, m.ChannelHealth)
		require.Equal(t, PlazaChannelHealthStateUnknown, m.ChannelHealth.State)
	}
}

// 没有数据源（没注入）+ 开关打开：不 panic、不带字段。
func TestListGroups_ChannelHealthNoSource(t *testing.T) {
	svc := newPlazaServiceWithHealth(t, nil, true)
	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 1)
	for _, m := range out[0].Models {
		require.Nil(t, m.ChannelHealth)
	}
}

// 开关读取：缺失 / false / 垃圾值一律关，只有字面量 true 才算开。
func TestGetModelPlazaChannelHealthRuntime(t *testing.T) {
	tests := []struct {
		name  string
		value map[string]string
		err   error
		want  bool
	}{
		{"缺省按关处理", map[string]string{}, nil, false},
		{"显式 false", map[string]string{SettingKeyModelPlazaChannelHealthEnabled: "false"}, nil, false},
		{"垃圾值", map[string]string{SettingKeyModelPlazaChannelHealthEnabled: "yes"}, nil, false},
		{"显式 true", map[string]string{SettingKeyModelPlazaChannelHealthEnabled: "true"}, nil, true},
		{"读设置有错按关处理", nil, errors.New("boom"), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewSettingService(&settingRepoStub{values: tc.value, err: tc.err}, nil)
			require.Equal(t, tc.want, svc.GetModelPlazaChannelHealthRuntime(context.Background()).Enabled)
		})
	}

	// nil service 也不能 panic。
	var nilSvc *SettingService
	require.False(t, nilSvc.GetModelPlazaChannelHealthRuntime(context.Background()).Enabled)
}
