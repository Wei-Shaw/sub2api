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
	rejection      string // client-facing reason when officialOnly is false
}

// CodexPoolClientsOnlyMessage is returned when every account that could serve
// the request is reserved for Codex clients.
const CodexPoolClientsOnlyMessage = "This group only allows Codex official clients for the requested model"

// WithCodexClientRestriction evaluates the original client before routing or
// upstream identity rewriting. Both account policies share one global policy
// snapshot and the forwarding detector. No request body is retained in context.
func (s *OpenAIGatewayService) WithCodexClientRestriction(ctx context.Context, c *gin.Context, body []byte) context.Context {
	return s.withCodexClientRestrictionPolicy(ctx, c, body, s.codexPoolRestrictionPolicy(ctx))
}

// WithCodexClientDiscoveryRestriction is the model-list variant. Codex sends no
// x-codex-* headers and no body on GET /models, so requiring an engine
// fingerprint would reject genuine clients. Identity, version and blacklist
// checks still apply, and generation requests keep the full policy.
func (s *OpenAIGatewayService) WithCodexClientDiscoveryRestriction(ctx context.Context, c *gin.Context) context.Context {
	policy := s.codexPoolRestrictionPolicy(ctx)
	policy.EngineFingerprintSignals = nil
	return s.withCodexClientRestrictionPolicy(ctx, c, nil, policy)
}

func (s *OpenAIGatewayService) codexPoolRestrictionPolicy(ctx context.Context) CodexRestrictionPolicy {
	if s != nil && s.settingService != nil {
		return s.settingService.GetCodexRestrictionPolicy(ctx)
	}
	return CodexRestrictionPolicy{EngineFingerprintSignals: openai.DefaultEngineFingerprintSignals}
}

func (s *OpenAIGatewayService) withCodexClientRestrictionPolicy(ctx context.Context, c *gin.Context, body []byte, policy CodexRestrictionPolicy) context.Context {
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
	if !matched {
		decision.rejection = CodexPoolClientsOnlyMessage
		if result.Reason == CodexClientRestrictionReasonVersionTooLow || result.Reason == CodexClientRestrictionReasonVersionTooHigh {
			decision.rejection = CodexClientRestrictionMessage(result)
		}
	}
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

// codexPoolRejectsClient reports a positive client rejection. Unlike
// codexPoolAllowsRequest it never treats missing evidence as the client's fault.
func codexPoolRejectsClient(ctx context.Context, account *Account) bool {
	if ctx == nil {
		return false
	}
	_, evaluated := ctx.Value(codexPoolRoutingContextKey{}).(codexPoolRoutingDecision)
	return evaluated && !codexPoolAllowsRequest(ctx, account)
}

// CodexPoolRejectionMessage returns the client-facing reason recorded for ctx.
func CodexPoolRejectionMessage(ctx context.Context) string {
	if ctx != nil {
		if decision, ok := ctx.Value(codexPoolRoutingContextKey{}).(codexPoolRoutingDecision); ok && decision.rejection != "" {
			return decision.rejection
		}
	}
	return CodexPoolClientsOnlyMessage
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
