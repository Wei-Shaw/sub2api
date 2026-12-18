//go:build unit

package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

// ★ claude 平台 OAuth 账号：默认画像 = 官方 2.1.332 Bun 栈（HTTP/1.1 + 官方头序重写）。
func TestResolveClaudeClientTLSProfile_DefaultBunForOAuth(t *testing.T) {
	svc := &GatewayService{cfg: &config.Config{}}
	profile := svc.resolveClaudeClientTLSProfile(&Account{
		ID: 1, Platform: PlatformAnthropic, Type: AccountTypeOAuth,
	})
	require.NotNil(t, profile)
	require.Equal(t, "Claude Code 2.1.332 (Bun 1.4.6 fetch)", profile.Name)
	require.True(t, tlsfingerprint.IsClaudeAlignedProfileName(profile.Name),
		"默认画像必须携带官方头序重写语义")
}

// ★ gateway.claude_client_profile=off → nil（Go 默认 transport）。
func TestResolveClaudeClientTLSProfile_Off(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.ClaudeClientProfile = "off"
	svc := &GatewayService{cfg: cfg}
	require.Nil(t, svc.resolveClaudeClientTLSProfile(&Account{
		ID: 1, Platform: PlatformAnthropic, Type: AccountTypeOAuth,
	}))
}

// ★ 非 anthropic 平台 / API-key 账号不套 CLI 画像。
func TestResolveClaudeClientTLSProfile_NonAnthropicOrAPIKey(t *testing.T) {
	svc := &GatewayService{cfg: &config.Config{}}
	require.Nil(t, svc.resolveClaudeClientTLSProfile(&Account{
		ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
	}))
	require.Nil(t, svc.resolveClaudeClientTLSProfile(&Account{
		ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
	}))
}
