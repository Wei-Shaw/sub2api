package service

import (
	"crypto/sha256"
	"fmt"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// withChatCompletionsMetadataUserID carries the client's top-level
// metadata.user_id of a Chat Completions request into the Anthropic body
// converted from it. ChatCompletionsRequest and ResponsesRequest have no
// metadata field, so the conversion never sets AnthropicRequest.Metadata and
// without this the Anthropic request never sees the id the client sent.
//
// Only a string user_id that ParseMetadataUserID accepts (JSON form with
// non-empty device_id and session_id, or the legacy form) is carried, as the
// raw JSON string token of the original body, so its bytes do not change.
// Every other metadata key is dropped. In every other case anthropicBody is
// returned as it is.
func withChatCompletionsMetadataUserID(chatBody, anthropicBody []byte) []byte {
	userID := gjson.GetBytes(chatBody, "metadata.user_id")
	if userID.Type != gjson.String {
		return anthropicBody
	}
	if parsed := ParseMetadataUserID(userID.String()); parsed == nil || parsed.SessionID == "" {
		return anthropicBody
	}
	out, err := sjson.SetRawBytes(anthropicBody, "metadata", []byte(`{"user_id":`+userID.Raw+`}`))
	if err != nil {
		return anthropicBody
	}
	return out
}

// Preserve client-supplied Anthropic identifiers. The upstream request builder
// syncs an existing X-Claude-Code-Session-Id from metadata.user_id.
func withClaudeChatSessionFallback(c *gin.Context, body []byte) []byte {
	session := explicitOpenAIHeaderSessionID(c)
	if session == "" || c.GetHeader("X-Claude-Code-Session-Id") != "" {
		return body
	}
	keyID := getAPIKeyIDFromContext(c)
	if keyID <= 0 || gjson.GetBytes(body, "metadata.user_id").Exists() {
		return body
	}

	// Keep the device stable per API key and scope each conversation to that key.
	scope := fmt.Sprintf("claude-chat:%d", keyID)
	deviceID := fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))
	sessionID := generateSessionUUID(scope + ":" + session)
	userID := FormatMetadataUserID(deviceID, "", sessionID, NewMetadataFormatMinVersion)
	out, err := sjson.SetBytes(body, "metadata.user_id", userID)
	if err != nil {
		return body
	}
	return out
}
