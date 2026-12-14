package schema

import (
	"github.com/Wei-Shaw/sub2api/ent/schema/mixins"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// ChannelMonitor holds the schema definition for the ChannelMonitor entity.
// 渠道监控配置：定期对指定 provider/endpoint/api_key 下的模型做心跳测试。
type ChannelMonitor struct {
	ent.Schema
}

func (ChannelMonitor) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "channel_monitors"},
	}
}

func (ChannelMonitor) Mixin() []ent.Mixin {
	return []ent.Mixin{
		mixins.TimeMixin{},
	}
}

func (ChannelMonitor) Fields() []ent.Field {
	return []ent.Field{
		field.String("name").
			NotEmpty().
			MaxLen(100),
		field.Enum("provider").
			Values("openai", "anthropic", "gemini", "grok",
				"antigravity", "kimi", "zhipu", "deepseek", "minimax", "opencode_go", "ollama_cloud"),
		// platform: 这条渠道属于哪个「平台大类」，后台按它给渠道分组展示
		// （openai / anthropic / google / deepseek / xai / kimi / zhipu / minimax …）。
		//
		// 为什么单独加一列而不直接用 provider：
		//   provider 是探针代码里的枚举（gemini、grok 这种写法），而后台展示和
		//   模型广场的价格卡用的是「平台」口径（google、xai），两边名字对不上；
		//   以后再接一家「同一平台、不同协议」的上游时，也只是多一个 provider，
		//   platform 仍然指向同一个大类，分组不会散掉。
		// 存量行由迁移 257 用 provider 回填，所以这里给空串默认值而不是 NotEmpty。
		field.String("platform").
			Default("").
			MaxLen(50).
			Comment("平台大类（openai/anthropic/google/deepseek/xai…）；空串表示沿用 provider"),
		// check_mode: 'probe' | 'quota' | 'quota_probe'
		//   probe       - LLM 探活（默认，原有行为）
		//   quota       - 仅查关联账号的用量/余额（零 LLM 成本；endpoint/api_key 可空）
		//   quota_probe - 探活 + 配额并存（配额快照挂到主模型历史行）
		// antigravity 无探活 adapter，仅允许 quota。
		field.String("check_mode").
			Default("probe").
			MaxLen(32).
			Comment("probe = LLM probe (default); quota = account usage only; quota_probe = both"),
		// account_id: 配额模式的数据源账号（复用账号侧用量服务，不直接对接上游）。
		// 普通字段而非 edge（FK 由 SQL 迁移管理）；账号删除时数据库置空，
		// 监控保留并报「账号未关联」。
		field.Int64("account_id").
			Optional().
			Nillable(),
		// group_id: 该监控在「模型广场」里代表哪个分组（**唯一权威来源**）。
		//
		// 普通字段而非 edge（FK 由 SQL 迁移 249 管理），与上面的 account_id 同构。
		// 历史包袱：在加这一列之前，「监控 → 分组」只能靠三级降级猜
		// （account_id → account_groups ＞ group_name 同名 ＞ 监控名同名），
		// 而两级同名匹配遇到「删旧建新」留下的同名记录时会认领到已软删的那条，
		// 使模型广场 Pro 的卡片显示「0 个模型」。本列落地后猜测逻辑已整体下线。
		//
		// ⚠️ 硬删除分组时由 DB 置空（ON DELETE SET NULL）；**软删除不会触发**，
		// 因此读取侧必须同时过滤 `deleted_at IS NULL AND status = 'active'`
		// （与 ChannelMonitorV2 的既有做法一致）。
		field.Int64("group_id").
			Optional().
			Nillable(),
		field.String("api_mode").
			Default("chat_completions").
			MaxLen(32).
			Comment("OpenAI request protocol: chat_completions or responses; non-OpenAI uses chat_completions"),
		// endpoint: 探活模式必填（service 层校验）；quota 模式存空串
		// （列保持 NOT NULL，去掉 NotEmpty 校验器即可）。
		field.String("endpoint").
			MaxLen(500).
			Comment("Provider base origin, e.g. https://api.openai.com; empty for quota-only monitors"),
		field.String("api_key_encrypted").
			NotEmpty().
			Sensitive().
			Comment("AES-256-GCM encrypted API key"),
		field.String("primary_model").
			NotEmpty().
			MaxLen(200),
		field.JSON("extra_models", []string{}).
			Default([]string{}).
			Comment("Additional model names to test alongside primary_model"),
		field.String("group_name").
			Optional().
			Default("").
			MaxLen(100),
		field.Int("sort_order").
			Default(1000).
			Comment("Display order for admin/user lists; smaller values appear first"),
		field.Bool("enabled").
			Default(true),
		field.Int("interval_seconds").
			Range(15, 3600),
		field.Int("jitter_seconds").
			Default(0).
			Range(0, 3600).
			Comment("每次调度在 interval 基础上 ± [0, jitter] 的均匀随机偏移（秒）；0 表示固定间隔。service 层另保证 interval - jitter >= 15"),
		field.Time("last_checked_at").
			Optional().
			Nillable(),
		field.Int64("created_by"),

		// ---- 自定义请求快照字段（来自模板 / 手动编辑） ----

		// template_id: 关联的请求模板 ID（仅用于 UI 分组 + 一键应用）。
		// 实际运行时 checker 只读下面 3 个快照字段，**不再回查模板表**。
		// 模板被删除时此字段会被 SET NULL（见 Edges 的 OnDelete 注解）。
		field.Int64("template_id").
			Optional().
			Nillable(),
		// extra_headers: 自定义 HTTP 头快照（来自模板 or 用户手填）。
		// 运行时 merge 进 adapter 默认 headers。
		field.JSON("extra_headers", map[string]string{}).
			Default(map[string]string{}),
		// body_override_mode: 同 ChannelMonitorRequestTemplate.body_override_mode
		// （off / merge / replace / reply；reply = 只要求有回复，不做数学题）
		field.String("body_override_mode").
			Default("off").
			MaxLen(10),
		// body_override: 同 ChannelMonitorRequestTemplate.body_override
		field.JSON("body_override", map[string]any{}).
			Optional(),
	}
}

func (ChannelMonitor) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("history", ChannelMonitorHistory.Type).
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("daily_rollups", ChannelMonitorDailyRollup.Type).
			Annotations(entsql.OnDelete(entsql.Cascade)),
		// 每模型专属探针：渠道删除时由迁移里的 ON DELETE CASCADE 一起清掉。
		edge.To("model_probes", ChannelMonitorModelProbe.Type).
			Annotations(entsql.OnDelete(entsql.Cascade)),
		// 关联请求模板：模板被删除时 template_id 自动置空，
		// 监控本身保留（继续用快照字段跑）。
		edge.To("request_template", ChannelMonitorRequestTemplate.Type).
			Field("template_id").
			Unique().
			Annotations(entsql.OnDelete(entsql.SetNull)),
	}
}

func (ChannelMonitor) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("enabled", "last_checked_at"),
		index.Fields("sort_order"),
		index.Fields("provider"),
		index.Fields("provider", "api_mode"),
		index.Fields("group_name"),
		index.Fields("template_id"),
		index.Fields("account_id"),
		index.Fields("group_id"),
	}
}
