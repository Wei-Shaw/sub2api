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

// ChannelMonitorModelProbe 是「某个渠道监控下、某个模型」的专属探针设置。
//
// 为什么需要一张表：一条渠道监控原来只有一套 endpoint + api_key，探活时所有模型
// 共用。但实际运维里经常出现「同一个渠道里某个模型得走另一家上游 / 得换一把 key」
// 的情况，共用一套设置要么探不通，要么探出来的健康度不是真实用户体验。
// 所以这里允许给单个模型单独指定「平台 / 上游网址 / key」，留空就跟着所属渠道走
// （读取侧用 COALESCE 落到渠道的默认值，见 repository 的批量 SQL）。
//
// 表名显式写死成 channel_monitor_model_probes（跟迁移 257 建的表同名）。
// ent 默认也会按类型名复数化得到这个名字，但显式写一遍，
// 以后改类型名或 ent 版本变了表名也不会悄悄跟着变。
type ChannelMonitorModelProbe struct {
	ent.Schema
}

func (ChannelMonitorModelProbe) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "channel_monitor_model_probes"},
	}
}

func (ChannelMonitorModelProbe) Mixin() []ent.Mixin {
	return []ent.Mixin{
		mixins.TimeMixin{},
	}
}

func (ChannelMonitorModelProbe) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("monitor_id"),
		field.String("model").
			NotEmpty().
			MaxLen(200),
		// provider: 这个模型探活时用哪个 provider 的协议（openai / anthropic / …）。
		// 空串 = 跟随所属渠道的 provider。这里不用 Enum：
		// 渠道的 provider 是写死的枚举，但单个模型只是「可以覆盖」，
		// 一旦以后 provider 枚举扩容，这张表不该跟着迁移。
		field.String("provider").
			Default("").
			MaxLen(50),
		// endpoint: 这个模型单独打的上游地址。空串 = 跟随所属渠道的 endpoint。
		field.String("endpoint").
			Default("").
			MaxLen(500),
		// api_key_encrypted: 这个模型单独的 key，AES-256-GCM 密文。
		// 空串 = 跟随所属渠道的 key。
		// Sensitive() 让 ent 在日志/错误里不打印这个字段，避免密文进日志后被离线解开。
		field.String("api_key_encrypted").
			Default("").
			Sensitive().
			Comment("AES-256-GCM encrypted API key；空串表示跟随渠道"),
		// reasoning_effort / stream_mode（2026-12-11 主人要求）：
		// 「每个模型要能各自设思考强度和流式」—— 例如同一条渠道里
		// gpt-5.5 用 low + 非流式、gpt-6.1-sol 用 high + 流式。
		//
		// 空串 = 跟随渠道（渠道的 body_override 里怎么写就怎么发），
		// 与 provider / endpoint / api_key 是同一套「空即跟随」的约定。
		// 不做 Enum：这两个值来自上游协议，以后加档位不该逼着迁移。
		field.String("reasoning_effort").
			Default("").
			MaxLen(20).
			Comment("该模型单独的思考强度；空串 = 跟随渠道 body_override"),
		field.String("stream_mode").
			Default("").
			MaxLen(20).
			Comment("该模型单独的流式设置（stream/non_stream）；空串 = 跟随渠道"),
		// body_override_mode / body_override（2026-12-11 主人要求）：
		// 「每个模型可以自由选择探测方式、请求体」—— 有的模型要 merge 几个字段，
		// 有的要整份覆盖。空串 / NULL = 跟随渠道那份。
		field.String("body_override_mode").
			Default("").
			MaxLen(20).
			Comment("该模型单独的请求体处理方式（off/merge/replace/reply）；空串 = 跟随渠道"),
		field.JSON("body_override", map[string]any{}).
			Optional().
			Comment("该模型单独的请求体 JSON；NULL = 跟随渠道"),
	}
}

func (ChannelMonitorModelProbe) Edges() []ent.Edge {
	return []ent.Edge{
		// 渠道监控删掉时，它下面的专属探针跟着删（迁移里也有 ON DELETE CASCADE，两层兜底）。
		edge.From("monitor", ChannelMonitor.Type).
			Ref("model_probes").
			Field("monitor_id").
			Unique().
			Required(),
	}
}

func (ChannelMonitorModelProbe) Indexes() []ent.Index {
	return []ent.Index{
		// 同一个渠道下同一个模型只能有一条专属探针设置。
		index.Fields("monitor_id", "model").Unique(),
		index.Fields("monitor_id"),
	}
}
