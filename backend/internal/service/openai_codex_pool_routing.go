package service

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

type codexPoolRoutingContextKey struct{}

type codexPoolRoutingDecision struct {
	officialOnly   bool
	allowAppServer bool
}

// WithCodexClientRestriction evaluates the original client before routing or
// upstream identity rewriting. Both account policies share one global policy
// snapshot and the forwarding detector. No request body is retained in context.
func (s *OpenAIGatewayService) WithCodexClientRestriction(ctx context.Context, c *gin.Context, body []byte) context.Context {
	policy := CodexRestrictionPolicy{EngineFingerprintSignals: openai.DefaultEngineFingerprintSignals}
	if s != nil && s.settingService != nil {
		policy = s.settingService.GetCodexRestrictionPolicy(ctx)
	}
	account := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"pool_mode": true},
		Extra:       map[string]any{"codex_cli_only": true},
	}
	detector := s.getCodexClientRestrictionDetector()
	result := detector.Detect(c, account, policy, body)
	matched := result.Enabled && result.Matched
	decision := codexPoolRoutingDecision{officialOnly: matched, allowAppServer: matched}
	// The app-server exception only widens the identity gate. Blacklist, version
	// and fingerprint failures cannot be rescued by it; avoid rescanning bodies.
	if result.Enabled && result.Reason == CodexClientRestrictionReasonNotMatchedUA {
		account.Extra["codex_cli_only_allow_app_server"] = true
		result = detector.Detect(c, account, policy, body)
		decision.allowAppServer = result.Enabled && result.Matched
	}
	return context.WithValue(ctx, codexPoolRoutingContextKey{}, decision)
}

// Only opted-in pool accounts are filtered here. Existing OAuth forwarding
// policy is unchanged. Missing client evidence cannot admit a restricted pool.
func codexPoolAllowsRequest(ctx context.Context, account *Account) bool {
	if account == nil || !account.IsPoolMode() || !account.IsCodexCLIOnlyEnabled() {
		return true
	}
	if ctx == nil {
		return false
	}
	decision, ok := ctx.Value(codexPoolRoutingContextKey{}).(codexPoolRoutingDecision)
	if !ok {
		return false
	}
	if account.IsCodexCLIOnlyAppServerAllowed() {
		return decision.allowAppServer
	}
	return decision.officialOnly
}

// Check each WS turn before identity normalization, including passthrough mode.
func (s *OpenAIGatewayService) checkCodexPoolWebSocketRequest(c *gin.Context, account *Account, body []byte) error {
	if account == nil || !account.IsPoolMode() || !account.IsCodexCLIOnlyEnabled() {
		return nil
	}
	result := s.detectCodexClientRestriction(c, account, body)
	if result.Enabled && !result.Matched {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		return NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, CodexClientRestrictionMessage(result), nil)
	}
	return nil
}
