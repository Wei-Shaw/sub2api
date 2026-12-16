package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 真实 Claude Code CLI 以 ANTHROPIC_BASE_URL 指向网关时,启动探测面与遥测面
// 会直接打到网关(与 2.1.332 抓包基线一致)。这些路径必须被接住(空 200),
// 否则 CLI 侧每会话产生 404 噪声。形状采用"空对象"——宁缺勿错:不伪造
// settings/policy 字段,空对象是合法的"无配置"形态,不触发 enforced/shadow 分支。
func TestClaudeTelemetryAndProbeRoutesServedEmpty(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterCommonRoutes(router)

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/event_logging/batch"},
		{http.MethodPost, "/api/event_logging/v2/batch"},
		{http.MethodHead, "/api/hello"},
		{http.MethodGet, "/api/hello"},
		{http.MethodGet, "/api/claude_code/settings"},
		{http.MethodGet, "/api/claude_code_penguin_mode"},
		{http.MethodGet, "/api/claude_code/policy_limits"},
		{http.MethodGet, "/api/claude_cli/bootstrap"},
		{http.MethodGet, "/api/directory/server-urls"},
		// 2.1.341 新增:MCP 目录 listing id 下载,与 server-urls 同族同处置
		// (docs/superpowers/plans/2026-12-11-claude-cli-2.1.341-routes-triage.md §B)。
		{http.MethodGet, "/api/directory/server-ids"},
		{http.MethodGet, "/api/claude_code/organizations/metrics_enabled"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(tc.method, tc.path, nil)
			router.ServeHTTP(recorder, request)
			require.Equal(t, http.StatusOK, recorder.Code)
			if tc.method != http.MethodHead {
				require.JSONEq(t, "{}", recorder.Body.String())
			}
		})
	}
}

// 2.1.341 在 /v1/messages 命名空间下新增两个端点(字符串池 + 同段常量确证):
//   POST /v1/messages/evaluate_safeguards      —— 安全评估,配套 evaluate-safeguards-2026-11-21 beta
//   POST /v1/messages/threads/{id}/messages    —— 会话线程消息,配套 x-cc-compaction-request 头
// 网关对 /v1/messages 是精确注册,这两条不接住就是 404。空对象形态同既有探测面。
func TestClaudeNewMainAPIEndpointsServedEmpty(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterCommonRoutes(router)

	cases := []string{
		"/v1/messages/evaluate_safeguards",
		"/v1/messages/threads/thread_abc123/messages",
	}
	for _, path := range cases {
		t.Run(path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, path, nil)
			router.ServeHTTP(recorder, request)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.JSONEq(t, "{}", recorder.Body.String())
		})
	}
}
