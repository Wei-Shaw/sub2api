package repository

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/channelmonitormodelprobe"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// 渠道监控的「平台大类 + 每模型探针」相关读写。
//
// 单独一个文件而不是塞进 channel_monitor_repo.go：那个文件已经 900 多行，
// 这里放的是新加的一块功能（每模型探针 + 模型健康聚合），混在一起只会越来越难找。

// ---------- 每模型探针：读写 ----------

// ReplaceModelProbes 用 probes 整体替换某个渠道下的全部专属探针。
//
// 先删后插放在同一个事务里：中途失败会整批回滚，不会出现「删干净了但新的没写进去」
// 这种既丢设置又报成功的状态。
//
// 注意调用方（service 层）传进来的 APIKey 必须是**密文**，这里不做任何加密。
func (r *channelMonitorRepository) ReplaceModelProbes(ctx context.Context, monitorID int64, probes []service.ModelProbe) error {
	client := clientFromContext(ctx, r.client)
	tx, err := client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("begin replace model probes tx: %w", err)
	}
	if _, err := tx.ChannelMonitorModelProbe.Delete().
		Where(channelmonitormodelprobe.MonitorIDEQ(monitorID)).
		Exec(ctx); err != nil {
		return rollbackWithError(tx, fmt.Errorf("delete model probes of monitor %d: %w", monitorID, err))
	}
	if len(probes) > 0 {
		bulk := make([]*dbent.ChannelMonitorModelProbeCreate, 0, len(probes))
		for i := range probes {
			p := probes[i]
			bulk = append(bulk, tx.ChannelMonitorModelProbe.Create().
				SetMonitorID(monitorID).
				SetModel(textColumnSafe(strings.TrimSpace(p.Model))).
				SetProvider(strings.TrimSpace(p.Provider)).
				SetEndpoint(strings.TrimSpace(p.Endpoint)).
				SetAPIKeyEncrypted(p.APIKey).
				SetReasoningEffort(strings.TrimSpace(p.ReasoningEffort)).
				SetStreamMode(strings.TrimSpace(p.StreamMode)).
				SetBodyOverrideMode(strings.TrimSpace(p.BodyOverrideMode)).
				SetBodyOverride(cloneBodyOverride(p.BodyOverride)))
		}
		if _, err := tx.ChannelMonitorModelProbe.CreateBulk(bulk...).Save(ctx); err != nil {
			return rollbackWithError(tx, fmt.Errorf("insert model probes of monitor %d: %w", monitorID, err))
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit replace model probes: %w", err)
	}
	return nil
}

// rollbackWithError 回滚事务并把原始错误原样带出去。
// 回滚本身失败只并进错误文本，不覆盖真正的失败原因（否则排查时会看错方向）。
func rollbackWithError(tx *dbent.Tx, cause error) error {
	if rbErr := tx.Rollback(); rbErr != nil {
		return fmt.Errorf("%w (rollback also failed: %v)", cause, rbErr)
	}
	return cause
}

// ListModelProbes 一次查出多个渠道下的全部专属探针，按 monitor_id 分组返回。
//
// 列表页一次要几十条渠道，如果每个渠道查一次就是 N+1，所以这里用 IN 一把查完。
// 返回的 APIKey 是**密文**，解密在 service 层做（加密器只在 service 手里）。
func (r *channelMonitorRepository) ListModelProbes(ctx context.Context, monitorIDs []int64) (map[int64][]service.ModelProbe, error) {
	out := make(map[int64][]service.ModelProbe, len(monitorIDs))
	if len(monitorIDs) == 0 {
		return out, nil
	}
	rows, err := r.client.ChannelMonitorModelProbe.Query().
		Where(channelmonitormodelprobe.MonitorIDIn(monitorIDs...)).
		Order(dbent.Asc(channelmonitormodelprobe.FieldMonitorID), dbent.Asc(channelmonitormodelprobe.FieldID)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list model probes: %w", err)
	}
	for _, row := range rows {
		out[row.MonitorID] = append(out[row.MonitorID], service.ModelProbe{
			Model:            row.Model,
			Provider:         row.Provider,
			Endpoint:         row.Endpoint,
			APIKey:           row.APIKeyEncrypted, // 仍为密文
			ReasoningEffort:  row.ReasoningEffort,
			StreamMode:       row.StreamMode,
			BodyOverrideMode: row.BodyOverrideMode,
			BodyOverride:     row.BodyOverride,
		})
	}
	return out, nil
}

// cloneBodyOverride 复制一份 body_override 再落库：调用方（service/handler）手里的 map
// 后面还会被复用（比如同一个请求里接着处理别的模型），直接塞进 ent 会被它原地改写。
// nil 传进去仍是 nil —— ent 那边是 Optional 字段，nil 表示「跟随渠道」。
func cloneBodyOverride(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ---------- 模型健康聚合（原生 SQL） ----------

// AggregateModelHealth 一次批量算出「每个渠道 + 每个模型」在窗口内的最近状态与次数。
//
// 为什么用一条 SQL：列表页可能有几十上百条渠道、每条约几个模型，如果按
// (monitor_id, model) 逐个查就是几百次往返。这里用窗口函数在一趟里同时拿到：
//   - checked_at 最大的那一行（= 最新状态、最新延迟、最近探测时间）
//   - 窗口内的总次数与成功次数（operational + degraded 算成功，口径与现有可用率一致）
//
// 然后调用方按 (monitor_id, model) 直接拼装。
//
// 参数 monitorIDs 为空时直接返回空 map（不拼出空 IN 列表这种怪 SQL）。
func (r *channelMonitorRepository) AggregateModelHealth(
	ctx context.Context,
	monitorIDs []int64,
	window time.Duration,
) (map[int64][]service.ModelHealthAggregate, error) {
	out := make(map[int64][]service.ModelHealthAggregate, len(monitorIDs))
	if len(monitorIDs) == 0 {
		return out, nil
	}
	if window <= 0 {
		window = defaultModelHealthWindow
	}
	// 窗口起点在 Go 侧算好再传进去（而不是让 PG 用 NOW() - interval 自己算）：
	// SQL 里只有一个时间变量，口径由调用方决定，排查时也容易复现。
	const q = `
		WITH scoped AS (
		    SELECT monitor_id, model, status, latency_ms, checked_at
		    FROM channel_monitor_histories
		    WHERE monitor_id = ANY($1)
		      AND checked_at >= $2
		),
		ranked AS (
		    SELECT monitor_id, model, status, latency_ms, checked_at,
		           ROW_NUMBER() OVER (PARTITION BY monitor_id, model ORDER BY checked_at DESC) AS rn,
		           COUNT(*) OVER (PARTITION BY monitor_id, model) AS total_checks,
		           COUNT(*) FILTER (WHERE status IN ('operational','degraded'))
		               OVER (PARTITION BY monitor_id, model) AS ok_checks
		    FROM scoped
		)
		SELECT monitor_id, model, status, latency_ms, total_checks, ok_checks, checked_at
		FROM ranked
		WHERE rn = 1
	`
	cutoff := time.Now().UTC().Add(-window)
	rows, err := r.db.QueryContext(ctx, q, pq.Array(monitorIDs), cutoff)
	if err != nil {
		return nil, fmt.Errorf("aggregate model health: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var monitorID int64
		var row service.ModelHealthAggregate
		var latency sql.NullInt64
		if err := rows.Scan(&monitorID, &row.Model, &row.Status, &latency,
			&row.Total, &row.OK, &row.CheckedAt); err != nil {
			return nil, fmt.Errorf("scan model health row: %w", err)
		}
		if latency.Valid {
			v := int(latency.Int64)
			row.LatencyMs = &v
		}
		out[monitorID] = append(out[monitorID], row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 同一渠道内的模型按名字排序：每次请求顺序都稳定，前端不用自己再排一次，
	// 也不会因为数据库返回顺序抖动导致界面上模型跳来跳去。
	for id := range out {
		sort.SliceStable(out[id], func(i, j int) bool { return out[id][i].Model < out[id][j].Model })
	}
	return out, nil
}

// defaultModelHealthWindow 调用方没给窗口时用的默认值（一天），与前端「近 24 小时」对齐。
const defaultModelHealthWindow = 24 * time.Hour
