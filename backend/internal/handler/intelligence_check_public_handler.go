package handler

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// 公开作品墙的返回上限与安全头。
const (
	// publicIntelligenceCheckMaxCards 单页最多返回多少条记录，避免超大站点一次拉全量。
	publicIntelligenceCheckMaxCards = 200
	// publicIntelligenceCheckRankLimit 计算「账号序号」时最多认多少个账号。
	// 序号只用来让用户区分「不同的账号」，正常站点的账号数远小于这个值。
	publicIntelligenceCheckRankLimit = 1000
	publicIntelligenceCheckCSP       = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; script-src 'none'"
)

// IntelligenceCheckPublicHandler 是智力检测的**用户侧只读脱敏**接口。
//
// 与 admin 侧的关键差别：这里从不返回 account_id、账号名与上游标识（UpstreamModel）。
// 卡片只带一个按账号固定的展示序号，作品通过 run id 单独取回，因此普通用户
// 看得到「有几个账号在跑、哪天跑得怎么样」，看不出这些账号是谁、接的哪家上游。
//
// 例外：模型名（ModelID）与智力等级（ReasoningEffort）对用户可见。作品墙的意义
// 本就是「哪个模型、用什么智力等级，答得怎么样」，把这两项藏起来这面墙就没有信息量了。
type IntelligenceCheckPublicHandler struct {
	checkService *service.IntelligenceCheckService
}

// NewIntelligenceCheckPublicHandler 构造用户侧只读 handler。
func NewIntelligenceCheckPublicHandler(checkService *service.IntelligenceCheckService) *IntelligenceCheckPublicHandler {
	return &IntelligenceCheckPublicHandler{checkService: checkService}
}

// publicIntelligenceCheckCard 是脱敏后的作品墙卡片。
type publicIntelligenceCheckCard struct {
	// ID 是这条跑测记录的主键。对用户不敏感（作品地址里本来就带它），
	// 前端用它做列表键与缩略图缓存键 —— 没有它时，同一天多条「执行失败」的卡片
	// 会共用同一个键，重新渲染时串位。
	ID          int64  `json:"id"`
	Index       int    `json:"index"`
	Status      string `json:"status"`
	Verdict     string `json:"verdict"`
	LatencyMs   int64  `json:"latency_ms"`
	ErrorCode   string `json:"error_code,omitempty"`
	HasArtifact bool   `json:"has_artifact"`
	ArtifactURL string `json:"artifact_url,omitempty"`
	CreatedAt   string `json:"created_at"`
	// ModelID 是本次跑测实际请求的模型名（如 glm-5.3-flashx）。
	// 用 omitempty：极少数记录在跑测前就失败（没走到选模型那一步），此时整行不渲染，
	// 前端也不该编一个「未记录模型」出来。
	ModelID string `json:"model_id,omitempty"`
	// ReasoningEffort 是本次跑测使用的智力等级（如 low / medium / high / xhigh / max）。
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// ListPublicRuns 返回脱敏后的跑测记录，支持 since / page / page_size。
//
// 2026-12-01 主人要求：用户端作品墙要跟管理端一样**按天**展示，
// 也就是「左侧时间、右侧该天的真实结果」。原来这里是「每个账号只回最新一条」，
// 结果墙上是不同日期的记录混在一起 —— 那正是主人说的「拿别的结果去堆砌」。
// 现在改成按时间窗口翻页取**该窗口内的全部记录**，由前端按本地自然日分格。
//
// 序号（index）仍然是唯一的身份线索：它按账号固定（见 accountRanks），
// 同一个账号在今天与昨天的卡片上序号相同，用户才能看出「这是同一台账号的两天」。
func (h *IntelligenceCheckPublicHandler) ListPublicRuns(c *gin.Context) {
	if h == nil || h.checkService == nil {
		response.Success(c, gin.H{"items": []publicIntelligenceCheckCard{}, "total": 0})
		return
	}

	page, pageSize := response.ParsePagination(c)
	if pageSize > publicIntelligenceCheckMaxCards {
		pageSize = publicIntelligenceCheckMaxCards
	}

	ctx := c.Request.Context()
	filter := service.IntelligenceCheckRunFilter{
		Limit:  pageSize,
		Offset: (page - 1) * pageSize,
		// 用户端结果墙**不展示执行失败的记录**（2026-12-10 主人：
		// 「智力检测模块失败的不在用户端显示，可以在管理员端显示」）。
		// 为什么在 SQL 里排除、不靠前端过滤：前端过滤只是「不画」，
		// 谁把浏览器 devtools 一开照样能从接口里拿到；这里排除掉才是真的不对外。
		// 管理员端走 /admin/intelligence-check/runs，不带这个字段 —— 失败记录照旧全量可见。
		ExcludeStatuses: []string{
			service.IntelligenceCheckStatusFailed,
			service.IntelligenceCheckStatusCancelled,
			service.IntelligenceCheckStatusInterrupted,
		},
		// 只放**真有作品**的记录上公众墙（2026-12-11 主人：待评审但没出土的也不能给用户看）。
		// 管理员端不带这个条件，失败/无作品的记录照旧全量可见。
		OnlyWithArtifact: true,
	}
	// since 与 admin 侧同义：只看这个时间点之后创建的记录。
	// 解析失败必须报 400 —— 静默忽略会让用户端悄悄拿到窗口外的历史记录。
	if raw := strings.TrimSpace(c.Query("since")); raw != "" {
		since, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			response.BadRequest(c, "invalid since, expected RFC3339 time such as 2026-11-19T00:00:00Z")
			return
		}
		filter.Since = &since
	}

	runs, total, err := h.checkService.ListRuns(ctx, filter)
	if err != nil {
		response.InternalError(c, err.Error())
		return
	}

	ranks, err := h.accountRanks(ctx)
	if err != nil {
		response.InternalError(c, err.Error())
		return
	}

	items := make([]publicIntelligenceCheckCard, 0, len(runs))
	for _, run := range runs {
		if run == nil {
			continue
		}
		card := publicIntelligenceCheckCard{
			ID: run.ID,
			// 序号不认识这个账号时给 0，前端据此只显示模型信息，不编一个假序号。
			Index:       ranks[run.AccountID],
			Status:      run.Status,
			Verdict:     run.Verdict,
			LatencyMs:   run.LatencyMs,
			ErrorCode:   run.ErrorCode,
			HasArtifact: run.HasHTML,
			CreatedAt:   run.CreatedAt.Format(time.RFC3339),
			// 模型名与智力等级照实带出：它们不泄露账号身份，却是这面墙的看点。
			ModelID:         strings.TrimSpace(run.ModelID),
			ReasoningEffort: strings.TrimSpace(run.ReasoningEffort),
		}
		if run.HasHTML {
			card.ArtifactURL = "/api/v1/intelligence-check/runs/" + strconv.FormatInt(run.ID, 10) + "/artifact"
		}
		items = append(items, card)
	}

	response.Paginated(c, items, total, page, pageSize)
}

// accountRanks 给每个账号一个**跨天稳定**的展示序号（从 1 开始）。
//
// 为什么不能让前端自己数：公开接口刻意不带 account_id，前端无法判断两条记录是不是
// 同一个账号。序号必须由服务端按账号算好，否则「账号 3」今天指一台、明天指另一台，
// 用户看到的就是假的对应关系。
//
// 排序沿用作品墙用了一年的那套（每个账号最近一条记录，按 account_id 升序），
// 所以老用户看到的「账号 1..9」编号不会变。只回序号，不回 account_id。
func (h *IntelligenceCheckPublicHandler) accountRanks(ctx context.Context) (map[int64]int, error) {
	latest, err := h.checkService.ListLatestPerAccount(ctx, publicIntelligenceCheckRankLimit)
	if err != nil {
		return nil, err
	}
	ranks := make(map[int64]int, len(latest))
	for _, run := range latest {
		if run == nil {
			continue
		}
		if _, seen := ranks[run.AccountID]; seen {
			continue
		}
		ranks[run.AccountID] = len(ranks) + 1
	}
	return ranks, nil
}

// GetPublicArtifact 返回作品原文，供前端以 srcdoc 方式在沙箱 iframe 中预览。
func (h *IntelligenceCheckPublicHandler) GetPublicArtifact(c *gin.Context) {
	if h == nil || h.checkService == nil {
		response.NotFound(c, "artifact not found")
		return
	}

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		response.BadRequest(c, "invalid run id")
		return
	}

	artifact, err := h.checkService.GetArtifact(c.Request.Context(), runID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			response.NotFound(c, "artifact not found")
			return
		}
		response.InternalError(c, err.Error())
		return
	}

	// 与 admin 侧同一条安全策略：即便有人直接打开这个 URL，脚本也不会执行。
	// 前端预览走 sandbox iframe + srcdoc，动画在那个隔离环境里跑。
	c.Header("Content-Security-Policy", publicIntelligenceCheckCSP)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(artifact.HTMLText))
}
