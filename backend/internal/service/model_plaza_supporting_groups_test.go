//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 这个文件测「支持该模型的分组」这条链路里不需要数据库的部分：
// 规则判定（挂渠道 / 只有账号 / 全部分组 / 专属）、去重排序、缓存与降级。
// 真实 SQL 需要 PostgreSQL，这里不测（任务书要求不连数据库）；数据源用假的，
// 正好也能数出来「一次广场请求到底查了几次库」。

// fakeSupportingGroupSource 假数据源：既满足广场构造函数要的渠道健康数据源接口，
// 又能回答「分组 -> 账号平台」，顺便记下调用次数和传进来的分组 id。
// 健康那一路本测试用不到，返回空。
type fakeSupportingGroupSource struct {
	platforms map[int64][]string
	err       error
	calls     int32
	lastIDs   []int64
}

func (f *fakeSupportingGroupSource) LoadModelPlazaChannelHealth(ctx context.Context, windowStart, now time.Time) ([]PlazaChannelHealthSourceRow, error) {
	return nil, nil
}

func (f *fakeSupportingGroupSource) LoadModelPlazaSupportingGroupPlatforms(ctx context.Context, groupIDs []int64) (map[int64][]string, error) {
	atomic.AddInt32(&f.calls, 1)
	f.lastIDs = append([]int64(nil), groupIDs...)
	if f.err != nil {
		return nil, f.err
	}
	return f.platforms, nil
}

func (f *fakeSupportingGroupSource) callCount() int { return int(atomic.LoadInt32(&f.calls)) }

// plazaSupportingGroupsFixture 复刻线上那批分组（数字照任务书钉死的那张表，2026-11-24）。
//
//   - 30 / 37 / 38 / 39：挂了渠道的普通分组；
//   - 40 / 41 / 42：月卡各档，挂的渠道数 = 0，只绑了 anthropic + openai 的账号；
//   - 43：额外造的「只绑 openai 账号」的月卡档，用来测平台不匹配；
//   - 44：全部分组（is_system_default = true）；
//   - 50：专属分组（is_exclusive = true），挂了渠道也不许被列出来；
//   - 60：只挂了一条**停用**渠道的分组，账号是 openai（停用渠道算不算「挂渠道」见测试注释）。
func plazaSupportingGroupsFixture() ([]Channel, []Group, map[int64][]string) {
	offChannel := plazaPricedChannel(105, "codex-已停用-渠道", []int64{60}, PlatformOpenAI, "gpt-5-codex")
	offChannel.Status = "inactive"
	channels := []Channel{
		plazaPricedChannel(101, "codex-0.1折-渠道", []int64{39}, PlatformOpenAI, "gpt-5-codex"),
		plazaPricedChannel(102, "codex-0.3折-渠道", []int64{37}, PlatformOpenAI, "gpt-5-codex"),
		plazaPricedChannel(103, "codex-0.5折-渠道", []int64{38}, PlatformOpenAI, "gpt-5-codex"),
		plazaPricedChannel(104, "claude-主力-渠道", []int64{30}, PlatformAnthropic, "claude-sonnet-4"),
		plazaPricedChannel(106, "专属-渠道", []int64{50}, PlatformAnthropic, "claude-sonnet-4"),
		offChannel,
	}
	groups := []Group{
		{ID: 30, Name: "Claude-主力", Platform: PlatformAnthropic, RateMultiplier: 0.3, SubscriptionType: SubscriptionTypeStandard},
		{ID: 37, Name: "codex-官方0.3折", Platform: PlatformOpenAI, RateMultiplier: 0.03, SubscriptionType: SubscriptionTypeStandard},
		{ID: 38, Name: "codex-官方0.5折", Platform: PlatformOpenAI, RateMultiplier: 0.05, SubscriptionType: SubscriptionTypeStandard},
		{ID: 39, Name: "codex-官方0.1折", Platform: PlatformOpenAI, RateMultiplier: 0.01, SubscriptionType: SubscriptionTypeStandard},
		{ID: 40, Name: "月卡-主力-$50", Platform: PlatformComposite, RateMultiplier: 1, SubscriptionType: SubscriptionTypeSubscription},
		{ID: 41, Name: "月卡-高额-$200", Platform: PlatformComposite, RateMultiplier: 1, SubscriptionType: SubscriptionTypeSubscription},
		{ID: 42, Name: "月卡-引流-$10", Platform: PlatformComposite, RateMultiplier: 1, SubscriptionType: SubscriptionTypeSubscription},
		{ID: 43, Name: "月卡-只挂openai", Platform: PlatformComposite, RateMultiplier: 1, SubscriptionType: SubscriptionTypeSubscription},
		{ID: 44, Name: "全部分组", Platform: PlatformComposite, RateMultiplier: 1, SubscriptionType: SubscriptionTypeStandard, IsSystemDefault: true},
		{ID: 50, Name: "专属-内部", Platform: PlatformAnthropic, RateMultiplier: 0.01, SubscriptionType: SubscriptionTypeStandard, IsExclusive: true},
		{ID: 60, Name: "半挂渠道-账号兜底", Platform: PlatformOpenAI, RateMultiplier: 0.02, SubscriptionType: SubscriptionTypeStandard},
	}
	platforms := map[int64][]string{
		40: {PlatformAnthropic, PlatformOpenAI},
		41: {PlatformAnthropic, PlatformOpenAI},
		42: {PlatformAnthropic, PlatformOpenAI},
		43: {PlatformOpenAI},
		44: {PlatformAnthropic, PlatformOpenAI},
		60: {PlatformOpenAI},
	}
	return channels, groups, platforms
}

func newPlazaServiceWithSupportingGroups(channels []Channel, groups []Group, source *fakeSupportingGroupSource) *ModelPlazaService {
	repo := &mockChannelRepository{
		listAllFn: func(ctx context.Context) ([]Channel, error) { return channels, nil },
	}
	return NewModelPlazaService(repo, &stubGroupRepoForAvailable{activeGroups: groups}, nil, nil, nil, source, nil)
}

// newPlazaSupportingSnapshot 按 refreshSupportingGroupAccounts 同样的口径造快照
// （小写去空白、空平台丢掉），这样纯函数测试和真实链路用的是同一种数据形状。
func newPlazaSupportingSnapshot(platforms map[int64][]string) *plazaSupportingGroupSnapshot {
	accounts := make(map[int64]map[string]struct{}, len(platforms))
	for groupID, list := range platforms {
		set := make(map[string]struct{}, len(list))
		for _, platform := range list {
			p := normalizePlazaPlatform(platform)
			if p != "" {
				set[p] = struct{}{}
			}
		}
		if len(set) > 0 {
			accounts[groupID] = set
		}
	}
	return &plazaSupportingGroupSnapshot{accountPlatforms: accounts}
}

func plazaSupportingRefIDs(refs []PlazaSupportingGroupRef) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		out = append(out, fmt.Sprintf("%d", ref.ID))
	}
	return out
}

// plazaSupportingRefKeys 把清单压成 "id:倍率:是不是月卡:名字" 便于整体比对。
func plazaSupportingRefKeys(refs []PlazaSupportingGroupRef) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		out = append(out, fmt.Sprintf("%d:%g:sub=%t:%s", ref.ID, ref.RateMultiplier, ref.Subscription, ref.Name))
	}
	return out
}

func plazaSupportingListFor(t *testing.T, groups []PlazaGroup, groupID int64, modelName string) []PlazaSupportingGroupRef {
	t.Helper()
	for i := range groups {
		if groups[i].ID != groupID {
			continue
		}
		for j := range groups[i].Models {
			if groups[i].Models[j].Name == modelName {
				return groups[i].Models[j].SupportingGroups
			}
		}
		t.Fatalf("分组 %d 里没有模型 %s", groupID, modelName)
	}
	t.Fatalf("广场里没有分组 %d", groupID)
	return nil
}

// 主测试：照线上真实形状跑一遍全链路（ListGroups -> attachSupportingGroups）。
func TestPlazaSupportingGroups_OnlineShape(t *testing.T) {
	channels, groups, platforms := plazaSupportingGroupsFixture()
	source := &fakeSupportingGroupSource{platforms: platforms}
	svc := newPlazaServiceWithSupportingGroups(channels, groups, source)

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)

	// codex（openai 平台）：三个挂渠道的 codex 档 + 月卡各档 + 全部分组 + 账号兜底那条；
	// 60 只挂了一条停用渠道 —— 停用渠道带不出模型，按「没挂渠道」走账号那条路，它绑的是
	// openai 账号，所以对 openai 模型成立（这是有意为之：算「挂渠道」只看活跃渠道）。
	codex := plazaSupportingListFor(t, out, 39, "gpt-5-codex")
	require.Equal(t, []string{
		"39:0.01:sub=false:codex-官方0.1折",
		"60:0.02:sub=false:半挂渠道-账号兜底",
		"37:0.03:sub=false:codex-官方0.3折",
		"38:0.05:sub=false:codex-官方0.5折",
		"40:1:sub=true:月卡-主力-$50",
		"41:1:sub=true:月卡-高额-$200",
		"42:1:sub=true:月卡-引流-$10",
		"43:1:sub=true:月卡-只挂openai",
		"44:1:sub=false:全部分组",
	}, plazaSupportingRefKeys(codex), "倍率升序、同倍率按 id；月卡各档与全部分组都在")

	// Claude（anthropic 平台）：只绑 openai 账号的月卡档 43 不该出现；
	// 专属分组 50 挂了渠道也不该出现；60 是 openai 分组平台，也不该给 anthropic 模型背书。
	claude := plazaSupportingListFor(t, out, 30, "claude-sonnet-4")
	require.Equal(t, []string{
		"30:0.3:sub=false:Claude-主力",
		"40:1:sub=true:月卡-主力-$50",
		"41:1:sub=true:月卡-高额-$200",
		"42:1:sub=true:月卡-引流-$10",
		"44:1:sub=false:全部分组",
	}, plazaSupportingRefKeys(claude))

	// 不变式：清单是按 (平台, 模型) 算的，同一个模型在哪个分组里看到都必须一模一样。
	seen := map[string][]string{}
	for _, group := range out {
		for _, model := range group.Models {
			key := model.Platform + "|" + model.Name
			keys := plazaSupportingRefKeys(model.SupportingGroups)
			if want, ok := seen[key]; ok {
				require.Equal(t, want, keys, "同一模型的清单必须一致：%s", key)
				continue
			}
			seen[key] = keys
		}
	}
	require.Contains(t, seen, PlatformOpenAI+"|gpt-5-codex")
	require.Contains(t, seen, PlatformAnthropic+"|claude-sonnet-4")
}

// 纯函数：规则 1/2/3 三条路都走一遍。
func TestBuildPlazaSupportingGroups_Rules(t *testing.T) {
	_, groups, platforms := plazaSupportingGroupsFixture()
	snapshot := newPlazaSupportingSnapshot(platforms)
	// 挂了活跃渠道的分组：30(claude 渠道)、37/38/39(codex 渠道)、50(专属渠道)。
	channelGroups := map[int64]struct{}{30: {}, 37: {}, 38: {}, 39: {}, 50: {}}
	// channelSupported 是「哪些分组被渠道带出了**这个平台这个模型**」，
	// 主流程里它是按 (平台, 模型) 分别算的，所以这里也要分开给：
	// codex 那条只被 37/38/39/50 的渠道带出来，Claude 那条只被 30/50 的渠道带出来。
	openaiSupported := map[int64]struct{}{37: {}, 38: {}, 39: {}, 50: {}}
	anthropicSupported := map[int64]struct{}{30: {}, 50: {}}

	openaiRefs := buildPlazaSupportingGroups(groups, channelGroups, openaiSupported, snapshot, PlatformOpenAI)
	require.Equal(t, []string{"39", "60", "37", "38", "40", "41", "42", "43", "44"}, plazaSupportingRefIDs(openaiRefs),
		"挂渠道的 + 只绑同平台账号的月卡档 + 全部分组；专属分组不在里面")

	anthropicRefs := buildPlazaSupportingGroups(groups, channelGroups, anthropicSupported, snapshot, PlatformAnthropic)
	require.Equal(t, []string{"30", "40", "41", "42", "44"}, plazaSupportingRefIDs(anthropicRefs),
		"只绑 openai 账号的月卡档 43 不能出现；专属 50 不能出现")

	// 平台对不上就一个账号型分组都不该出现，只剩「全部分组」。
	deepseekRefs := buildPlazaSupportingGroups(groups, channelGroups, nil, snapshot, PlatformDeepseek)
	require.Equal(t, []string{"44"}, plazaSupportingRefIDs(deepseekRefs), "没有 deepseek 账号的分组一个都不算")
}

func TestBuildPlazaSupportingGroups_SystemDefaultNeedsNoAccounts(t *testing.T) {
	groups := []Group{{ID: 44, Name: "全部分组", Platform: PlatformComposite, RateMultiplier: 1, IsSystemDefault: true}}
	// 它一个账号都没绑、也没挂渠道，仍然对任何模型的平台成立。
	refs := buildPlazaSupportingGroups(groups, nil, nil, emptyPlazaSupportingGroupSnapshot(), PlatformGemini)
	require.Equal(t, []string{"44"}, plazaSupportingRefIDs(refs))
}

func TestBuildPlazaSupportingGroups_ExclusiveExcluded(t *testing.T) {
	groups := []Group{
		{ID: 7, Name: "专属", Platform: PlatformOpenAI, RateMultiplier: 0.01, IsExclusive: true},
		{ID: 8, Name: "普通", Platform: PlatformOpenAI, RateMultiplier: 1},
	}
	channelGroups := map[int64]struct{}{7: {}, 8: {}}
	channelSupported := map[int64]struct{}{7: {}, 8: {}}
	refs := buildPlazaSupportingGroups(groups, channelGroups, channelSupported, emptyPlazaSupportingGroupSnapshot(), PlatformOpenAI)
	require.Equal(t, []string{"8"}, plazaSupportingRefIDs(refs), "专属分组哪怕挂了渠道也不能列出来")
}

func TestBuildPlazaSupportingGroups_DedupByIDAndSort(t *testing.T) {
	groups := []Group{
		{ID: 10, Name: "同 id 重复项", Platform: PlatformOpenAI, RateMultiplier: 1},
		{ID: 10, Name: "同 id 重复项-2", Platform: PlatformOpenAI, RateMultiplier: 1},
		{ID: 5, Name: "同倍率小 id", Platform: PlatformOpenAI, RateMultiplier: 1},
		{ID: 3, Name: "便宜", Platform: PlatformOpenAI, RateMultiplier: 0.5},
	}
	snapshot := newPlazaSupportingSnapshot(map[int64][]string{3: {PlatformOpenAI}, 5: {PlatformOpenAI}, 10: {PlatformOpenAI}})
	refs := buildPlazaSupportingGroups(groups, nil, nil, snapshot, PlatformOpenAI)
	require.Equal(t, []string{"3", "5", "10"}, plazaSupportingRefIDs(refs), "倍率升序、同倍率按 id、按 id 去重")
}

func TestBuildPlazaSupportingGroups_NormalizesPlatform(t *testing.T) {
	groups := []Group{{ID: 40, Name: "月卡-引流-$10", Platform: PlatformComposite, RateMultiplier: 1, SubscriptionType: SubscriptionTypeSubscription}}
	// 账号侧大小写和空格不干净时也要认得出是同一个平台。
	snapshot := newPlazaSupportingSnapshot(map[int64][]string{40: {" OpenAI "}})
	refs := buildPlazaSupportingGroups(groups, nil, nil, snapshot, "openai")
	require.Len(t, refs, 1)
	require.True(t, refs[0].Subscription)
	require.Equal(t, float64(1), refs[0].RateMultiplier)
}

// 数据源是 nil（老的单测假体 / 没接库）：整条清单不出现，既有行为一点不变。
func TestListGroups_SupportingGroups_NilSourceLeavesFieldNil(t *testing.T) {
	channels, groups, _ := plazaSupportingGroupsFixture()
	out, err := newPlazaService(channels, groups, nil).ListGroups(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, out)
	for _, group := range out {
		for _, model := range group.Models {
			require.Nil(t, model.SupportingGroups, "没有数据源时不该凭空造清单，也不该给空数组")
		}
	}
}

// 账号平台查不到：降级成「挂渠道的分组 + 全部分组」，广场不能 500。
func TestListGroups_SupportingGroups_SourceErrorDegrades(t *testing.T) {
	channels, groups, _ := plazaSupportingGroupsFixture()
	source := &fakeSupportingGroupSource{err: errors.New("db down")}
	svc := newPlazaServiceWithSupportingGroups(channels, groups, source)

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err, "账号平台查不到不能把广场整页打挂")
	codex := plazaSupportingListFor(t, out, 39, "gpt-5-codex")
	require.Equal(t, []string{"39", "37", "38", "44"}, plazaSupportingRefIDs(codex),
		"降级后只剩挂渠道的 codex 三档 + 全部分组；月卡档这次先不出现")
}

// 一次批量查：5 次广场请求只查一次库，而且一次把全部分组 id 传过去。
func TestListGroups_SupportingGroups_BatchQueryAndCache(t *testing.T) {
	channels, groups, platforms := plazaSupportingGroupsFixture()
	source := &fakeSupportingGroupSource{platforms: platforms}
	svc := newPlazaServiceWithSupportingGroups(channels, groups, source)

	for i := 0; i < 5; i++ {
		_, err := svc.ListGroups(context.Background())
		require.NoError(t, err)
	}
	require.Equal(t, 1, source.callCount(), "60 秒 TTL 内只查一次库")
	require.Len(t, source.lastIDs, len(groups), "一次把全部活跃分组 id 传过去，不是每个分组一条 SQL")
	require.Contains(t, source.lastIDs, int64(44), "没挂渠道的「全部分组」也必须被查到")
}

// 一个都算不出来（只有专属分组支持它）：字段保持 nil，DTO 那边 omitempty 整个省掉。
func TestListGroups_SupportingGroups_EmptyWhenOnlyExclusiveSupporter(t *testing.T) {
	channels := []Channel{plazaPricedChannel(1, "ch", []int64{7}, PlatformOpenAI, "gpt-exclusive-only")}
	groups := []Group{{ID: 7, Name: "专属-内部", Platform: PlatformOpenAI, RateMultiplier: 0.5, SubscriptionType: SubscriptionTypeStandard, IsExclusive: true}}
	source := &fakeSupportingGroupSource{}
	svc := newPlazaServiceWithSupportingGroups(channels, groups, source)

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Len(t, out[0].Models, 1)
	require.Nil(t, out[0].Models[0].SupportingGroups, "一个都算不出来时保持 nil")
}
