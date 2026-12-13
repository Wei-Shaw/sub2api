package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 透传模式按禁止列表转发客户端请求头：Claude Code 新增的 x-claude-code-* 等头
// 无需逐个加入白名单即可到达上游；凭证、Cookie、hop-by-hop、终端 IP / 代理链
// 与内部头仍被剔除。Messages 与 count_tokens 两条构造路径行为一致。
func TestGatewayService_AnthropicAPIKeyPassthrough_ForwardsClientHeadersByDenylist(t *testing.T) {
	gin.SetMode(gin.TestMode)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	h := c.Request.Header
	// 应转发：Claude Code 真实请求中出现、但旧白名单未收录的头
	h.Set("User-Agent", "claude-cli/2.1.326 (external, cli)")
	h.Set("Anthropic-Beta", "oauth-2025-04-20,claude-code-20250219")
	h.Set("X-Claude-Code-Request-Class", "main")
	h.Set("X-Claude-1p-Request-Class", "main")
	h.Set("X-Claude-Code-Prompt-Id", "3a40c98c-59a4-497f-8903-ec7737580c30")
	h.Set("X-Claude-Code-Sandy-Plover", "[]")
	h.Set("X-Claude-Code-Prev-Tool-Durations", "Bash=12;Read=3")
	h.Set("Anthropic-Dispatch-Id", "dispatch-1")
	h.Set("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	// 应剔除：凭证 / Cookie
	h.Set("Authorization", "Bearer inbound-token")
	h.Set("X-Api-Key", "inbound-api-key")
	h.Set("X-Goog-Api-Key", "inbound-goog-key")
	h.Set("Cookie", "secret=1")
	// 应剔除：hop-by-hop 与 Connection 点名的字段
	h.Set("Connection", "keep-alive, X-Hop-Custom")
	h.Set("X-Hop-Custom", "hop")
	h.Set("Keep-Alive", "timeout=5")
	h.Set("Proxy-Authorization", "Basic abc")
	h.Set("Te", "trailers")
	// 应剔除：终端 IP / 代理链 / 部署层与内部头
	h.Set("X-Forwarded-For", "203.0.113.7")
	h.Set("X-Forwarded-Proto", "https")
	h.Set("Forwarded", "for=203.0.113.7")
	h.Set("X-Real-Ip", "203.0.113.7")
	h.Set("Cf-Connecting-Ip", "203.0.113.7")
	h.Set("True-Client-Ip", "203.0.113.7")
	h.Set("Via", "1.1 edge")
	h.Set("X-Forwarded-Client-Cert", "Hash=abc")
	h.Set("X-Auth-Request-Email", "user@example.com")
	h.Set("X-Original-Url", "/internal")
	h.Set("X-Admin-Ui-Request", "1")
	h.Set("X-Sub2api-Grok-Client-Tool-Cache", "1")
	h.Set("X-Cdn-Client-Ip", "203.0.113.7")
	h.Set("X-My-Edge-Client-Ip", "203.0.113.7") // 部署自定义的客户端 IP 头
	h.Set("X-Gateway-User-Id", "forged-user")
	h.Set("X-Gateway-Group-Id", "forged-group")
	h.Set("Sec-Websocket-Protocol", "admin-jwt")
	h.Set("X-Csrf-Token", "csrf")
	h.Set("Content-Digest", "sha-256=:abc=:")
	h.Set("Chatgpt-Account-Id", "acct")
	h["session_id"] = []string{"codex-session"}
	ip.SetForwardedIPSettings(c, true, []string{"X-My-Edge-Client-Ip"})

	svc := &GatewayService{
		cfg: &config.Config{
			Security: config.SecurityConfig{
				URLAllowlist: config.URLAllowlistConfig{Enabled: false},
			},
		},
	}
	account := &Account{
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "upstream-key", "base_url": "https://relay.example.com"},
		Extra:       map[string]any{"anthropic_passthrough": true},
	}
	body := []byte(`{"model":"claude-sonnet-4-5","messages":[]}`)

	msgReq, _, err := svc.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "upstream-key")
	require.NoError(t, err)
	countReq, err := svc.buildCountTokensRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "upstream-key")
	require.NoError(t, err)

	for name, req := range map[string]*http.Request{"messages": msgReq, "count_tokens": countReq} {
		t.Run(name, func(t *testing.T) {
			got := req.Header
			for key, want := range map[string]string{
				"user-agent":                        "claude-cli/2.1.326 (external, cli)",
				"anthropic-beta":                    "oauth-2025-04-20,claude-code-20250219",
				"x-claude-code-request-class":       "main",
				"x-claude-1p-request-class":         "main",
				"x-claude-code-prompt-id":           "3a40c98c-59a4-497f-8903-ec7737580c30",
				"x-claude-code-sandy-plover":        "[]",
				"x-claude-code-prev-tool-durations": "Bash=12;Read=3",
				"anthropic-dispatch-id":             "dispatch-1",
				"traceparent":                       "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
			} {
				require.Equal(t, want, getHeaderRaw(got, key), key)
			}

			// 认证只有一份，且来自账号凭证
			require.Equal(t, "upstream-key", getHeaderRaw(got, "x-api-key"))
			requireSingleHeaderValueAnyCase(t, got, "x-api-key")
			for _, key := range []string{
				"authorization", "x-goog-api-key", "cookie",
				"connection", "x-hop-custom", "keep-alive", "proxy-authorization", "te",
				"x-forwarded-for", "x-forwarded-proto", "forwarded", "x-real-ip", "cf-connecting-ip",
				"true-client-ip", "via", "x-forwarded-client-cert", "x-auth-request-email",
				"x-original-url", "x-admin-ui-request", "x-sub2api-grok-client-tool-cache",
				"x-cdn-client-ip", "x-my-edge-client-ip", "x-gateway-user-id", "x-gateway-group-id",
				"sec-websocket-protocol", "x-csrf-token", "content-digest", "chatgpt-account-id", "session_id",
			} {
				require.Empty(t, getHeaderRaw(got, key), key)
			}
		})
	}
}

// requireSingleHeaderValueAnyCase 统计所有大小写变体下的值，确保只有一份。
func requireSingleHeaderValueAnyCase(t *testing.T, h http.Header, name string) {
	t.Helper()
	n := 0
	for key, values := range h {
		if strings.EqualFold(key, name) {
			n += len(values)
		}
	}
	require.Equal(t, 1, n, name)
}

func newPassthroughHeaderTestService() *GatewayService {
	return &GatewayService{cfg: &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}}}
}

// 禁止列表按名称大小写无关匹配：直接写入 map 的非 canonical 键、同名多键也会被
// 剔除；客户端伪造的认证头无论何种大小写都不会与账号凭证并存。
func TestAnthropicPassthroughHeaderFilter_CaseInsensitiveAndSingleAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header = http.Header{
		"x-forwarded-for":          {"203.0.113.7"},
		"AUTHORIZATION":            {"Bearer t"},
		"x-api-key":                {"inbound-lower"},
		"X-API-KEY":                {"inbound-upper"},
		"X-Claude-Code-Agent-Type": {"subagent"},
		"Connection":               {"close", "X-Second-Hop"},
		"X-Second-Hop":             {"hop"},
	}
	account := &Account{
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "upstream-key", "base_url": "https://relay.example.com"},
		Extra:       map[string]any{"anthropic_passthrough": true},
	}
	req, _, err := newPassthroughHeaderTestService().buildUpstreamRequestAnthropicAPIKeyPassthrough(
		context.Background(), c, account, []byte(`{"model":"claude-sonnet-4-5","messages":[]}`), "upstream-key")
	require.NoError(t, err)
	require.Empty(t, getHeaderRaw(req.Header, "x-forwarded-for"))
	require.Empty(t, getHeaderRaw(req.Header, "authorization"))
	require.Empty(t, getHeaderRaw(req.Header, "x-second-hop"), "多行 Connection 点名的字段也应剔除")
	require.Equal(t, "subagent", getHeaderRaw(req.Header, "x-claude-code-agent-type"))
	requireSingleHeaderValueAnyCase(t, req.Header, "x-api-key")
	require.Equal(t, "upstream-key", getHeaderRaw(req.Header, "x-api-key"))
}

// Connection 点名 anthropic-beta 时该头不会转发，body 的 beta 能力净化也必须
// 按“无 beta”处理，避免 body 带 context_management 而上游收不到对应 beta。
func TestAnthropicPassthroughHeaderFilter_BetaSanitizeMatchesForwardedHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := &Account{
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "upstream-key", "base_url": "https://relay.example.com"},
		Extra:       map[string]any{"anthropic_passthrough": true},
	}
	body := []byte(`{"model":"claude-sonnet-4-5","context_management":{"edits":[]},"messages":[]}`)
	for _, tc := range []struct {
		name       string
		connection string
		wantBeta   string
		wantCM     bool
	}{
		{"beta forwarded", "", "context-management-2025-06-27", true},
		{"beta named by Connection", "anthropic-beta", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			c.Request.Header.Set("Anthropic-Beta", "context-management-2025-06-27")
			if tc.connection != "" {
				c.Request.Header.Set("Connection", tc.connection)
			}
			svc := newPassthroughHeaderTestService()
			msgReq, wireBody, err := svc.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "upstream-key")
			require.NoError(t, err)
			require.Equal(t, tc.wantBeta, getHeaderRaw(msgReq.Header, "anthropic-beta"))
			require.Equal(t, tc.wantCM, strings.Contains(string(wireBody), "context_management"))

			countReq, err := svc.buildCountTokensRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "upstream-key")
			require.NoError(t, err)
			require.Equal(t, tc.wantBeta, getHeaderRaw(countReq.Header, "anthropic-beta"))
			countBody, err := io.ReadAll(countReq.Body)
			require.NoError(t, err)
			require.Equal(t, tc.wantCM, strings.Contains(string(countBody), "context_management"))
		})
	}
}
