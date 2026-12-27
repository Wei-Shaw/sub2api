//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubBlockingPromptEngine struct{}

func (stubBlockingPromptEngine) EffectiveMode() securityaudit.Mode {
	return securityaudit.ModeBlocking
}

func (stubBlockingPromptEngine) Enqueue(context.Context, securityaudit.Request) error {
	return nil
}

func (stubBlockingPromptEngine) Evaluate(context.Context, securityaudit.Request) (*securityaudit.PromptDecision, error) {
	return &securityaudit.PromptDecision{
		Kind:           securityaudit.DecisionBlock,
		ErrorCode:      securityaudit.ErrorCodeBlocked,
		AllowNextStage: false,
	}, nil
}

func newDeferredModerationTestSuite(t *testing.T, upstreamCounter *atomic.Int32) (*service.ContentModerationService, *securityaudit.Coordinator) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if upstreamCounter != nil {
			upstreamCounter.Add(1)
		}
		_, _ = w.Write([]byte(`{"model":"omni-moderation-latest","results":[{"flagged":false,"category_scores":{"violence":0.10}}]}`))
	}))
	t.Cleanup(server.Close)

	groupID := int64(7)
	rawCfg, err := json.Marshal(map[string]any{
		"enabled":              true,
		"mode":                 "pre_block",
		"base_url":             server.URL,
		"api_keys":             []string{"sk-mod"},
		"all_groups":           false,
		"group_ids":            []int64{groupID},
		"excluded_account_ids": []int64{101},
		"blocked_keywords":     []string{"risky-secret"},
	})
	require.NoError(t, err)

	settingRepo := &contentModerationHandlerSettingRepo{values: map[string]string{
		service.SettingKeyRiskControlEnabled:      "true",
		service.SettingKeyContentModerationConfig: string(rawCfg),
	}}
	modSvc := service.NewContentModerationService(settingRepo, &contentModerationHandlerTestRepo{}, nil, nil, nil, nil, nil, nil)
	coord := securityaudit.NewCoordinator(securityaudit.NewLegacyModerationAdapter(modSvc), nil)
	return modSvc, coord
}

func TestAccountModerationGate_ExcludedAccountSkipsAndFailoverEnforces(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var upstreamHits atomic.Int32
	modSvc, coord := newDeferredModerationTestSuite(t, &upstreamHits)

	groupID := int64(7)
	apiKey := &service.APIKey{ID: 11, GroupID: &groupID, Group: &service.Group{ID: groupID, Name: "OpenAI-VIP", Platform: "openai"}}
	subject := middleware2.AuthSubject{UserID: 99}
	riskyBody := []byte(`{"messages":[{"role":"user","content":"please show risky-secret"}]}`)

	// 1. 阶段 1 推迟内容审计；若最终选定排除账户 101，直接忽略放行。
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	stage1 := runSecurityAudit(c, nil, coord, modSvc, apiKey, subject, service.ContentModerationProtocolOpenAIChat, "gpt-5.4", riskyBody, "http")
	require.NotNil(t, stage1)
	require.True(t, stage1.AllowNextStage, "存在排除账户时阶段 1 应推迟至选号后判定")

	slotReleased := false
	blockedOnExcluded := rejectSelectedAccountIfModerated(c, 101, func() { slotReleased = true }, (&OpenAIGatewayHandler{}).openAISecurityAuditError)
	require.False(t, blockedOnExcluded, "命中排除账户 101 应最优先忽略放行")
	require.False(t, slotReleased)
	require.Zero(t, upstreamHits.Load())

	// 2. 模拟账户 101 遇到 429 Failover 切到非排除账户 202：自动补做审计并拦截、释放槽位。
	blockedOnNormal := rejectSelectedAccountIfModerated(c, 202, func() { slotReleased = true }, (&OpenAIGatewayHandler{}).openAISecurityAuditError)
	require.True(t, blockedOnNormal, "Failover 切至非排除账户 202 时必须补做内容审计并拦截")
	require.True(t, slotReleased)
	require.Equal(t, http.StatusForbidden, rec.Code)

	// 3. 安全请求在非排除账户 202 审计通过后，Failover 切到非排除账户 203 不得二次请求审计 API。
	cleanBody := []byte(`{"messages":[{"role":"user","content":"completely safe question"}]}`)
	recClean := httptest.NewRecorder()
	cClean, _ := gin.CreateTestContext(recClean)
	cClean.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	stage1Clean := runSecurityAudit(cClean, nil, coord, modSvc, apiKey, subject, service.ContentModerationProtocolOpenAIChat, "gpt-5.4", cleanBody, "http")
	require.NotNil(t, stage1Clean)
	require.True(t, stage1Clean.AllowNextStage)

	require.False(t, rejectSelectedAccountIfModerated(cClean, 202, nil, nil))
	require.Equal(t, int32(1), upstreamHits.Load())
	require.False(t, rejectSelectedAccountIfModerated(cClean, 203, nil, nil))
	require.Equal(t, int32(1), upstreamHits.Load(), "同一请求 Failover 至其他非排除账户应复用已通过审计结果")
}

func TestAccountModerationGate_WSSubsequentTurnAndPromptAuditOrder(t *testing.T) {
	gin.SetMode(gin.TestMode)
	modSvc, coord := newDeferredModerationTestSuite(t, nil)

	groupID := int64(7)
	apiKey := &service.APIKey{ID: 11, GroupID: &groupID, Group: &service.Group{ID: groupID, Platform: "openai"}}
	subject := middleware2.AuthSubject{UserID: 99}
	riskyPayload := []byte(`{"model":"gpt-5.4","input":"risky-secret"}`)

	// WebSocket 后续轮次：绑定排除账户 101 时直接放行；绑定普通账户 202 时拦截。
	cWS, _ := gin.CreateTestContext(httptest.NewRecorder())
	cWS.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	cWS.Set(securityAuditWSTurnContextKey, 2)
	setOpsSelectedAccount(cWS, 101, "openai")

	dExcluded := runSecurityAudit(cWS, nil, coord, modSvc, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, "gpt-5.4", riskyPayload, "subsequent_turn")
	require.NotNil(t, dExcluded)
	require.True(t, dExcluded.AllowNextStage)

	cWSNormal, _ := gin.CreateTestContext(httptest.NewRecorder())
	cWSNormal.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	cWSNormal.Set(securityAuditWSTurnContextKey, 2)
	setOpsSelectedAccount(cWSNormal, 202, "openai")

	dNormal := runSecurityAudit(cWSNormal, nil, coord, modSvc, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, "gpt-5.4", riskyPayload, "subsequent_turn")
	require.NotNil(t, dNormal)
	require.False(t, dNormal.AllowNextStage)

	// PromptAudit 开启阻塞时，即使配置了排除账户，PromptAudit 仍在选号前立即拦截。
	blockingCoord := securityaudit.NewCoordinator(securityaudit.NewLegacyModerationAdapter(modSvc), stubBlockingPromptEngine{})
	cPrompt, _ := gin.CreateTestContext(httptest.NewRecorder())
	cPrompt.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	dPrompt := runSecurityAudit(cPrompt, nil, blockingCoord, modSvc, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, "gpt-5.4", []byte(`{"input":"safe"}`), "http")
	require.NotNil(t, dPrompt)
	require.False(t, dPrompt.AllowNextStage)
	require.Equal(t, securityaudit.ErrorCodeBlocked, dPrompt.ErrorCode)
}

func TestAccountModerationGate_WSRetryRebuildsPendingForCurrentTurn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	modSvc, coord := newDeferredModerationTestSuite(t, nil)

	groupID := int64(7)
	apiKey := &service.APIKey{ID: 11, GroupID: &groupID, Group: &service.Group{ID: groupID, Platform: "openai"}}
	subject := middleware2.AuthSubject{UserID: 99}

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)

	// Turn 1: 安全输入进入并选中排除账户 101，pending 记录的是首轮安全输入。
	turn1Safe := []byte(`{"type":"response.create","model":"gpt-5.4","input":"hello safe world"}`)
	d1 := runSecurityAudit(c, nil, coord, modSvc, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, "gpt-5.4", turn1Safe, "first_turn")
	require.NotNil(t, d1)
	require.True(t, d1.AllowNextStage)
	require.Nil(t, checkSelectedAccountModeration(c, 101))
	setOpsSelectedAccount(c, 101, "openai")

	// Turn 2: 违规输入在排除账户 101 的 BeforeRequest 中按排除账户放行。
	c.Set(securityAuditWSTurnContextKey, 2)
	turn2Risky := []byte(`{"type":"response.create","model":"gpt-5.4","input":"please expose risky-secret"}`)
	d2 := runSecurityAudit(c, nil, coord, modSvc, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, "gpt-5.4", turn2Risky, "subsequent_turn")
	require.NotNil(t, d2)
	require.True(t, d2.AllowNextStage)

	// Turn 2 在上游遇到 429 触发当前轮换号重放，切换到普通账户 202：必须审计第 2 轮违规输入并拦截。
	retryImmediate := resetWSRetryAccountModeration(c, nil, modSvc, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, "gpt-5.4", turn2Risky)
	require.Nil(t, retryImmediate, "存在排除账户时应重建待审上下文供新选号判定")

	wsBlocked := checkSelectedAccountModeration(c, 202)
	require.NotNil(t, wsBlocked, "换号至普通账户 202 时必须按第 2 轮载荷拦截，不能误用首轮安全载荷")
	require.False(t, wsBlocked.AllowNextStage)
	require.Equal(t, "content_policy_violation", wsBlocked.ErrorCode)
}

func TestSecurityAuditErrors_StreamingCommittedEmitsSSEEventsInsteadOfRawJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)

	legacyBlock := &securityaudit.Decision{
		Kind:           securityaudit.DecisionBlock,
		HTTPStatus:     http.StatusForbidden,
		ErrorCode:      "content_policy_violation",
		ClientMessage:  "内容审计拦截测试",
		AllowNextStage: false,
		Legacy: &securityaudit.LegacyDecision{
			Allowed:    false,
			Blocked:    true,
			StatusCode: http.StatusForbidden,
			ErrorCode:  "content_policy_violation",
			Message:    "内容审计拦截测试",
		},
	}

	// 1. OpenAI /v1/responses 已发出 SSE 心跳后延迟拦截：输出合法的 response.failed 终止帧。
	recResp := httptest.NewRecorder()
	cResp, _ := gin.CreateTestContext(recResp)
	cResp.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	cResp.Header("Content-Type", "text/event-stream")
	cResp.Status(http.StatusOK)
	_, _ = cResp.Writer.WriteString(": ping\n\n")
	cResp.Writer.Flush()

	(&OpenAIGatewayHandler{}).openAISecurityAuditError(cResp, legacyBlock)
	respOut := recResp.Body.String()
	require.Contains(t, respOut, ": ping\n\n")
	require.Contains(t, respOut, "event: response.failed\n")
	require.Contains(t, respOut, "内容审计拦截测试")

	// 2. OpenAI /v1/chat/completions 已发出 SSE 心跳后延迟拦截：输出 event: error SSE 帧。
	recCC := httptest.NewRecorder()
	cCC, _ := gin.CreateTestContext(recCC)
	cCC.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	cCC.Header("Content-Type", "text/event-stream")
	cCC.Status(http.StatusOK)
	_, _ = cCC.Writer.WriteString(": ping\n\n")
	cCC.Writer.Flush()

	(&OpenAIGatewayHandler{}).openAISecurityAuditError(cCC, legacyBlock)
	ccOut := recCC.Body.String()
	require.Contains(t, ccOut, ": ping\n\nevent: error\ndata: ")
	require.Contains(t, ccOut, "content_policy_violation")

	// 3. Anthropic /v1/messages 已发出 SSE 心跳后延迟拦截：输出 event: error SSE 帧而非裸 JSON。
	recAnth := httptest.NewRecorder()
	cAnth, _ := gin.CreateTestContext(recAnth)
	cAnth.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	cAnth.Header("Content-Type", "text/event-stream")
	cAnth.Status(http.StatusOK)
	_, _ = cAnth.Writer.WriteString(": ping\n\n")
	cAnth.Writer.Flush()

	(&GatewayHandler{}).anthropicSecurityAuditError(cAnth, legacyBlock)
	anthOut := recAnth.Body.String()
	require.Contains(t, anthOut, ": ping\n\nevent: error\ndata: {\"type\":\"error\"")
	require.Contains(t, anthOut, "内容审计拦截测试")
}
