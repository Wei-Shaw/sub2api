package service

import (
	"net/http"
	"strings"
	"time"
)

func (s *OpenAIGatewayService) SetPluginManager(manager *PluginManager) {
	s.pluginManager = manager
}

func (s *OpenAIGatewayService) doOpenAIUpstreamWithToken(request *http.Request, proxyURL string, account *Account, replay *openAI401Replay) (*http.Response, error) {
	if replay == nil || account == nil || account.IsShadow() {
		return s.doOpenAIUpstream(request, proxyURL, account)
	}
	identity := oauth401RequestIdentity(account)
	if replay.used != "" {
		paused := time.Now()
		if replay.guard != nil {
			replay.guard.stopHeaderWait()
		}
		current, err := s.accountRepo.GetByID(request.Context(), replay.identity.accountID)
		if err != nil || current == nil || strings.TrimSpace(current.GetOpenAIAccessToken()) != replay.used ||
			oauth401Bearer(request) != replay.given || identity != replay.identity ||
			!oauth401CanResend(request, replay.expected, current) {
			*replay = openAI401Replay{}
			if request.Body != nil {
				_ = request.Body.Close()
			}
			return nil, errOpenAIReplayUnavailable
		}
		request.Header.Set("Authorization", "Bearer "+replay.used)
		replay.resumeHeaderWait(paused)
	}
	response, err := s.doOpenAIUpstream(request, proxyURL, account)
	if err == nil && response != nil && response.StatusCode == http.StatusUnauthorized {
		return s.retryOpenAIOAuth401(request, proxyURL, account, response, identity, replay)
	}
	return response, err
}

// doOpenAIUpstream 只在 OpenAI OAuth 能力绑定已启用时把真实请求交给插件。
// 插件返回标准 http.Response，响应解析、错误映射、SSE 和计费仍由现有核心链处理。
func (s *OpenAIGatewayService) doOpenAIUpstream(request *http.Request, proxyURL string, account *Account) (*http.Response, error) {
	if s.pluginManager != nil {
		response, handled, err := s.pluginManager.RoundTripOpenAIOAuth(request.Context(), request, proxyURL, account)
		if handled {
			return response, err
		}
	}
	// Compress only what goes over the wire, after every step that reads or
	// rewrites the body (including plugins) has run.
	if err := applyCodexRequestCompression(request, account); err != nil {
		return nil, err
	}
	return s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
}

// doOpenAIAccountTestUpstream 让 OpenAI OAuth 账号测试与真实转发使用同一插件路径。
// API Key 和未命中插件的账号保持各自原有的 HTTPUpstream 行为。
func (s *AccountTestService) doOpenAIAccountTestUpstream(
	request *http.Request,
	proxyURL string,
	account *Account,
	useTLSFallback bool,
) (*http.Response, error) {
	if s.pluginManager != nil {
		response, handled, err := s.pluginManager.RoundTripOpenAIOAuth(request.Context(), request, proxyURL, account)
		if handled {
			return response, err
		}
	}
	if useTLSFallback {
		return s.httpUpstream.DoWithTLS(
			request,
			proxyURL,
			account.ID,
			account.Concurrency,
			s.tlsFPProfileService.ResolveTLSProfile(account),
		)
	}
	return s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
}
