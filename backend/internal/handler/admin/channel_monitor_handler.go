package admin

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

const (
	// monitorMaxPageSize 列表分页上限。
	monitorMaxPageSize = 100
	// monitorAPIKeyMaskPrefix 脱敏时保留的明文前缀长度。
	monitorAPIKeyMaskPrefix = 4
	// monitorAPIKeyMaskSuffix 脱敏后追加的占位字符串。
	monitorAPIKeyMaskSuffix = "***"
)

// ChannelMonitorHandler 渠道监控管理后台 handler。
type ChannelMonitorHandler struct {
	monitorService *service.ChannelMonitorService
	// settingService 用于读写 V1 主动探测的调优参数（并发/超时/连接保活）。
	settingService *service.SettingService
}

// NewChannelMonitorHandler 创建 handler。
func NewChannelMonitorHandler(monitorService *service.ChannelMonitorService, settingService *service.SettingService) *ChannelMonitorHandler {
	return &ChannelMonitorHandler{monitorService: monitorService, settingService: settingService}
}

// --- 探测调优（V1 主动探测）---

// channelMonitorTuningRequest 探测调优的可写字段。全部可选：
// 未传或传 0 表示"沿用默认值"，越界值会被夹到合法范围。
type channelMonitorTuningRequest struct {
	WorkerConcurrency            *int `json:"worker_concurrency"`
	ModelConcurrency             *int `json:"model_concurrency"`
	ResponseHeaderTimeoutSeconds *int `json:"response_header_timeout_seconds"`
	IdleConnTimeoutSeconds       *int `json:"idle_conn_timeout_seconds"`
	MaxIdleConnsPerHost          *int `json:"max_idle_conns_per_host"`
	RequestTimeoutSeconds        *int `json:"request_timeout_seconds"`
}

type channelMonitorTuningResponse struct {
	service.ChannelMonitorTuning
	// Limits 回传各项允许范围，前端据此渲染输入框约束，避免前后端约束漂移。
	Limits map[string][2]int `json:"limits"`
	// EffectiveImmediatelySeconds 提示改完多久生效（runner 每次触发时重读配置）。
	EffectiveImmediatelySeconds int `json:"effective_immediately_seconds"`
}

func channelMonitorTuningLimits() map[string][2]int {
	return map[string][2]int{
		"worker_concurrency":              {service.ChannelMonitorWorkerConcurrencyMin, service.ChannelMonitorWorkerConcurrencyMax},
		"model_concurrency":               {service.ChannelMonitorModelConcurrencyMin, service.ChannelMonitorModelConcurrencyMax},
		"response_header_timeout_seconds": {service.ChannelMonitorResponseHeaderTimeoutMin, service.ChannelMonitorResponseHeaderTimeoutMax},
		"idle_conn_timeout_seconds":       {service.ChannelMonitorIdleConnTimeoutMin, service.ChannelMonitorIdleConnTimeoutMax},
		"max_idle_conns_per_host":         {service.ChannelMonitorMaxIdleConnsPerHostMin, service.ChannelMonitorMaxIdleConnsPerHostMax},
		"request_timeout_seconds":         {service.ChannelMonitorRequestTimeoutMin, service.ChannelMonitorRequestTimeoutMax},
	}
}

// GetTuning 返回当前生效的探测调优参数。
func (h *ChannelMonitorHandler) GetTuning(c *gin.Context) {
	if h.settingService == nil {
		response.Success(c, channelMonitorTuningResponse{
			ChannelMonitorTuning: service.DefaultChannelMonitorTuning(),
			Limits:               channelMonitorTuningLimits(),
		})
		return
	}
	response.Success(c, channelMonitorTuningResponse{
		ChannelMonitorTuning:        h.settingService.GetChannelMonitorTuning(c.Request.Context()),
		Limits:                      channelMonitorTuningLimits(),
		EffectiveImmediatelySeconds: 60,
	})
}

// UpdateTuning 校验并保存探测调优参数；越界值自动夹到范围边界后返回最终值。
func (h *ChannelMonitorHandler) UpdateTuning(c *gin.Context) {
	if h.settingService == nil {
		response.ErrorFrom(c, infraerrors.InternalServer("SETTING_UNAVAILABLE", "setting service is unavailable"))
		return
	}
	var req channelMonitorTuningRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_TUNING_PAYLOAD", "invalid request body: "+err.Error()))
		return
	}

	cur := h.settingService.GetChannelMonitorTuning(c.Request.Context())
	next := cur
	if req.WorkerConcurrency != nil {
		next.WorkerConcurrency = *req.WorkerConcurrency
	}
	if req.ModelConcurrency != nil {
		next.ModelConcurrency = *req.ModelConcurrency
	}
	if req.ResponseHeaderTimeoutSeconds != nil {
		next.ResponseHeaderTimeoutSeconds = *req.ResponseHeaderTimeoutSeconds
	}
	if req.IdleConnTimeoutSeconds != nil {
		next.IdleConnTimeoutSeconds = *req.IdleConnTimeoutSeconds
	}
	if req.MaxIdleConnsPerHost != nil {
		next.MaxIdleConnsPerHost = *req.MaxIdleConnsPerHost
	}
	if req.RequestTimeoutSeconds != nil {
		next.RequestTimeoutSeconds = *req.RequestTimeoutSeconds
	}

	saved, err := h.settingService.SetChannelMonitorTuning(c.Request.Context(), next)
	if err != nil {
		response.ErrorFrom(c, infraerrors.InternalServer("TUNING_SAVE_FAILED", err.Error()))
		return
	}
	slog.Info("channel_monitor: tuning updated by admin",
		"worker_concurrency", saved.WorkerConcurrency,
		"response_header_timeout_s", saved.ResponseHeaderTimeoutSeconds,
		"idle_conn_timeout_s", saved.IdleConnTimeoutSeconds,
		"max_idle_conns_per_host", saved.MaxIdleConnsPerHost,
		"request_timeout_s", saved.RequestTimeoutSeconds)
	response.Success(c, channelMonitorTuningResponse{
		ChannelMonitorTuning:        saved,
		Limits:                      channelMonitorTuningLimits(),
		EffectiveImmediatelySeconds: 60,
	})
}

// --- Request / Response ---

// channelMonitorModelProbeRequest 每模型专属探针的请求体。
//
// 三个字段都可以留空，留空 = 跟随所属渠道：
//   - provider 空：用渠道的 provider
//   - endpoint 空：用渠道的 endpoint
//   - api_key  空：用渠道的 key
//
// api_key 是**明文**，只在保存时一过性传进来，service 立刻用 SecretEncryptor
// 加密落库；任何响应里都不会回传它（只回 api_key_masked）。
type channelMonitorModelProbeRequest struct {
	Model    string `json:"model" binding:"required,max=200"`
	Provider string `json:"provider" binding:"omitempty,max=50"`
	Endpoint string `json:"endpoint" binding:"omitempty,max=500"`
	APIKey   string `json:"api_key" binding:"omitempty,max=2000"`
	// FollowChannel 这个模型是否**跟随渠道**（2026-12-10 补）。
	//
	// ⚠️ 以前这个字段只存在前端，后端根本没有接 —— 前端切回「跟随渠道」时发的是
	// `{model, follow_channel:true, api_key:""}`，后端把三个空字段照收，于是**插了一行
	// 「空配置但带着加密空串 key」的垃圾行**。前端下次打开弹窗时拿不到 follow_channel
	// （响应里没有这个字段），只能按「这一行有记录 = 专属探针」判断，于是永远显示「不跟随」，
	// 表现出来就是「切回跟随每次都失败」。
	// 现在：follow_channel=true 的条目在保存时**直接丢弃**（不落行）—— 跟随就是没有专属配置。
	FollowChannel bool `json:"follow_channel"`
	// ReasoningEffort / StreamMode：这个模型单独的思考强度与流式设置（2026-12-11）。
	// 空串 = 跟随渠道（渠道 body_override 里怎么写就怎么发）。
	ReasoningEffort string `json:"reasoning_effort" binding:"omitempty,oneof=minimal low medium high xhigh"`
	StreamMode      string `json:"stream_mode" binding:"omitempty,oneof=stream non_stream"`
	// BodyOverrideMode / BodyOverride：这个模型单独的请求体处理（2026-12-11）。
	// 空串 = 跟随渠道；body_override 传 null/不传 = 跟随渠道。
	BodyOverrideMode string         `json:"body_override_mode" binding:"omitempty,oneof=off merge replace reply"`
	BodyOverride     map[string]any `json:"body_override"`
}

// channelMonitorModelProbeResponse 每模型专属探针的响应体。
//
// 注意这里**没有明文 key 字段**：只有掩码。掩码规则与渠道级 api_key_masked
// 完全一致（前 4 位 + ***），前端拿到的信息量刚好够用户认出「这是哪把 key」。
type channelMonitorModelProbeResponse struct {
	Model        string `json:"model"`
	Provider     string `json:"provider"`
	Endpoint     string `json:"endpoint"`
	APIKeyMasked string `json:"api_key_masked"`
	// ReasoningEffort / StreamMode 该模型单独的思考强度与流式设置；空串 = 跟随渠道。
	ReasoningEffort string `json:"reasoning_effort"`
	StreamMode      string `json:"stream_mode"`
	// BodyOverrideMode / BodyOverride 该模型单独的请求体处理；空串 / null = 跟随渠道。
	BodyOverrideMode string         `json:"body_override_mode"`
	BodyOverride     map[string]any `json:"body_override,omitempty"`
	// HasCustomProbe 这一行是否是「专属探针」。放在这里固定为 true，
	// 是为了让渠道详情里的 model_probes 和模型健康接口里的同名字段类型一致，
	// 前端两边可以共用同一段渲染逻辑。
	HasCustomProbe bool `json:"has_custom_probe"`
}

// channelMonitorModelHealthResponse 模型健康接口的单行。
//
// 字段口径（前端会拿它们画健康条）：
//   - status：operational / degraded / failed / error；空串 = 窗口内没有历史（未知）
//   - success_rate：0~100；null = 没有样本（不要当成 0 显示）
//   - sample_count：窗口内探测次数
//   - latency_ms：最近一次探测延迟；null = 没有历史
//   - has_custom_probe：这个模型有没有单独设置探针
//   - checked_at：最近一次探测时间（RFC3339）；null = 没有历史
type channelMonitorModelHealthResponse struct {
	MonitorID      int64    `json:"monitor_id"`
	MonitorName    string   `json:"monitor_name"`
	Platform       string   `json:"platform"`
	Model          string   `json:"model"`
	Status         string   `json:"status"`
	LatencyMs      *int     `json:"latency_ms"`
	SuccessRate    *float64 `json:"success_rate"`
	SampleCount    int      `json:"sample_count"`
	HasCustomProbe bool     `json:"has_custom_probe"`
	CheckedAt      *string  `json:"checked_at"`
}

type channelMonitorCreateRequest struct {
	Name             string            `json:"name" binding:"required,max=100"`
	Provider         string            `json:"provider" binding:"required,oneof=openai anthropic gemini grok antigravity kimi zhipu deepseek minimax opencode_go ollama_cloud"`
	APIMode          string            `json:"api_mode" binding:"omitempty,oneof=chat_completions responses"`
	Endpoint         string            `json:"endpoint" binding:"omitempty,max=500"`
	APIKey           string            `json:"api_key" binding:"omitempty,max=2000"`
	PrimaryModel     string            `json:"primary_model" binding:"max=200"`
	ExtraModels      []string          `json:"extra_models"`
	GroupName        string            `json:"group_name" binding:"max=100"`
	Enabled          *bool             `json:"enabled"`
	IntervalSeconds  int               `json:"interval_seconds" binding:"required,min=15,max=3600"`
	JitterSeconds    int               `json:"jitter_seconds" binding:"omitempty,min=0,max=3585"`
	TemplateID       *int64            `json:"template_id"`
	ExtraHeaders     map[string]string `json:"extra_headers"`
	BodyOverrideMode string            `json:"body_override_mode" binding:"omitempty,oneof=off merge replace reply"`
	BodyOverride     map[string]any    `json:"body_override"`

	// CheckMode: probe（默认）/ quota / quota_probe。quota 模式 endpoint/api_key
	// 可空（条件必填校验在 service 层按模式分支）。
	CheckMode string `json:"check_mode" binding:"omitempty,oneof=probe quota quota_probe"`
	// AccountID: 配额模式关联的账号 ID。
	AccountID *int64 `json:"account_id"`
	// GroupID: 绑定的模型广场分组（唯一权威来源，取代早期的名字猜测）。
	// > 0 绑定；nil / <= 0 不绑定（卡片照常显示，只是没有模型与定价）。
	GroupID *int64 `json:"group_id"`

	// Platform: 平台大类（openai / anthropic / google / deepseek / xai …）。
	// 留空按 provider 存，这样后台「按平台分组」的页面不会出现空分组。
	Platform string `json:"platform" binding:"omitempty,max=50"`
	// ModelProbes: 每模型专属探针。模型必须在 primary_model / extra_models 里，
	// 否则 service 层报 400（避免留下永远探不到的幽灵行）。
	ModelProbes []channelMonitorModelProbeRequest `json:"model_probes"`
	// PlazaHealthModels: 要在模型广场卡片上显示健康度的模型名（2026-12-10）。
	// 不在渠道模型清单里的名字会被 service 层静默裁掉（这是展示开关，不值得报 400）。
	PlazaHealthModels []string `json:"plaza_health_models"`
}

type channelMonitorUpdateRequest struct {
	Name             *string            `json:"name" binding:"omitempty,max=100"`
	Provider         *string            `json:"provider" binding:"omitempty,oneof=openai anthropic gemini grok antigravity kimi zhipu deepseek minimax opencode_go ollama_cloud"`
	APIMode          *string            `json:"api_mode" binding:"omitempty,oneof=chat_completions responses"`
	Endpoint         *string            `json:"endpoint" binding:"omitempty,max=500"`
	APIKey           *string            `json:"api_key" binding:"omitempty,max=2000"`
	PrimaryModel     *string            `json:"primary_model" binding:"omitempty,max=200"`
	ExtraModels      *[]string          `json:"extra_models"`
	GroupName        *string            `json:"group_name" binding:"omitempty,max=100"`
	Enabled          *bool              `json:"enabled"`
	IntervalSeconds  *int               `json:"interval_seconds" binding:"omitempty,min=15,max=3600"`
	JitterSeconds    *int               `json:"jitter_seconds" binding:"omitempty,min=0,max=3585"`
	TemplateID       *int64             `json:"template_id"`
	ClearTemplate    bool               `json:"clear_template"` // true 时把 template_id 置空，忽略 TemplateID
	ExtraHeaders     *map[string]string `json:"extra_headers"`
	BodyOverrideMode *string            `json:"body_override_mode" binding:"omitempty,oneof=off merge replace reply"`
	BodyOverride     *map[string]any    `json:"body_override"`

	// CheckMode/AccountID：nil = 不更新；AccountID 指向 0 = 清空关联。
	CheckMode *string `json:"check_mode" binding:"omitempty,oneof=probe quota quota_probe"`
	AccountID *int64  `json:"account_id"`
	// GroupID：nil = 不更新；> 0 = 绑定到该分组；<= 0 = 清空绑定。
	GroupID *int64 `json:"group_id"`

	// Platform: nil = 不更新；传空串 = 退回跟着 provider 走。
	Platform *string `json:"platform" binding:"omitempty,max=50"`
	// ModelProbes: nil = 不动；传数组（含空数组）= 整体替换。
	ModelProbes *[]channelMonitorModelProbeRequest `json:"model_probes"`
	// PlazaHealthModels: nil = 不动；传数组（含空数组）= 整体替换「广场健康度白名单」。
	PlazaHealthModels *[]string `json:"plaza_health_models"`
}

type channelMonitorResponse struct {
	ID                  int64                                `json:"id"`
	Name                string                               `json:"name"`
	Provider            string                               `json:"provider"`
	APIMode             string                               `json:"api_mode"`
	Endpoint            string                               `json:"endpoint"`
	APIKeyMasked        string                               `json:"api_key_masked"`
	APIKeyDecryptFailed bool                                 `json:"api_key_decrypt_failed"`
	PrimaryModel        string                               `json:"primary_model"`
	ExtraModels         []string                             `json:"extra_models"`
	GroupName           string                               `json:"group_name"`
	Enabled             bool                                 `json:"enabled"`
	IntervalSeconds     int                                  `json:"interval_seconds"`
	JitterSeconds       int                                  `json:"jitter_seconds"`
	LastCheckedAt       *string                              `json:"last_checked_at"`
	CreatedBy           int64                                `json:"created_by"`
	CreatedAt           string                               `json:"created_at"`
	UpdatedAt           string                               `json:"updated_at"`
	PrimaryStatus       string                               `json:"primary_status"`
	PrimaryLatencyMs    *int                                 `json:"primary_latency_ms"`
	Availability7d      float64                              `json:"availability_7d"`
	ExtraModelsStatus   []dto.ChannelMonitorExtraModelStatus `json:"extra_models_status"`
	// 请求自定义快照：前端编辑 / 展示「高级设置」用
	TemplateID       *int64            `json:"template_id"`
	ExtraHeaders     map[string]string `json:"extra_headers"`
	BodyOverrideMode string            `json:"body_override_mode"`
	BodyOverride     map[string]any    `json:"body_override"`

	// 配额模式：check_mode + 关联账号 + 主模型最近配额快照
	// （LatestQuota 由 List handler 批量聚合后填充；管理端不受 channel_monitor_show_quota 影响）。
	CheckMode string `json:"check_mode"`
	AccountID *int64 `json:"account_id"`
	// GroupID: 绑定的模型广场分组；nil = 未绑定。
	// 前端据此在表单里回显选中项；解析侧只认它，不再猜名字。
	GroupID     *int64                       `json:"group_id"`
	LatestQuota *domain.MonitorQuotaSnapshot `json:"latest_quota,omitempty"`

	// Platform 平台大类（空串时由 repository 用 provider 兜底，这里拿到的总是有值）。
	Platform string `json:"platform"`
	// ModelProbes 每模型专属探针；key 只以掩码形式出现。
	ModelProbes []channelMonitorModelProbeResponse `json:"model_probes"`
	// PlazaHealthModels 这个渠道里「会在模型广场显示健康度」的模型名（2026-12-10）。
	// 空数组 = 一个都不显示；前端据此给每个模型画开关。
	PlazaHealthModels []string `json:"plaza_health_models"`
}

type channelMonitorCheckResultResponse struct {
	Model         string                       `json:"model"`
	Status        string                       `json:"status"`
	LatencyMs     *int                         `json:"latency_ms"`
	PingLatencyMs *int                         `json:"ping_latency_ms"`
	Message       string                       `json:"message"`
	CheckedAt     string                       `json:"checked_at"`
	Quota         *domain.MonitorQuotaSnapshot `json:"quota,omitempty"`
}

type channelMonitorHistoryItemResponse struct {
	ID            int64                        `json:"id"`
	Model         string                       `json:"model"`
	Status        string                       `json:"status"`
	LatencyMs     *int                         `json:"latency_ms"`
	PingLatencyMs *int                         `json:"ping_latency_ms"`
	Message       string                       `json:"message"`
	CheckedAt     string                       `json:"checked_at"`
	Quota         *domain.MonitorQuotaSnapshot `json:"quota,omitempty"`
}

// maskAPIKey 对 API Key 明文做脱敏：前 4 字符 + "***"，长度 ≤ 4 时只显示 "***"。
func maskAPIKey(plain string) string {
	if len(plain) <= monitorAPIKeyMaskPrefix {
		return monitorAPIKeyMaskSuffix
	}
	return plain[:monitorAPIKeyMaskPrefix] + monitorAPIKeyMaskSuffix
}

func channelMonitorToResponse(m *service.ChannelMonitor) *channelMonitorResponse {
	if m == nil {
		return nil
	}
	extras := m.ExtraModels
	if extras == nil {
		extras = []string{}
	}
	headers := m.ExtraHeaders
	if headers == nil {
		headers = map[string]string{}
	}
	resp := &channelMonitorResponse{
		ID:                  m.ID,
		Name:                m.Name,
		Provider:            m.Provider,
		APIMode:             m.APIMode,
		Endpoint:            m.Endpoint,
		APIKeyMasked:        maskAPIKey(m.APIKey),
		APIKeyDecryptFailed: m.APIKeyDecryptFailed,
		PrimaryModel:        m.PrimaryModel,
		ExtraModels:         extras,
		GroupName:           m.GroupName,
		Enabled:             m.Enabled,
		IntervalSeconds:     m.IntervalSeconds,
		JitterSeconds:       m.JitterSeconds,
		CreatedBy:           m.CreatedBy,
		CreatedAt:           m.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:           m.UpdatedAt.UTC().Format(time.RFC3339),
		TemplateID:          m.TemplateID,
		ExtraHeaders:        headers,
		BodyOverrideMode:    m.BodyOverrideMode,
		BodyOverride:        m.BodyOverride,
		CheckMode:           m.CheckMode,
		AccountID:           m.AccountID,
		GroupID:             m.GroupID,
		Platform:            m.Platform,
		ModelProbes:         modelProbesToResponse(m.ModelProbes),
		PlazaHealthModels:   emptyStringsIfNil(m.PlazaHealthModels),
		// PrimaryStatus / PrimaryLatencyMs / Availability7d / LatestQuota
		// 由 List handler 在批量聚合后填充。
	}
	if m.LastCheckedAt != nil {
		s := m.LastCheckedAt.UTC().Format(time.RFC3339)
		resp.LastCheckedAt = &s
	}
	return resp
}

// modelProbesToResponse 把 service 层的探针（key 是明文）转成响应。
//
// 这里是「明文出不出得去」的唯一关口：只把 maskAPIKey(明文) 写进响应结构，
// 明文本身不赋值给响应里的任何字段，所以即使以后有人给响应结构加字段，
// 也不会顺手把明文带出去。
// emptyStringsIfNil 保证响应里这个字段永远是数组（不是 null）。
//
// 前端拿它来画每个模型的开关；null 会让前端的 `includes()` 直接抛错，
// 而「没有打开任何一个」本来就是最常见的状态，必须是 []。
func emptyStringsIfNil(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}

func modelProbesToResponse(probes []service.ModelProbe) []channelMonitorModelProbeResponse {
	out := make([]channelMonitorModelProbeResponse, 0, len(probes))
	for _, p := range probes {
		out = append(out, channelMonitorModelProbeResponse{
			Model:    p.Model,
			Provider: p.Provider,
			Endpoint: p.Endpoint,
			// 解不开的密文也给 "***"：不暴露「这把 key 坏了 vs 没设置」的差别，
			// 同时前端仍能看出这里有配置。
			APIKeyMasked:     maskAPIKey(p.APIKey),
			HasCustomProbe:   true,
			ReasoningEffort:  p.ReasoningEffort,
			StreamMode:       p.StreamMode,
			BodyOverrideMode: p.BodyOverrideMode,
			BodyOverride:     p.BodyOverride,
		})
	}
	return out
}

// modelProbesFromRequest 把请求体转成 service 层的探针参数（api_key 仍是明文，
// 交给 service 统一加密；handler 不做任何加密/解密）。
func modelProbesFromRequest(reqs []channelMonitorModelProbeRequest) []service.ModelProbe {
	out := make([]service.ModelProbe, 0, len(reqs))
	for _, r := range reqs {
		// follow_channel=true = 跟随渠道 = **这一模型不该有专属行**。
		// 直接跳过：漏下这一行的话，前端下次会把它当成「专属探针」，
		// 用户切回跟随就永远「切不回去」（线上 2026-12-10 21:2x 的反馈）。
		if r.FollowChannel {
			continue
		}
		out = append(out, service.ModelProbe{
			Model:            r.Model,
			Provider:         r.Provider,
			Endpoint:         r.Endpoint,
			APIKey:           r.APIKey,
			ReasoningEffort:  strings.TrimSpace(r.ReasoningEffort),
			StreamMode:       strings.TrimSpace(r.StreamMode),
			BodyOverrideMode: strings.TrimSpace(r.BodyOverrideMode),
			BodyOverride:     r.BodyOverride,
		})
	}
	return out
}

// modelProbesPointerFromRequest 保留「没传 model_probes」和「传了空数组」的区别：
//   - 没传（nil）→ 返回 nil → service 不动探针（例如只改个渠道名）
//   - 传了 []   → 返回指向空切片的指针 → service 把探针清空
//
// 用类型断言判断 nil 切片，是因为 binding 里 *[]T 为 nil 时表示字段没出现。
func modelProbesPointerFromRequest(reqs *[]channelMonitorModelProbeRequest) *[]service.ModelProbe {
	if reqs == nil {
		return nil
	}
	probes := modelProbesFromRequest(*reqs)
	return &probes
}

// parseModelHealthWindow 解析模型健康接口的 window 查询参数。
//
// 支持 Go 的 time.ParseDuration 写法（24h / 7d 除外）以及「Nd」天写法：
// 前端更习惯写 7d，而 time.ParseDuration 不认 d，这里单独兜一下。
// 非法值或超出范围（15 分钟 ~ 30 天）一律回落到默认 24 小时，
// 不报错 —— 这是个只读展示接口，宁可给默认窗口也别让图表整块空掉。
func parseModelHealthWindow(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return service.MonitorModelHealthDefaultWindow
	}
	var d time.Duration
	if strings.HasSuffix(raw, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err != nil {
			return service.MonitorModelHealthDefaultWindow
		}
		d = time.Duration(days) * 24 * time.Hour
	} else {
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return service.MonitorModelHealthDefaultWindow
		}
		d = parsed
	}
	if d < modelHealthWindowMin {
		return modelHealthWindowMin
	}
	if d > modelHealthWindowMax {
		return modelHealthWindowMax
	}
	return d
}

// modelHealthWindowMin/Max 模型健康接口允许的窗口范围。
// 上限 30 天是因为探测明细只保留 30 天，再大也查不出东西。
const (
	modelHealthWindowMin = 15 * time.Minute
	modelHealthWindowMax = 30 * 24 * time.Hour
)

func checkResultToResponse(r *service.CheckResult) channelMonitorCheckResultResponse {
	return channelMonitorCheckResultResponse{
		Model:         r.Model,
		Status:        r.Status,
		LatencyMs:     r.LatencyMs,
		PingLatencyMs: r.PingLatencyMs,
		Message:       r.Message,
		CheckedAt:     r.CheckedAt.UTC().Format(time.RFC3339),
		Quota:         r.Quota,
	}
}

func historyEntryToResponse(e *service.ChannelMonitorHistoryEntry) channelMonitorHistoryItemResponse {
	return channelMonitorHistoryItemResponse{
		ID:            e.ID,
		Model:         e.Model,
		Status:        e.Status,
		LatencyMs:     e.LatencyMs,
		PingLatencyMs: e.PingLatencyMs,
		Message:       e.Message,
		CheckedAt:     e.CheckedAt.UTC().Format(time.RFC3339),
		Quota:         e.Quota,
	}
}

// ParseChannelMonitorID 提取并校验路径参数 :id（admin 与 user handler 共享）。
// 校验失败时已写入 4xx 响应，调用方只需 return。
func ParseChannelMonitorID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_MONITOR_ID", "invalid monitor id"))
		return 0, false
	}
	return id, true
}

// parseListEnabled 解析 enabled query 参数：true/false 转为 *bool，空或非法则返回 nil。
func parseListEnabled(raw string) *bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes":
		v := true
		return &v
	case "false", "0", "no":
		v := false
		return &v
	default:
		return nil
	}
}

// --- Handlers ---

// List GET /api/v1/admin/channel-monitors
func (h *ChannelMonitorHandler) List(c *gin.Context) {
	page, pageSize := response.ParsePagination(c)
	if pageSize > monitorMaxPageSize {
		pageSize = monitorMaxPageSize
	}

	params := service.ChannelMonitorListParams{
		Page:     page,
		PageSize: pageSize,
		Provider: strings.TrimSpace(c.Query("provider")),
		Enabled:  parseListEnabled(c.Query("enabled")),
		Search:   strings.TrimSpace(c.Query("search")),
	}

	items, total, err := h.monitorService.List(c.Request.Context(), params)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	summaries := h.batchSummaryFor(c, items)
	out := make([]*channelMonitorResponse, 0, len(items))
	for _, m := range items {
		out = append(out, buildListItemResponse(m, summaries[m.ID]))
	}
	response.Paginated(c, out, total, page, pageSize)
}

// batchSummaryFor 批量聚合 latest + 7d 可用率，避免每行 2 次 SQL（消除 N+1）。
func (h *ChannelMonitorHandler) batchSummaryFor(c *gin.Context, items []*service.ChannelMonitor) map[int64]service.MonitorStatusSummary {
	ids := make([]int64, 0, len(items))
	primaryByID := make(map[int64]string, len(items))
	extrasByID := make(map[int64][]string, len(items))
	for _, m := range items {
		ids = append(ids, m.ID)
		primaryByID[m.ID] = m.PrimaryModel
		extrasByID[m.ID] = m.ExtraModels
	}
	return h.monitorService.BatchMonitorStatusSummary(c.Request.Context(), ids, primaryByID, extrasByID)
}

// buildListItemResponse 把 monitor + summary 装成 admin list 的响应行。
func buildListItemResponse(m *service.ChannelMonitor, summary service.MonitorStatusSummary) *channelMonitorResponse {
	resp := channelMonitorToResponse(m)
	resp.PrimaryStatus = summary.PrimaryStatus
	resp.PrimaryLatencyMs = summary.PrimaryLatencyMs
	resp.Availability7d = summary.Availability7d
	resp.LatestQuota = summary.LatestQuota
	resp.ExtraModelsStatus = make([]dto.ChannelMonitorExtraModelStatus, 0, len(summary.ExtraModels))
	for _, e := range summary.ExtraModels {
		resp.ExtraModelsStatus = append(resp.ExtraModelsStatus, dto.ChannelMonitorExtraModelStatus{
			Model:     e.Model,
			Status:    e.Status,
			LatencyMs: e.LatencyMs,
		})
	}
	return resp
}

// Get GET /api/v1/admin/channel-monitors/:id
func (h *ChannelMonitorHandler) Get(c *gin.Context) {
	id, ok := ParseChannelMonitorID(c)
	if !ok {
		return
	}
	m, err := h.monitorService.Get(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, channelMonitorToResponse(m))
}

// Create POST /api/v1/admin/channel-monitors
func (h *ChannelMonitorHandler) Create(c *gin.Context) {
	var req channelMonitorCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("VALIDATION_ERROR", err.Error()))
		return
	}

	subject, _ := middleware2.GetAuthSubjectFromContext(c)

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	m, err := h.monitorService.Create(c.Request.Context(), service.ChannelMonitorCreateParams{
		Name:              req.Name,
		Provider:          req.Provider,
		APIMode:           req.APIMode,
		Endpoint:          req.Endpoint,
		APIKey:            req.APIKey,
		PrimaryModel:      req.PrimaryModel,
		ExtraModels:       req.ExtraModels,
		GroupName:         req.GroupName,
		Enabled:           enabled,
		IntervalSeconds:   req.IntervalSeconds,
		JitterSeconds:     req.JitterSeconds,
		CreatedBy:         subject.UserID,
		TemplateID:        req.TemplateID,
		ExtraHeaders:      req.ExtraHeaders,
		BodyOverrideMode:  req.BodyOverrideMode,
		BodyOverride:      req.BodyOverride,
		CheckMode:         req.CheckMode,
		AccountID:         req.AccountID,
		GroupID:           req.GroupID,
		Platform:          req.Platform,
		ModelProbes:       modelProbesFromRequest(req.ModelProbes),
		PlazaHealthModels: req.PlazaHealthModels,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Created(c, channelMonitorToResponse(m))
}

// Duplicate POST /api/v1/admin/channel-monitors/:id/duplicate
func (h *ChannelMonitorHandler) Duplicate(c *gin.Context) {
	id, ok := ParseChannelMonitorID(c)
	if !ok {
		return
	}
	subject, _ := middleware2.GetAuthSubjectFromContext(c)
	actorScope := adminActorScope(c)

	result, err := executeAdminIdempotent(
		c,
		"admin.channel_monitors.duplicate",
		struct {
			MonitorID int64 `json:"monitor_id"`
		}{MonitorID: id},
		service.DefaultWriteIdempotencyTTL(),
		func(ctx context.Context) (any, error) {
			monitor, err := h.monitorService.Duplicate(
				ctx,
				id,
				subject.UserID,
				actorScope,
				c.GetHeader("Idempotency-Key"),
			)
			if err != nil {
				return nil, err
			}
			return channelMonitorToResponse(monitor), nil
		},
	)
	if err != nil {
		reason := infraerrors.Reason(err)
		if reason == infraerrors.Reason(service.ErrIdempotencyInProgress) || reason == infraerrors.Reason(service.ErrIdempotencyStoreUnavail) {
			recovered, recoverErr := h.monitorService.RecoverDuplicate(
				c.Request.Context(),
				id,
				actorScope,
				c.GetHeader("Idempotency-Key"),
			)
			if recoverErr != nil {
				slog.Warn("channel_monitor_duplicate_recovery_failed", "monitor_id", id, "actor_scope", actorScope, "reason", reason, "error", recoverErr)
			} else if recovered != nil {
				c.Header("X-Idempotency-Recovered", "true")
				response.Success(c, channelMonitorToResponse(recovered))
				return
			}
		}
		response.ErrorFrom(c, err)
		return
	}

	if result != nil && result.Replayed {
		c.Header("X-Idempotency-Replayed", "true")
	}
	response.Success(c, result.Data)
}

// Update PUT /api/v1/admin/channel-monitors/:id
func (h *ChannelMonitorHandler) Update(c *gin.Context) {
	id, ok := ParseChannelMonitorID(c)
	if !ok {
		return
	}
	var req channelMonitorUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("VALIDATION_ERROR", err.Error()))
		return
	}

	m, err := h.monitorService.Update(c.Request.Context(), id, service.ChannelMonitorUpdateParams{
		Name:              req.Name,
		Provider:          req.Provider,
		APIMode:           req.APIMode,
		Endpoint:          req.Endpoint,
		APIKey:            req.APIKey,
		PrimaryModel:      req.PrimaryModel,
		ExtraModels:       req.ExtraModels,
		GroupName:         req.GroupName,
		Enabled:           req.Enabled,
		IntervalSeconds:   req.IntervalSeconds,
		JitterSeconds:     req.JitterSeconds,
		TemplateID:        req.TemplateID,
		ClearTemplate:     req.ClearTemplate,
		ExtraHeaders:      req.ExtraHeaders,
		BodyOverrideMode:  req.BodyOverrideMode,
		BodyOverride:      req.BodyOverride,
		CheckMode:         req.CheckMode,
		AccountID:         req.AccountID,
		GroupID:           req.GroupID,
		Platform:          req.Platform,
		ModelProbes:       modelProbesPointerFromRequest(req.ModelProbes),
		PlazaHealthModels: req.PlazaHealthModels,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, channelMonitorToResponse(m))
}

// Delete DELETE /api/v1/admin/channel-monitors/:id
func (h *ChannelMonitorHandler) Delete(c *gin.Context) {
	id, ok := ParseChannelMonitorID(c)
	if !ok {
		return
	}
	if err := h.monitorService.Delete(c.Request.Context(), id); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, nil)
}

// Run POST /api/v1/admin/channel-monitors/:id/run
func (h *ChannelMonitorHandler) Run(c *gin.Context) {
	id, ok := ParseChannelMonitorID(c)
	if !ok {
		return
	}
	results, err := h.monitorService.RunCheck(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	out := make([]channelMonitorCheckResultResponse, 0, len(results))
	for _, r := range results {
		out = append(out, checkResultToResponse(r))
	}
	response.Success(c, gin.H{"results": out})
}

// ModelHealth GET /api/v1/admin/channel-monitors/model-health?window=24h
//
// 返回「每个渠道下每个模型」在窗口内的健康状态，供后台按平台/模型展示健康条。
//
// 不传 ids 时返回当前**全部**渠道（按 sort_order、id 排序，跟渠道列表一致）；
// 传了 ids（逗号分隔）就只查这些渠道 —— 前端列表页手里已经有 ID，
// 只查当前页的渠道可以少查很多历史行。
//
// 注意这条路由必须注册在 /:id 之前，否则 "model-health" 会被当成 :id 的值。
func (h *ChannelMonitorHandler) ModelHealth(c *gin.Context) {
	window := parseModelHealthWindow(c.Query("window"))
	monitorIDs := h.modelHealthMonitorIDs(c)
	if len(monitorIDs) == 0 {
		// 空的 items 而不是 null：前端不用额外判空。
		response.Success(c, gin.H{"window_seconds": int(window.Seconds()), "items": []channelMonitorModelHealthResponse{}})
		return
	}

	statuses, err := h.monitorService.ModelProbeStatuses(c.Request.Context(), monitorIDs, window)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	// 渠道名和平台：列表接口已经拿过一次，ModelProbeStatuses 也会自己读一遍，
	// 这里再读一遍是最便宜的（一次主键查询量级），换来响应自己带名字，
	// 前端不用再跟渠道列表做 join。
	names := h.monitorNamesByIDs(c.Request.Context(), monitorIDs)

	items := make([]channelMonitorModelHealthResponse, 0, len(monitorIDs)*2)
	for _, id := range monitorIDs {
		meta := names[id]
		for _, s := range statuses[id] {
			item := channelMonitorModelHealthResponse{
				MonitorID:      id,
				MonitorName:    meta.name,
				Platform:       meta.platform,
				Model:          s.Model,
				Status:         s.Status,
				LatencyMs:      s.LatencyMs,
				SuccessRate:    s.SuccessRate,
				SampleCount:    s.SampleCount,
				HasCustomProbe: s.HasCustomProbe,
			}
			if s.CheckedAt != nil {
				formatted := s.CheckedAt.UTC().Format(time.RFC3339)
				item.CheckedAt = &formatted
			}
			items = append(items, item)
		}
	}
	response.Success(c, gin.H{"window_seconds": int(window.Seconds()), "items": items})
}

// monitorMeta 模型健康响应里附带的渠道摘要（名字 + 平台）。
type monitorMeta struct {
	name     string
	platform string
}

// modelHealthMonitorIDs 解析模型健康接口要查哪些渠道：
//   - 传了 ids 就用 ids（非法数字直接忽略，不让一个手误的 ID 打挂整页）
//   - 没传就取当前全部渠道（上限 monitorHealthMaxMonitors 条）
func (h *ChannelMonitorHandler) modelHealthMonitorIDs(c *gin.Context) []int64 {
	if raw := strings.TrimSpace(c.Query("ids")); raw != "" {
		out := make([]int64, 0, 8)
		seen := make(map[int64]struct{}, 8)
		for _, part := range strings.Split(raw, ",") {
			id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
			if err != nil || id <= 0 {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
		return out
	}
	// 没传 ids：把全部渠道拉出来。分页拉够为止，防止真有几千条时一次全查。
	params := service.ChannelMonitorListParams{Page: 1, PageSize: monitorHealthMaxMonitors}
	all, _, err := h.monitorService.List(c.Request.Context(), params)
	if err != nil {
		slog.Warn("channel_monitor: list monitors for model health failed", "error", err)
		return nil
	}
	return monitorIDsFromServiceList(all)
}

// monitorHealthMaxMonitors 不带 ids 时最多覆盖多少个渠道。
// 1000 条渠道 × 每条约 3 个模型 = 3000 行响应，前端一次画得动；
// 再多就该让前端分页传 ids 了。
const monitorHealthMaxMonitors = 1000

// monitorIDsFromServiceList 抽出 ID 列表（保持列表顺序）。
func monitorIDsFromServiceList(monitors []*service.ChannelMonitor) []int64 {
	out := make([]int64, 0, len(monitors))
	for _, m := range monitors {
		if m != nil {
			out = append(out, m.ID)
		}
	}
	return out
}

// monitorNamesByIDs 取渠道名字与平台，读失败只记日志（响应里名字留空，不影响健康数据）。
func (h *ChannelMonitorHandler) monitorNamesByIDs(ctx context.Context, ids []int64) map[int64]monitorMeta {
	out := make(map[int64]monitorMeta, len(ids))
	for _, id := range ids {
		m, err := h.monitorService.Get(ctx, id)
		if err != nil || m == nil {
			continue
		}
		out[id] = monitorMeta{name: m.Name, platform: m.Platform}
	}
	return out
}

// History GET /api/v1/admin/channel-monitors/:id/history
func (h *ChannelMonitorHandler) History(c *gin.Context) {
	id, ok := ParseChannelMonitorID(c)
	if !ok {
		return
	}
	limit := parseHistoryLimit(c.Query("limit"))
	model := strings.TrimSpace(c.Query("model"))

	entries, err := h.monitorService.ListHistory(c.Request.Context(), id, model, limit)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	out := make([]channelMonitorHistoryItemResponse, 0, len(entries))
	for _, e := range entries {
		out = append(out, historyEntryToResponse(e))
	}
	response.Success(c, gin.H{"items": out})
}

// ClearHistory DELETE /api/v1/admin/channel-monitors/:id/history
// 清空该监控的全部监控数据（探测明细 + 每日聚合），返回各表删除行数。
// 只清数据，不动监控配置本身（endpoint / api_key / interval / enabled 全部保留），
// 清完下一次探测会照常写入，等于把该渠道的可用率与延迟统计重置。
func (h *ChannelMonitorHandler) ClearHistory(c *gin.Context) {
	id, ok := ParseChannelMonitorID(c)
	if !ok {
		return
	}
	result, err := h.monitorService.ClearData(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{
		"deleted_history": result.DeletedHistory,
		"deleted_rollups": result.DeletedRollups,
	})
}

// parseHistoryLimit 解析 history 接口的 limit query。
// 使用 service 包的统一上下限常量，避免在 handler 重复定义同名魔法值。
func parseHistoryLimit(raw string) int {
	if strings.TrimSpace(raw) == "" {
		return service.MonitorHistoryDefaultLimit
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return service.MonitorHistoryDefaultLimit
	}
	if v > service.MonitorHistoryMaxLimit {
		return service.MonitorHistoryMaxLimit
	}
	return v
}
