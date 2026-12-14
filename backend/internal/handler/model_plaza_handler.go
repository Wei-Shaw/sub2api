package handler

import (
	"log/slog"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// ModelPlazaHandler 处理「模型广场」查询。
//
// 广场路由挂 OptionalJWT 中间件：匿名可访问（除非 require_auth 开启），带 token 则
// 识别用户。可见性规则（橱窗语义，与「可用渠道」的可绑定语义不同）：
//   - 匿名：仅非专属分组（订阅型照常展示）；
//   - 登录：非专属分组 + user_allowed_groups 授权或持有有效订阅的专属分组；
//     若该用户开启了公开分组限制，则公开分组同样需要落在授权集合内。
type ModelPlazaHandler struct {
	plazaService   *service.ModelPlazaService
	apiKeyService  *service.APIKeyService
	settingService *service.SettingService
}

// NewModelPlazaHandler 创建模型广场 handler。
func NewModelPlazaHandler(
	plazaService *service.ModelPlazaService,
	apiKeyService *service.APIKeyService,
	settingService *service.SettingService,
) *ModelPlazaHandler {
	return &ModelPlazaHandler{
		plazaService:   plazaService,
		apiKeyService:  apiKeyService,
		settingService: settingService,
	}
}

// modelPlazaOfficialPricing 官方参考价（USD per token，与计费目录同源）。
type modelPlazaOfficialPricing struct {
	InputPrice         *float64 `json:"input_price"`
	OutputPrice        *float64 `json:"output_price"`
	CacheWritePrice    *float64 `json:"cache_write_price"`
	CacheWrite1hPrice  *float64 `json:"cache_write_1h_price,omitempty"`
	CacheWrite12hPrice *float64 `json:"cache_write_12h_price,omitempty"`
	CacheReadPrice     *float64 `json:"cache_read_price"`
	// Intervals 官方长上下文阶梯，仅多档模型给出。
	Intervals []userPricingIntervalDTO `json:"intervals,omitempty"`
}

// modelPlazaTimePricingPeriod 分时倍率时段（配置时区当天 [start, end)）。
type modelPlazaTimePricingPeriod struct {
	StartTime  string  `json:"start_time"`
	EndTime    string  `json:"end_time"`
	Multiplier float64 `json:"multiplier"`
}

// modelPlazaTimePricing 计费会生效的分时倍率（仅倍率 ≠ 1 的时段）。
// WeekdaysOnly 为 true 时时段仅周一至周五生效，周末整天按标准价计费。
type modelPlazaTimePricing struct {
	Timezone     string                        `json:"timezone"`
	WeekdaysOnly bool                          `json:"weekdays_only,omitempty"`
	Periods      []modelPlazaTimePricingPeriod `json:"periods"`
}

// modelPlazaSupportingGroup 「支持该模型的分组」清单里的一项（白名单字段）。
//
// 只给名字、倍率和是不是月卡：卡片上那一行胶囊要回答的是「用哪个分组能跑、大概什么价」，
// 分组的描述、上限、逐模型倍率这些细节在「我的分组」页里看，这里不摊开。
type modelPlazaSupportingGroup struct {
	// ID 分组 id（前端去重 / 列表 key 用）。
	ID int64 `json:"id"`
	// Name 分组名，例如「月卡-引流-$10」。
	Name string `json:"name"`
	// RateMultiplier 分组统一倍率（已按升序排好，前端照顺序画即可）。
	RateMultiplier float64 `json:"rate_multiplier"`
	// Subscription 是不是订阅型（月卡）：要先买卡再换 Key，前端据此标一下。
	Subscription bool `json:"subscription"`
}

// modelPlazaModel 广场模型条目：实收口径展示定价（白名单形态）+ 官方参考价。
type modelPlazaModel struct {
	Name     string                     `json:"name"`
	Platform string                     `json:"platform"`
	Pricing  *userSupportedModelPricing `json:"pricing"`
	// RateMultiplier 该模型对当前访问者的生效倍率（用户专属 > 分组逐模型 > 分组统一），
	// 与记账链路同源；前端按行展示并据此算实付，不再一律使用分组统一倍率。
	RateMultiplier  float64                    `json:"rate_multiplier"`
	OfficialPricing *modelPlazaOfficialPricing `json:"official_pricing"`
	// LongContextBasis 多档时的计价基准："whole_request"（整单按档）| "marginal"（仅超出部分）。
	LongContextBasis string `json:"long_context_basis,omitempty"`
	// TimePricing 分时倍率时段，落在时段内的请求整单乘倍率；无分时省略。
	TimePricing *modelPlazaTimePricing `json:"time_pricing,omitempty"`
	// ChannelHealth 渠道健康条（价格上方那一行）。开关 model_plaza_channel_health_enabled
	// 关着时整个字段不出现，前端「有就画、没有就不画」即可。
	ChannelHealth *modelPlazaChannelHealth `json:"channel_health,omitempty"`
	// SupportingGroups 支持该模型的分组（挂渠道的 + 没挂渠道但绑了同平台账号的月卡各档
	// + 「全部分组」），按倍率升序。一个都算不出来时**整个字段省略**（omitempty），
	// 前端「有就画、没有就不画」，不用去判 null 和空数组两种情形。
	SupportingGroups []modelPlazaSupportingGroup `json:"supporting_groups,omitempty"`
}

// modelPlazaChannelHealth 广场模型上的渠道健康（白名单字段，只给用户看这几项）。
//
// 为什么 SuccessRate / SampleCount / CheckedAt 用指针：查不到监控时要输出 null
// （前端显示灰色「—」），不能输出 0 —— 0 会被读成「成功率 0，全坏」。
// Upstream 只给主机名（例如 api.anthropic.com），不带路径、不带 query、不碰 key。
type modelPlazaChannelHealth struct {
	// State 健康档位：healthy（绿）| warning（黄）| critical（红）| unknown（灰）。
	State string `json:"state"`
	// SuccessRate 近 7 天成功率，0~100，一位小数；没样本为 null。
	SuccessRate *float64 `json:"success_rate"`
	// SampleCount 近 7 天探测次数；没样本为 0。
	SampleCount int `json:"sample_count"`
	// CheckedAt 最近一次探测时间（RFC3339）；没样本为 null。
	CheckedAt *string `json:"checked_at"`
	// ChannelName 这条数据来自哪条渠道监控。
	ChannelName string `json:"channel_name"`
	// Upstream 上游站点域名；拿不到为空串。
	Upstream string `json:"upstream"`
	// Probes 最近若干次真实探测的状态序列，最旧 → 最新（前端左旧右新）。
	// 取值原样透出 channel_monitor_histories.status：operational | degraded | failed | error。
	// **不加 omitempty**：一条历史都没有时必须是空数组 []，不能是 null、更不能整个字段消失 ——
	// 前端只写一句 probes.length 就能决定画不画脉冲条，不用再判 null。
	Probes []string `json:"probes"`
}

// modelPlazaGroup 广场分组条目（白名单字段）。
type modelPlazaGroup struct {
	ID                 int64    `json:"id"`
	Name               string   `json:"name"`
	Description        string   `json:"description"`
	Platform           string   `json:"platform"`
	SubscriptionType   string   `json:"subscription_type"`
	RateMultiplier     float64  `json:"rate_multiplier"`
	UserRateMultiplier *float64 `json:"user_rate_multiplier,omitempty"`
	PeakRateEnabled    bool     `json:"peak_rate_enabled"`
	PeakStart          string   `json:"peak_start"`
	PeakEnd            string   `json:"peak_end"`
	PeakRateMultiplier float64  `json:"peak_rate_multiplier"`
	IsExclusive        bool     `json:"is_exclusive"`
	// 生图独立倍率：为 true 时图片计费模型的实付倍率取 ImageRateMultiplier，
	// 不取分组/用户专属倍率。
	ImageRateIndependent bool    `json:"image_rate_independent"`
	ImageRateMultiplier  float64 `json:"image_rate_multiplier"`
	VideoRateIndependent bool    `json:"video_rate_independent"`
	VideoRateMultiplier  float64 `json:"video_rate_multiplier"`
	// 分组是否启用长上下文阶梯计费；关闭时模型实付列只展示最低档/基础价。
	LongContextPricingEnabled bool              `json:"long_context_pricing_enabled"`
	Models                    []modelPlazaModel `json:"models"`
}

// modelPlazaResponse 广场页响应。
type modelPlazaResponse struct {
	Description string            `json:"description"`
	Groups      []modelPlazaGroup `json:"groups"`
}

// Get 返回模型广场数据。
// GET /api/v1/model-plaza
func (h *ModelPlazaHandler) Get(c *gin.Context) {
	if h.settingService == nil {
		response.NotFound(c, "Model plaza is not enabled")
		return
	}
	rt := h.settingService.GetModelPlazaRuntime(c.Request.Context())
	if !rt.Enabled {
		response.NotFound(c, "Model plaza is not enabled")
		return
	}

	subject, authed := middleware.GetAuthSubjectFromContext(c)
	if rt.RequireAuth && !authed {
		response.Unauthorized(c, "Authentication required")
		return
	}

	groups, err := h.plazaService.ListGroups(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	// allowedGroups == nil 表示匿名；登录用户恒为非 nil（可能为空集合）。
	var allowedGroups map[int64]struct{}
	var restrictPublicGroups bool
	var userRates map[int64]float64
	if authed {
		allowedGroups, restrictPublicGroups, err = h.apiKeyService.GetUserGroupVisibility(c.Request.Context(), subject.UserID)
		if err != nil {
			// 可见性数据拿不到时不能静默降级成匿名视图（会错漏专属分组），直接报错。
			response.ErrorFrom(c, err)
			return
		}
		userRates, err = h.apiKeyService.GetUserGroupRates(c.Request.Context(), subject.UserID)
		if err != nil {
			// 专属倍率仅是展示增强，失败降级为分组默认倍率。
			slog.Warn("model_plaza_user_rates_failed", "error", err, "user_id", subject.UserID)
			userRates = nil
		}
	}

	visible := filterPlazaVisibleGroups(groups, allowedGroups, restrictPublicGroups)

	// 广场可匿名访问，分组文案随请求语言变化，提示中间缓存按语言区分。
	// 追加而非覆盖：CORS 中间件已为具体来源写入 Vary: Origin。
	c.Writer.Header().Add("Vary", "Accept-Language")
	out := toLocalizedModelPlazaGroups(visible, userRates, c.GetHeader("Accept-Language"))
	response.Success(c, modelPlazaResponse{
		Description: rt.Description,
		Groups:      out,
	})
}

// filterPlazaVisibleGroups 按登录态裁剪分组可见性。
// allowedGroups == nil 表示匿名（仅非专属）；非 nil 包含普通授权及有效订阅分组。
// restrictPublicGroups 为 true 时，公开分组也必须落在 allowedGroups 内，否则用户会
// 在广场看到自己实际绑定不了的分组。
func filterPlazaVisibleGroups(
	groups []service.PlazaGroup,
	allowedGroups map[int64]struct{},
	restrictPublicGroups bool,
) []service.PlazaGroup {
	visible := make([]service.PlazaGroup, 0, len(groups))
	for _, g := range groups {
		if g.IsExclusive || (restrictPublicGroups && allowedGroups != nil) {
			if allowedGroups == nil {
				continue
			}
			if _, ok := allowedGroups[g.ID]; !ok {
				continue
			}
		}
		visible = append(visible, g)
	}
	return visible
}

// toLocalizedModelPlazaGroups 转换可见分组，并把名称与描述换成请求首选语言的版本。
func toLocalizedModelPlazaGroups(visible []service.PlazaGroup, userRates map[int64]float64, acceptLanguage string) []modelPlazaGroup {
	out := make([]modelPlazaGroup, 0, len(visible))
	for i := range visible {
		group := toModelPlazaGroupDTO(&visible[i], userRates)
		group.Name, group.Description = visible[i].I18n.Localize(acceptLanguage, group.Name, group.Description)
		out = append(out, group)
	}
	return out
}

// toModelPlazaGroupDTO 将 service 层广场分组映射为白名单 DTO,并合并用户专属倍率。
func toModelPlazaGroupDTO(g *service.PlazaGroup, userRates map[int64]float64) modelPlazaGroup {
	// 用户专属倍率优先于分组「逐模型倍率/统一倍率」（与记账 chain 一致）；没有专属时
	// 直接用 service 层按 EffectiveRateMultiplier 算好的行倍率。
	userRate, hasUserRate := userRates[g.ID]
	models := make([]modelPlazaModel, 0, len(g.Models))
	for i := range g.Models {
		m := &g.Models[i]
		rate := m.RateMultiplier
		if hasUserRate {
			rate = userRate
		}
		models = append(models, modelPlazaModel{
			Name:             m.Name,
			Platform:         m.Platform,
			Pricing:          toUserPricing(m.Pricing),
			RateMultiplier:   rate,
			OfficialPricing:  toModelPlazaOfficialPricing(m.OfficialPricing),
			LongContextBasis: string(m.LongContextBasis),
			TimePricing:      toModelPlazaTimePricing(m.TimePricing),
			ChannelHealth:    toModelPlazaChannelHealth(m.ChannelHealth),
			SupportingGroups: toModelPlazaSupportingGroups(m.SupportingGroups),
		})
	}
	dto := modelPlazaGroup{
		ID:                        g.ID,
		Name:                      g.Name,
		Description:               g.Description,
		Platform:                  g.Platform,
		SubscriptionType:          g.SubscriptionType,
		RateMultiplier:            g.RateMultiplier,
		PeakRateEnabled:           g.PeakRateEnabled,
		PeakStart:                 g.PeakStart,
		PeakEnd:                   g.PeakEnd,
		PeakRateMultiplier:        g.PeakRateMultiplier,
		IsExclusive:               g.IsExclusive,
		ImageRateIndependent:      g.ImageRateIndependent,
		ImageRateMultiplier:       g.ImageRateMultiplier,
		VideoRateIndependent:      g.VideoRateIndependent,
		VideoRateMultiplier:       g.VideoRateMultiplier,
		LongContextPricingEnabled: g.LongContextPricingEnabled,
		Models:                    models,
	}
	if hasUserRate {
		rate := userRate
		dto.UserRateMultiplier = &rate
	}
	return dto
}

// toModelPlazaSupportingGroups 转换「支持该模型的分组」清单。
//
// 空清单返回 nil：DTO 上带 omitempty，nil（和空切片一样）会让整个字段不出现 ——
// 前端只写一句 if (model.supporting_groups) 就够了，不用同时判 null 和空数组。
func toModelPlazaSupportingGroups(refs []service.PlazaSupportingGroupRef) []modelPlazaSupportingGroup {
	if len(refs) == 0 {
		return nil
	}
	out := make([]modelPlazaSupportingGroup, 0, len(refs))
	for _, ref := range refs {
		out = append(out, modelPlazaSupportingGroup{
			ID:             ref.ID,
			Name:           ref.Name,
			RateMultiplier: ref.RateMultiplier,
			Subscription:   ref.Subscription,
		})
	}
	return out
}

// toModelPlazaChannelHealth 转换渠道健康；nil 透传（JSON 里整个字段省略）。
//
// 时间统一转成 UTC 的 RFC3339 字符串，前端自己按浏览器时区显示；
// 不在后端拼成本地时间字符串，省得服务器时区和用户时区不一样时对不上。
func toModelPlazaChannelHealth(h *service.PlazaChannelHealth) *modelPlazaChannelHealth {
	if h == nil {
		return nil
	}
	out := &modelPlazaChannelHealth{
		State:       h.State,
		SuccessRate: h.SuccessRate,
		SampleCount: h.SampleCount,
		ChannelName: h.ChannelName,
		Upstream:    h.Upstream,
	}
	// service 层保证 Probes 永不为 nil（没历史就是空切片）。这里仍然兜一道底：
	// DTO 是直接序列化出去的，万一日后被别人从别的路径构造出 nil，输出就会变成 null。
	out.Probes = h.Probes
	if out.Probes == nil {
		out.Probes = []string{}
	}
	if h.CheckedAt != nil {
		checkedAt := h.CheckedAt.UTC().Format(time.RFC3339)
		out.CheckedAt = &checkedAt
	}
	return out
}

// toModelPlazaTimePricing 转换分时倍率；nil 透传（JSON 省略）。
func toModelPlazaTimePricing(p *service.TimePricingSchedule) *modelPlazaTimePricing {
	if p == nil || len(p.Periods) == 0 {
		return nil
	}
	periods := make([]modelPlazaTimePricingPeriod, 0, len(p.Periods))
	for _, period := range p.Periods {
		periods = append(periods, modelPlazaTimePricingPeriod{
			StartTime:  period.StartTime,
			EndTime:    period.EndTime,
			Multiplier: period.Multiplier,
		})
	}
	return &modelPlazaTimePricing{Timezone: p.Timezone, WeekdaysOnly: p.WeekdaysOnly, Periods: periods}
}

// toModelPlazaOfficialPricing 转换官方参考价；nil 透传（前端显示 "-"）。
func toModelPlazaOfficialPricing(p *service.PlazaOfficialPricing) *modelPlazaOfficialPricing {
	if p == nil {
		return nil
	}
	return &modelPlazaOfficialPricing{
		InputPrice:         p.InputPrice,
		OutputPrice:        p.OutputPrice,
		CacheWritePrice:    p.CacheWritePrice,
		CacheWrite1hPrice:  p.CacheWrite1hPrice,
		CacheWrite12hPrice: p.CacheWrite12hPrice,
		CacheReadPrice:     p.CacheReadPrice,
		Intervals:          toUserPricingIntervals(p.Intervals),
	}
}
