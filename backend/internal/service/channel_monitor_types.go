package service

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
)

// MonitorBodyOverrideMode 自定义请求体处理模式。
//
//   - off     使用 adapter 默认 body（忽略 BodyOverride）
//   - merge   adapter 默认 body 与 BodyOverride 浅合并（用户优先；
//     model/messages/contents 等关键字段在 checker 黑名单内会被静默丢弃）
//   - replace 完全用 BodyOverride 作为 body；跳过 challenge 校验，
//     改成 HTTP 2xx + 响应非空即视为可用（用户负责构造 body）
//   - reply   2026-11-26 主人要求的「只要求回复就判定健康」：
//     仍然用 adapter 默认 body（**模型名是真的**，不像 replace 那样被 body 钉死），
//     只把 prompt 换成一句「回个 OK 就行」，判定改成 HTTP 2xx + 响应非空即 operational。
//     为什么塞进 mode 而不是新开一个 judge_mode 列：mode 本来就是「这条渠道怎么发探针请求」
//     的开关，模板又会把它整份快照到渠道上 —— 复用它就能做到「建一个只要求回复的模板，
//     在每个探测渠道里选它」，不用加列、不用动 ent、也不用改模板应用链路。
const (
	MonitorBodyOverrideModeOff     = "off"
	MonitorBodyOverrideModeMerge   = "merge"
	MonitorBodyOverrideModeReplace = "replace"
	MonitorBodyOverrideModeReply   = "reply"
)

// MonitorAPIMode 描述 OpenAI provider 的请求协议。
//
//   - chat_completions  OpenAI-compatible Chat Completions: /v1/chat/completions + messages
//   - responses         OpenAI Responses API: /v1/responses + instructions/input
//
// 非 OpenAI provider 固定使用 chat_completions 作为占位默认值，避免为每个 provider 单独扩表。
const (
	MonitorAPIModeChatCompletions = "chat_completions"
	MonitorAPIModeResponses       = "responses"
)

// ChannelMonitor 渠道监控配置（service 层模型，不直接暴露 ent 类型）。
type ChannelMonitor struct {
	ID       int64
	Name     string
	Provider string
	// Platform 是这条渠道在后台展示时归到哪个「平台大类」
	// （openai / anthropic / google / deepseek / xai / kimi / zhipu / minimax …）。
	//
	// 为什么不直接用 Provider：Provider 是探针代码里的枚举写法（gemini、grok），
	// 页面上的平台名是另一套口径（google、xai）。空串按 Provider 处理，
	// 这样存量行不需要回填也不会在页面上丢分组。
	Platform        string
	APIMode         string
	Endpoint        string
	APIKey          string // 解密后的明文 API Key（仅在 service 内部使用，handler 层不应直接序列化返回）
	PrimaryModel    string
	ExtraModels     []string
	GroupName       string
	SortOrder       int
	Enabled         bool
	IntervalSeconds int
	JitterSeconds   int // 每次调度 ± [0, jitter] 的随机偏移（秒），0 = 固定间隔
	LastCheckedAt   *time.Time
	CreatedBy       int64
	CreatedAt       time.Time
	UpdatedAt       time.Time

	// 配额模式（check_mode = quota / quota_probe）：
	// 关联已有账号复用账号侧用量服务，Endpoint/APIKey 可为空（quota 模式）。
	CheckMode string // probe（默认）/ quota / quota_probe；空串按 probe 处理
	AccountID *int64 // 关联账号 ID；账号删除后被 DB 置空（监控保留并报「账号未关联」）

	// PlazaHealthModels 是「要在模型广场的卡片上显示健康度」的模型名清单（2026-12-10）。
	//
	// 空数组 = 这个渠道一个模型的健康度都不对外展示（默认）。
	// 为什么是「按模型的白名单」而不是「按模型的黑名单」：健康度是给客户看的对外信息，
	// 新增模型时宁可默认不展示、由管理员逐个打开，也不要静默把上游探测结果推出去。
	PlazaHealthModels []string

	// GroupID 是该监控在「模型广场」里代表哪个分组 —— **唯一权威来源**。
	//
	// 它取代了早期的三级降级猜测（account_id → account_groups ＞ group_name 同名
	// ＞ 监控名同名）：那套猜测在同名分组存在时会认领到已软删的那条，使模型广场 Pro
	// 的卡片显示「0 个模型」。现在起「选谁就是谁」。
	//
	// ⚠️ 硬删除分组时由 DB 置空（ON DELETE SET NULL）；**软删除不会触发**，
	// 因此读取侧仍须过滤 `deleted_at IS NULL AND status = 'active'`。
	GroupID *int64

	// 请求自定义快照（来自模板拷贝 or 用户手填，运行时直接读取）
	TemplateID       *int64            // 仅用于 UI 分组 + 一键应用，运行时不用
	ExtraHeaders     map[string]string // 与 adapter 默认 headers 合并，用户优先
	BodyOverrideMode string            // off / merge / replace
	BodyOverride     map[string]any    // 仅 mode != off 时使用

	// DuplicateOperationID is internal persistence metadata used to recover an
	// already committed duplicate after an ambiguous idempotency-store failure.
	// Repository implementations must keep it out of ExtraHeaders so it can
	// never be serialized to clients or forwarded to an upstream provider.
	DuplicateOperationID string

	// APIKeyDecryptFailed 表示 APIKey 字段无法解密（密钥不一致或损坏）。
	// 此时 APIKey 为空字符串，runner / RunCheck 必须跳过该监控并提示重填。
	APIKeyDecryptFailed bool

	// ModelProbes 是这个渠道下「按模型单独设置」的探针覆盖项。
	// 只包含用户显式设置过的模型；没设置的模型一律跟随本渠道的
	// Provider / Endpoint / APIKey（读取时兜底，不在这里补全）。
	//
	// 其中 ModelProbe.APIKey 在 repo 返回时是**密文**，service 解密后成明文，
	// 与上面的 APIKey 字段同一约定：handler 层只能拿它来做脱敏，绝不原样序列化。
	ModelProbes []ModelProbe
}

// ModelProbe 单个模型的专属探针设置。
//
// 三个字段都可以留空，留空 = 跟随所属渠道：
//   - Provider 空：用渠道的 Provider
//   - Endpoint 空：用渠道的 Endpoint
//   - APIKey 空：用渠道的 API Key
//
// 这样「只换 key」「只换上游地址」这类常见需求都只要填一项。
type ModelProbe struct {
	Model string
	// Provider 该模型探活时用的 provider 协议；空串 = 跟随渠道。
	Provider string
	// Endpoint 该模型单独打的上游地址；空串 = 跟随渠道。
	Endpoint string
	// APIKey 该模型的 API Key：
	//   - 从 repo 读出来时是密文
	//   - service 解密后是明文（只在 service 内部用）
	// 空串表示跟随渠道。
	APIKey string
	// APIKeyDecryptFailed 与渠道级同名字段含义一致：密文解不开时置 true，
	// 读取侧据此把该行的 key 当作「不可用」而不是「跟随渠道」。
	APIKeyDecryptFailed bool

	// ReasoningEffort 该模型单独指定的思考强度（minimal/low/medium/high/xhigh）。
	// 空串 = 跟随渠道（渠道 body_override 里怎么写就怎么发）。
	ReasoningEffort string
	// StreamMode 该模型单独的流式设置：stream / non_stream。空串 = 跟随渠道。
	StreamMode string
	// BodyOverrideMode 该模型单独的请求体处理方式：off / merge / replace / reply。
	// 空串 = 跟随渠道（渠道那份 body_override）。
	BodyOverrideMode string
	// BodyOverride 该模型单独的请求体 JSON；nil = 跟随渠道。
	BodyOverride map[string]any
}

// ModelProbeHealth 单个模型在某个时间窗口内的健康状态（模型健康接口用）。
//
// 状态口径沿用现有 4 态常量（operational / degraded / failed / error）；
// Status 为空串表示 window 内一条历史都没有 —— 前端要显示「未采集」，
// 不要把它当成失败。
type ModelProbeHealth struct {
	Model  string
	Status string
	// LatencyMs 最近一次探测的延迟；没有历史时为 nil。
	LatencyMs *int
	// SuccessRate 窗口内成功率（0-100）；没有历史时为 nil（不是 0）。
	//
	// 口径沿用现有可用率的算法：operational 与 degraded 都算「可用」，
	// failed / error 算不可用。「degraded 也算成功」是因为它表示上游能回话、
	// 只是慢或降级，对「用户能不能用」这个判断来说仍然是可用。
	SuccessRate *float64
	// SampleCount 窗口内探测次数；没有历史时为 0。
	SampleCount int
	// HasCustomProbe 这个模型是否有专属探针（有专属探针时平台/上游/key 可能与渠道不同）。
	HasCustomProbe bool
	// CheckedAt 最近一次探测时间；没有历史时为 nil。
	CheckedAt *time.Time
}

// ModelHealthAggregate 是「某个渠道某个模型在窗口内的原始统计」。
//
// 这是 repo 层能直接算出来的东西（SQL 一行），不掺任何判断：
// 成功率换算成百分比、没有历史时给 null，都在 service 层做，
// 这样那部分逻辑可以脱离数据库写单测。
type ModelHealthAggregate struct {
	Model     string
	Status    string
	LatencyMs *int
	// Total 窗口内探测次数（所有状态都算）。
	Total int
	// OK operational + degraded 的次数（口径与现有可用率一致）。
	OK        int
	CheckedAt time.Time
}

// ChannelMonitorListParams 列表查询过滤参数。
type ChannelMonitorListParams struct {
	Page     int
	PageSize int
	Provider string
	Enabled  *bool
	Search   string
}

// ChannelMonitorCreateParams 创建参数。
type ChannelMonitorCreateParams struct {
	Name     string
	Provider string
	// Platform 平台大类；空串时 service 用 Provider 兜底。
	Platform         string
	APIMode          string
	Endpoint         string
	APIKey           string
	PrimaryModel     string
	ExtraModels      []string
	GroupName        string
	SortOrder        int
	Enabled          bool
	IntervalSeconds  int
	JitterSeconds    int
	CreatedBy        int64
	TemplateID       *int64
	ExtraHeaders     map[string]string
	BodyOverrideMode string
	BodyOverride     map[string]any

	// 配额模式：CheckMode 空串默认 probe；quota/quota_probe 必须关联账号。
	CheckMode string
	AccountID *int64

	// GroupID：绑定的模型广场分组；nil 或 <= 0 表示不绑定（卡片照常显示，
	// 只是没有模型与定价明细）。存在性由数据库外键保证（migration 249）。
	GroupID *int64

	// ModelProbes 创建时一并写入的每模型探针。
	// 每个元素的 APIKey 是**明文**，service 统一加密后再给 repo（与渠道 key 同一条路径）。
	// 模型名必须在 PrimaryModel / ExtraModels 里，否则校验报错。
	ModelProbes []ModelProbe

	// PlazaHealthModels 创建时就打开的「广场健康度」模型（2026-12-10）。
	// 会被裁剪到 PrimaryModel / ExtraModels / ModelProbes 里出现过的名字。
	PlazaHealthModels []string
}

// ChannelMonitorUpdateParams 更新参数（指针字段表示"未提供则不更新"）。
type ChannelMonitorUpdateParams struct {
	Name            *string
	Provider        *string
	APIMode         *string
	Endpoint        *string
	APIKey          *string // 空字符串表示不修改；非空字符串覆盖
	PrimaryModel    *string
	ExtraModels     *[]string
	GroupName       *string
	SortOrder       *int
	Enabled         *bool
	IntervalSeconds *int
	JitterSeconds   *int
	// 自定义快照字段：指针为 nil 表示不更新，非 nil 覆盖
	// TemplateID *(*int64)：用 ** 表达三态：nil=不更新；&nil=清空；&&id=设为 id。
	// 简化处理：用 ClearTemplate 显式标志 + TemplateID（普通指针）
	TemplateID       *int64
	ClearTemplate    bool // true 时无视 TemplateID，把监控的 template_id 置空
	ExtraHeaders     *map[string]string
	BodyOverrideMode *string
	BodyOverride     *map[string]any

	// 配额模式：CheckMode nil = 不更新；AccountID nil = 不更新，
	// 指向 0 = 清空关联（退回 probe 模式时由 CheckMode 分支兜底）。
	CheckMode *string
	AccountID *int64

	// GroupID 同样用「指向 0 = 清空」的三态表达：
	// nil = 不更新；> 0 = 绑定到该分组；<= 0 = 清空绑定。
	GroupID *int64

	// Platform 平台大类：nil = 不更新；指向空串 = 退回跟着 Provider 走。
	Platform *string

	// PlazaHealthModels 广场健康度的模型白名单：nil = 不更新；非 nil（含空切片）= 整体替换。
	//
	// 与 ModelProbes 同一套「整体替换」语义：前端手里就是完整清单，提交什么就是什么。
	// service 层会把它裁剪到「这条渠道真的有的模型」上（见 normalizePlazaHealthModels）。
	PlazaHealthModels *[]string

	// ModelProbes 每模型探针：nil = 整表不动；非 nil（含空切片）= 整体替换。
	//
	// 选整体替换而不是逐个合并，是因为前端那个弹窗保存时手里就有完整的
	// 探针列表，整体替换语义最直观：提交什么就是什么。想把某个模型的专属探针
	// 删掉，就从列表里去掉它，不需要再额外约定一个「删除」字段。
	// 每个元素的 APIKey 是明文；空串表示这个模型继续跟随渠道的 key。
	ModelProbes *[]ModelProbe
}

// CheckResult 单个模型一次检测的结果。
type CheckResult struct {
	Model         string
	Status        string // operational / degraded / failed / error
	LatencyMs     *int
	PingLatencyMs *int
	Message       string
	CheckedAt     time.Time
	// Quota 配额模式附带快照（quota 模式唯一数据；quota_probe 挂在主模型行）。
	Quota *domain.MonitorQuotaSnapshot

	// 以下字段只服务于「直连上游探针记账」（见 channel_monitor_usage.go），
	// 不写入历史表、也不改变探针自身的判定。

	// StatusCode 上游 HTTP 状态码；0 表示连响应都没拿到（网络/构造错误）。
	// 记账只认 2xx：非 2xx 与网络失败基本没有产生消费。
	StatusCode int
	// UpstreamBody 上游返回的**原始**响应体（仅错误/空正文时填），用于写进错误详情的
	// error_body —— 2026-12-11 主人：「所有错误都要管理员一眼看懂，且知道什么原因」。
	// 以前只把 body 塞进 message 并截到 300 字，真正的字段名就丢了。
	// 这里按 ops 侧入库上限（20KB）先截一刀，避免无谓地占队列。
	UpstreamBody string
	// Stream 表示这次探针是否以流式发起（决定记账行的 request_type / stream 口径）。
	Stream bool
	// FirstTokenMs 流式探针首个 **SSE 数据块**到达耗时；非流式或流里没有数据块时为 nil。
	//
	// 口径刻意与网关的 first_token_ms 保持一致（首个数据块，而不是首个正文块）：
	// 使用记录页会把本值与 A6 账单的上游首字相减算「中转开销」，若这里等到正文才计时，
	// 推理模型下会虚高整个推理时长，得出完全错误的中转开销。
	FirstTokenMs *int
	// UpstreamEndpoint 本次探针实际打到的上游路径（/v1/chat/completions 等）。
	//
	// 探针按模板直连原生端点，这个值就是它真实使用的协议；写进记账行后，
	// 使用记录页的「上游」列即可显示真实协议，而不是空白。
	UpstreamEndpoint string
	// UpstreamRequestID 直连上游时从响应头读到的请求标识，供 A6 反查真实成本。
	// 走本地网关的探针不填（那条账由网关自己记）。
	UpstreamRequestID string
	// Usage 从上游响应里解析出的 token 用量（输入/输出/缓存），供记账行填写。
	Usage ProbeUsageTokens
}

// UserMonitorView 用户只读视图：监控概览（含主模型最近状态 + 7d 可用率 + 附加模型最近状态）。
type UserMonitorView struct {
	ID                   int64
	Name                 string
	Provider             string
	GroupName            string
	PrimaryModel         string
	PrimaryStatus        string
	PrimaryLatencyMs     *int
	PrimaryPingLatencyMs *int    // 主模型最近一次 ping 延迟
	Availability7d       float64 // 0-100
	ExtraModels          []ExtraModelStatus
	Timeline             []UserMonitorTimelinePoint // 主模型最近 N 个历史点（按 checked_at DESC，最新在前）
	// LatestQuota 主模型最近一次配额快照；channel_monitor_show_quota=false
	// 时由 handler 服务端剥离。
	LatestQuota *domain.MonitorQuotaSnapshot
}

// UserMonitorTimelinePoint 用户视图 timeline 单点数据（去除 message 以减小响应体）。
type UserMonitorTimelinePoint struct {
	Status        string    `json:"status"`
	LatencyMs     *int      `json:"latency_ms"`
	PingLatencyMs *int      `json:"ping_latency_ms"`
	CheckedAt     time.Time `json:"checked_at"`
}

// ExtraModelStatus 附加模型最近一次状态。
type ExtraModelStatus struct {
	Model     string
	Status    string
	LatencyMs *int
}

// UserMonitorDetail 用户只读视图：监控详情（含全部模型 7d/15d/30d 可用率与平均延迟）。
type UserMonitorDetail struct {
	ID        int64
	Name      string
	Provider  string
	GroupName string
	Models    []ModelDetail
}

// ModelDetail 单个模型的可用率/延迟统计。
type ModelDetail struct {
	Model           string
	LatestStatus    string
	LatestLatencyMs *int
	Availability7d  float64 // 0-100
	Availability15d float64
	Availability30d float64
	AvgLatency7dMs  *int
}

// ChannelMonitorHistoryRow 历史记录入库行（service 层向 repository 提交的数据）。
type ChannelMonitorHistoryRow struct {
	MonitorID     int64
	Model         string
	Status        string
	LatencyMs     *int
	PingLatencyMs *int
	Message       string
	CheckedAt     time.Time
	Quota         *domain.MonitorQuotaSnapshot
}

// ChannelMonitorHistoryEntry 历史记录查询返回行（含 ent 主键 ID）。
type ChannelMonitorHistoryEntry struct {
	ID            int64
	Model         string
	Status        string
	LatencyMs     *int
	PingLatencyMs *int
	Message       string
	CheckedAt     time.Time
	Quota         *domain.MonitorQuotaSnapshot
}

// ChannelMonitorClearResult 一次"清除数据"实际删掉的行数（管理端展示用）。
type ChannelMonitorClearResult struct {
	DeletedHistory int64
	DeletedRollups int64
}

// ChannelMonitorLatest 最近一次检测的简明信息（用于 UserMonitorView 聚合）。
type ChannelMonitorLatest struct {
	Model         string
	Status        string
	LatencyMs     *int
	PingLatencyMs *int
	CheckedAt     time.Time
	Quota         *domain.MonitorQuotaSnapshot
}

// ChannelMonitorAvailability 单个模型在某窗口内的可用率与平均延迟（用于 UserMonitorDetail 聚合）。
type ChannelMonitorAvailability struct {
	Model             string
	WindowDays        int
	TotalChecks       int
	OperationalChecks int // operational + degraded 视为可用
	AvailabilityPct   float64
	AvgLatencyMs      *int
}

// MonitorStatusSummary 监控状态聚合（admin list 用，单次 repo 查询消除前端 N+1）。
// PrimaryStatus / PrimaryLatencyMs 描述主模型最近状态；Availability7d 是主模型 7 天可用率；
// ExtraModels 描述附加模型最近状态（用于 hover 展示）。
type MonitorStatusSummary struct {
	PrimaryStatus    string // 空字符串表示无历史
	PrimaryLatencyMs *int
	Availability7d   float64 // 0-100，无历史时为 0
	ExtraModels      []ExtraModelStatus
	LatestQuota      *domain.MonitorQuotaSnapshot // 主模型最近配额快照（配额模式）
}
