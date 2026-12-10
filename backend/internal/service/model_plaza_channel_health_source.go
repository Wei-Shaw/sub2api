package service

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/lib/pq"
)

// 这个文件是「广场渠道健康」真正去数据库取数的地方。
//
// 为什么写在 service 包而不是 repository 包：这条查询只读、只有一条 SQL，
// 需要的就是一个 *sql.DB。仓库那边的 channel_monitor*.go 正在被别人改，
// 我这边不往里塞东西、也不新增迁移，放在 service 里对谁都是零影响。
//
// 三条必须守住的底线（改 SQL 前先看）：
//  1. 全部用 SELECT，并且**把列名一个一个写出来**，绝不用 SELECT *：
//     渠道监控那边正在加 platform / model_probes 这些新东西，列的上下线时间
//     和这边不一样；写死列名，那边加列不会让我这条查询炸，我这边也不会
//     因为多出一列就扫错位。
//  2. 一句话查完：一次批量查全部渠道监控 + 7 天统计，不在循环里发 SQL。
//  3. 任何一个「新表可能还没有」的部分（如每模型探针表）都要能降级：
//     第一次查如果报「表不存在」，就把那一段去掉再查一次，并记住结果，
//     避免每次都白报一次错。

// 平台兜底的说明（重要）：
// channel_monitors 上的 platform 列由 be-monitor 的迁移 257 加；在它上线之前，
// 数据库里根本没有这一列。所以这里**不直接查 platform 列**，而是先用
// 查 information_schema 的方式确认列在不在：
//   - 在：SQL 里带上 platform，并且空串时用 provider 兜底；
//   - 不在：只查 provider，平台一律用 provider 代替。
// 等 be-monitor 的 257 迁移上了 platform 列，这里会**自动**改走 platform 优先、
// provider 兜底，不需要再改代码。

// plazaChannelHealthSource 实现 ModelPlazaChannelHealthSource。
type plazaChannelHealthSource struct {
	db *sql.DB

	// 下面两个是「探到的库长什么样」，第一次查库后记住，别每次重新探。
	// 值为空表示还不知道（零值）。
	knowsColumns        bool
	hasPlatformColumn   bool
	hasModelProbesTable bool
	// hasPlazaHealthColumn 迁移 259 的「广场健康度白名单」列是否存在（没有就保持老的「全部展示」）。
	hasPlazaHealthColumn bool
}

// NewPlazaChannelHealthSource 用现成的 *sql.DB 造一个数据源。
// db 为 nil 时返回 nil（调用方据此判断「这个功能没接数据库」）。
func NewPlazaChannelHealthSource(db *sql.DB) ModelPlazaChannelHealthSource {
	if db == nil {
		return nil
	}
	return &plazaChannelHealthSource{db: db}
}

// LoadModelPlazaChannelHealth 一次取出所有渠道监控的 7 天成功率。
//
// 返回的行是「一条渠道监控 × 一个被探测的模型」；成功率按探测记录算，
// 口径与渠道监控后台自己算的一致：operational / degraded 算成功，
// failed / error 算失败（见 repository 里写日汇总的那段 SQL）。
//
// 时间窗口：明细表只留 1 天，所以窗口里**今天以前**的部分从日汇总表
// （channel_monitor_daily_rollups）读，今天这半天的部分从明细表读，两边相加。
// 只读明细表的话「近 7 天」会退化成「近 1 天」，用户看到的健康条太容易跳。
func (s *plazaChannelHealthSource) LoadModelPlazaChannelHealth(
	ctx context.Context,
	windowStart time.Time,
	now time.Time,
) ([]PlazaChannelHealthSourceRow, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	s.probeSchema(ctx)
	rows, err := s.query(ctx, windowStart, now)
	if err != nil {
		// 第一版 SQL 里如果引用了还没上线的表（比如每模型探针表），或者
		// 列名不对，这里降级成「不带探针表」的版本再查一次。
		if fallback, fallbackErr := s.queryWithoutProbes(ctx, windowStart, now); fallbackErr == nil {
			slog.Warn("model_plaza_channel_health_query_fallback", "error", err)
			return fallback, nil
		}
		return nil, err
	}
	return rows, nil
}

// probeSchema 记下库里「platform 列 / 每模型探针表」到底有没有。
// 探不到就当没有（回退到 provider 兜底），这比让查询整体失败要好。
func (s *plazaChannelHealthSource) probeSchema(ctx context.Context) {
	if s.knowsColumns {
		return
	}
	var hasPlatform bool
	err := s.db.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM information_schema.columns
  WHERE table_name = 'channel_monitors' AND column_name = 'platform'
)
	`).Scan(&hasPlatform)
	if err != nil {
		// 连 information_schema 都读不到（权限问题等），按「没有 platform 列」走，
		// 用 provider 兜底，功能照样能显示，只是平台名不够准。
		return
	}
	var hasProbes bool
	err = s.db.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM information_schema.tables
  WHERE table_name = 'channel_monitor_model_probes'
)
	`).Scan(&hasProbes)
	if err != nil {
		hasProbes = false
	}
	// 广场健康度白名单（迁移 259，2026-12-10）：有这一列才按它过滤。
	// 老库没有这一列时保持原来的「所有模型都展示」，不然升级顺序一反就整片健康度消失。
	var hasPlazaHealth bool
	err = s.db.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM information_schema.columns
  WHERE table_name = 'channel_monitors' AND column_name = 'plaza_health_models'
)
	`).Scan(&hasPlazaHealth)
	if err != nil {
		hasPlazaHealth = false
	}
	s.hasPlatformColumn = hasPlatform
	s.hasModelProbesTable = hasProbes
	s.hasPlazaHealthColumn = hasPlazaHealth
	s.knowsColumns = true
}

// plazaChannelHealthProbesSQL 取每个 (监控, 模型) 最近 limit 条探测状态，聚成一个数组。
//
// 口径与 Pro 页脉冲条完全一致（repository/channel_monitor_v1_matrix_repo.go 的
// channelMonitorV1MatrixRecentPointsSQL）：
//   - **不带 checked_at 过滤**，就是「最近 N 次真实探测」，与任何时间档位无关；
//   - 不做时间分桶，有几次探测就是几个元素；
//   - PARTITION BY 必须带 model —— 一条监控挂多个模型时，只按 monitor_id 分区会把
//     几个模型的历史混在一起，那是假数据；
//   - ORDER BY checked_at DESC, id DESC：同一秒并列时用 id 兜底，保证「最近」是确定的。
//
// 为什么内层套 row_number 而不是全局 ORDER BY ... LIMIT：全局 LIMIT 只能取全世界的
// 最近 N 条，做不到「每个监控各自最近 N 条」。先按时间倒序编号、外层留 rn <= $2，
// 再按 checked_at 升序 array_agg 成数组 —— 数组就是前端要的「最旧 → 最新」。
//
// 索引：channel_monitor_histories 上已经有 idx_channel_monitor_histories_monitor_model_checked
// (monitor_id, model, checked_at DESC) —— WHERE monitor_id = ANY($1) 直接走它的前缀，
// 同一条监控的若干模型各自是一段连续索引区间，分区键 (monitor_id, model) 又和索引列顺序一致，
// 所以不需要为这次改动新增任何索引、也没有迁移。
//
// 参数：$1 = 监控 id 数组（lib/pq 的 Array，走 monitor_id = ANY($1)）；
//
//	$2 = 每个 (监控, 模型) 最多取多少条。
const plazaChannelHealthProbesSQL = `
SELECT
    r.monitor_id,
    r.model,
    array_agg(r.status ORDER BY r.checked_at ASC, r.id ASC) AS probes
FROM (
    SELECT
        h.id,
        h.monitor_id,
        h.model,
        h.status,
        h.checked_at,
        row_number() OVER (PARTITION BY h.monitor_id, h.model ORDER BY h.checked_at DESC, h.id DESC) AS rn
    FROM channel_monitor_histories h
    WHERE h.monitor_id = ANY($1)
) r
WHERE r.rn <= $2
GROUP BY r.monitor_id, r.model
`

// LoadModelPlazaChannelHealthProbes 一次批量查出所有目标 (监控, 模型) 的最近探测状态。
//
// 一次查询覆盖全部目标（monitor_id = ANY($1)），**没有 N+1**：广场上有多少个带健康条的
// 模型，就只会执行这一条 SQL，而不是每个模型一条。
//
// 返回 map 里每个数组都是升序（最旧 → 最新）；一条历史都没有的键不会出现在 map 里，
// 由调用方兜成空数组。
//
// 这条查询失败**不会**让整次刷新失败（调用方只记 warn），因为脉冲条是装饰、成功率才是主信息。
func (s *plazaChannelHealthSource) LoadModelPlazaChannelHealthProbes(
	ctx context.Context,
	keys []ModelPlazaChannelHealthProbeKey,
	limit int,
) (map[ModelPlazaChannelHealthProbeKey][]string, error) {
	out := make(map[ModelPlazaChannelHealthProbeKey][]string, len(keys))
	// 输入不合法就返回空 map（nil error）：这是「没有可查的东西」，不是故障。
	if s == nil || s.db == nil || len(keys) == 0 || limit <= 0 {
		return out, nil
	}

	// 只传去重后的监控 id：一条监控往往挂着好几个模型，不省下来会重复传几十次。
	monitorIDs := make([]int64, 0, len(keys))
	seen := make(map[int64]struct{}, len(keys))
	for _, key := range keys {
		if key.MonitorID <= 0 {
			continue
		}
		if _, ok := seen[key.MonitorID]; ok {
			continue
		}
		seen[key.MonitorID] = struct{}{}
		monitorIDs = append(monitorIDs, key.MonitorID)
	}
	if len(monitorIDs) == 0 {
		return out, nil
	}

	// pq.Array 负责把 []int64 编成 PostgreSQL 数组字面量，同时也能把 array_agg 出来的
	// text[] 解回 []string —— 不能用逗号 split 手搓，status 里万一带逗号（现在不会，但别赌）。
	rows, err := s.db.QueryContext(ctx, plazaChannelHealthProbesSQL, pq.Array(monitorIDs), limit)
	if err != nil {
		return nil, fmt.Errorf("query model plaza channel health probes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			key    ModelPlazaChannelHealthProbeKey
			probes pq.StringArray
		)
		if err := rows.Scan(&key.MonitorID, &key.Model, &probes); err != nil {
			return nil, fmt.Errorf("scan model plaza channel health probes: %w", err)
		}
		out[key] = []string(probes)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// query 拼出并执行主查询。
func (s *plazaChannelHealthSource) query(ctx context.Context, windowStart, now time.Time) ([]PlazaChannelHealthSourceRow, error) {
	return s.runQuery(ctx, windowStart, now, true)
}

// queryWithoutProbes 是降级版本：不引用每模型探针表。
func (s *plazaChannelHealthSource) queryWithoutProbes(ctx context.Context, windowStart, now time.Time) ([]PlazaChannelHealthSourceRow, error) {
	s.hasModelProbesTable = false
	return s.runQuery(ctx, windowStart, now, false)
}

// runQuery 真正发 SQL 的地方。
//
// 列的来历（每个都写死，不用 SELECT *）：
//
//	m.id / m.name / m.provider / m.group_id / m.endpoint / m.primary_model / m.extra_models
//	  —— 渠道监控自己的基础信息，这几列历史版本就有。
//	m.platform —— 只有探到库里有这一列时才拼进 SQL；没有就用 m.provider 顶替。
//	p.model —— 每模型探针表（表存在时才 join）；它代表「这个模型单独配了探针」。
func (s *plazaChannelHealthSource) runQuery(
	ctx context.Context,
	windowStart time.Time,
	now time.Time,
	withProbes bool,
) ([]PlazaChannelHealthSourceRow, error) {
	platformExpr := "m.provider"
	// 等 be-monitor 的 257 迁移上了 platform 列，这里就会优先读 platform，
	// platform 为空（存量没回填）时再退回 provider。
	if s.hasPlatformColumn {
		platformExpr = "COALESCE(NULLIF(m.platform, ''), m.provider)"
	}

	probeJoin := ""
	probeModelExpr := "NULL::varchar"
	if withProbes && s.hasModelProbesTable {
		probeJoin = "\n    LEFT JOIN channel_monitor_model_probes p ON p.monitor_id = m.id"
		probeModelExpr = "p.model"
	}

	// 今天的起始时刻（UTC 零点）：明细表从这一刻开始算，之前的从日汇总表算。
	todayStart := now.UTC().Truncate(24 * time.Hour)
	rollupStart := windowStart.UTC().Truncate(24 * time.Hour)

	// 广场健康度白名单（迁移 259）：只展示管理员在渠道监控里逐个打开的模型。
	//   · 有这一列（正常情况）：`candidate = ANY(白名单)` —— 空数组 = 一个都不展示；
	//   · 没有这一列（老库还没跑迁移）：保持原来的「全部展示」，不让升级顺序把功能弄没。
	// 这一步必须写在 LATERAL 里面：在外面过滤也行，但那样「模型 x 分组」的行数会先膨胀再被砍掉。
	plazaHealthFilter := ""
	if s.hasPlazaHealthColumn {
		plazaHealthFilter = "AND candidate = ANY(COALESCE(m.plaza_health_models, '{}'::text[]))"
	}

	query := fmt.Sprintf(`
SELECT
    x.monitor_id,
    x.monitor_name,
    x.platform,
    x.group_id,
    x.model,
    x.endpoint,
    x.total,
    x.succeeded,
    x.last_checked_at
FROM (
    -- 每个「监控 × 模型」一行；模型集合 = 主模型 + 附加模型 + 每模型探针里配过的模型
    SELECT
        m.id                                          AS monitor_id,
        m.name                                        AS monitor_name,
        %[1]s                                         AS platform,
        m.group_id                                    AS group_id,
        model_name                                    AS model,
        m.endpoint                                    AS endpoint,
        COALESCE(r.total_checks, 0) + COALESCE(t.total_checks, 0) AS total,
        COALESCE(r.ok_count, 0)     + COALESCE(t.ok_count, 0)     AS succeeded,
        GREATEST(r.last_bucket, t.last_checked_at)    AS last_checked_at
    FROM channel_monitors m
    %[2]s
    CROSS JOIN LATERAL (
        SELECT DISTINCT TRIM(candidate) AS model_name
        FROM UNNEST(
            ARRAY[m.primary_model::varchar]
            || ARRAY(SELECT jsonb_array_elements_text(COALESCE(m.extra_models, '[]'::jsonb)))
            || ARRAY[%[3]s::varchar]
        ) AS candidate
        WHERE candidate IS NOT NULL AND TRIM(candidate) <> ''
          %[4]s
    ) AS models
    -- 日汇总：窗口起点到今天零点之前（这条以后可能没有，LEFT JOIN 不影响）
    LEFT JOIN (
        SELECT dr.monitor_id, dr.model,
               SUM(dr.total_checks)::bigint AS total_checks,
               SUM(dr.ok_count)::bigint     AS ok_count,
               MAX(dr.bucket_date)::timestamp AS last_bucket
        FROM channel_monitor_daily_rollups dr
        WHERE dr.bucket_date >= $1::date
          AND dr.bucket_date <  $2::date
        GROUP BY dr.monitor_id, dr.model
    ) r ON r.monitor_id = m.id AND r.model = model_name
    -- 明细：今天零点到现在（明细表只留 1 天，正好接上日汇总）
    LEFT JOIN (
        SELECT h.monitor_id, h.model,
               COUNT(*)::bigint AS total_checks,
               COUNT(*) FILTER (WHERE h.status IN ('operational', 'degraded'))::bigint AS ok_count,
               MAX(h.checked_at) AS last_checked_at
        FROM channel_monitor_histories h
        WHERE h.checked_at >= $2::date
          AND h.checked_at <= $3
        GROUP BY h.monitor_id, h.model
    ) t ON t.monitor_id = m.id AND t.model = model_name
) x
WHERE x.group_id IS NOT NULL
  AND x.total > 0
ORDER BY x.group_id, x.model, x.succeeded DESC, x.monitor_id ASC
`, platformExpr, probeJoin, probeModelExpr, plazaHealthFilter)

	rows, err := s.db.QueryContext(ctx, query, rollupStart, todayStart, now.UTC())
	if err != nil {
		return nil, fmt.Errorf("query model plaza channel health: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]PlazaChannelHealthSourceRow, 0, 64)
	for rows.Next() {
		var (
			row       PlazaChannelHealthSourceRow
			platform  sql.NullString
			groupID   sql.NullInt64
			model     sql.NullString
			endpoint  sql.NullString
			total     sql.NullInt64
			succeeded sql.NullInt64
			lastCheck sql.NullTime
		)
		if err := rows.Scan(
			&row.MonitorID,
			&row.MonitorName,
			&platform,
			&groupID,
			&model,
			&endpoint,
			&total,
			&succeeded,
			&lastCheck,
		); err != nil {
			return nil, fmt.Errorf("scan model plaza channel health: %w", err)
		}
		row.Platform = strings.TrimSpace(platform.String)
		if groupID.Valid {
			gid := groupID.Int64
			row.GroupID = &gid
		}
		row.Model = strings.TrimSpace(model.String)
		row.Upstream = endpoint.String
		row.Total = total.Int64
		row.Succeeded = succeeded.Int64
		if lastCheck.Valid {
			t := lastCheck.Time.UTC()
			row.CheckedAt = &t
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
