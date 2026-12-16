package service

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"time"
)

// 这个文件负责「支持该模型的分组」这张清单：广场每张模型卡上那一行胶囊。
//
// 一句话说明白它要回答的问题：**这个模型，用哪个分组能跑起来？**
// 只按渠道算是不全的 —— 线上的「月卡-主力-$50 / 月卡-高额-$200 / 月卡-引流-$10」
// 和「全部分组」压根没挂渠道（挂的渠道数 = 0），可是它们的用户确实能调这些模型。
//
// 判定规则（先命中先算数）：
//  1. 挂了活跃渠道的分组：这个模型得在渠道带出来的模型清单里（直接复用广场主流程
//     已经算好的那份 group -> models，口径天然一致，不会出现「卡片上有这个模型、
//     清单里反而没有这个分组」）；
//  2. 没挂渠道的分组（线上就是月卡各档）：得绑了至少一个未删除账号，且账号平台和
//     模型平台对得上（composite 分组按账号实际平台算，非 composite 看分组自己的平台）；
//  3. is_system_default = true 的「全部分组」：它的定义就是一把密钥调全部，
//     视为支持所有模型，不用再判账号；
//  4. is_exclusive = true 的专属分组：一律不列（只对特定人开放，列在公开卡片上是误导）。
//
// 去重按分组 id，排序按倍率升序、同倍率按 id。

// PlazaSupportingGroupRef 清单里的一项（一个能跑起该模型的分组）。
type PlazaSupportingGroupRef struct {
	// ID 分组 id：前端排序/去重/做列表 key 都用得上。
	ID int64
	// Name 分组名（月卡-引流-$10 这种）。
	Name string
	// RateMultiplier 分组统一倍率，与广场分组排序同源。
	// 这里故意不用「逐模型倍率」：一行胶囊想表达的是「这个分组大概什么价」，
	// 同一个分组在不同模型上显示两个数会把用户绕晕；要精确到模型的价钱，
	// 卡片自己的 rate_multiplier 已经是那个口径了。
	RateMultiplier float64
	// Subscription 是不是订阅型（月卡）。订阅型要先买卡再换 Key，和标准分组按余额扣费
	// 不是一回事，前端据此标一下。
	Subscription bool
}

// plazaSupportingModelKey 清单是按「平台 + 模型名」算的：同名模型在不同平台上是两条
// 记录（composite 分组下 openai 的 gpt-5 和别的平台的 gpt-5 不能混），键必须带平台。
type plazaSupportingModelKey struct {
	platform string
	name     string
}

// plazaSupportingGroupSnapshot 「分组 -> 该分组绑定的账号平台」的快照。
//
// 为什么要有缓存：这张清单每个广场请求都要算（模型卡几十张），而账号平台这种数据
// 几分钟才变一次，没必要每个请求都去问库。TTL 和降级策略**直接复用渠道健康那套常量**
// （plazaChannelHealthCacheTTL / plazaChannelHealthStaleTTL，见 model_plaza_channel_health.go），
// 不另立一套调参，也不新增第二个后台刷新线程。
type plazaSupportingGroupSnapshot struct {
	// accountPlatforms[分组 id] = 该分组绑定的未删除账号平台集合（都已小写去空白）。
	// 一个账号都没绑的分组不会出现在 map 里。
	accountPlatforms map[int64]map[string]struct{}
	LoadedAt         time.Time
	Refreshed        bool
}

// platformsFor 取某个分组的账号平台集合；没有就返回 nil。
// 返回 nil 而不是空 map：调用方只判长度，省得为「没绑账号」这种常见情况反复分配。
func (s *plazaSupportingGroupSnapshot) platformsFor(groupID int64) map[string]struct{} {
	if s == nil || s.accountPlatforms == nil {
		return nil
	}
	return s.accountPlatforms[groupID]
}

// emptyPlazaSupportingGroupSnapshot 空快照（数据源没接上 / 查库失败时用）。
func emptyPlazaSupportingGroupSnapshot() *plazaSupportingGroupSnapshot {
	return &plazaSupportingGroupSnapshot{accountPlatforms: map[int64]map[string]struct{}{}}
}

// plazaSupportingGroupSource 取注入的那个数据源。
//
// 只有「能顺带回答账号平台这件事」的数据源才算数：老的单测假体、没接库的部署
// 会在这里被挡掉，整条清单就不出现 —— 宁可字段不出现，也不要给一份缺了月卡档的半截数据。
// 这和渠道健康是同一种取舍（数据源是 nil 时那套功能直接不出字段）。
func (s *ModelPlazaService) plazaSupportingGroupSource() ModelPlazaSupportingGroupSource {
	if s == nil {
		return nil
	}
	s.channelHealthMu.RLock()
	source := s.channelHealthSource
	s.channelHealthMu.RUnlock()
	if source == nil {
		return nil
	}
	supporting, _ := source.(ModelPlazaSupportingGroupSource)
	return supporting
}

// supportingGroupAccountSnapshot 取「分组 -> 账号平台」的当前快照。
//
// 流程和 ChannelHealthSnapshot 一模一样（60 秒 TTL、同一时刻只有一个人查库、
// 查失败还能续用 10 分钟内的旧数据），差别只有两点：
//   - 刷新的入参是「当前所有活跃分组 id」（只有 ListGroups 在调，它手上就有全量列表）；
//   - 查库失败时只记一条 warn，整条清单降级成「挂渠道的分组 + 全部分组」——
//     那两部分是从内存事实算的，不受这次查库失败影响。
func (s *ModelPlazaService) supportingGroupAccountSnapshot(ctx context.Context, groupIDs []int64) *plazaSupportingGroupSnapshot {
	now := time.Now()
	s.supportingGroupsMu.RLock()
	cached := s.supportingGroupsCache
	s.supportingGroupsMu.RUnlock()

	source := s.plazaSupportingGroupSource()
	if source == nil {
		return emptyPlazaSupportingGroupSnapshot()
	}
	if cached != nil && now.Sub(cached.LoadedAt) < plazaChannelHealthCacheTTL {
		return cached
	}

	// 抢刷新权：抢不到的人不排队，拿旧数据先返回（页面先出来，下次再新）。
	if !s.supportingGroupsRefreshMu.TryLock() {
		if cached != nil && now.Sub(cached.LoadedAt) < plazaChannelHealthStaleTTL {
			return cached
		}
		return emptyPlazaSupportingGroupSnapshot()
	}
	defer s.supportingGroupsRefreshMu.Unlock()

	// 抢到锁之前别人可能已经刷完了，再看一眼，避免连着查两次库。
	s.supportingGroupsMu.RLock()
	cached = s.supportingGroupsCache
	s.supportingGroupsMu.RUnlock()
	if cached != nil && time.Since(cached.LoadedAt) < plazaChannelHealthCacheTTL {
		return cached
	}

	fresh, err := s.refreshSupportingGroupAccounts(ctx, source, groupIDs)
	if err != nil {
		slog.Warn("model_plaza_supporting_groups_refresh_failed", "error", err)
		if cached != nil && time.Since(cached.LoadedAt) < plazaChannelHealthStaleTTL {
			return cached
		}
		return emptyPlazaSupportingGroupSnapshot()
	}
	return fresh
}

// refreshSupportingGroupAccounts 真正去查库并整理成快照。
//
// 这里**只发一条 SQL**：全部分组一次性查完（见 model_plaza_supporting_groups_source.go），
// 循环里没有任何数据库调用，广场再怎么加分组建模也不会退化成 N+1。
// 空平台的脏数据（历史里有过空串）直接丢掉，不留一个「匹配不上任何模型」的幽灵平台。
func (s *ModelPlazaService) refreshSupportingGroupAccounts(ctx context.Context, source ModelPlazaSupportingGroupSource, groupIDs []int64) (*plazaSupportingGroupSnapshot, error) {
	queryCtx, cancel := context.WithTimeout(ctx, plazaChannelHealthQueryTimeout)
	defer cancel()

	rows, err := source.LoadModelPlazaSupportingGroupPlatforms(queryCtx, groupIDs)
	if err != nil {
		return nil, err
	}
	accounts := make(map[int64]map[string]struct{}, len(rows))
	for groupID, platforms := range rows {
		set := make(map[string]struct{}, len(platforms))
		for _, platform := range platforms {
			p := normalizePlazaPlatform(platform)
			if p == "" {
				continue
			}
			set[p] = struct{}{}
		}
		if len(set) > 0 {
			accounts[groupID] = set
		}
	}
	snapshot := &plazaSupportingGroupSnapshot{accountPlatforms: accounts, LoadedAt: time.Now(), Refreshed: true}
	s.supportingGroupsMu.Lock()
	s.supportingGroupsCache = snapshot
	s.supportingGroupsMu.Unlock()
	return snapshot, nil
}

// normalizePlazaPlatform 统一平台写法：账号/渠道/分组里存的大小写和前后空白不一定一致，
// 比较前一律小写 + 去空白（"OpenAI " 和 "openai" 是同一个平台）。
func normalizePlazaPlatform(platform string) string {
	return strings.ToLower(strings.TrimSpace(platform))
}

// attachSupportingGroups 给广场每个分组的每个模型填上「支持该模型的分组」清单。
//
// 这里故意做成「尽力而为」，和渠道健康条一个态度：
//   - 数据源没接上（单测 / 没接库）→ 什么都不填，DTO 那边这个字段整个省略；
//   - 账号平台查不到 → 只按「挂渠道的分组 + 全部分组」给，月卡档位这次先不出现（日志有 warn）；
//   - 全程只读，不会把广场请求整页打挂。
//
// activeGroups 是**全部**活跃分组（不只是广场上展示了模型的那几个）：月卡各档和
// 「全部分组」没挂渠道，在广场上根本不是顶层分组，但它们是别人的清单项，必须从这里取。
// channelGroups 是「至少挂了一条活跃渠道」的分组集合，由 ListGroups 遍历活跃渠道时顺手记下。
func (s *ModelPlazaService) attachSupportingGroups(ctx context.Context, activeGroups []Group, channelGroups map[int64]struct{}, out []PlazaGroup) {
	if s == nil || len(out) == 0 || len(activeGroups) == 0 {
		return
	}
	if s.plazaSupportingGroupSource() == nil {
		return
	}

	// 规则 1 的事实来源：广场上已经算好的 group -> models。
	// 直接用它有两个好处：口径和卡片完全一致；主流程不用再多存一份中间结果。
	channelSupported := make(map[plazaSupportingModelKey]map[int64]struct{}, len(out))
	for gi := range out {
		group := &out[gi]
		for mi := range group.Models {
			key := plazaSupportingModelKey{platform: group.Models[mi].Platform, name: group.Models[mi].Name}
			set := channelSupported[key]
			if set == nil {
				set = make(map[int64]struct{}, 4)
				channelSupported[key] = set
			}
			set[group.ID] = struct{}{}
		}
	}

	groupIDs := make([]int64, 0, len(activeGroups))
	for i := range activeGroups {
		groupIDs = append(groupIDs, activeGroups[i].ID)
	}
	snapshot := s.supportingGroupAccountSnapshot(ctx, groupIDs)

	// 同一个 (平台, 模型) 会出现在好几个分组里，清单只算一次，别每个分组重算一遍。
	memo := make(map[plazaSupportingModelKey][]PlazaSupportingGroupRef, len(channelSupported))
	for gi := range out {
		group := &out[gi]
		for mi := range group.Models {
			model := &group.Models[mi]
			key := plazaSupportingModelKey{platform: model.Platform, name: model.Name}
			refs, ok := memo[key]
			if !ok {
				refs = buildPlazaSupportingGroups(activeGroups, channelGroups, channelSupported[key], snapshot, model.Platform)
				memo[key] = refs
			}
			model.SupportingGroups = refs
		}
	}
}

// buildPlazaSupportingGroups 纯函数：算出「能把 (platform, model) 跑起来」的活跃分组清单。
//
// 拆成纯函数是为了单测能直接打它（不用造 HTTP、不用起数据库）。
// 入参全是事实：全部活跃分组、哪些分组挂了活跃渠道、哪些分组被渠道带出了这个模型，
// 外加一份「分组 -> 账号平台」快照。
func buildPlazaSupportingGroups(
	activeGroups []Group,
	channelGroups map[int64]struct{},
	channelSupported map[int64]struct{},
	snapshot *plazaSupportingGroupSnapshot,
	modelPlatform string,
) []PlazaSupportingGroupRef {
	out := make([]PlazaSupportingGroupRef, 0, len(activeGroups))
	seen := make(map[int64]struct{}, len(activeGroups))
	for i := range activeGroups {
		group := &activeGroups[i]
		// 专属分组一律不列：它只对特定的人开放，列在公开卡片上就是误导。
		if group.IsExclusive {
			continue
		}
		// 按 id 去重：分组列表理论上不会重复，但守一道，
		// 免得将来「渠道带的」和「账号带的」两条路径命中同一个分组时出现两遍。
		if _, dup := seen[group.ID]; dup {
			continue
		}
		switch {
		case group.IsSystemDefault:
		// 「全部分组」的定义就是一把密钥调全部，不用再判账号。
		case isPlazaChannelLinkedGroup(group.ID, channelGroups):
			// 挂了渠道：模型清单以渠道为准，渠道带了才算它能跑这个模型。
			if _, ok := channelSupported[group.ID]; !ok {
				continue
			}
		default:
			// 没挂渠道（线上就是月卡各档）：由它绑的账号平台决定。
			if !plazaSupportingGroupRunnableByAccounts(group.Platform, modelPlatform, snapshot.platformsFor(group.ID)) {
				continue
			}
		}
		seen[group.ID] = struct{}{}
		out = append(out, PlazaSupportingGroupRef{
			ID:             group.ID,
			Name:           group.Name,
			RateMultiplier: group.RateMultiplier,
			Subscription:   group.SubscriptionType == SubscriptionTypeSubscription,
		})
	}
	// 倍率升序、同倍率按 id 升序：便宜的分组排前面，同价时顺序也是确定的
	//（不然每次刷新前端会看到胶囊乱跳）。
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].RateMultiplier != out[j].RateMultiplier {
			return out[i].RateMultiplier < out[j].RateMultiplier
		}
		return out[i].ID < out[j].ID
	})
	// 空清单统一返回 nil（而不是长度为 0 的切片）：DTO 那边带 omitempty，
	// nil 和空切片序列化出来都是「字段不出现」，但 nil 让 service 层只有一种「没有」的表示，
	// 单测和调用方都不用去分辨「nil 还是空」。
	if len(out) == 0 {
		return nil
	}
	return out
}

// isPlazaChannelLinkedGroup 判断这个分组算不算「挂了渠道」。
//
// 口径取「至少一条 active 渠道的 group_ids 里有它」：停用的渠道本来也带不出模型，
// 不该算挂上。这里刻意不看「渠道有没有带出这个模型」—— 挂了渠道的分组走规则 1，
// 模型清单以渠道为准，不因为它绑了账号就把它当回「没挂渠道」的分组。
func isPlazaChannelLinkedGroup(groupID int64, channelGroups map[int64]struct{}) bool {
	if len(channelGroups) == 0 {
		return false
	}
	_, ok := channelGroups[groupID]
	return ok
}

// plazaSupportingGroupRunnableByAccounts 判断「只绑账号、没挂渠道」的分组能不能跑起这个模型。
//
// 两条：
//   - 至少要有一个未删除账号（一个都没有 = 它自己都起不来，谈不上支持）；
//   - composite 分组没有自己的平台，按账号的实际平台算：账号里有这个模型的平台就成立；
//     非 composite 分组是单平台的，分组平台必须和模型平台一致（平台隔离那条老规矩）。
//
// 平台名统一小写去空白后再比。这里故意不做渠道监控那边 google<->gemini / xai<->grok
// 的改名映射：那是监控 platform 列自己的口径问题，账号和分组用的是同一套 domain 常量。
func plazaSupportingGroupRunnableByAccounts(groupPlatform, modelPlatform string, accountPlatforms map[string]struct{}) bool {
	if len(accountPlatforms) == 0 {
		return false
	}
	model := normalizePlazaPlatform(modelPlatform)
	if model == "" {
		return false
	}
	if normalizePlazaPlatform(groupPlatform) == PlatformComposite {
		_, ok := accountPlatforms[model]
		return ok
	}
	return normalizePlazaPlatform(groupPlatform) == model
}
