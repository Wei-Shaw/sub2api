package service

import (
	"fmt"
	"net/http"
	"strings"
)

// openAIAccountBoundHistoryMessage is how some third-party Responses upstreams
// reject history that another account created. The error carries no error.code.
const openAIAccountBoundHistoryMessage = "this request contains account-bound history or file references"

// isOpenAIAccountBoundHistoryError matches only the start of the message, so an
// unrelated error that quotes customer text cannot trigger the recovery.
func isOpenAIAccountBoundHistoryError(statusCode int, body []byte) bool {
	if statusCode != http.StatusBadRequest {
		return false
	}
	message := strings.ToLower(strings.TrimSpace(extractUpstreamErrorMessage(body)))
	return strings.HasPrefix(message, openAIAccountBoundHistoryMessage)
}

// buildOpenAISelfContainedRetryBody removes the account-bound parts of input that
// can be dropped without leaving a dangling reference: reasoning items, encrypted
// compaction items, and the server-issued ids of plain messages and tool calls
// (a tool call id may otherwise still demand its dropped reasoning item).
//
// It reports false, meaning the request must not be retried, when nothing
// encrypted was removed or when the remainder still needs the original account:
// previous_response_id, conversation, item_reference, file or container
// references, or ciphertext nested inside other items. Removing those would
// silently drop content the customer sent, or orphan a tool result.
//
// The rejected ciphertext is deliberately not recorded in the
// invalid_encrypted_content lineage: it is still valid on the account that
// created it, and the session may return there.
func buildOpenAISelfContainedRetryBody(body []byte) ([]byte, bool, error) {
	var reqBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &reqBody); err != nil {
		return nil, false, fmt.Errorf("decode account-bound history retry body: %w", err)
	}
	input, ok := reqBody["input"].([]any)
	if !ok {
		return nil, false, nil
	}

	kept := make([]any, 0, len(input))
	removedCiphertext := false
	for _, rawItem := range input {
		item, ok := rawItem.(map[string]any)
		if !ok {
			kept = append(kept, rawItem)
			continue
		}
		_, encrypted := item["encrypted_content"]
		itemType, _ := item["type"].(string)
		switch strings.TrimSpace(itemType) {
		case "reasoning":
			removedCiphertext = removedCiphertext || encrypted
			continue
		case "compaction", "compaction_summary":
			if encrypted {
				removedCiphertext = true
				continue
			}
		case "", "message", "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output":
			delete(item, "id")
		}
		kept = append(kept, item)
	}
	if !removedCiphertext || len(kept) == 0 {
		return nil, false, nil
	}
	reqBody["input"] = kept
	if openAIRequestNeedsOriginalAccount(reqBody) {
		return nil, false, nil
	}
	retryBody, err := marshalOpenAIUpstreamJSON(reqBody)
	if err != nil {
		return nil, false, fmt.Errorf("serialize account-bound history retry body: %w", err)
	}
	return retryBody, true, nil
}

func openAIRequestNeedsOriginalAccount(reqBody map[string]any) bool {
	for _, key := range []string{"previous_response_id", "conversation"} {
		if isNonEmptyOpenAIReference(reqBody[key]) {
			return true
		}
	}
	return hasOpenAIAccountBoundReference(reqBody["input"]) || hasOpenAIAccountBoundReference(reqBody["tools"])
}

// hasOpenAIAccountBoundReference errs toward true: a false positive only means
// the original upstream error is returned instead of retrying.
func hasOpenAIAccountBoundReference(value any) bool {
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if hasOpenAIAccountBoundReference(item) {
				return true
			}
		}
	case map[string]any:
		if typed["type"] == "item_reference" {
			return true
		}
		for key, nested := range typed {
			switch key {
			case "encrypted_content", "file_id", "file_ids", "vector_store_ids", "container_id":
				if isNonEmptyOpenAIReference(nested) {
					return true
				}
			case "container":
				if id, ok := nested.(string); ok && id != "" {
					return true
				}
			case "parameters":
				// A tool's JSON schema may name a property file_id; it is not a reference.
				continue
			}
			if hasOpenAIAccountBoundReference(nested) {
				return true
			}
		}
	}
	return false
}

func isNonEmptyOpenAIReference(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(typed) != ""
	case []any:
		return len(typed) > 0
	default:
		return true
	}
}
