package handler

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// kiroReasoningCanonicalBody mirrors a native OpenAI Responses request whose input
// carries a provider-specific encrypted reasoning item (Kiro shape: encrypted_content
// coupled with an id and summary), plus surrounding message items.
const kiroReasoningCanonicalBody = `{"model":"gpt-5.1","stream":false,"input":[` +
	`{"type":"message","role":"user","content":"hello"},` +
	`{"type":"reasoning","id":"rs_kiro_abc123","encrypted_content":"ENC_BLOB","summary":[{"type":"summary_text","text":"thinking"}]},` +
	`{"type":"message","role":"assistant","content":"hi"}` +
	`]}`

func newOpenAIPassthroughAccount(id int64, passthrough bool) *service.Account {
	extra := map[string]any{"openai_passthrough": passthrough}
	return &service.Account{
		ID:       id,
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeAPIKey,
		Extra:    extra,
	}
}

func reasoningItemCount(t *testing.T, body []byte) int {
	t.Helper()
	count := 0
	gjson.GetBytes(body, "input").ForEach(func(_, item gjson.Result) bool {
		if item.Get("type").String() == "reasoning" {
			count++
		}
		return true
	})
	return count
}

// TestDeriveOpenAIForwardAttemptBody_CrossModeStripsKiroReasoning drives the real
// account-switch/request-body seam used inside OpenAIGatewayHandler.Responses: the
// same deriveOpenAIForwardAttemptBody call the failover loop makes, fed real
// *service.Account values in sequence. It proves the first passthrough attempt gets
// the untouched reasoning item, and after a failover to a non-passthrough account
// the second attempt body has the entire reasoning item removed — while the
// immutable canonical body is never mutated.
func TestDeriveOpenAIForwardAttemptBody_CrossModeStripsKiroReasoning(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	canonical := []byte(kiroReasoningCanonicalBody)

	kiro := newOpenAIPassthroughAccount(1, true)     // Kiro: openai_passthrough=true
	bedrock := newOpenAIPassthroughAccount(2, false) // Bedrock Mantle: passthrough disabled

	state := &openAIPassthroughFailoverState{}

	// Attempt 1 — passthrough (Kiro): original reasoning item must survive intact.
	firstBody := h.deriveOpenAIForwardAttemptBody(nil, canonical, kiro, state, true)
	require.Equal(t, 1, reasoningItemCount(t, firstBody), "first passthrough attempt must keep the reasoning item")
	require.Equal(t, "ENC_BLOB", gjson.GetBytes(firstBody, "input.1.encrypted_content").String())
	require.Equal(t, "rs_kiro_abc123", gjson.GetBytes(firstBody, "input.1.id").String())
	require.JSONEq(t, kiroReasoningCanonicalBody, string(firstBody), "first attempt body must equal the canonical body")

	// Attempt 2 — failover switches to non-passthrough (Bedrock): the whole
	// provider-specific encrypted reasoning item (id/summary/encrypted_content) is dropped.
	secondBody := h.deriveOpenAIForwardAttemptBody(nil, canonical, bedrock, state, true)
	require.Equal(t, 0, reasoningItemCount(t, secondBody), "cross-mode attempt must drop the reasoning item entirely")
	require.False(t, gjson.GetBytes(secondBody, "input.#(encrypted_content)").Exists(), "no encrypted_content may remain")
	require.NotContains(t, string(secondBody), "rs_kiro_abc123", "coupled reasoning id must be gone")
	require.NotContains(t, string(secondBody), "ENC_BLOB")

	// Surviving message items are preserved.
	require.Equal(t, 2, int(gjson.GetBytes(secondBody, "input.#").Int()))
	require.Equal(t, "hello", gjson.GetBytes(secondBody, "input.0.content").String())
	require.Equal(t, "hi", gjson.GetBytes(secondBody, "input.1.content").String())

	// The canonical body is immutable across attempts.
	require.JSONEq(t, kiroReasoningCanonicalBody, string(canonical), "canonical forwardBody must never be mutated")
}

// TestDeriveOpenAIForwardAttemptBody_SameModePreservesReasoning proves that
// non-passthrough attempts before any passthrough attempt, passthrough-family
// failovers, and switching into passthrough forward the canonical reasoning item
// unchanged.
func TestDeriveOpenAIForwardAttemptBody_SameModePreservesReasoning(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	canonical := []byte(kiroReasoningCanonicalBody)

	t.Run("non_passthrough_to_non_passthrough", func(t *testing.T) {
		state := &openAIPassthroughFailoverState{}
		first := h.deriveOpenAIForwardAttemptBody(nil, canonical, newOpenAIPassthroughAccount(10, false), state, true)
		second := h.deriveOpenAIForwardAttemptBody(nil, canonical, newOpenAIPassthroughAccount(11, false), state, true)
		require.Equal(t, 1, reasoningItemCount(t, first))
		require.Equal(t, 1, reasoningItemCount(t, second), "Bedrock-family failover must preserve reasoning")
		require.JSONEq(t, kiroReasoningCanonicalBody, string(second))
	})

	t.Run("passthrough_to_passthrough", func(t *testing.T) {
		state := &openAIPassthroughFailoverState{}
		first := h.deriveOpenAIForwardAttemptBody(nil, canonical, newOpenAIPassthroughAccount(20, true), state, true)
		second := h.deriveOpenAIForwardAttemptBody(nil, canonical, newOpenAIPassthroughAccount(21, true), state, true)
		require.Equal(t, 1, reasoningItemCount(t, first))
		require.Equal(t, 1, reasoningItemCount(t, second), "Kiro-family failover must preserve reasoning")
	})

	t.Run("non_passthrough_to_passthrough", func(t *testing.T) {
		state := &openAIPassthroughFailoverState{}
		_ = h.deriveOpenAIForwardAttemptBody(nil, canonical, newOpenAIPassthroughAccount(30, false), state, true)
		second := h.deriveOpenAIForwardAttemptBody(nil, canonical, newOpenAIPassthroughAccount(31, true), state, true)
		require.Equal(t, 1, reasoningItemCount(t, second), "switching into passthrough must preserve reasoning")
	})

	t.Run("same_account_pool_retry", func(t *testing.T) {
		state := &openAIPassthroughFailoverState{}
		kiro := newOpenAIPassthroughAccount(40, true)
		_ = h.deriveOpenAIForwardAttemptBody(nil, canonical, kiro, state, true)
		retry := h.deriveOpenAIForwardAttemptBody(nil, canonical, kiro, state, true)
		require.Equal(t, 1, reasoningItemCount(t, retry), "same-account retry must preserve reasoning")
	})
}

// TestDeriveOpenAIForwardAttemptBody_SanitizationSticksAcrossBedrockRetries proves
// that once a passthrough account has been attempted, all later non-passthrough
// retries and failovers remain sanitized instead of restoring the canonical Kiro
// reasoning item after the first Bedrock failure.
func TestDeriveOpenAIForwardAttemptBody_SanitizationSticksAcrossBedrockRetries(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	canonical := []byte(kiroReasoningCanonicalBody)
	state := &openAIPassthroughFailoverState{}

	kiro := newOpenAIPassthroughAccount(50, true)
	bedrockA := newOpenAIPassthroughAccount(51, false)
	bedrockB := newOpenAIPassthroughAccount(52, false)

	first := h.deriveOpenAIForwardAttemptBody(nil, canonical, kiro, state, true)
	second := h.deriveOpenAIForwardAttemptBody(nil, canonical, bedrockA, state, true)
	retry := h.deriveOpenAIForwardAttemptBody(nil, canonical, bedrockA, state, true)
	nextAccount := h.deriveOpenAIForwardAttemptBody(nil, canonical, bedrockB, state, true)

	require.Equal(t, 1, reasoningItemCount(t, first))
	require.Equal(t, 0, reasoningItemCount(t, second))
	require.Equal(t, 0, reasoningItemCount(t, retry), "same Bedrock account retry must remain sanitized")
	require.Equal(t, 0, reasoningItemCount(t, nextAccount), "later Bedrock account must remain sanitized")
	require.JSONEq(t, kiroReasoningCanonicalBody, string(canonical), "canonical forwardBody must never be mutated")
}

const accountBoundEncryptedCanonicalBody = `{"model":"gpt-5.1","stream":false,"input":[` +
	`{"type":"message","role":"user","content":"hello"},` +
	`{"type":"reasoning","id":"rs_acct_a","encrypted_content":"ENC_A","summary":[{"type":"summary_text","text":"keep"}]},` +
	`{"type":"compaction","id":"cmp_a","encrypted_content":"COMPACT_A"},` +
	`{"type":"agent_message","id":"amsg_a","content":[{"type":"input_text","text":"envelope"},{"type":"encrypted_content","encrypted_content":"AMSG_CIPHER"}]},` +
	`{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"},` +
	`{"type":"function_call_output","call_id":"call_1","output":"ok"}` +
	`]}`

// TestDeriveOpenAIForwardAttemptBody_AccountSwitchWithoutOwnerStripsAccountBoundCiphertext
// covers the OAuth -> OAuth failover seam: the target account is not the
// sticky/previous-response owner, so encrypted payload it cannot hydrate is
// stripped before the request, while plaintext, tool items and native compaction
// survive.
func TestDeriveOpenAIForwardAttemptBody_AccountSwitchWithoutOwnerStripsAccountBoundCiphertext(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	canonical := []byte(accountBoundEncryptedCanonicalBody)
	state := &openAIPassthroughFailoverState{}

	first := h.deriveOpenAIForwardAttemptBody(nil, canonical, newOpenAIPassthroughAccount(60, false), state, true)
	require.JSONEq(t, accountBoundEncryptedCanonicalBody, string(first), "the first account receives the canonical body")

	second := h.deriveOpenAIForwardAttemptBody(nil, canonical, newOpenAIPassthroughAccount(61, false), state, false)
	require.Equal(t, "hello", gjson.GetBytes(second, "input.0.content").String())
	require.False(t, gjson.GetBytes(second, "input.1.encrypted_content").Exists(),
		"reasoning ciphertext minted by the previous account must be stripped")
	require.Equal(t, "keep", gjson.GetBytes(second, "input.1.summary.0.text").String(), "reasoning skeleton must survive")
	require.Equal(t, "COMPACT_A", gjson.GetBytes(second, "input.2.encrypted_content").String(),
		"native compaction is the only persisted history and must not be dropped pre-emptively")
	require.Equal(t, "envelope", gjson.GetBytes(second, "input.3.content.0.text").String())
	require.Equal(t, int64(1), gjson.GetBytes(second, "input.3.content.#").Int(),
		"content[] encrypted fragments (amsg_* items) must be dropped")
	require.Equal(t, "lookup", gjson.GetBytes(second, "input.4.name").String())
	require.Equal(t, "ok", gjson.GetBytes(second, "input.5.output").String())

	require.JSONEq(t, accountBoundEncryptedCanonicalBody, string(canonical), "canonical forwardBody must never be mutated")
}

// TestDeriveOpenAIForwardAttemptBody_AccountSwitchWithOwnerEvidencePreserves
// proves the ownership evidence gate: when the target account is the sticky
// session / previous_response owner, its recoverable encrypted history is kept.
func TestDeriveOpenAIForwardAttemptBody_AccountSwitchWithOwnerEvidencePreserves(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	canonical := []byte(accountBoundEncryptedCanonicalBody)
	state := &openAIPassthroughFailoverState{}

	_ = h.deriveOpenAIForwardAttemptBody(nil, canonical, newOpenAIPassthroughAccount(70, false), state, true)
	second := h.deriveOpenAIForwardAttemptBody(nil, canonical, newOpenAIPassthroughAccount(71, false), state, true)
	require.JSONEq(t, accountBoundEncryptedCanonicalBody, string(second),
		"an account with ownership evidence must keep its encrypted history intact")
}

// TestDeriveOpenAIForwardAttemptBody_FirstAttemptWithoutOwnerEvidencePreserves
// keeps the preserve-first policy: proactive stripping only happens after the
// loop has actually switched accounts, so an unknown-owner first attempt is never
// silently shortened.
func TestDeriveOpenAIForwardAttemptBody_FirstAttemptWithoutOwnerEvidencePreserves(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	canonical := []byte(accountBoundEncryptedCanonicalBody)
	state := &openAIPassthroughFailoverState{}

	first := h.deriveOpenAIForwardAttemptBody(nil, canonical, newOpenAIPassthroughAccount(80, false), state, false)
	require.JSONEq(t, accountBoundEncryptedCanonicalBody, string(first))
}

// TestOpenAIForwardFailureCountsAsAccountFailure verifies that an exhausted
// invalid_encrypted_content recovery is not recorded as an account scheduling
// failure (which would raise the account error rate and feed the sticky-escape
// loop), while ordinary forward failures still are.
func TestOpenAIForwardFailureCountsAsAccountFailure(t *testing.T) {
	require.False(t, openAIForwardFailureCountsAsAccountFailure(
		fmt.Errorf("wrapped: %w", service.ErrOpenAIInvalidEncryptedContent)))
	require.True(t, openAIForwardFailureCountsAsAccountFailure(errors.New("upstream error: 500")))
	require.False(t, openAIForwardFailureCountsAsAccountFailure(nil))
}
