package service

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
)

// resolveClaudeClientTLSProfile 解析 claude 平台出站的 TLS/线缆画像。
//
// 优先级（与 codex/gemini 画像机制同构）：
//  1. account 级 TLS 指纹绑定（管理面板 opt-in）——显式绑定优先，含随机选择；
//  2. gateway.claude_client_profile 未关闭时：anthropic 平台 OAuth 账号默认
//     使用官方 Claude Code CLI 2.1.332 主 API 画像（Bun fetch 栈，HTTP/1.1，
//     aligned transport 按 official 头序重写请求头，见 repository/claudecode_header_order.go）；
//  3. "off" 或非 anthropic OAuth 账号：nil（Go 默认 transport）。
//
// API-key 账号不走画像：官方 CLI 不使用 x-api-key 认证上链，强套 CLI 指纹
// 反而制造身份矛盾（上游按认证方式区分客户端类别）。
func (s *GatewayService) resolveClaudeClientTLSProfile(account *Account) *tlsfingerprint.Profile {
	return resolveClaudeClientTLSProfile(s.cfg, s.tlsFPProfileService, account)
}

// resolveClaudeClientTLSProfile 是跨服务共用的 claude 出站画像解析
// （GatewayService / AccountTestService / UpstreamModels 出站面共用）。
func resolveClaudeClientTLSProfile(cfg *config.Config, tlsFP *TLSFingerprintProfileService, account *Account) *tlsfingerprint.Profile {
	// account 级显式绑定优先（含 id=-1 随机选择与绑定的自定义 profile）。
	if tlsFP != nil {
		if p := tlsFP.ResolveTLSProfile(account); p != nil {
			return p
		}
	}
	if account == nil || account.Platform != PlatformAnthropic || !account.IsOAuth() {
		return nil
	}
	if cfg != nil && strings.EqualFold(strings.TrimSpace(cfg.Gateway.ClaudeClientProfile), "off") {
		return nil
	}
	// 默认画像即官方主 API 握手；启动探测面（undici 栈）是 CLI 进程内部行为，
	// 网关无对应面（遥测 face 由 ClaudeTelemetryService 单独处理）。
	return tlsfingerprint.ClaudeCodeBunProfile()
}
