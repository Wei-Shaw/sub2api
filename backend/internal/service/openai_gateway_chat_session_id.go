package service

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// OpenAIChatSessionIDExtraKey 是账号 extra 中的可选开关，通过 admin 账号更新 API 的 extra
// 字段设置。为 true 时，OpenAI API Key 账号的 CC 出站请求携带按 API Key 隔离的会话标识，
// 供可信的自托管上游（如 vLLM router）做会话亲和。
const OpenAIChatSessionIDExtraKey = "openai_chat_session_id"

// openAIChatSessionIDHeader 是 vLLM router 读取会话标识的请求头。
const openAIChatSessionIDHeader = "X-Session-ID"

// applyOpenAIChatSessionIDHeader 为开启 OpenAIChatSessionIDExtraKey 的账号写入会话头。
// 会话来源与 x-opencode-session 相同：客户端会话头优先，其次是协议转换前记下的
// prompt_cache_key / metadata.user_id。出站值经 isolateOpenAIUpstreamSessionID 隔离，
// 不同 API Key 的同名会话互不冲突。
func applyOpenAIChatSessionIDHeader(c *gin.Context, account *Account, headers http.Header, body []byte) {
	if account == nil || !account.IsOpenAIApiKey() || !account.getExtraBool(OpenAIChatSessionIDExtraKey) {
		return
	}
	clientSessionID := resolveOpenCodeSessionID(c, nil, false, append(openCodeInboundBodies(c), body)...)
	sessionID := isolateOpenAIUpstreamSessionID(getAPIKeyIDFromContext(c), codexAccountIdentitySource(c, account), clientSessionID)
	if sessionID != "" {
		headers.Set(openAIChatSessionIDHeader, sessionID)
	}
}
