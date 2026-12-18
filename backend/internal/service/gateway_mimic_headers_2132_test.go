//go:build unit

package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// 官方 Claude Code CLI 2.1.332 每请求发送的 request-class 头（基线
// linux-2.1.332-sdkcli-http.json /v1/messages）：
//
//	x-claude-1p-request-class: main
//	x-claude-code-request-class: main
//	x-claude-code-prompt-id: <uuid>
//	x-claude-code-sandy-plover: []        （tools-used 压缩 JSON，首请求为空数组）
//
// 网关 OAuth mimic 出站全部是主会话语义 → request-class 固定 "main"；
// 真实 CC 透传路径保留客户端原值（含 subagent 等类），绝不覆盖。

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func newMimicHeadersTestContext(t *testing.T, clientBeta string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	if clientBeta != "" {
		c.Request.Header.Set("anthropic-beta", clientBeta)
	}
	return c
}

// ★ mimic 路径：四个 request-class 头必须注入且取官方 2.1.332 值。
func TestBuildUpstreamRequestOAuthMimic_RequestClassHeaders2132(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c := newMimicHeadersTestContext(t, "")

	account := &Account{ID: 701, Platform: PlatformAnthropic, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "oauth-tok"},
		Status:      StatusActive, Schedulable: true}
	body := []byte(`{"model":"claude-opus-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)

	svc := &GatewayService{cfg: &config.Config{}}
	req, _, err := svc.buildUpstreamRequest(
		context.Background(), c, account, body, "oauth-tok", "oauth", "claude-opus-5", false, true)
	require.NoError(t, err)

	require.Equal(t, "main", getHeaderRaw(req.Header, "x-claude-1p-request-class"),
		"mimic 出站必须带官方 2.1.332 的 x-claude-1p-request-class=main")
	require.Equal(t, "main", getHeaderRaw(req.Header, "x-claude-code-request-class"))
	require.True(t, uuidPattern.MatchString(getHeaderRaw(req.Header, "x-claude-code-prompt-id")),
		"x-claude-code-prompt-id 必须是 UUID，实际 %q", getHeaderRaw(req.Header, "x-claude-code-prompt-id"))
	require.Equal(t, "[]", getHeaderRaw(req.Header, "x-claude-code-sandy-plover"),
		"tools-used 头必须取官方首请求形态（空数组）")
}

// ★ mimic 路径连续两个请求：prompt-id 必须逐请求重新生成（官方每 turn 一个新 UUID），
// 不得整进程固化。
func TestApplyClaudeCodeMimicHeaders_PromptIDRegeneratedPerRequest(t *testing.T) {
	newReq := func() *http.Request {
		req, err := http.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
		require.NoError(t, err)
		return req
	}
	r1, r2 := newReq(), newReq()
	applyClaudeCodeMimicHeaders(r1, false, claude.DefaultUserAgent())
	applyClaudeCodeMimicHeaders(r2, false, claude.DefaultUserAgent())

	id1 := getHeaderRaw(r1.Header, "x-claude-code-prompt-id")
	id2 := getHeaderRaw(r2.Header, "x-claude-code-prompt-id")
	require.True(t, uuidPattern.MatchString(id1))
	require.True(t, uuidPattern.MatchString(id2))
	require.NotEqual(t, id1, id2, "prompt-id 必须逐请求生成")
}

// ★ 透传路径（真实 CC 客户端）：客户端自己的 request-class 头必须原样透传，
// 不得被改写成 "main"（subagent/compaction 等类别丢了会被上游会话指纹判定误伤）。
func TestBuildUpstreamRequestOAuthPassthrough_PreservesClientRequestClassHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c := newMimicHeadersTestContext(t, "")
	c.Request.Header.Set("x-claude-code-request-class", "subagent")
	c.Request.Header.Set("x-claude-code-agent-type", "agent:custom:reviewer")
	c.Request.Header.Set("x-claude-1p-request-class", "subagent")

	account := &Account{ID: 701, Platform: PlatformAnthropic, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "oauth-tok"},
		Status:      StatusActive, Schedulable: true}
	body := []byte(`{"model":"claude-opus-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)

	svc := &GatewayService{cfg: &config.Config{}}
	req, _, err := svc.buildUpstreamRequest(
		context.Background(), c, account, body, "oauth-tok", "oauth", "claude-opus-5", false, false)
	require.NoError(t, err)

	require.Equal(t, "subagent", getHeaderRaw(req.Header, "x-claude-code-request-class"),
		"真实 CC 客户端的 request-class 必须透传保留")
	require.Equal(t, "agent:custom:reviewer", getHeaderRaw(req.Header, "x-claude-code-agent-type"),
		"真实 CC 客户端的 agent-type 必须透传保留")
	require.Equal(t, "subagent", getHeaderRaw(req.Header, "x-claude-1p-request-class"))
}

// ★ passthrough allowedHeaders 白名单必须放行这批新头，否则真实 CC 客户端的
// request-class 头到不了白名单透传分支。
func TestAllowedHeadersIncludeRequestClass2132(t *testing.T) {
	for _, key := range []string{
		"x-claude-1p-request-class",
		"x-claude-code-request-class",
		"x-claude-code-prompt-id",
		"x-claude-code-sandy-plover",
		"x-claude-code-agent-type",
	} {
		require.Truef(t, allowedHeaders[key], "allowedHeaders 必须放行 %s", key)
	}
}

// ★ wire casing：新头在真实线缆上是全小写（基线逐字），必须登记进
// headerWireCasing，保证 Go canonical 转换后能恢复官方大小写。
func TestHeaderWireCasingIncludesRequestClass2132(t *testing.T) {
	require.Equal(t, "x-claude-1p-request-class", resolveWireCasing("X-Claude-1p-Request-Class"))
	require.Equal(t, "x-claude-code-request-class", resolveWireCasing("X-Claude-Code-Request-Class"))
	require.Equal(t, "x-claude-code-prompt-id", resolveWireCasing("X-Claude-Code-Prompt-Id"))
	require.Equal(t, "x-claude-code-sandy-plover", resolveWireCasing("X-Claude-Code-Sandy-Plover"))
	require.Equal(t, "x-claude-code-agent-type", resolveWireCasing("X-Claude-Code-Agent-Type"))
}

// ★ 2.1.346：OAuth mimic 主请求的 billing 头补齐 cc_prompt_id 等字段，
// 且 cc_prompt_id 与 HTTP 头 x-claude-code-prompt-id 逐字一致。
func TestBuildUpstreamRequestOAuthMimic_21346BillingPromptFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c := newMimicHeadersTestContext(t, "")

	account := &Account{ID: 702, Platform: PlatformAnthropic, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "oauth-tok"},
		Status:      StatusActive, Schedulable: true}
	body := []byte(`{"model":"claude-sonnet-5-5","max_tokens":64,"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.346.5fd; cc_entrypoint=cli; cch=00000;"}],"messages":[{"role":"user","content":[{"type":"text","text":"<system-reminder>\nAttribution for git commits.\n</system-reminder>"},{"type":"text","text":"say ok"}]}]}`)

	svc := &GatewayService{cfg: &config.Config{}}
	req, wireBody, err := svc.buildUpstreamRequest(
		context.Background(), c, account, body, "oauth-tok", "oauth", "claude-sonnet-5-5", true, true)
	require.NoError(t, err)

	promptID := getHeaderRaw(req.Header, "x-claude-code-prompt-id")
	require.True(t, uuidPattern.MatchString(promptID))
	require.Equal(t, "[]", getHeaderRaw(req.Header, "x-claude-code-sandy-plover"))
	// 用户输入文本 "say ok" → 2.1.346.5fd，未被 system-reminder 首块污染。
	billing := gjson.GetBytes(wireBody, "system.0.text").String()
	require.Contains(t, billing, "cc_version=2.1.346.5fd;")
	require.Contains(t, billing, "cc_prompt_id="+promptID+"; cc_turn_origin=human; cc_prompt_index=1; cc_turn_index=1;")
	// 2.1.346 抓包 /v1/messages 不带 x-stainless-helper-method（即使 stream=true）。
	require.Empty(t, getHeaderRaw(req.Header, "x-stainless-helper-method"))

	// X-Claude-Code-Session-Id 必须存在且与 metadata.user_id.session_id 一致。
	uid := gjson.GetBytes(wireBody, "metadata.user_id").String()
	require.NotEmpty(t, uid)
	parsedUID := ParseMetadataUserID(uid)
	require.NotNil(t, parsedUID)
	require.True(t, uuidPattern.MatchString(parsedUID.SessionID))
	require.Equal(t, parsedUID.SessionID, getHeaderRaw(req.Header, "X-Claude-Code-Session-Id"))
}

// ★ 2.1.346：同一用户提示的工具往返（续跳）期间 prompt-id / session 保持
// 稳定；append 新用户提示后 prompt index 递增并换新 prompt-id。
func TestBuildUpstreamRequestOAuthMimic_21346PromptIDStableAcrossToolRoundtrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := &Account{ID: 703, Platform: PlatformAnthropic, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "oauth-tok"},
		Status:      StatusActive, Schedulable: true}
	svc := &GatewayService{cfg: &config.Config{}}
	build := func(body string) (*http.Request, []byte) {
		c := newMimicHeadersTestContext(t, "")
		req, wireBody, err := svc.buildUpstreamRequest(
			context.Background(), c, account, []byte(body), "oauth-tok", "oauth",
			"claude-sonnet-5-5", true, true)
		require.NoError(t, err)
		return req, wireBody
	}

	base := `{"model":"claude-sonnet-5-5","max_tokens":64,"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.346.5fd; cc_entrypoint=cli; cch=00000;"}],"messages":[{"role":"user","content":[{"type":"text","text":"say ok"}]}%s]}`
	firstReq, _ := build(fmt.Sprintf(base, ""))
	toolReq, toolBody := build(fmt.Sprintf(base, `,{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}`))

	id1 := getHeaderRaw(firstReq.Header, "x-claude-code-prompt-id")
	id2 := getHeaderRaw(toolReq.Header, "x-claude-code-prompt-id")
	require.Equal(t, id1, id2, "同一提示的词工具往返 prompt-id 必须稳定")
	require.Equal(t, getHeaderRaw(firstReq.Header, "X-Claude-Code-Session-Id"),
		getHeaderRaw(toolReq.Header, "X-Claude-Code-Session-Id"))
	require.Equal(t, `[{"name":"Bash"}]`, getHeaderRaw(toolReq.Header, "x-claude-code-sandy-plover"))
	require.Contains(t, gjson.GetBytes(toolBody, "system.0.text").String(), "cc_prompt_index=1; cc_turn_index=1;")

	nextReq, nextBody := build(fmt.Sprintf(base, `,{"role":"assistant","content":[{"type":"text","text":"ok"}]},{"role":"user","content":"next prompt"}`))
	id3 := getHeaderRaw(nextReq.Header, "x-claude-code-prompt-id")
	require.NotEqual(t, id1, id3, "新用户提示必须换新 prompt-id")
	require.Contains(t, gjson.GetBytes(nextBody, "system.0.text").String(), "cc_prompt_id="+id3+"; cc_turn_origin=human; cc_prompt_index=2; cc_turn_index=2;")
}

func TestCountClaudePromptTurnsAndStablePromptID(t *testing.T) {
	require.Equal(t, 1, countClaudePromptTurns([]byte(`{"messages":[{"role":"user","content":"hi"}]}`)))
	require.Equal(t, 1, countClaudePromptTurns([]byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","name":"Bash"}]},{"role":"user","content":[{"type":"tool_result","content":"ok"}]}]}`)))
	require.Equal(t, 2, countClaudePromptTurns([]byte(`{"messages":[{"role":"user","content":"one"},{"role":"assistant","content":"a"},{"role":"user","content":[{"type":"text","text":"two"}]}]}`)))
	idA := stableClaudePromptID("session-a", 1)
	idB := stableClaudePromptID("session-a", 1)
	idC := stableClaudePromptID("session-a", 2)
	require.Equal(t, idA, idB)
	require.NotEqual(t, idA, idC)
	require.True(t, uuidPattern.MatchString(idA))
	require.Equal(t, "4", string(idA[14]), "v4 version nibble")
}

// ★ 2.1.346：执行过工具后 x-claude-code-sandy-plover 变为对象数组。
func TestDeriveClaudeCodeSandyPlover(t *testing.T) {
	require.Equal(t, "[]", deriveClaudeCodeSandyPlover([]byte(`{"messages":[{"role":"user","content":"hi"}]}`)))
	require.Equal(t, `[{"name":"Bash"}]`, deriveClaudeCodeSandyPlover([]byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`)))
	require.Equal(t, `[{"name":"Bash"},{"name":"Read"}]`, deriveClaudeCodeSandyPlover([]byte(`{"messages":[{"role":"assistant","content":[{"type":"tool_use","name":"Bash"},{"type":"tool_use","name":"Read"},{"type":"tool_use","name":"Bash"}]}]}`)))
}

// ★ 2.1.346：diagnostics.previous_message_id 首请求为 null，收到上一响应
// message.id 后，同会话下一跳改为该 id。
func TestBuildUpstreamRequestOAuthMimic_21346DiagnosticsPreviousMessageID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c := newMimicHeadersTestContext(t, "")
	account := &Account{ID: 704, Platform: PlatformAnthropic, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "oauth-tok"},
		Status:      StatusActive, Schedulable: true}
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"claude-sonnet-5-5","max_tokens":64,"diagnostics":{"previous_message_id":null},"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.346.5fd; cc_entrypoint=cli; cch=00000;"}],"messages":[{"role":"user","content":"say ok"}]}`)

	firstReq, firstBody, err := svc.buildUpstreamRequest(
		context.Background(), c, account, body, "oauth-tok", "oauth", "claude-sonnet-5-5", true, true)
	require.NoError(t, err)
	require.Equal(t, "null", gjson.GetBytes(firstBody, "diagnostics.previous_message_id").Raw)

	svc.rememberClaudeAssistantMessageID(c, "msg_capture")
	secondReq, secondBody, err := svc.buildUpstreamRequest(
		context.Background(), c, account, body, "oauth-tok", "oauth", "claude-sonnet-5-5", true, true)
	require.NoError(t, err)
	require.Equal(t, `"msg_capture"`, gjson.GetBytes(secondBody, "diagnostics.previous_message_id").Raw)
	require.Equal(t, getHeaderRaw(firstReq.Header, "X-Claude-Code-Session-Id"),
		getHeaderRaw(secondReq.Header, "X-Claude-Code-Session-Id"))
	require.Equal(t, getHeaderRaw(firstReq.Header, "x-claude-code-prompt-id"),
		getHeaderRaw(secondReq.Header, "x-claude-code-prompt-id"))
}
