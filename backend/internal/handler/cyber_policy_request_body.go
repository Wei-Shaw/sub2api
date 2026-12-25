package handler

import "github.com/gin-gonic/gin"

const cyberPolicyRequestBodyKey = "cyber_policy_original_request_body"

// Capture before parsing, model mapping or policy rewrites. An immutable copy
// also protects the evidence from in-place edits in downstream adapters.
func captureCyberPolicyRequestBody(c *gin.Context, body []byte) {
	if _, exists := c.Get(cyberPolicyRequestBodyKey); !exists {
		c.Set(cyberPolicyRequestBodyKey, string(body))
	}
}

func cyberPolicyRequestBody(c *gin.Context, fallback []byte) string {
	value, _ := c.Get(cyberPolicyRequestBodyKey)
	if body, ok := value.(string); ok {
		return body
	}
	return string(fallback)
}
