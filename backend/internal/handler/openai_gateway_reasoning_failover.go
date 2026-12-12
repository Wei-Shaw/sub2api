package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/service"
	"go.uber.org/zap"
)

// openAIPassthroughFailoverState tracks account and passthrough transitions for
// one Responses forwarding loop. Replayable reasoning may be stripped after a
// provider transition; account-bound encrypted content is stripped when the
// upcoming account cannot be shown to own it.
type openAIPassthroughFailoverState struct {
	passthroughSeen bool
	lastAccountID   int64
}

// deriveOpenAIForwardAttemptBody returns the request body for the upcoming forward
// attempt against account. It always derives from the immutable canonical body.
//
// Two independent rewrites may apply:
//   - Cross-mode failover: once a passthrough account has been attempted, every
//     later non-passthrough attempt drops the provider-specific encrypted
//     reasoning item in full.
//   - Account switch without ownership evidence: when the loop switched accounts
//     and the selected account is not the sticky-session / previous-response
//     owner, account-bound encrypted content that the new account cannot hydrate
//     is stripped (reasoning.encrypted_content and content[] encrypted
//     fragments), while native compaction items are preserved because they can be
//     the only persisted representation of earlier history.
//
// The canonical slice is never mutated. This method is invoked exactly once per
// forward attempt, immediately before the Forward call, and advances the failover
// state as a side effect.
func (h *OpenAIGatewayHandler) deriveOpenAIForwardAttemptBody(
	reqLog *zap.Logger,
	canonicalBody []byte,
	account *service.Account,
	state *openAIPassthroughFailoverState,
	encryptedHistoryOwnerMatched bool,
) []byte {
	if account == nil || state == nil {
		return canonicalBody
	}
	accountSwitched := state.lastAccountID != 0 && state.lastAccountID != account.ID
	state.lastAccountID = account.ID

	attemptBody := canonicalBody
	currentPassthrough := account.IsOpenAIPassthroughEnabled()
	if currentPassthrough {
		state.passthroughSeen = true
	} else if state.passthroughSeen {
		sanitized, changed, err := service.SanitizeOpenAICrossModeFailoverReasoning(canonicalBody)
		if err != nil {
			if reqLog != nil {
				reqLog.Warn("openai.failover_cross_mode_reasoning_sanitize_failed",
					zap.Int64("account_id", account.ID),
					zap.Error(err),
				)
			}
		} else if changed {
			if reqLog != nil {
				reqLog.Info("openai.failover_cross_mode_reasoning_stripped",
					zap.Int64("account_id", account.ID),
					zap.Bool("account_passthrough", currentPassthrough),
					zap.Bool("passthrough_seen", true),
				)
			}
			attemptBody = sanitized
		}
	}

	if accountSwitched && !encryptedHistoryOwnerMatched {
		sanitized, changed, err := service.SanitizeOpenAIAccountFailoverEncryptedContent(attemptBody)
		if err != nil {
			if reqLog != nil {
				reqLog.Warn("openai.failover_account_bound_encrypted_content_sanitize_failed",
					zap.Int64("account_id", account.ID),
					zap.Error(err),
				)
			}
		} else if changed {
			if reqLog != nil {
				reqLog.Info("openai.failover_account_bound_encrypted_content_stripped",
					zap.Int64("account_id", account.ID),
				)
			}
			attemptBody = sanitized
		}
	}
	return attemptBody
}
