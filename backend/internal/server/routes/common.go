package routes

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// RegisterCommonRoutes 注册通用路由（健康检查、状态等）
func RegisterCommonRoutes(r *gin.Engine) {
	// 健康检查
	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	// Claude Code 遥测日志（忽略，直接返回200）。
	// 真实 CLI（ANTHROPIC_BASE_URL 指向网关）会打到这里；2.1.332 起走 v2 路径。
	r.POST("/api/event_logging/batch", serveEmptyJSON)
	r.POST("/api/event_logging/v2/batch", serveEmptyJSON)

	registerClaudeCodeProbeRoutes(r)
	registerClaudeNewMainAPIRoutes(r)

	// Setup status endpoint (always returns needs_setup: false in normal mode)
	// This is used by the frontend to detect when the service has restarted after setup
	r.GET("/setup/status", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"code": 0,
			"data": gin.H{
				"needs_setup": false,
				"step":        "completed",
			},
		})
	})
}

// serveEmptyJSON 返回 200 + `{}`。形状宁缺勿错：空对象是官方语义里的
// "无配置/无策略" 合法形态，不触发 CLI 端 enforced/shadow 等判定分支，
// 也不与任何字段级指纹冲突。
func serveEmptyJSON(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{})
}

// registerClaudeCodeProbeRoutes 接住真实 CLI 的启动探测面（2.1.332 基线
// conn0–conn4 七端点，官方同样对 404 容忍，这里以空成功形态回复消除噪声）。
// 与网关业务路由（/v1/*、/api/v1/*）命名空间无冲突。
func registerClaudeCodeProbeRoutes(r *gin.Engine) {
	r.HEAD("/api/hello", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/api/hello", serveEmptyJSON)
	for _, path := range []string{
		"/api/claude_code/settings",
		"/api/claude_code_penguin_mode",
		"/api/claude_code/policy_limits",
		"/api/claude_cli/bootstrap",
		"/api/directory/server-urls",
		"/api/directory/server-ids",
		"/api/claude_code/organizations/metrics_enabled",
	} {
		r.GET(path, serveEmptyJSON)
	}
}

// registerClaudeNewMainAPIRoutes 接住 2.1.341 在 /v1/messages 命名空间下新增的
// 两个端点。网关对 /v1/messages 是精确注册（routes/gateway.go），这两条不接住
// 就是 404；官方同样对 404 容忍，这里以空成功形态消除噪声。
//
//   - POST /v1/messages/evaluate_safeguards   —— 安全评估，配套
//     evaluate-safeguards-2026-11-21 beta（同段常量 program_use_case_stamps_v1、
//     task_budgets）；空对象 = "无需评估"，不伪造 verdict。
//   - POST /v1/messages/threads/{id}/messages —— 会话线程消息，配套
//     x-cc-compaction-request / x-claude-code-compaction 头。
//
// 注意：这两条只做空成功，不代理上游。真实语义（评估结果、线程消息落库）
// 待运行时触达后再按需实现真代理。
func registerClaudeNewMainAPIRoutes(r *gin.Engine) {
	r.POST("/v1/messages/evaluate_safeguards", serveEmptyJSON)
	r.POST("/v1/messages/threads/:thread_id/messages", serveEmptyJSON)
}
