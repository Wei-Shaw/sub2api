package service

import (
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/gin-gonic/gin"
)

// Anthropic API Key 自动透传：客户端请求头按“禁止列表”转发。
//
// 透传模式的目标是让上游看到与客户端直连时相同的请求。白名单只能覆盖已知
// 的头，Claude Code 每个版本都会新增 x-claude-code-* 等请求头（请求分类、
// prompt id、工具耗时等），白名单会把它们静默丢掉。这里改为默认转发，只剔除
// 以下几类：
//   - 入站凭证、Cookie、CSRF 与 WebSocket 握手头（凭证由账号替换）；
//   - hop-by-hop 头，以及 Connection 头点名的字段；
//   - 暴露终端用户 IP 或代理链的头，包括部署配置的自定义客户端 IP 头；
//   - 部署层、sub2api 自身以及其他协议使用的内部 / 身份 / 会话头；
//   - 针对原始 body 计算的摘要与签名（网关可能改写 body）。
//
// 账号级 header_overrides 随后应用于允许覆写的头。

var anthropicPassthroughDeniedHeaders = map[string]bool{
	// 入站凭证（之后由账号凭证注入）
	"authorization":  true,
	"x-api-key":      true,
	"x-goog-api-key": true,
	"cookie":         true,
	"cookie2":        true,
	"x-csrf-token":   true,

	// hop-by-hop / 由 HTTP 客户端自行生成
	"connection":          true,
	"keep-alive":          true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"proxy-connection":    true,
	"te":                  true,
	"trailer":             true,
	"transfer-encoding":   true,
	"upgrade":             true,
	"host":                true,
	"content-length":      true,

	// 终端用户 IP 与代理链
	"forwarded":           true,
	"via":                 true,
	"x-real-ip":           true,
	"true-client-ip":      true,
	"x-client-ip":         true,
	"x-cluster-client-ip": true,
	"x-cdn-client-ip":     true,
	"fastly-client-ip":    true,

	// 部署层（反向代理 / 认证网关）注入的内部头
	"x-forwarded-client-cert": true,
	"x-original-url":          true,
	"x-original-uri":          true,
	"x-rewrite-url":           true,
	"x-amzn-trace-id":         true,

	// sub2api 前端标记，以及其他协议的身份 / 会话头
	"x-admin-ui-request":              true,
	"x-user-ui-request":               true,
	"x-gemini-api-privileged-user-id": true,
	"chatgpt-account-id":              true,
	"session_id":                      true,
	"conversation_id":                 true,
	"x-grok-conv-id":                  true,

	// 针对原始 body 的摘要 / 签名
	"content-md5":          true,
	"digest":               true,
	"content-digest":       true,
	"signature":            true,
	"signature-input":      true,
	"x-amz-content-sha256": true,
}

var anthropicPassthroughDeniedHeaderPrefixes = []string{
	"x-forwarded-",
	"cf-",
	"x-envoy-",
	"x-auth-request-",
	"x-sub2api-",
	// 网关身份头（x-gateway-user-id 等）只能由账号级覆写写入，不接受客户端值
	"x-gateway-",
	"x-openai-internal-",
	"sec-websocket-",
}

// anthropicPassthroughHeaderFilter 是单个请求的客户端头过滤器。
type anthropicPassthroughHeaderFilter struct {
	denied map[string]bool // 本请求额外剔除的名称（Connection 点名、部署自定义 IP 头）
}

// newAnthropicPassthroughHeaderFilter 构造本请求的过滤器：在固定禁止列表之外，
// 再剔除 Connection 头点名的字段，以及部署配置的自定义客户端 IP 头（取请求级
// 快照与当前配置的并集）。
func (s *GatewayService) newAnthropicPassthroughHeaderFilter(c *gin.Context) anthropicPassthroughHeaderFilter {
	f := anthropicPassthroughHeaderFilter{denied: make(map[string]bool)}
	addNames := func(names []string) {
		for _, name := range names {
			if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
				f.denied[name] = true
			}
		}
	}
	addNames(ip.ForwardedIPHeaderNames(c))
	if s != nil && s.cfg != nil {
		addNames(s.cfg.ForwardedClientIPSettings().Headers)
	}
	if c != nil && c.Request != nil {
		for key, values := range c.Request.Header {
			if !strings.EqualFold(strings.TrimSpace(key), "connection") {
				continue
			}
			for _, value := range values {
				addNames(strings.Split(value, ","))
			}
		}
	}
	return f
}

func (f anthropicPassthroughHeaderFilter) allows(key string) bool {
	lowerKey := strings.ToLower(strings.TrimSpace(key))
	if lowerKey == "" || f.denied[lowerKey] || anthropicPassthroughDeniedHeaders[lowerKey] {
		return false
	}
	for _, prefix := range anthropicPassthroughDeniedHeaderPrefixes {
		if strings.HasPrefix(lowerKey, prefix) {
			return false
		}
	}
	return true
}

// copyTo 把允许的客户端头复制到上游请求头。名称比较不区分大小写。
func (f anthropicPassthroughHeaderFilter) copyTo(dst http.Header, src http.Header) {
	if dst == nil || src == nil {
		return
	}
	for key, values := range src {
		if !f.allows(key) {
			continue
		}
		wireKey := resolveWireCasing(key)
		for _, v := range values {
			addHeaderRaw(dst, wireKey, v)
		}
	}
}

// clientBeta 返回会被转发给上游的客户端 anthropic-beta 值；被过滤时返回空串，
// 保证 body 的 beta 能力净化与实际发出的头一致。
func (f anthropicPassthroughHeaderFilter) clientBeta(src http.Header) string {
	if src == nil || !f.allows("anthropic-beta") {
		return ""
	}
	return getHeaderRaw(src, "anthropic-beta")
}
