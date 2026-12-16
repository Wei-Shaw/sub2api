package service

import "strings"

// OpsErrorDiagnosis 是给管理员看的「一句话诊断」（2026-12-11 主人要求：
// 「现在所有的错误都需要管理员一眼看懂，且知道什么原因导致的」）。
//
// 为什么要后端算、不放到前端：同一条报错可能在多个页面出现（错误请求列表、错误详情、
// 用户自助页），判定规则只能有一份；而且规则要用到 error_message 里的上游原文，
// 放前端会因为字段裁剪而判错。
type OpsErrorDiagnosis struct {
	// Key 分类键（稳定的英文标识，前端可用于分组/筛选）。
	Key string `json:"key"`
	// Owner 责任方：client（客户）/ platform（我们）/ upstream（上游）/ unknown。
	Owner string `json:"owner"`
	// Title 分类名（中文，一句话）。
	Title string `json:"title"`
	// Cause 为什么会这样（人话，尽量点出具体机制）。
	Cause string `json:"cause"`
	// Action 该做什么（能自动化的说清楚在哪操作，不用处理的直接说不用管）。
	Action string `json:"action"`
	// Severity info / warning / critical —— 决定详情页横幅颜色。
	Severity string `json:"severity"`
}

// 责任方常量（与前端徽章配色对应）。
const (
	opsOwnerClient   = "client"
	opsOwnerPlatform = "platform"
	opsOwnerUpstream = "upstream"
	opsOwnerUnknown  = "unknown"
)

// DiagnoseOpsError 把一条错误记录翻译成「谁的问题 + 为什么 + 怎么办」。
//
// 判定顺序刻意从「最具体的原文特征」走到「最粗的类型 + 状态码」：
//  1. 先认 message 里那些一眼能对的原文（缺 model、余额不足、路由池空…）；
//  2. 再按 error_type + status_code 归类；
//  3. 都不认识就给一个诚实的「未分类」，并提示去看 error_body 原文 ——
//     宁可说不知道，也不编一个看起来合理的解释。
func DiagnoseOpsError(detail *OpsErrorLogDetail) OpsErrorDiagnosis {
	if detail == nil {
		return OpsErrorDiagnosis{Key: "unknown", Owner: opsOwnerUnknown, Title: "未知错误",
			Cause: "没有可用的错误记录。", Action: "无。", Severity: "info"}
	}
	msg := strings.ToLower(strings.TrimSpace(detail.Message))
	body := strings.ToLower(strings.TrimSpace(detail.ErrorBody))
	upstream := strings.ToLower(strings.TrimSpace(detail.UpstreamErrorMessage))
	haystack := msg + " " + body + " " + upstream
	status := detail.StatusCode
	if status == 0 && detail.UpstreamStatusCode != nil {
		status = *detail.UpstreamStatusCode
	}
	errType := strings.ToLower(strings.TrimSpace(detail.Type))

	// ==== 1. 原文特征优先（这些能直接说出「具体是什么」）====

	// 我们自己把这个请求取消了：重启/超时/客户端断开。
	if strings.Contains(haystack, "context canceled") {
		return OpsErrorDiagnosis{
			Key: "self_canceled", Owner: opsOwnerPlatform, Severity: "info",
			Title: "请求被我们自己取消",
			Cause: "请求发出去后，我们这边结束了它（常见于发版重启容器、探针一轮超时、上游迟迟不回我们自己放弃）。" +
				"上游此时没有回话，所以状态码是空的。",
			Action: "不用处理。频繁出现时看是不是刚发过版，或把「请求总超时」调大。",
		}
	}

	// 上游嫌请求体不合法（缺字段 / 多字段）。
	if strings.Contains(haystack, "请求参数不正确") || strings.Contains(haystack, "请求中存在目标接口不支持的字段") ||
		strings.Contains(haystack, "缺少必填字段") {
		return OpsErrorDiagnosis{
			Key: "upstream_bad_request", Owner: opsOwnerUpstream, Severity: "warning",
			Title: "上游拒绝了我们的请求体",
			Cause: "上游收到 JSON 后判定「缺必填字段 / 带了它不认的字段 / JSON 不完整」。" +
				"最常见的一种是我们没把模型名写进请求体（探针的「覆盖」模式以前不写 model，已于 0.2.9.96 修复）。",
			Action: "看下方「上游原始返回」里提到的具体字段；探针类的改成「合并」模式或补上 model，客户请求则检查客户端发的 body。",
		}
	}

	// 上游余额/权限问题。
	if strings.Contains(haystack, "insufficient account balance") || strings.Contains(haystack, "insufficient balance") {
		owner := opsOwnerClient
		cause := "客户账户余额不足（计费层直接拒绝）。这是正常业务响应，不是系统故障。"
		action := "不用处理；客户充值后自动恢复。"
		if strings.EqualFold(strings.TrimSpace(detail.Owner), "provider") {
			owner = opsOwnerUpstream
			cause = "上游账户余额不足，我们这边付不出钱，上游拒绝服务。"
			action = "给对应的上游账号充值，或把这类账号从调度里摘掉。"
		}
		return OpsErrorDiagnosis{Key: "insufficient_balance", Owner: owner, Severity: "info",
			Title: "余额不足", Cause: cause, Action: action}
	}

	// 上游封了我们的 key。
	if strings.Contains(haystack, "access forbidden") || strings.Contains(haystack, "please contact administrator") {
		return OpsErrorDiagnosis{
			Key: "upstream_forbidden", Owner: opsOwnerUpstream, Severity: "critical",
			Title:  "上游拒绝我们的账号访问",
			Cause:  "上游网关判定这把 key 无权访问（被封禁、套餐过期、或该模型未授权）。",
			Action: "联系上游或换一把 key；临时把该账号从调度里禁用。",
		}
	}

	// 上游池子空了 / 熔断。
	if strings.Contains(haystack, "没有活跃候选") || strings.Contains(haystack, "被熔断保护拦截") ||
		strings.Contains(haystack, "候选均请求失败") {
		return OpsErrorDiagnosis{
			Key: "upstream_pool_empty", Owner: opsOwnerUpstream, Severity: "warning",
			Title:  "上游没有可用商家（熔断/池空）",
			Cause:  "上游的「智能路由池」里候选商家全部失败或已被熔断保护挡下。供给侧的问题，不是我们发错。",
			Action: "短时不用管；持续 10 分钟以上就把该渠道权重调低或临时禁用。",
		}
	}

	// 流式中途断掉。
	if strings.Contains(haystack, "流式响应") && strings.Contains(haystack, "中途失败") {
		return OpsErrorDiagnosis{
			Key: "upstream_stream_broken", Owner: opsOwnerUpstream, Severity: "warning",
			Title:  "上游流式中途断开",
			Cause:  "流式响应开始后商家中断。流式一旦开始就无法切换商家，只能让客户端重试。",
			Action: "不用处理（客户端重试即可）；同模型一天几十次就换渠道。",
		}
	}

	// 我们没读全请求体。
	if strings.Contains(haystack, "failed to read request body") {
		return OpsErrorDiagnosis{
			Key: "client_body_read_failed", Owner: opsOwnerClient, Severity: "info",
			Title:  "客户端的请求体没传完",
			Cause:  "请求体在传输中断开（客户端超时、断网、代理截断）。我们连 body 都没读全，请求根本没发到上游。",
			Action: "不用处理。同一个 IP 反复出现就让客户检查超时设置。",
		}
	}

	// 模型不存在 / 没配置。
	if strings.Contains(haystack, "is not supported by any config") || strings.Contains(haystack, "model_not_found") ||
		(strings.Contains(haystack, "model") && strings.Contains(haystack, "not found")) {
		return OpsErrorDiagnosis{
			Key: "model_not_configured", Owner: opsOwnerClient, Severity: "info",
			Title:  "请求的模型没有配置",
			Cause:  "客户端点名的模型在平台上不存在，或者没有任何账号能提供它。",
			Action: "不用处理；想卖这个模型就在对应分组里开启，并把账号挂进去。",
		}
	}

	// 文生图接口被塞了非生图模型。
	if strings.Contains(haystack, "requires an image model") {
		return OpsErrorDiagnosis{
			Key: "wrong_model_for_image_api", Owner: opsOwnerClient, Severity: "info",
			Title:  "生图接口用了非生图模型",
			Cause:  "客户端调 `/v1/images/**` 却传了一个文本模型。",
			Action: "不用处理；让客户换成生图模型。",
		}
	}

	// 探针：2xx 但正文为空。
	if strings.Contains(haystack, "returned 2xx with empty text") {
		return OpsErrorDiagnosis{
			Key: "probe_empty_text", Owner: opsOwnerUpstream, Severity: "info",
			Title:  "探针收到 200 但正文为空",
			Cause:  "上游回了 2xx，却一个字都没写（内容可能全在 reasoning/thinking，或上游回了空 choices）。",
			Action: "观察；某模型长期如此说明它在这条渠道上不产出内容，应摘掉。",
		}
	}

	// ==== 2. 我们自己的账号池问题 ====

	if strings.Contains(haystack, "no available accounts") {
		supported := strings.Contains(haystack, "supporting model")
		title := "没有任何可用账号"
		cause := "派单时发现该分组下的账号全部不可用（被限流、被禁、余额不足）。"
		action := "查该分组的账号健康度；把异常账号禁用后补新账号。"
		if supported {
			title = "没有任何账号能提供这个模型"
			cause = "这个模型没有挂到任何可用账号上（模型没启用，或账号被渠道定价限制挡住）。"
			action = "到「分组管理」把该模型加进对应分组，并确认有账号能跑它 —— 否则客户一来就 503。"
		}
		return OpsErrorDiagnosis{Key: "no_available_account", Owner: opsOwnerPlatform, Severity: "warning",
			Title: title, Cause: cause, Action: action}
	}
	if strings.Contains(haystack, "all available accounts exhausted") {
		return OpsErrorDiagnosis{
			Key: "accounts_exhausted", Owner: opsOwnerPlatform, Severity: "warning",
			Title:  "所有账号都试过了，全失败",
			Cause:  "不是没账号，而是每个账号请求都失败（上游限流/超时/封禁）。",
			Action: "配合上游 429/502 一起看；给该分组补充账号或降低权重。",
		}
	}
	if strings.Contains(haystack, "failed to resolve composite model route") {
		return OpsErrorDiagnosis{
			Key: "composite_route_failed", Owner: opsOwnerPlatform, Severity: "error",
			Title:  "「全部分组」找不到能派单的成员",
			Cause:  "复合分组的成员分组里，没有任何一个提供该模型（模型没挂到成员，或成员都被渠道定价限制挡掉）。",
			Action: "检查该模型在成员分组里的挂载情况；临时可从具体分组直接调用。",
		}
	}

	// ==== 3. 按类型 + 状态码兜底 ====

	switch {
	case errType == "probe_failed" && strings.Contains(haystack, "timeout"):
		return OpsErrorDiagnosis{
			Key: "upstream_timeout", Owner: opsOwnerUpstream, Severity: "warning",
			Title:  "上游超时（连上了但不回响应头）",
			Cause:  "请求已发出，上游接了连接却迟迟不开始回包。同一渠道的其他模型往往正常，说明是某个模型在这条线上不可用。",
			Action: "偶发忽略；同一模型连续 3 轮以上超时就从该渠道的模型清单里摘掉。",
		}
	case status == 429:
		return OpsErrorDiagnosis{
			Key: "rate_limited", Owner: opsOwnerUpstream, Severity: "info",
			Title:  "被限流",
			Cause:  "上游（或我们自己的频率限制）判定请求太快。",
			Action: "降速/加大探测间隔即可；持续出现说明该渠道配额紧。",
		}
	case status == 402:
		return OpsErrorDiagnosis{
			Key: "upstream_payment_required", Owner: opsOwnerUpstream, Severity: "critical",
			Title:  "上游要求付费",
			Cause:  "上游账户额度耗尽。",
			Action: "充值或换上游。",
		}
	case status == 499:
		return OpsErrorDiagnosis{
			Key: "client_closed", Owner: opsOwnerClient, Severity: "info",
			Title:  "客户端主动断开",
			Cause:  "客户端在响应回来之前就关了连接（关页面、取消请求）。",
			Action: "不用处理。",
		}
	case status == 502 || status == 504:
		return OpsErrorDiagnosis{
			Key: "upstream_gateway_error", Owner: opsOwnerUpstream, Severity: "warning",
			Title:  "上游网关错误",
			Cause:  "上游 502/504：它的网关或商家侧出错（含 Cloudflare/Nginx 的错误页）。",
			Action: "不用处理（重试）；持续出现就换渠道。",
		}
	case status == 503:
		return OpsErrorDiagnosis{
			Key: "service_unavailable", Owner: opsOwnerPlatform, Severity: "warning",
			Title:  "服务暂时不可用",
			Cause:  "两种可能：① 我们刚发版重启容器（15 秒窗口内进来的请求会 503）；② 上游整体不可用。",
			Action: "看时间点是不是刚发过版；不是就查上游。",
		}
	case status >= 400 && status < 500:
		return OpsErrorDiagnosis{
			Key: "request_rejected", Owner: opsOwnerClient, Severity: "info",
			Title:  "请求被拒绝（4xx）",
			Cause:  "请求本身不合法（参数、权限、路径）。具体原因看下方上游/平台返回。",
			Action: "按返回里的提示改请求。",
		}
	case status >= 500:
		return OpsErrorDiagnosis{
			Key: "server_error", Owner: opsOwnerPlatform, Severity: "warning",
			Title:  "服务端错误（5xx）",
			Cause:  "我们或上游内部报错。",
			Action: "看 error_body 原文与日志；持续出现需排查。",
		}
	}

	// ==== 4. 认不出来就诚实说认不出来 ====
	return OpsErrorDiagnosis{
		Key: "unclassified", Owner: opsOwnerUnknown, Severity: "info",
		Title:  "未分类",
		Cause:  "这类报错还没被纳入诊断规则（新出现上游文案或新代码路径）。",
		Action: "把这条的「上游原始返回」发给我，我把它加进规则；期间可以按原始报错判断。",
	}
}
