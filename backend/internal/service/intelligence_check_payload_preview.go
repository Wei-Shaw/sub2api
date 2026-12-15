package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
)

// 这个文件回答一个问题：**「按现在设置/账号配置，这次跑测会发给上游什么？」**
//
// 为什么需要它（主人 2026-12-15）：「模型发给上游的内容要能对照着看，系统设置和账号管理里都显示出来，
// 这样管理员改完之后想恢复有参考」。
//
// 关键约束：**预览必须和真实跑测走同一条构建路径**，否则"预览说一套、实际发另一套"，
// 比没有预览更糟。所以这里不复刻任何逻辑，只做两件事：
//  1. 用与真实跑测完全相同的 intelligenceCheckOverride（题面/系统提示词/额外请求体/上限/强度/流式）挂到 gin.Context；
//  2. 调用**真实跑测用的同一个 payload 构造函数**（providerAdapters 那三个 wrapper），拿到 map 就返回，不发送。
//
// 协议选择也与跑测一致：anthropic → /v1/messages；openai 且 extra 允许 Responses → /v1/responses；其余 → chat completions。

// IntelligenceCheckPayloadPreview 是一次「会发什么」的只读快照。
type IntelligenceCheckPayloadPreview struct {
	// Protocol 触发这条请求体的协议：claude / responses / chat。
	Protocol string
	// Endpoint 实际会打的协议路径（/v1/messages 等）。
	Endpoint string
	// Model 这次会用哪个模型（账号级优先，其次全局）。
	Model string
	// Body 最终请求体（已含题面 / 系统提示词 / 额外请求体 / 上限 / 强度 / 流式）。
	Body json.RawMessage
}

// PreviewIntelligenceCheckPayload 按「账号 → 全局设置 → 内置默认」解析出真实参数，再构建请求体。
//
// accountID <= 0 时只看全局设置；此时 protocol 必须显式给（system / responses / chat 任选其一），
// 因为「用哪个协议」取决于跑测账号，没有账号就只能让调用方指定。
func (s *IntelligenceCheckService) PreviewIntelligenceCheckPayload(
	ctx context.Context, accountID int64, protocol string,
) (*IntelligenceCheckPayloadPreview, error) {
	if s == nil || s.accountTest == nil {
		return nil, fmt.Errorf("intelligence check service is not ready")
	}
	req := IntelligenceCheckRequest{AccountID: accountID}
	req = s.resolveRequestDefaults(ctx, req)
	req = req.withDefaults()
	return s.accountTest.BuildIntelligenceCheckPayloadPreview(ctx, req, protocol)
}

// BuildIntelligenceCheckPayloadPreview 用真实跑测的构造函数拼出请求体，只拼不发。
func (s *AccountTestService) BuildIntelligenceCheckPayloadPreview(
	ctx context.Context, req IntelligenceCheckRequest, protocol string,
) (*IntelligenceCheckPayloadPreview, error) {
	if s == nil {
		return nil, fmt.Errorf("account test service is not available")
	}

	// 1) 没有账号时用调用方指定的协议；有账号时按账号真实配置推断（与跑测同一判据）。
	resolvedProtocol := strings.ToLower(strings.TrimSpace(protocol))
	var account *Account
	if req.AccountID > 0 {
		loaded, err := s.resolveIntelligenceCheckPreviewAccount(ctx, req.AccountID)
		if err != nil {
			return nil, err
		}
		account = loaded
		resolvedProtocol = intelligenceCheckPreviewProtocol(account)
	}
	if resolvedProtocol == "" {
		resolvedProtocol = "chat"
	}

	// 2) 挂上覆盖值：与 RunIntelligenceCheckProbe 完全同一组字段。
	ginCtx, _ := gin.CreateTestContext(newLimitedResponseRecorder(intelligenceCheckProbeMaxCaptureBytes))
	ginCtx.Request = (&http.Request{}).WithContext(ctx)
	withIntelligenceCheckOverride(ginCtx, intelligenceCheckOverride{
		Prompt:          req.Prompt,
		SystemPrompt:    req.SystemPrompt,
		BodyOverride:    req.BodyOverride,
		MaxTokens:       req.MaxTokens,
		ReasoningEffort: req.ReasoningEffort,
		DisableStream:   req.DisableStream,
	})

	// 3) 调真实构造函数。
	var (
		payload  map[string]any
		endpoint string
		err      error
	)
	switch resolvedProtocol {
	case "claude", "anthropic":
		resolvedProtocol = "claude"
		payload, err = createClaudeTestPayloadForIntelligenceCheck(ginCtx, req.ModelID)
		endpoint = providerAnthropicPath
	case "responses":
		payload = createOpenAIResponsesPayloadForIntelligenceCheck(ginCtx, req.ModelID, account != nil && account.IsOAuth())
		endpoint = providerOpenAIResponsesPath
	default:
		resolvedProtocol = "chat"
		payload = createOpenAIChatPayloadForIntelligenceCheck(ginCtx, req.ModelID, req.Prompt)
		endpoint = providerOpenAIPath
	}
	if err != nil {
		return nil, err
	}
	body, marshalErr := json.MarshalIndent(payload, "", "  ")
	if marshalErr != nil {
		return nil, fmt.Errorf("marshal preview payload: %w", marshalErr)
	}
	return &IntelligenceCheckPayloadPreview{
		Protocol: resolvedProtocol,
		Endpoint: endpoint,
		Model:    req.ModelID,
		Body:     body,
	}, nil
}

// intelligenceCheckPreviewProtocol 与跑测的分支判断同源：
// anthropic 打 /v1/messages；openai 由 extra 决定 Responses 还是 Chat；其余按 Chat 展示（最接近）。
func intelligenceCheckPreviewProtocol(account *Account) string {
	if account == nil {
		return ""
	}
	switch {
	case account.Platform == PlatformAnthropic:
		return "claude"
	case account.Platform == PlatformOpenAI:
		if openai_compat.ShouldUseResponsesAPI(account.Extra) {
			return "responses"
		}
		return "chat"
	default:
		return "chat"
	}
}

// resolveIntelligenceCheckPreviewAccount 只是给预览用的一层薄包装，方便单测替换。
func (s *AccountTestService) resolveIntelligenceCheckPreviewAccount(ctx context.Context, accountID int64) (*Account, error) {
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("load account %d for preview: %w", accountID, err)
	}
	return account, nil
}
