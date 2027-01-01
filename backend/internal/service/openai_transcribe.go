package service

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	chatgptTranscribeURL      = "https://chatgpt.com/backend-api/transcribe"
	chatgptTranscribeEndpoint = "/backend-api/transcribe"

	// OpenAITranscribeBillingModel 是 transcribe 用量记录的模型名。上游既不返回模型
	// 也不返回 token 用量：为该模型名配置渠道「按次」定价即按次固定计费；未配置时
	// 沿用定价缺失的既有口径，按零成本落一条用量记录。
	OpenAITranscribeBillingModel = "chatgpt-transcribe"
)

// ForwardTranscribe 把 ChatGPT 听写转写请求（multipart/form-data，字段 file）原样
// 转发到 chatgpt.com/backend-api/transcribe，并把上游响应原样写回客户端。
//
// 与 alpha/search 不同，这里刻意不做任何账号副作用：上游 429 / 401 / 5xx 与传输
// 错误都不标记限流、不临时下线、不写账号错误，也不返回 UpstreamFailoverError
// 触发换号。transcribe 是附属端点，单次失败不能代表账号的推理可用性。
//
// 返回值约定：仅上游 2xx 时返回非 nil 的 *OpenAIForwardResult（供按次计费）；
// 上游非 2xx 已原样透传给客户端时返回 (nil, nil)，不计费；传输错误返回普通
// error 且未写响应，由调用方写 502。
func (s *OpenAIGatewayService) ForwardTranscribe(ctx context.Context, c *gin.Context, account *Account, body []byte, contentType string) (*OpenAIForwardResult, error) {
	if s == nil || c == nil || account == nil {
		return nil, fmt.Errorf("service, context, and account are required")
	}
	if !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityTranscribe) {
		return nil, fmt.Errorf("account %d does not support transcribe", account.ID)
	}
	if _, err := s.prepareCodexAccountIdentitySource(ctx, c, account); err != nil {
		return nil, err
	}
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, err
	}
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, chatgptTranscribeURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		return nil, fmt.Errorf("build openai authentication headers: %w", err)
	}
	for key, values := range authHeaders {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	if err := s.applyCodexOAuthEndpointHeaders(ctx, c, account, req); err != nil {
		return nil, err
	}
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	SetOpsUpstreamEndpoint(c, chatgptTranscribeEndpoint)

	upstreamStart := time.Now()
	resp, err := s.doOpenAIUpstream(req, proxyURL, account)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
	if err != nil {
		return nil, fmt.Errorf("transcribe upstream request: %s", sanitizeUpstreamErrorMessage(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, fmt.Errorf("read transcribe response: %w", err)
	}
	writeOpenAIPassthroughResponseHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	responseContentType := resp.Header.Get("Content-Type")
	if responseContentType == "" {
		responseContentType = "application/json"
	}
	c.Data(resp.StatusCode, responseContentType, respBody)
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, nil
	}
	return &OpenAIForwardResult{
		RequestID:        strings.TrimSpace(resp.Header.Get("x-request-id")),
		UpstreamHeaders:  resp.Header,
		Model:            OpenAITranscribeBillingModel,
		UpstreamEndpoint: chatgptTranscribeEndpoint,
		Duration:         time.Since(upstreamStart),
	}, nil
}

// HasOpenAITranscribeAccount 报告分组内是否存在可承接 transcribe 的账号（不看
// 限流等临时状态）。仅在选号失败后调用，用于区分「分组只有 API Key 等不支持的
// 账号」（应返回 4xx）与「支持的账号暂时都不可用」（503）。
func (s *OpenAIGatewayService) HasOpenAITranscribeAccount(ctx context.Context, groupID *int64) (hasAccounts bool, hasCapable bool, err error) {
	accounts, err := s.listSchedulableAccounts(ctx, groupID, PlatformOpenAI)
	if err != nil {
		return false, false, err
	}
	for i := range accounts {
		if accounts[i].SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityTranscribe) {
			return true, true, nil
		}
	}
	return len(accounts) > 0, false, nil
}
