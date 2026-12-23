package service

import (
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// opsCyberPolicyKey 在 gin context 中携带 cyber_policy 命中标记。
// 由 gateway 服务层在检测到上游 error.code=="cyber_policy" 时设置，
// handler 在 Forward 返回后读取以触发风控记录、邮件与 tokens=0 用量行。
const opsCyberPolicyKey = "ops_cyber_policy"

// errOpenAICyberPolicyForwarded 表示 cyber_policy 已按当前端点格式透传给客户端
// （error 已写出/下发）。compat 路径 ForwardAsChatCompletions / ForwardAsAnthropic 出口
// 据此丢弃 result 并返回该哨兵，使 handler 落入 tokens=0 免费用量行（对齐 /v1/responses），
// 既不计费、也不 failover、不重复写响应。
var errOpenAICyberPolicyForwarded = errors.New("openai cyber_policy forwarded to client")

// CyberPolicyMark 记录一次 cyber_policy（或同口径处置的 claude_safeguard）硬阻断/安全拒答的上游证据。
type CyberPolicyMark struct {
	Code           string // 默认 "cyber_policy"；Claude Safeguard 可为 "claude_safeguard" / "refusal"
	Action         string // 默认 ContentModerationActionCyberPolicy；Claude 为 ContentModerationActionClaudeSafeguard
	Category       string // 默认 EffectiveAction()；可带子分类如 "claude_safeguard:cyber" / "refusal:cyber"
	Provider       string // 默认 "openai"；Claude 填 account.Platform
	Message        string // 上游 error.message 或拒答说明
	Body           string // 上游 response.failed / 400 / refusal 原始响应片段（未脱敏，落库前统一脱敏）
	UpstreamStatus int    // 上游 HTTP 状态（流式/refusal=200，非流式=400）
	UpstreamInTok  int    // 上游已报 input tokens（如有）
	UpstreamOutTok int    // 上游已报 output tokens（如有）
}

// EffectiveAction 返回风控日志使用的 action（缺省回退 "cyber_policy"）。
func (m *CyberPolicyMark) EffectiveAction() string {
	if m != nil {
		if a := strings.TrimSpace(m.Action); a != "" {
			return a
		}
	}
	return ContentModerationActionCyberPolicy
}

// EffectiveCategory 返回风控日志使用的 highest_category（缺省回退 EffectiveAction）。
func (m *CyberPolicyMark) EffectiveCategory() string {
	if m != nil {
		if c := strings.TrimSpace(m.Category); c != "" {
			return c
		}
	}
	return m.EffectiveAction()
}

// EffectiveProvider 返回风控日志使用的 provider（优先 mark.Provider，其次 fallback，最后按 action 回退）。
func (m *CyberPolicyMark) EffectiveProvider(fallback string) string {
	if m != nil {
		if p := strings.TrimSpace(m.Provider); p != "" {
			return p
		}
	}
	if fb := strings.TrimSpace(fallback); fb != "" {
		return fb
	}
	if m != nil && m.EffectiveAction() == ContentModerationActionClaudeSafeguard {
		return PlatformAnthropic
	}
	return PlatformOpenAI
}

// EffectiveOpsErrorType 返回 ops_error_logs 使用的 error_type。
func (m *CyberPolicyMark) EffectiveOpsErrorType() string {
	if m.EffectiveAction() == ContentModerationActionClaudeSafeguard {
		return ContentModerationActionClaudeSafeguard
	}
	return "cyber_policy"
}

// MarkOpsCyberPolicy 记录 cyber/safeguard 标记；首个写入生效，后续忽略（同一 turn 只记一次）。
// WS 多轮场景由 handler 在每个 turn 结束后调用 ClearOpsCyberPolicy 重置。
func MarkOpsCyberPolicy(c *gin.Context, mark CyberPolicyMark) {
	if c == nil {
		return
	}
	if GetOpsCyberPolicy(c) != nil {
		return
	}
	if strings.TrimSpace(mark.Code) == "" {
		mark.Code = "cyber_policy"
	} else {
		mark.Code = strings.TrimSpace(mark.Code)
	}
	mark.Action = strings.TrimSpace(mark.Action)
	mark.Category = strings.TrimSpace(mark.Category)
	mark.Provider = strings.TrimSpace(mark.Provider)
	mark.Message = strings.TrimSpace(mark.Message)
	mark.Body = strings.TrimSpace(mark.Body)
	c.Set(opsCyberPolicyKey, &mark)
}

// UpdateOpsCyberPolicyUsage 在流式结束合并出完整 usage 后回填已标记事件的 token 数。
func UpdateOpsCyberPolicyUsage(c *gin.Context, inTok, outTok int) {
	mark := GetOpsCyberPolicy(c)
	if mark == nil {
		return
	}
	if inTok > mark.UpstreamInTok {
		mark.UpstreamInTok = inTok
	}
	if outTok > mark.UpstreamOutTok {
		mark.UpstreamOutTok = outTok
	}
}

// GetOpsCyberPolicy 返回 cyber 标记，未命中（或已被 Clear）返回 nil。
func GetOpsCyberPolicy(c *gin.Context) *CyberPolicyMark {
	if c == nil {
		return nil
	}
	if v, ok := c.Get(opsCyberPolicyKey); ok {
		if m, ok := v.(*CyberPolicyMark); ok && m != nil {
			return m
		}
	}
	return nil
}

// ClearOpsCyberPolicy 清除 cyber 标记（typed-nil 覆盖；gin context 无并发安全的
// 删除原语，Set 走内部锁，与异步 GetOpsCyberPolicy 不构成 data race）。
// 仅 WS 多轮路径在 turn 收尾调用；HTTP 单请求路径不调用（context 随请求销毁，
// 且中间件 shouldSkipOpsErrorLogForCyber 依赖标记防双写）。
// WS 路径 clear 发生在中间件收尾之前，连接响应状态为 101，不触发中间件 status>=400
// 落库分支，故无双写/漏写。
func ClearOpsCyberPolicy(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(opsCyberPolicyKey, (*CyberPolicyMark)(nil))
}

// detectOpenAICyberPolicy 精确识别 cyber_policy（对齐 codex api_bridge.rs:145 /
// sse/responses.rs:529）。命中返回 (true, "cyber_policy", message)。
func detectOpenAICyberPolicy(payload []byte) (bool, string, string) {
	code := gjson.GetBytes(payload, "error.code").String()
	if code == "" {
		code = gjson.GetBytes(payload, "response.error.code").String()
	}
	if !strings.EqualFold(strings.TrimSpace(code), "cyber_policy") {
		return false, "", ""
	}
	msg := gjson.GetBytes(payload, "error.message").String()
	if msg == "" {
		msg = gjson.GetBytes(payload, "response.error.message").String()
	}
	return true, "cyber_policy", strings.TrimSpace(msg)
}

func markOpenAICyberPolicyEvent(c *gin.Context, payload []byte, upstreamStatus int, usage *OpenAIUsage) bool {
	hit, code, message := detectOpenAICyberPolicy(payload)
	if !hit {
		return false
	}
	mark := CyberPolicyMark{
		Code:           code,
		Message:        message,
		Body:           truncateString(string(payload), 4096),
		UpstreamStatus: upstreamStatus,
	}
	if usage != nil {
		mark.UpstreamInTok = usage.InputTokens
		mark.UpstreamOutTok = usage.OutputTokens
	}
	MarkOpsCyberPolicy(c, mark)
	return true
}
