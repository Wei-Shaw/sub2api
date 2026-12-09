package service

import (
	"context"
	"fmt"

	"github.com/lib/pq"
)

// 这个文件是「支持该模型的分组」唯一去数据库取数的地方。
//
// 为什么只有一条 SQL、而且只查「分组 × 账号平台」这一件事：
//  1. 「哪个分组挂了哪些渠道、渠道带了哪些模型」广场主流程 ListGroups 本来就已经全查出来了，
//     在这里再查一遍纯属重复劳动，而且容易和主流程的口径跑偏；
//  2. 「是不是那个『全部分组』」在 Group.IsSystemDefault 里，跟着 groupRepo.ListActive 一起来；
//  3. 唯一必须问库的只剩一件：哪些分组绑了还没被删的账号、这些账号是什么平台 ——
//     月卡各档和「全部分组」没挂渠道，能不能跑某个模型完全由绑的账号平台决定。
//
// 索引：account_groups 上本来就有 index.Fields("group_id")
// （见 ent/schema/account_group.go 的 Indexes()），WHERE ag.group_id = ANY($1) 直接走它；
// accounts 侧按主键 id 回表。所以这次改动不加列、不加表、不加索引、不加迁移。
//
// 三条底线（改 SQL 前先看）：
//  1. 只 SELECT，列名一个一个写出来，绝不 SELECT *（别人正在给 accounts 加列，写死列名不怕）；
//  2. 一次批量查全部分组，绝不在 Go 循环里为每个分组发一条 SQL（不许 N+1）；
//  3. 参数用 pq.Array 走 = ANY($1)，不手拼 IN 列表。
const plazaSupportingGroupPlatformsSQL = "SELECT ag.group_id, a.platform" +
	" FROM account_groups ag" +
	" JOIN accounts a ON a.id = ag.account_id" +
	" WHERE ag.group_id = ANY($1)" +
	" AND a.deleted_at IS NULL" +
	" GROUP BY ag.group_id, a.platform" +
	" ORDER BY ag.group_id, a.platform"

// ModelPlazaSupportingGroupSource 批量查「分组 -> 绑定的未删除账号的平台集合」。
//
// 定成窄接口（而不是塞进 ModelPlazaChannelHealthSource）的理由，和探测序列那条一样：
// 单测里塞个假数据源就能把整条逻辑跑起来，不用起数据库；生产里那个实现类型
// 顺带也实现了它，广场照原样注入，DI 图一行都不用动。
//
// 返回的 map：键是分组 id，值是该分组绑定的账号平台（去重由 SQL 的 GROUP BY 保证，
// 顺序按平台名升序）。一个未删除账号都没绑的分组不会出现在 map 里（调用方当空集合处理）。
type ModelPlazaSupportingGroupSource interface {
	LoadModelPlazaSupportingGroupPlatforms(ctx context.Context, groupIDs []int64) (map[int64][]string, error)
}

// LoadModelPlazaSupportingGroupPlatforms 一次批量查出全部分组的账号平台。
//
// 为什么这个方法挂在 plazaChannelHealthSource 上、而不是新建一个类型：
// 广场服务的构造函数和 wire 依赖图都是生成/别人在维护的代码（cmd/server/wire_gen.go），
// 不在本次改动范围内；而 plazaChannelHealthSource 本来就攥着全局的 *sql.DB。
// Go 允许在同一个包的另一份文件里给这个类型加方法，于是「要数据库的那点事」
// 可以在不碰任何既有文件、不动 DI 图的前提下加进来。
//
// 入参为空（没分组可查）返回空 map + nil error：这是「没东西可查」，不是故障。
func (s *plazaChannelHealthSource) LoadModelPlazaSupportingGroupPlatforms(ctx context.Context, groupIDs []int64) (map[int64][]string, error) {
	if s == nil || s.db == nil || len(groupIDs) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, plazaSupportingGroupPlatformsSQL, pq.Array(groupIDs))
	if err != nil {
		return nil, fmt.Errorf("query model plaza supporting group platforms: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[int64][]string, len(groupIDs))
	for rows.Next() {
		var (
			groupID  int64
			platform string
		)
		if err := rows.Scan(&groupID, &platform); err != nil {
			return nil, fmt.Errorf("scan model plaza supporting group platforms: %w", err)
		}
		out[groupID] = append(out[groupID], platform)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
