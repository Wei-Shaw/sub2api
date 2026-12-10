package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/channelmonitor"
	"github.com/Wei-Shaw/sub2api/ent/channelmonitordailyrollup"
	"github.com/Wei-Shaw/sub2api/ent/channelmonitorhistory"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/sirupsen/logrus"

	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
)

// channelMonitorRepository 实现 service.ChannelMonitorRepository。
//
// 选型说明：
//   - CRUD 走 ent，复用项目的事务上下文支持
//   - 聚合查询（latest per model / availability）走原生 SQL，避免 ent 在 GROUP BY 上
//     的样板代码，并保证索引能被命中
type channelMonitorRepository struct {
	client *dbent.Client
	db     *sql.DB

	// plazaHealthModelsColumn 迁移 259 那一列是否存在（nil = 还没探过）。
	//
	// 为什么要在代码里探而不是直接写死：这一列是 2026-12-10 才加的，而广场健康度是
	// 「取不到就当没有」的展示功能 —— 老库（还没跑迁移）上如果直接 SELECT 它会整页报错，
	// 那比不显示健康度严重得多。探到就缓存，只付一次查询成本。
	plazaHealthModelsColumn *bool
}

// NewChannelMonitorRepository 创建仓储实例。
func NewChannelMonitorRepository(client *dbent.Client, db *sql.DB) service.ChannelMonitorRepository {
	return &channelMonitorRepository{client: client, db: db}
}

// ---------- CRUD ----------

func (r *channelMonitorRepository) Create(ctx context.Context, m *service.ChannelMonitor) error {
	client := clientFromContext(ctx, r.client)
	builder := client.ChannelMonitor.Create().
		SetName(m.Name).
		SetProvider(channelmonitor.Provider(m.Provider)).
		SetPlatform(strings.TrimSpace(m.Platform)).
		SetAPIMode(defaultAPIModeRepo(m.APIMode)).
		SetEndpoint(m.Endpoint).
		SetAPIKeyEncrypted(m.APIKey). // 调用方传入的已是密文
		SetPrimaryModel(m.PrimaryModel).
		SetExtraModels(emptySliceIfNil(m.ExtraModels)).
		SetGroupName(m.GroupName).
		SetSortOrder(m.SortOrder).
		SetEnabled(m.Enabled).
		SetIntervalSeconds(m.IntervalSeconds).
		SetJitterSeconds(m.JitterSeconds).
		SetCreatedBy(m.CreatedBy).
		SetExtraHeaders(channelMonitorHeadersForPersistence(m)).
		SetBodyOverrideMode(defaultBodyModeRepo(m.BodyOverrideMode)).
		SetCheckMode(defaultCheckModeRepo(m.CheckMode))
	if m.TemplateID != nil {
		builder = builder.SetTemplateID(*m.TemplateID)
	}
	if m.AccountID != nil {
		builder = builder.SetAccountID(*m.AccountID)
	}
	if m.GroupID != nil {
		builder = builder.SetGroupID(*m.GroupID)
	}
	if m.BodyOverride != nil {
		builder = builder.SetBodyOverride(m.BodyOverride)
	}

	created, err := builder.Save(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrChannelMonitorNotFound, nil)
	}
	m.ID = created.ID
	m.CreatedAt = created.CreatedAt
	m.UpdatedAt = created.UpdatedAt
	return nil
}

func (r *channelMonitorRepository) FindByDuplicateOperationID(ctx context.Context, operationID string) (*service.ChannelMonitor, error) {
	if strings.TrimSpace(operationID) == "" {
		return nil, nil
	}
	client := clientFromContext(ctx, r.client)
	row, err := client.ChannelMonitor.Query().
		Where(func(selector *entsql.Selector) {
			selector.Where(sqljson.ValueEQ(
				channelmonitor.FieldExtraHeaders,
				operationID,
				sqljson.Path(service.ChannelMonitorDuplicateOperationIDMetadataKey),
			))
		}).
		Order(dbent.Asc(channelmonitor.FieldID)).
		First(ctx)
	if dbent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find channel monitor duplicate operation: %w", err)
	}
	return entToServiceMonitor(row), nil
}

func (r *channelMonitorRepository) GetByID(ctx context.Context, id int64) (*service.ChannelMonitor, error) {
	row, err := r.client.ChannelMonitor.Query().
		Where(channelmonitor.IDEQ(id)).
		Only(ctx)
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrChannelMonitorNotFound, nil)
	}
	out := entToServiceMonitor(row)
	if loaded := r.loadPlazaHealthModels(ctx, []int64{id})[id]; loaded != nil {
		out.PlazaHealthModels = loaded
	}
	return out, nil
}

func (r *channelMonitorRepository) Update(ctx context.Context, m *service.ChannelMonitor) error {
	client := clientFromContext(ctx, r.client)
	updater := client.ChannelMonitor.UpdateOneID(m.ID).
		SetName(m.Name).
		SetProvider(channelmonitor.Provider(m.Provider)).
		SetPlatform(strings.TrimSpace(m.Platform)).
		SetAPIMode(defaultAPIModeRepo(m.APIMode)).
		SetEndpoint(m.Endpoint).
		SetAPIKeyEncrypted(m.APIKey).
		SetPrimaryModel(m.PrimaryModel).
		SetExtraModels(emptySliceIfNil(m.ExtraModels)).
		SetGroupName(m.GroupName).
		SetSortOrder(m.SortOrder).
		SetEnabled(m.Enabled).
		SetIntervalSeconds(m.IntervalSeconds).
		SetJitterSeconds(m.JitterSeconds).
		SetExtraHeaders(channelMonitorHeadersForPersistence(m)).
		SetBodyOverrideMode(defaultBodyModeRepo(m.BodyOverrideMode)).
		SetCheckMode(defaultCheckModeRepo(m.CheckMode))
	if m.TemplateID != nil {
		updater = updater.SetTemplateID(*m.TemplateID)
	} else {
		updater = updater.ClearTemplateID()
	}
	if m.AccountID != nil {
		updater = updater.SetAccountID(*m.AccountID)
	} else {
		updater = updater.ClearAccountID()
	}
	// 与 AccountID 同构：repo 层 nil 即清空，「不更新」由 service 层提前拦住。
	if m.GroupID != nil {
		updater = updater.SetGroupID(*m.GroupID)
	} else {
		updater = updater.ClearGroupID()
	}
	if m.BodyOverride != nil {
		updater = updater.SetBodyOverride(m.BodyOverride)
	} else {
		updater = updater.ClearBodyOverride()
	}

	updated, err := updater.Save(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrChannelMonitorNotFound, nil)
	}
	m.UpdatedAt = updated.UpdatedAt
	// plaza_health_models 是 TEXT[]，ent 那边没有对应字段（不为一个展示开关重新生成整包 ORM），
	// 所以走一条原生 UPDATE。写失败不算致命：这是「展不展示健康度」的开关，
	// 让它把整次渠道保存（用户刚改的探针/模型）一起回滚才是更糟的结果。
	r.savePlazaHealthModels(ctx, m)
	return nil
}

// savePlazaHealthModels 写「广场健康度模型白名单」那一列。
//
// 三条降级规则（都是故意的）：
//  1. 老库没有这一列 → 直接跳过，不报错（迁移还没跑也能正常存别的字段）；
//  2. 空清单 → 写 '{}'（= 这个渠道不展示任何模型），不是 NULL：
//     读取侧只认数组，NULL 会让 `= ANY(...)` 退化成 NULL 判断；
//  3. 写失败只记日志、不往上抛：这个字段只影响广场展示，不该连累探针/模型的保存。
func (r *channelMonitorRepository) savePlazaHealthModels(ctx context.Context, m *service.ChannelMonitor) {
	if r == nil || r.db == nil || m == nil || m.ID <= 0 {
		return
	}
	if !r.hasPlazaHealthModelsColumn(ctx) {
		return
	}
	models := m.PlazaHealthModels
	if models == nil {
		models = []string{}
	}
	if _, err := r.db.ExecContext(ctx,
		`UPDATE channel_monitors SET plaza_health_models = $2 WHERE id = $1`,
		m.ID, pq.Array(models),
	); err != nil {
		logrus.WithError(err).WithField("monitor_id", m.ID).
			Warn("channel_monitor_plaza_health_models_save_failed")
	}
}

// hasPlazaHealthModelsColumn 探测 plaza_health_models 列是否存在（结果缓存）。
func (r *channelMonitorRepository) hasPlazaHealthModelsColumn(ctx context.Context) bool {
	if r == nil || r.db == nil {
		return false
	}
	if r.plazaHealthModelsColumn != nil {
		return *r.plazaHealthModelsColumn
	}
	var exists bool
	err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM information_schema.columns
		    WHERE table_name = 'channel_monitors' AND column_name = 'plaza_health_models')`,
	).Scan(&exists)
	if err != nil {
		return false // 不缓存失败：下次请求再试一次
	}
	r.plazaHealthModelsColumn = &exists
	return exists
}

// loadPlazaHealthModels 一次批量读回多条渠道的白名单（List / GetByID 共用）。
//
// 为什么单独一条 SQL 而不是并进 ent 查询：ent 里没有这个字段（见 savePlazaHealthModels 的说明）。
// 按 id 批量取，列表页也只多一次往返，不会退化成 N+1。
func (r *channelMonitorRepository) loadPlazaHealthModels(ctx context.Context, ids []int64) map[int64][]string {
	out := make(map[int64][]string, len(ids))
	if r == nil || r.db == nil || len(ids) == 0 {
		return out
	}
	if !r.hasPlazaHealthModelsColumn(ctx) {
		return out
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, plaza_health_models FROM channel_monitors WHERE id = ANY($1)`,
		pq.Array(ids),
	)
	if err != nil {
		logrus.WithError(err).Warn("channel_monitor_plaza_health_models_load_failed")
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var models []string
		if scanErr := rows.Scan(&id, pq.Array(&models)); scanErr != nil {
			continue
		}
		if models == nil {
			models = []string{}
		}
		out[id] = models
	}
	if err := rows.Err(); err != nil {
		logrus.WithError(err).Warn("channel_monitor_plaza_health_models_load_failed")
	}
	return out
}

func (r *channelMonitorRepository) Delete(ctx context.Context, id int64) error {
	client := clientFromContext(ctx, r.client)
	if err := client.ChannelMonitor.DeleteOneID(id).Exec(ctx); err != nil {
		return translatePersistenceError(err, service.ErrChannelMonitorNotFound, nil)
	}
	return nil
}

func (r *channelMonitorRepository) List(ctx context.Context, params service.ChannelMonitorListParams) ([]*service.ChannelMonitor, int64, error) {
	q := r.client.ChannelMonitor.Query()
	if params.Provider != "" {
		q = q.Where(channelmonitor.ProviderEQ(channelmonitor.Provider(params.Provider)))
	}
	if params.Enabled != nil {
		q = q.Where(channelmonitor.EnabledEQ(*params.Enabled))
	}
	if s := strings.TrimSpace(params.Search); s != "" {
		q = q.Where(channelmonitor.Or(
			channelmonitor.NameContainsFold(s),
			channelmonitor.GroupNameContainsFold(s),
			channelmonitor.PrimaryModelContainsFold(s),
		))
	}

	total, err := q.Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("count monitors: %w", err)
	}

	pageSize := params.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	page := params.Page
	if page <= 0 {
		page = 1
	}

	rows, err := q.
		Order(dbent.Asc(channelmonitor.FieldSortOrder), dbent.Asc(channelmonitor.FieldID)).
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("list monitors: %w", err)
	}

	out := make([]*service.ChannelMonitor, 0, len(rows))
	for _, row := range rows {
		out = append(out, entToServiceMonitor(row))
	}
	// 广场健康度白名单（2026-12-10）这一列不在 ent 里，批量补一次（一页 20 条也只有一次往返）。
	//
	// ⚠️ 2026-12-10 21:0x 线上问题：这段一度被写进了下面那个 ListEnabled（调度器用的），
	// 而管理端列表走的是本函数 —— 于是「打开某个模型的广场健康度」保存成功、PATCH 回包也对，
	// 但刷新后列表里没有这个字段，开关就显示成关着的。**加列之后一定要挂在这里。**
	if len(out) > 0 {
		ids := make([]int64, 0, len(out))
		for _, item := range out {
			ids = append(ids, item.ID)
		}
		byID := r.loadPlazaHealthModels(ctx, ids)
		for _, item := range out {
			if models, ok := byID[item.ID]; ok && models != nil {
				item.PlazaHealthModels = models
			}
		}
	}
	return out, int64(total), nil
}

// ---------- 调度器辅助 ----------

func (r *channelMonitorRepository) ListEnabled(ctx context.Context) ([]*service.ChannelMonitor, error) {
	rows, err := r.client.ChannelMonitor.Query().
		Where(channelmonitor.EnabledEQ(true)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list enabled monitors: %w", err)
	}
	out := make([]*service.ChannelMonitor, 0, len(rows))
	for _, row := range rows {
		out = append(out, entToServiceMonitor(row))
	}
	return out, nil
}

func (r *channelMonitorRepository) MarkChecked(ctx context.Context, id int64, checkedAt time.Time) error {
	client := clientFromContext(ctx, r.client)
	if err := client.ChannelMonitor.UpdateOneID(id).
		SetLastCheckedAt(checkedAt).
		Exec(ctx); err != nil {
		return translatePersistenceError(err, service.ErrChannelMonitorNotFound, nil)
	}
	return nil
}

// monitorUTF8Replacement 是替换非法 UTF-8 字节用的替换字符（U+FFFD）。
const monitorUTF8Replacement = "\uFFFD"

// textColumnSafe 保证送进 PostgreSQL text 列的字节一定合法。
//
// 上游返回的错误文本可能含被截断或被污染的字节，而 PostgreSQL 会**拒收整批** INSERT；
// service 层已在文本构造处清洗，这里是写库边界的最后一道防线 —— 任何调用方都不该
// 因为一行脏文本而让整批探测点静默消失。
func textColumnSafe(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, monitorUTF8Replacement)
}

// buildHistoryCreate 组装单行历史 INSERT。
// status 是包内常量枚举，不做清洗：取值非法时应当如实报错，而不是被悄悄改成别的值。
func buildHistoryCreate(client *dbent.Client, row *service.ChannelMonitorHistoryRow) *dbent.ChannelMonitorHistoryCreate {
	c := client.ChannelMonitorHistory.Create().
		SetMonitorID(row.MonitorID).
		SetModel(textColumnSafe(row.Model)).
		SetStatus(channelmonitorhistory.Status(row.Status)).
		SetMessage(textColumnSafe(row.Message)).
		SetCheckedAt(row.CheckedAt)
	if row.LatencyMs != nil {
		c = c.SetLatencyMs(*row.LatencyMs)
	}
	if row.PingLatencyMs != nil {
		c = c.SetPingLatencyMs(*row.PingLatencyMs)
	}
	if row.Quota != nil {
		c = c.SetQuota(row.Quota)
	}
	return c
}

func (r *channelMonitorRepository) InsertHistoryBatch(ctx context.Context, rows []*service.ChannelMonitorHistoryRow) error {
	if len(rows) == 0 {
		return nil
	}
	client := clientFromContext(ctx, r.client)
	bulk := make([]*dbent.ChannelMonitorHistoryCreate, 0, len(rows))
	for _, row := range rows {
		bulk = append(bulk, buildHistoryCreate(client, row))
	}
	if _, err := client.ChannelMonitorHistory.CreateBulk(bulk...).Save(ctx); err != nil {
		// 整批失败时降级为逐行写入：单行毒数据不该让同一批里其余健康的探测点一起陪葬。
		return insertHistoryRowByRow(ctx, client, rows, err)
	}
	return nil
}

// insertHistoryRowByRow 逐行重试，把所有失败行汇总成一个错误返回。
// 全部成功时返回 nil —— 数据已完整落库，调用方无需感知批量路径曾经失败。
func insertHistoryRowByRow(
	ctx context.Context,
	client *dbent.Client,
	rows []*service.ChannelMonitorHistoryRow,
	batchErr error,
) error {
	var failed []string
	for _, row := range rows {
		if _, err := buildHistoryCreate(client, row).Save(ctx); err != nil {
			failed = append(failed, fmt.Sprintf("model=%q: %v", row.Model, err))
		}
	}
	if len(failed) == 0 {
		return nil
	}
	return fmt.Errorf("insert history bulk failed (%v); row-by-row fallback dropped %d/%d rows: %s",
		batchErr, len(failed), len(rows), strings.Join(failed, "; "))
}

// DeleteHistoryBefore 物理删 checked_at < before 的明细，分批 channelMonitorPruneBatchSize 行一批，
// 避免单事务删除过多引起锁/WAL 压力。借助 (checked_at) 索引定位小批 id，再按 id 删。
func (r *channelMonitorRepository) DeleteHistoryBefore(ctx context.Context, before time.Time) (int64, error) {
	return deleteChannelMonitorBatched(ctx, r.db, channelMonitorPruneHistorySQL, before)
}

// DeleteHistoryByMonitor 物理删某个监控的全部探测明细，返回删除行数。
// 供管理端"清除数据"使用：单个监控的历史量受保留策略约束，用一次 DELETE 即可，
// 不需要像 DeleteHistoryBefore 那样按 id 分批（分批是为了跨全部监控清理大表）。
func (r *channelMonitorRepository) DeleteHistoryByMonitor(ctx context.Context, monitorID int64) (int64, error) {
	deleted, err := r.client.ChannelMonitorHistory.Delete().
		Where(channelmonitorhistory.MonitorIDEQ(monitorID)).
		Exec(ctx)
	if err != nil {
		return 0, fmt.Errorf("delete histories of monitor %d: %w", monitorID, err)
	}
	return int64(deleted), nil
}

// DeleteRollupsByMonitor 物理删某个监控的全部每日聚合，返回删除行数。
// 与 DeleteHistoryByMonitor 配对：明细和聚合一起清，该渠道的可用率/延迟才会真正归零。
func (r *channelMonitorRepository) DeleteRollupsByMonitor(ctx context.Context, monitorID int64) (int64, error) {
	deleted, err := r.client.ChannelMonitorDailyRollup.Delete().
		Where(channelmonitordailyrollup.MonitorIDEQ(monitorID)).
		Exec(ctx)
	if err != nil {
		return 0, fmt.Errorf("delete rollups of monitor %d: %w", monitorID, err)
	}
	return int64(deleted), nil
}

// ListHistory 按 checked_at 倒序返回某个监控的最近 N 条历史记录。
// model 为空时不过滤；非空时只返回该模型的记录。
func (r *channelMonitorRepository) ListHistory(ctx context.Context, monitorID int64, model string, limit int) ([]*service.ChannelMonitorHistoryEntry, error) {
	q := r.client.ChannelMonitorHistory.Query().
		Where(channelmonitorhistory.MonitorIDEQ(monitorID))
	if strings.TrimSpace(model) != "" {
		q = q.Where(channelmonitorhistory.ModelEQ(model))
	}
	rows, err := q.
		Order(dbent.Desc(channelmonitorhistory.FieldCheckedAt)).
		Limit(limit).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list history: %w", err)
	}
	out := make([]*service.ChannelMonitorHistoryEntry, 0, len(rows))
	for _, row := range rows {
		entry := &service.ChannelMonitorHistoryEntry{
			ID:            row.ID,
			Model:         row.Model,
			Status:        string(row.Status),
			LatencyMs:     row.LatencyMs,
			PingLatencyMs: row.PingLatencyMs,
			Message:       row.Message,
			CheckedAt:     row.CheckedAt,
			Quota:         row.Quota,
		}
		out = append(out, entry)
	}
	return out, nil
}

// ---------- 用户视图聚合（原生 SQL） ----------

// ListLatestPerModel 用 DISTINCT ON 取每个 (monitor_id, model) 的最近一条记录。
// 借助 (monitor_id, model, checked_at DESC) 索引可走 Index Scan。
func (r *channelMonitorRepository) ListLatestPerModel(ctx context.Context, monitorID int64) ([]*service.ChannelMonitorLatest, error) {
	const q = `
		SELECT DISTINCT ON (model)
		    model, status, latency_ms, ping_latency_ms, checked_at
		FROM channel_monitor_histories
		WHERE monitor_id = $1
		ORDER BY model, checked_at DESC
	`
	rows, err := r.db.QueryContext(ctx, q, monitorID)
	if err != nil {
		return nil, fmt.Errorf("query latest per model: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]*service.ChannelMonitorLatest, 0)
	for rows.Next() {
		l := &service.ChannelMonitorLatest{}
		var latency, ping sql.NullInt64
		if err := rows.Scan(&l.Model, &l.Status, &latency, &ping, &l.CheckedAt); err != nil {
			return nil, fmt.Errorf("scan latest row: %w", err)
		}
		assignNullInt(&l.LatencyMs, latency)
		assignNullInt(&l.PingLatencyMs, ping)
		out = append(out, l)
	}
	return out, rows.Err()
}

// assignNullInt 把 sql.NullInt64 解包到 *int 指针目标（valid 才分配新 int）。
// 集中实现避免 latency / ping 两处重复 if latency.Valid { v := int(...) ... } 模板。
func assignNullInt(dst **int, n sql.NullInt64) {
	if !n.Valid {
		return
	}
	v := int(n.Int64)
	*dst = &v
}

// scanMonitorQuota 把裸 SQL 读出的 JSONB quota 列解包为配额快照。
// NULL（探活模式旧行）返回 nil；解析失败也返回 nil 并由调用方日志感知，
// 不阻断列表渲染（与聚合层"失败仅日志"的原则一致）。
func scanMonitorQuota(data []byte) *domain.MonitorQuotaSnapshot {
	if len(data) == 0 {
		return nil
	}
	snapshot := &domain.MonitorQuotaSnapshot{}
	if err := json.Unmarshal(data, snapshot); err != nil {
		return nil
	}
	return snapshot
}

// ComputeAvailability 计算指定窗口内每个模型的可用率与平均延迟。
// "可用" = status IN (operational, degraded)。
//
// 数据来源：明细表只保留 1 天；窗口前其余天数走聚合表。
// 明细保留 30 天（monitorHistoryRetentionDays），窗口 <= 30 天时直接扫 histories，
// 精度到秒，避免与聚合表 UNION 带来的 UTC 日切精度损失。
func (r *channelMonitorRepository) ComputeAvailability(ctx context.Context, monitorID int64, windowDays int) ([]*service.ChannelMonitorAvailability, error) {
	if windowDays <= 0 {
		windowDays = 7
	}
	const q = `
		SELECT model,
		       COUNT(*)                                                             AS total,
		       COUNT(*) FILTER (WHERE status IN ('operational','degraded'))         AS ok,
		       CASE WHEN COUNT(latency_ms) > 0
		            THEN SUM(latency_ms) FILTER (WHERE latency_ms IS NOT NULL)::float8 / COUNT(latency_ms)
		            ELSE NULL END                                                   AS avg_latency_ms
		FROM channel_monitor_histories
		WHERE monitor_id = $1
		  AND checked_at >= NOW() - ($2::int || ' days')::interval
		GROUP BY model
	`
	rows, err := r.db.QueryContext(ctx, q, monitorID, windowDays)
	if err != nil {
		return nil, fmt.Errorf("query availability: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]*service.ChannelMonitorAvailability, 0)
	for rows.Next() {
		row, err := scanAvailabilityRow(rows, windowDays)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// scanAvailabilityRow 把单行 (model, total, ok, avg_latency) 扫描为 ChannelMonitorAvailability。
// 仅服务于 ComputeAvailability（4 列）；批量版本因为多一列 monitor_id 直接 inline 调 finalizeAvailabilityRow。
func scanAvailabilityRow(rows interface{ Scan(...any) error }, windowDays int) (*service.ChannelMonitorAvailability, error) {
	row := &service.ChannelMonitorAvailability{WindowDays: windowDays}
	var avgLatency sql.NullFloat64
	if err := rows.Scan(&row.Model, &row.TotalChecks, &row.OperationalChecks, &avgLatency); err != nil {
		return nil, fmt.Errorf("scan availability row: %w", err)
	}
	finalizeAvailabilityRow(row, avgLatency)
	return row, nil
}

// finalizeAvailabilityRow 根据 OperationalChecks/TotalChecks 算出可用率，
// 并把 sql.NullFloat64 的平均延迟解包为 *int。两处复用避免维护漂移。
func finalizeAvailabilityRow(row *service.ChannelMonitorAvailability, avgLatency sql.NullFloat64) {
	if row.TotalChecks > 0 {
		row.AvailabilityPct = float64(row.OperationalChecks) * 100.0 / float64(row.TotalChecks)
	}
	if avgLatency.Valid {
		v := int(avgLatency.Float64)
		row.AvgLatencyMs = &v
	}
}

// ListLatestForMonitorIDs 一次性查询多个监控的"每个 (monitor_id, model) 最近一条"记录。
// 利用 PG 的 DISTINCT ON 特性，借助 (monitor_id, model, checked_at DESC) 索引可走 Index Scan。
func (r *channelMonitorRepository) ListLatestForMonitorIDs(ctx context.Context, ids []int64) (map[int64][]*service.ChannelMonitorLatest, error) {
	out := make(map[int64][]*service.ChannelMonitorLatest, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	const q = `
		SELECT DISTINCT ON (monitor_id, model)
		    monitor_id, model, status, latency_ms, ping_latency_ms, checked_at, quota
		FROM channel_monitor_histories
		WHERE monitor_id = ANY($1)
		ORDER BY monitor_id, model, checked_at DESC
	`
	rows, err := r.db.QueryContext(ctx, q, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("query latest batch: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var monitorID int64
		l := &service.ChannelMonitorLatest{}
		var latency, ping sql.NullInt64
		var quota []byte
		if err := rows.Scan(&monitorID, &l.Model, &l.Status, &latency, &ping, &l.CheckedAt, &quota); err != nil {
			return nil, fmt.Errorf("scan latest batch row: %w", err)
		}
		assignNullInt(&l.LatencyMs, latency)
		assignNullInt(&l.PingLatencyMs, ping)
		l.Quota = scanMonitorQuota(quota)
		out[monitorID] = append(out[monitorID], l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ListRecentHistoryForMonitors 为多个 monitor 批量取各自"指定模型"最近 N 条历史（按 checked_at DESC，最新在前）。
// primaryModels[monitorID] 指定该监控要过滤的模型名；monitor 不在 primaryModels 中的记录不返回。
// 通过 CTE + unnest(两个 int8/text 数组) 构造 (monitor_id, model) 白名单，
// 再用 ROW_NUMBER() OVER (PARTITION BY monitor_id) 取各自前 N 条。
//
// 返回值：map[monitorID] -> []*ChannelMonitorHistoryEntry（不含 message，减少网络开销）。
// 空 ids / 空 primaryModels 返回空 map，不报错。
func (r *channelMonitorRepository) ListRecentHistoryForMonitors(
	ctx context.Context,
	ids []int64,
	primaryModels map[int64]string,
	perMonitorLimit int,
) (map[int64][]*service.ChannelMonitorHistoryEntry, error) {
	out := make(map[int64][]*service.ChannelMonitorHistoryEntry, len(ids))
	pairIDs, pairModels := buildMonitorModelPairs(ids, primaryModels)
	if len(pairIDs) == 0 {
		return out, nil
	}
	perMonitorLimit = clampTimelineLimit(perMonitorLimit)

	const q = `
		WITH targets AS (
		    SELECT unnest($1::bigint[]) AS monitor_id,
		           unnest($2::text[])   AS model
		),
		ranked AS (
		    SELECT h.monitor_id,
		           h.status,
		           h.latency_ms,
		           h.ping_latency_ms,
		           h.checked_at,
		           ROW_NUMBER() OVER (PARTITION BY h.monitor_id ORDER BY h.checked_at DESC) AS rn
		    FROM channel_monitor_histories h
		    JOIN targets t
		      ON t.monitor_id = h.monitor_id AND t.model = h.model
		)
		SELECT monitor_id, status, latency_ms, ping_latency_ms, checked_at
		FROM ranked
		WHERE rn <= $3
		ORDER BY monitor_id, checked_at DESC
	`
	rows, err := r.db.QueryContext(ctx, q, pq.Array(pairIDs), pq.Array(pairModels), perMonitorLimit)
	if err != nil {
		return nil, fmt.Errorf("query recent history batch: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var monitorID int64
		entry := &service.ChannelMonitorHistoryEntry{}
		var latency, ping sql.NullInt64
		if err := rows.Scan(&monitorID, &entry.Status, &latency, &ping, &entry.CheckedAt); err != nil {
			return nil, fmt.Errorf("scan recent history row: %w", err)
		}
		assignNullInt(&entry.LatencyMs, latency)
		assignNullInt(&entry.PingLatencyMs, ping)
		out[monitorID] = append(out[monitorID], entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// buildMonitorModelPairs 基于 ids 过滤出有效的 (monitor_id, model) 对，model 为空时跳过。
// 保证两个数组长度一致且一一对应，供 unnest 展开。
func buildMonitorModelPairs(ids []int64, primaryModels map[int64]string) ([]int64, []string) {
	if len(ids) == 0 || len(primaryModels) == 0 {
		return nil, nil
	}
	pairIDs := make([]int64, 0, len(ids))
	pairModels := make([]string, 0, len(ids))
	for _, id := range ids {
		model, ok := primaryModels[id]
		if !ok || strings.TrimSpace(model) == "" {
			continue
		}
		pairIDs = append(pairIDs, id)
		pairModels = append(pairModels, model)
	}
	return pairIDs, pairModels
}

// timelineLimit* 批量 timeline 查询的 perMonitorLimit 夹紧范围。
// 下限 1 表示至少返回最近一条；上限 200 控制单次响应体与 SQL 内存占用（ROW_NUMBER 窗口上限）。
const (
	timelineLimitMin = 1
	timelineLimitMax = 200
)

// clampTimelineLimit 把 perMonitorLimit 夹紧到 [timelineLimitMin, timelineLimitMax]，避免非法值或超大查询。
func clampTimelineLimit(n int) int {
	if n < timelineLimitMin {
		return timelineLimitMin
	}
	if n > timelineLimitMax {
		return timelineLimitMax
	}
	return n
}

// ComputeAvailabilityForMonitors 一次性计算多个监控在某个窗口内的每模型可用率与平均延迟。
// 明细保留 30 天，直接扫 histories（窗口 <= 30 天时无需聚合）。
func (r *channelMonitorRepository) ComputeAvailabilityForMonitors(ctx context.Context, ids []int64, windowDays int) (map[int64][]*service.ChannelMonitorAvailability, error) {
	out := make(map[int64][]*service.ChannelMonitorAvailability, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	if windowDays <= 0 {
		windowDays = 7
	}
	const q = `
		SELECT monitor_id,
		       model,
		       COUNT(*)                                                             AS total,
		       COUNT(*) FILTER (WHERE status IN ('operational','degraded'))         AS ok,
		       CASE WHEN COUNT(latency_ms) > 0
		            THEN SUM(latency_ms) FILTER (WHERE latency_ms IS NOT NULL)::float8 / COUNT(latency_ms)
		            ELSE NULL END                                                   AS avg_latency_ms
		FROM channel_monitor_histories
		WHERE monitor_id = ANY($1)
		  AND checked_at >= NOW() - ($2::int || ' days')::interval
		GROUP BY monitor_id, model
	`
	rows, err := r.db.QueryContext(ctx, q, pq.Array(ids), windowDays)
	if err != nil {
		return nil, fmt.Errorf("query availability batch: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var monitorID int64
		row := &service.ChannelMonitorAvailability{WindowDays: windowDays}
		var avgLatency sql.NullFloat64
		if err := rows.Scan(&monitorID, &row.Model, &row.TotalChecks, &row.OperationalChecks, &avgLatency); err != nil {
			return nil, fmt.Errorf("scan availability batch row: %w", err)
		}
		// 批量查询多了首列 monitor_id；其余字段的可用率/平均延迟换算与单 monitor 版本一致，
		// 抽出 finalizeAvailabilityRow 复用，避免两处分别维护除法与 NullFloat 解包。
		finalizeAvailabilityRow(row, avgLatency)
		out[monitorID] = append(out[monitorID], row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ---------- 聚合维护 ----------

// UpsertDailyRollupsFor 把 targetDate 当天（[targetDate, targetDate+1d)）的明细
// 按 (monitor_id, model, bucket_date) 聚合写入 channel_monitor_daily_rollups。
//   - 用 ON CONFLICT (monitor_id, model, bucket_date) DO UPDATE 实现幂等回填，
//     重复执行只会用最新统计覆盖；
//   - $1::date 让 PG 自动把入参 truncate 到 UTC 日期，调用方不需要预处理 targetDate。
func (r *channelMonitorRepository) UpsertDailyRollupsFor(ctx context.Context, targetDate time.Time) (int64, error) {
	const q = `
		INSERT INTO channel_monitor_daily_rollups (
		    monitor_id, model, bucket_date,
		    total_checks, ok_count,
		    operational_count, degraded_count, failed_count, error_count,
		    sum_latency_ms, count_latency,
		    sum_ping_latency_ms, count_ping_latency,
		    computed_at
		)
		SELECT
		    monitor_id,
		    model,
		    $1::date AS bucket_date,
		    COUNT(*)                                                         AS total_checks,
		    COUNT(*) FILTER (WHERE status IN ('operational','degraded'))     AS ok_count,
		    COUNT(*) FILTER (WHERE status = 'operational')                   AS operational_count,
		    COUNT(*) FILTER (WHERE status = 'degraded')                      AS degraded_count,
		    COUNT(*) FILTER (WHERE status = 'failed')                        AS failed_count,
		    COUNT(*) FILTER (WHERE status = 'error')                         AS error_count,
		    COALESCE(SUM(latency_ms) FILTER (WHERE latency_ms IS NOT NULL), 0)             AS sum_latency_ms,
		    COUNT(latency_ms)                                                AS count_latency,
		    COALESCE(SUM(ping_latency_ms) FILTER (WHERE ping_latency_ms IS NOT NULL), 0)   AS sum_ping_latency_ms,
		    COUNT(ping_latency_ms)                                           AS count_ping_latency,
		    NOW()
		FROM channel_monitor_histories
		WHERE checked_at >= $1::date
		  AND checked_at <  ($1::date + INTERVAL '1 day')
		GROUP BY monitor_id, model
		ON CONFLICT (monitor_id, model, bucket_date) DO UPDATE SET
		    total_checks        = EXCLUDED.total_checks,
		    ok_count            = EXCLUDED.ok_count,
		    operational_count   = EXCLUDED.operational_count,
		    degraded_count      = EXCLUDED.degraded_count,
		    failed_count        = EXCLUDED.failed_count,
		    error_count         = EXCLUDED.error_count,
		    sum_latency_ms      = EXCLUDED.sum_latency_ms,
		    count_latency       = EXCLUDED.count_latency,
		    sum_ping_latency_ms = EXCLUDED.sum_ping_latency_ms,
		    count_ping_latency  = EXCLUDED.count_ping_latency,
		    computed_at         = NOW()
	`
	res, err := r.db.ExecContext(ctx, q, targetDate)
	if err != nil {
		return 0, fmt.Errorf("upsert daily rollups for %s: %w", targetDate.Format("2006-01-02"), err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected (upsert rollups): %w", err)
	}
	return n, nil
}

// DeleteRollupsBefore 物理删 bucket_date < beforeDate 的聚合行，同样分批。
func (r *channelMonitorRepository) DeleteRollupsBefore(ctx context.Context, beforeDate time.Time) (int64, error) {
	return deleteChannelMonitorBatched(ctx, r.db, channelMonitorPruneRollupSQL, beforeDate)
}

// channelMonitorPruneBatchSize 单批删除上限。与 ops_cleanup_service 保持一致的 5000，
// 在大表上按 id 小批删可以避免长事务和 WAL 堆积。
const channelMonitorPruneBatchSize = 5000

// channelMonitorPruneHistorySQL 分批物理删明细表过期行。
const channelMonitorPruneHistorySQL = `
WITH batch AS (
    SELECT id FROM channel_monitor_histories
    WHERE checked_at < $1
    ORDER BY id
    LIMIT $2
)
DELETE FROM channel_monitor_histories
WHERE id IN (SELECT id FROM batch)
`

// channelMonitorPruneRollupSQL 分批物理删 rollup 表过期行。bucket_date 需要 ::date 转型
// 保证与 DATE 列一致比较。
const channelMonitorPruneRollupSQL = `
WITH batch AS (
    SELECT id FROM channel_monitor_daily_rollups
    WHERE bucket_date < $1::date
    ORDER BY id
    LIMIT $2
)
DELETE FROM channel_monitor_daily_rollups
WHERE id IN (SELECT id FROM batch)
`

// deleteChannelMonitorBatched 循环执行分批 DELETE，直到影响行为 0。返回累计删除行数。
// cutoff 由调用方按列类型传入（明细用 time.Time 对 TIMESTAMPTZ，rollup 用 time.Time SQL 侧 ::date 转型）。
func deleteChannelMonitorBatched(ctx context.Context, db *sql.DB, query string, cutoff time.Time) (int64, error) {
	var total int64
	for {
		res, err := db.ExecContext(ctx, query, cutoff, channelMonitorPruneBatchSize)
		if err != nil {
			return total, fmt.Errorf("channel_monitor prune batch: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("channel_monitor prune rows affected: %w", err)
		}
		total += affected
		if affected == 0 {
			break
		}
	}
	return total, nil
}

// LoadAggregationWatermark 读 watermark 表（id=1）。
// watermark 表不是 ent schema（只有一行），直接走原生 SQL。
//   - 行不存在或 last_aggregated_date IS NULL：返回 (nil, nil)，由调用方决定首次回填策略
func (r *channelMonitorRepository) LoadAggregationWatermark(ctx context.Context) (*time.Time, error) {
	const q = `SELECT last_aggregated_date FROM channel_monitor_aggregation_watermark WHERE id = 1`
	var t sql.NullTime
	if err := r.db.QueryRowContext(ctx, q).Scan(&t); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("load aggregation watermark: %w", err)
	}
	if !t.Valid {
		return nil, nil
	}
	return &t.Time, nil
}

// UpdateAggregationWatermark 更新 watermark（UPSERT 到 id=1）。
// $1::date 让 PG 把入参 truncate 到 UTC 日期，与 last_aggregated_date 列的 DATE 类型一致。
func (r *channelMonitorRepository) UpdateAggregationWatermark(ctx context.Context, date time.Time) error {
	const q = `
		INSERT INTO channel_monitor_aggregation_watermark (id, last_aggregated_date, updated_at)
		VALUES (1, $1::date, NOW())
		ON CONFLICT (id) DO UPDATE SET
		    last_aggregated_date = EXCLUDED.last_aggregated_date,
		    updated_at           = NOW()
	`
	if _, err := r.db.ExecContext(ctx, q, date); err != nil {
		return fmt.Errorf("update aggregation watermark: %w", err)
	}
	return nil
}

// ---------- helpers ----------

func entToServiceMonitor(row *dbent.ChannelMonitor) *service.ChannelMonitor {
	if row == nil {
		return nil
	}
	extras := row.ExtraModels
	if extras == nil {
		extras = []string{}
	}
	headers := make(map[string]string, len(row.ExtraHeaders))
	for key, value := range row.ExtraHeaders {
		headers[key] = value
	}
	duplicateOperationID := headers[service.ChannelMonitorDuplicateOperationIDMetadataKey]
	delete(headers, service.ChannelMonitorDuplicateOperationIDMetadataKey)
	out := &service.ChannelMonitor{
		ID:                   row.ID,
		Name:                 row.Name,
		Provider:             string(row.Provider),
		Platform:             normalizePlatformRepo(row.Provider, row.Platform),
		APIMode:              defaultAPIModeRepo(row.APIMode),
		Endpoint:             row.Endpoint,
		APIKey:               row.APIKeyEncrypted, // 仍为密文，service 层负责解密
		PrimaryModel:         row.PrimaryModel,
		ExtraModels:          extras,
		GroupName:            row.GroupName,
		SortOrder:            row.SortOrder,
		Enabled:              row.Enabled,
		IntervalSeconds:      row.IntervalSeconds,
		JitterSeconds:        row.JitterSeconds,
		LastCheckedAt:        row.LastCheckedAt,
		CreatedBy:            row.CreatedBy,
		CreatedAt:            row.CreatedAt,
		UpdatedAt:            row.UpdatedAt,
		ExtraHeaders:         headers,
		BodyOverrideMode:     row.BodyOverrideMode,
		BodyOverride:         row.BodyOverride,
		CheckMode:            defaultCheckModeRepo(row.CheckMode),
		DuplicateOperationID: duplicateOperationID,
	}
	if row.TemplateID != nil {
		id := *row.TemplateID
		out.TemplateID = &id
	}
	if row.AccountID != nil {
		id := *row.AccountID
		out.AccountID = &id
	}
	if row.GroupID != nil {
		id := *row.GroupID
		out.GroupID = &id
	}
	return out
}

func channelMonitorHeadersForPersistence(m *service.ChannelMonitor) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	headers := make(map[string]string, len(m.ExtraHeaders)+1)
	for key, value := range m.ExtraHeaders {
		if key == service.ChannelMonitorDuplicateOperationIDMetadataKey {
			continue
		}
		headers[key] = value
	}
	if operationID := strings.TrimSpace(m.DuplicateOperationID); operationID != "" {
		headers[service.ChannelMonitorDuplicateOperationIDMetadataKey] = operationID
	}
	return headers
}

// emptyHeadersIfNilRepo 与 service.emptyHeadersIfNil 功能一致，
// repo 独立一份避免 import 循环。
func emptyHeadersIfNilRepo(h map[string]string) map[string]string {
	if h == nil {
		return map[string]string{}
	}
	return h
}

// defaultBodyModeRepo 空串归一为 off（同上不循环）。
func defaultBodyModeRepo(mode string) string {
	if mode == "" {
		return "off"
	}
	return mode
}

func defaultAPIModeRepo(apiMode string) string {
	if apiMode == "" {
		return "chat_completions"
	}
	return apiMode
}

// defaultCheckModeRepo 空串归一为 probe（存量行有列默认值，这里兜底防御）。
// normalizePlatformRepo 空串平台回落到 provider。
//
// 迁移 257 已经用 provider 回填过存量行，这里再兜一次是因为：
//   - 迁移和代码可能不是同时上线的（先去库、后发版，或反过来）；
//   - 手工改库、导入数据绕过了迁移，也可能留下空串。
//
// 读取侧不兜底的话，这些渠道在「按平台分组」的页面上会掉进一个空分组里。
func normalizePlatformRepo(provider channelmonitor.Provider, platform string) string {
	platform = strings.TrimSpace(platform)
	if platform != "" {
		return platform
	}
	return string(provider)
}

func defaultCheckModeRepo(checkMode string) string {
	if checkMode == "" {
		return "probe"
	}
	return checkMode
}

func emptySliceIfNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
