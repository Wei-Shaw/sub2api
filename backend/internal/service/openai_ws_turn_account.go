package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	coderws "github.com/coder/websocket"
)

// openAIWSTurnRecheckTimeout bounds every read of one recheck together.
const openAIWSTurnRecheckTimeout = 3 * time.Second

// ErrOpenAIWSTurnAccountChanged marks a client connection closed between turns
// because its account changed. It is not a fault of the account.
var ErrOpenAIWSTurnAccountChanged = errors.New("websocket account changed since it was selected")

// RecheckOpenAIWSTurnAccount decides whether an open client WebSocket may send
// another turn to the account selected when it connected. HTTP requests recheck
// the account on every sticky hit; a WebSocket selects once, so each later turn
// has to repeat that recheck against the current account.
//
// A non-nil error closes the client with 1013. Codex then reconnects with its
// full input and goes through account selection again. When the account, its
// parent or its group cannot be read, the turn proceeds and the next one checks
// again: only a state that was actually read may end the connection.
func (s *OpenAIGatewayService) RecheckOpenAIWSTurnAccount(
	ctx context.Context,
	selected *Account,
	groupID *int64,
	sessionHash string,
	platform string,
	requestedModel string,
	requiredCapability OpenAIEndpointCapability,
) error {
	if s == nil || s.accountRepo == nil || selected == nil {
		return nil
	}
	latest, reason, err := s.readOpenAIWSTurnAccount(ctx, selected.ID, groupID, platform, requestedModel, requiredCapability)
	if err != nil {
		slog.Warn("openai_ws_turn_account_read_failed", "account_id", selected.ID, "group_id", derefGroupID(groupID), "error", err)
		return nil
	}
	if reason != "" {
		s.unbindOpenAIWSTurnAccount(ctx, groupID, sessionHash, selected.ID)
	} else if openAIWSAccountExitChanged(selected, latest) {
		// The account itself is still eligible: keep the binding so that the
		// client returns to it, and to its prompt cache, through the new exit.
		reason = "proxy_changed"
	}
	if reason == "" {
		return nil
	}
	slog.Info("openai_ws_turn_account_changed",
		"account_id", selected.ID, "group_id", derefGroupID(groupID), "model", requestedModel, "reason", reason)
	return NewOpenAIWSClientCloseError(
		coderws.StatusTryAgainLater,
		"account is no longer eligible for this connection, please reconnect",
		ErrOpenAIWSTurnAccountChanged,
	)
}

// readOpenAIWSTurnAccount loads the current account and the reason it may no
// longer serve the connection, or "" when it still may. The error is set only
// when a failed read left that undecided.
func (s *OpenAIGatewayService) readOpenAIWSTurnAccount(
	ctx context.Context,
	accountID int64,
	groupID *int64,
	platform string,
	requestedModel string,
	requiredCapability OpenAIEndpointCapability,
) (*Account, string, error) {
	ctx, cancel := context.WithTimeout(ctx, openAIWSTurnRecheckTimeout)
	defer cancel()
	latest, err := s.accountRepo.GetByID(ctx, accountID)
	if errors.Is(err, ErrAccountNotFound) || (err == nil && latest == nil) {
		return nil, "account_missing", nil
	}
	if err != nil {
		return nil, "", err
	}

	ctx = s.withOpenAIQuotaAutoPauseContext(ctx)
	ctx = s.withOpenAIVideoSchedulingChannelContext(ctx, groupID)
	ctx = withOpenAIImageSizeStickyAccount(ctx, latest.ID)
	// Selection re-admits quarantined exits when nothing else is left. Closing on
	// quarantine would then disconnect the client before every turn.
	ctx = withOpenAIProxyStreamQuarantineBypass(ctx)
	platform = NormalizeOpenAICompatiblePlatform(platform)
	reason, err := s.openAIAccountRecheckFailureReason(ctx, latest, groupID, platform, requestedModel, false, requiredCapability)
	if reason == "" && latest.IsGrok() {
		reason = s.grokWSTurnAccountFailureReason(ctx, latest, requestedModel)
	}
	if reason != "" {
		return latest, reason, nil
	}
	return latest, "", err
}

func (s *OpenAIGatewayService) grokWSTurnAccountFailureReason(ctx context.Context, latest *Account, requestedModel string) string {
	if len(s.filterGrokFreeQuotaAccountsForOpenAI(ctx, []Account{*latest})) == 0 {
		return "grok_free_quota"
	}
	now := time.Now()
	upstreamModel := canonicalOpenAIAccountSchedulingModel(latest, requestedModel)
	if isGrokTeamModelRateLimited(latest, upstreamModel, now) || isGrokModelQuotaBlocked(latest.ID, upstreamModel, now) {
		return "model_rate_limited"
	}
	return ""
}

// unbindOpenAIWSTurnAccount drops the sticky binding unless another connection
// has already moved the session to a different account.
func (s *OpenAIGatewayService) unbindOpenAIWSTurnAccount(ctx context.Context, groupID *int64, sessionHash string, accountID int64) {
	if sessionHash == "" {
		return
	}
	if bound, err := s.getStickySessionAccountID(ctx, groupID, sessionHash); err != nil || bound != accountID {
		return
	}
	_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
}

func openAIWSAccountExitChanged(selected, latest *Account) bool {
	if derefGroupID(selected.ProxyID) != derefGroupID(latest.ProxyID) {
		return true
	}
	// Scheduler projections may omit the proxy itself; compare it only when both
	// sides carry it.
	return selected.Proxy != nil && latest.Proxy != nil &&
		openAIWSAccountProxyURL(selected) != openAIWSAccountProxyURL(latest)
}
