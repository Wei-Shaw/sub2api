package service

import (
	"net/url"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const geminiAIStudioHost = "generativelanguage.googleapis.com"

// targetsGeminiAIStudio reports whether the account's Chat Completions
// upstream is Google AI Studio's OpenAI-compatible endpoint.
func targetsGeminiAIStudio(account *Account) bool {
	if account == nil {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(account.GetOpenAIBaseURL()))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), geminiAIStudioHost)
}

// ensureGeminiChatThoughtSignatures gives every replayed assistant tool call a
// Gemini thought signature before the request goes to AI Studio.
//
// Gemini returns the signature in tool_calls[].extra_content.google, but the
// Responses items Codex keeps have no place for it, so history comes back
// without one and AI Studio answers 400 "Function call is missing a
// thought_signature in functionCall parts". Missing signatures get the
// documented skip_thought_signature_validator value, the same one the native
// Gemini path uses. The "__thought__<signature>" suffix that Unity's LiteLLM
// puts in call ids is deliberately not reused: it comes from a different
// Google backend and AI Studio rejects it as "Corrupted thought signature".
// Existing signatures are kept, and other upstreams get the body unchanged.
func ensureGeminiChatThoughtSignatures(account *Account, body []byte) []byte {
	if !targetsGeminiAIStudio(account) || len(body) == 0 {
		return body
	}
	messages := parseRawJSONView(body).Get("messages")
	if !messages.IsArray() {
		return body
	}
	var edits []jsonSpanEdit
	failed := false
	messages.ForEach(func(_, msg gjson.Result) bool {
		if msg.Get("role").String() != "assistant" {
			return true
		}
		calls := msg.Get("tool_calls")
		if !calls.IsArray() {
			return true
		}
		calls.ForEach(func(_, call gjson.Result) bool {
			if call.Get("extra_content.google.thought_signature").String() != "" {
				return true
			}
			rewritten, err := sjson.Set(call.Raw, "extra_content.google.thought_signature", geminiDummyThoughtSignature)
			if err != nil {
				failed = true
				return false
			}
			edit, ok := newJSONSpanEdit(call, rewritten)
			if !ok {
				failed = true
				return false
			}
			edits = append(edits, edit)
			return true
		})
		return !failed
	})
	if failed || len(edits) == 0 {
		return body
	}
	if out, ok := applyJSONSpanEdits(body, edits); ok {
		return out
	}
	return body
}
