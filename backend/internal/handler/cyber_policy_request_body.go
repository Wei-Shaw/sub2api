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
	if body, exists := c.Get(cyberPolicyRequestBodyKey); exists {
		return body.(string)
	}
	// Callers without an ingress snapshot can still supply the request body.
	return string(fallback)
}
