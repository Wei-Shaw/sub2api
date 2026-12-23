package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGatewayRequestArrayRewritesLargePayloadAllocation(t *testing.T) {
	const itemCount = 3000
	padding := strings.Repeat("p", 1<<20)

	t.Run("enforceCacheControlLimit_many_overflow_blocks", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"messages":[{"role":"user","content":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{"type":"text","text":"m","cache_control":{"type":"ephemeral"}}`)
		}
		_, _ = b.WriteString(`]}],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		allocated := measureTotalAllocBytes(func() {
			out = enforceCacheControlLimit(body)
		})
		require.True(t, gjson.ValidBytes(out))
		require.Equal(t, maxCacheControlBlocks, bytes.Count(out, cacheControlKeyBytes))
		require.Less(t, allocated, uint64(16*len(body)))
	})

	t.Run("forceEphemeralCacheControlTTL_many_blocks", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"messages":[{"role":"user","content":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{"type":"text","text":"m","cache_control":{"type":"ephemeral","ttl":"5m"}}`)
		}
		_, _ = b.WriteString(`]}],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		allocated := measureTotalAllocBytes(func() {
			out = forceEphemeralCacheControlTTL(body, cacheTTLTarget1h)
		})
		require.True(t, gjson.ValidBytes(out))
		require.Equal(t, itemCount, bytes.Count(out, []byte(`"1h"`)))
		require.Less(t, allocated, uint64(16*len(body)))
	})

	t.Run("stripDeferredToolCacheControl_many_tools", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"tools":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = fmt.Fprintf(&b, `{"name":"t%d","defer_loading":true,"cache_control":{"type":"ephemeral"}}`, i)
		}
		_, _ = b.WriteString(`],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		allocated := measureTotalAllocBytes(func() {
			out = stripDeferredToolCacheControl(body)
		})
		require.True(t, gjson.ValidBytes(out))
		require.Zero(t, bytes.Count(out, cacheControlKeyBytes))
		require.Less(t, allocated, uint64(16*len(body)))
	})

	t.Run("stripMessageCacheControl_many_blocks", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"messages":[{"role":"user","content":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{"type":"text","text":"m","cache_control":{"type":"ephemeral"}}`)
		}
		_, _ = b.WriteString(`]}],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		allocated := measureTotalAllocBytes(func() {
			out = stripMessageCacheControl(body)
		})
		require.True(t, gjson.ValidBytes(out))
		require.Zero(t, bytes.Count(out, cacheControlKeyBytes))
		require.Less(t, allocated, uint64(16*len(body)))
	})

	t.Run("syncBillingHeaderVersion_many_system_blocks", func(t *testing.T) {
		buildBody := func(pad string) []byte {
			var b bytes.Buffer
			_, _ = b.WriteString(`{"system":[`)
			for i := 0; i < 1500; i++ {
				if i > 0 {
					_ = b.WriteByte(',')
				}
				_, _ = b.WriteString(`{"type":"text","text":"x-anthropic-billing-header: cc_version=1.0.0; cc_entrypoint=cli"}`)
			}
			_, _ = b.WriteString(`],"messages":[{"role":"user","content":"`)
			_, _ = b.WriteString(pad)
			_, _ = b.WriteString(`"}]}`)
			return b.Bytes()
		}
		smallBody := buildBody(strings.Repeat("p", 16<<10))
		largeBody := buildBody(strings.Repeat("p", 2<<20))

		smallAlloc := measureTotalAllocBytes(func() {
			_ = syncBillingHeaderVersion(smallBody, "claude-cli/2.1.200 (external, cli)")
		})
		var out []byte
		largeAlloc := measureTotalAllocBytes(func() {
			out = syncBillingHeaderVersion(largeBody, "claude-cli/2.1.200 (external, cli)")
		})
		require.True(t, gjson.ValidBytes(out))
		require.Equal(t, 1500, bytes.Count(out, []byte("cc_version=2.1.200")))
		deltaBytes := uint64(len(largeBody) - len(smallBody))
		if largeAlloc > smallAlloc {
			require.Less(t, largeAlloc-smallAlloc, 8*deltaBytes)
		}
	})

	t.Run("normalizeClaudeOAuthSystemBody_many_system_blocks", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"system":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{"type":"text","text":"You are OpenCode, the best coding agent on the planet."}`)
		}
		_, _ = b.WriteString(`],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		var modified bool
		allocated := measureTotalAllocBytes(func() {
			out, modified = normalizeClaudeOAuthSystemBody(body)
		})
		require.True(t, modified)
		require.True(t, gjson.ValidBytes(out))
		require.Zero(t, bytes.Count(out, []byte("OpenCode")))
		require.Less(t, allocated, uint64(16*len(body)))
	})

	t.Run("convertAntigravityCompatResponsesToAnthropic_root_input_array", func(t *testing.T) {
		const sysCount = 1500
		buildRawInput := func(pad string) json.RawMessage {
			var b bytes.Buffer
			_ = b.WriteByte('[')
			for i := 0; i < sysCount; i++ {
				if i > 0 {
					_ = b.WriteByte(',')
				}
				_, _ = b.WriteString(`{"role":"system","content":"You are Claude Code, Anthropic's official CLI for Claude. Follow user rules."}`)
			}
			_, _ = b.WriteString(`,{"role":"user","content":"`)
			_, _ = b.WriteString(pad)
			_, _ = b.WriteString(`"}]`)
			return json.RawMessage(append([]byte(nil), b.Bytes()...))
		}
		smallInput := buildRawInput(strings.Repeat("p", 16<<10))
		largeInput := buildRawInput(strings.Repeat("p", 2<<20))

		smallReq := &apicompat.ResponsesRequest{Model: "claude-sonnet-4-6", Input: smallInput}
		smallAlloc := measureTotalAllocBytes(func() {
			_, err := convertAntigravityCompatResponsesToAnthropic(smallReq)
			require.NoError(t, err)
		})

		largeReq := &apicompat.ResponsesRequest{Model: "claude-sonnet-4-6", Input: largeInput}
		var anthropicReq *apicompat.AnthropicRequest
		var err error
		largeAlloc := measureTotalAllocBytes(func() {
			anthropicReq, err = convertAntigravityCompatResponsesToAnthropic(largeReq)
		})
		require.NoError(t, err)
		require.NotNil(t, anthropicReq)
		require.Zero(t, bytes.Count(largeReq.Input, []byte("Claude Code")))
		require.Equal(t, sysCount, bytes.Count(largeReq.Input, []byte("You are an AI agent.")))
		deltaBytes := uint64(len(largeInput) - len(smallInput))
		if largeAlloc > smallAlloc {
			require.Less(t, largeAlloc-smallAlloc, 16*deltaBytes)
		}
	})

	t.Run("normalizeGPT6ResponsesSampling_many_includes", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"model":"gpt-6-sol","include":["reasoning.encrypted_content"`)
		for i := 0; i < itemCount; i++ {
			_, _ = b.WriteString(`,"message.output_text.logprobs"`)
		}
		_, _ = b.WriteString(`],"input":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		var changed bool
		var err error
		allocated := measureTotalAllocBytes(func() {
			out, changed, err = normalizeGPT6ResponsesSampling(body, "gpt-6-sol")
		})
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, `["reasoning.encrypted_content"]`, gjson.GetBytes(out, "include").Raw)
		require.Less(t, allocated, uint64(16*len(body)))
	})

	t.Run("ensureDeepSeekAnthropicThinkingBlocks_many_messages", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"messages":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = fmt.Fprintf(&b, `{"role":"assistant","content":[{"type":"tool_use","id":"c%d","name":"fn","input":{}}]}`, i)
		}
		_, _ = b.WriteString(`],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		allocated := measureTotalAllocBytes(func() {
			out = ensureDeepSeekAnthropicThinkingBlocks(body)
		})
		require.True(t, gjson.ValidBytes(out))
		require.Equal(t, "thinking", gjson.GetBytes(out, "messages.0.content.0.type").String())
		require.Less(t, allocated, uint64(16*len(body)))
	})

	t.Run("ensureGeminiChatThoughtSignatures_many_tool_calls", func(t *testing.T) {
		account := &Account{
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"base_url": "https://generativelanguage.googleapis.com/v1beta/openai"},
		}
		var b bytes.Buffer
		_, _ = b.WriteString(`{"messages":[{"role":"assistant","tool_calls":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = fmt.Fprintf(&b, `{"id":"c%d","type":"function","function":{"name":"fn","arguments":"{}"}}`, i)
		}
		_, _ = b.WriteString(`]}],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		allocated := measureTotalAllocBytes(func() {
			out = ensureGeminiChatThoughtSignatures(account, body)
		})
		require.True(t, gjson.ValidBytes(out))
		require.NotEmpty(t, gjson.GetBytes(out, "messages.0.tool_calls.0.extra_content.google.thought_signature").String())
		require.Less(t, allocated, uint64(16*len(body)))
	})

	t.Run("removeOpenAIResponsesRejectedStatusAtIndex_many_items", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"input":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{"type":"function_call","status":"completed","name":"fn"}`)
		}
		_, _ = b.WriteString(`],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		var ok bool
		var err error
		allocated := measureTotalAllocBytes(func() {
			out, _, ok, err = removeOpenAIResponsesRejectedStatusAtIndex(body, 0)
		})
		require.NoError(t, err)
		require.True(t, ok)
		require.True(t, gjson.ValidBytes(out))
		require.Zero(t, bytes.Count(out, []byte(`"status"`)))
		require.Less(t, allocated, uint64(16*len(body)))
	})

	t.Run("canonicalizeGrokMediaImageURLFields_many_images", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"images":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = fmt.Fprintf(&b, `{"image_url":"https://example.com/%d.png"}`, i)
		}
		_, _ = b.WriteString(`],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		var err error
		allocated := measureTotalAllocBytes(func() {
			out, err = canonicalizeGrokMediaImageURLFields(body, "images")
		})
		require.NoError(t, err)
		require.True(t, gjson.ValidBytes(out))
		require.Zero(t, bytes.Count(out, []byte(`"image_url"`)))
		require.Equal(t, "https://example.com/0.png", gjson.GetBytes(out, "images.0.url").String())
		require.Less(t, allocated, uint64(16*len(body)))
	})

	t.Run("ensureDeepSeekChatReasoningPlaceholders_truncated_tail", func(t *testing.T) {
		account := &Account{
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"base_url": "https://api.deepseek.com/v1"},
		}
		var b bytes.Buffer
		_, _ = b.WriteString(`{"model":"deepseek-reasoner","messages":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{"role":"assistant","content":"ok"}`)
		}
		// Unclosed trailing object should return unchanged without rewriting.
		_, _ = b.WriteString(`,{"role":"assistant","content":"`)
		_, _ = b.WriteString(padding)
		body := b.Bytes()

		var out []byte
		allocated := measureTotalAllocBytes(func() {
			out = ensureDeepSeekChatReasoningPlaceholders(account, body)
		})
		require.Equal(t, body, out)
		require.Less(t, allocated, uint64(4*len(body)))
	})

	t.Run("normalizeOllamaCloudChatCompletionsResponseJSON_many_choices", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"choices":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = fmt.Fprintf(&b, `{"index":%d,"message":{"role":"assistant","reasoning":"think"},"delta":{"reasoning":"d"}}`, i)
		}
		_, _ = b.WriteString(`],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		allocated := measureTotalAllocBytes(func() {
			out = normalizeOllamaCloudChatCompletionsResponseJSON(body)
		})
		require.True(t, gjson.ValidBytes(out))
		require.Equal(t, "think", gjson.GetBytes(out, "choices.0.message.reasoning_content").String())
		require.Equal(t, "d", gjson.GetBytes(out, "choices.0.delta.reasoning_content").String())
		require.Less(t, allocated, uint64(16*len(body)))
	})

	t.Run("stripEmptyChatToolCallIdentity_many_tool_calls", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"choices":[{"index":0,"delta":{"tool_calls":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = fmt.Fprintf(&b, `{"index":%d,"id":"","function":{"name":"","arguments":"x"}}`, i)
		}
		_, _ = b.WriteString(`]}}],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		payload := b.Bytes()

		var out []byte
		var changed bool
		allocated := measureTotalAllocBytes(func() {
			out, changed = stripEmptyChatToolCallIdentity(payload)
		})
		require.True(t, changed)
		require.True(t, gjson.ValidBytes(out))
		require.False(t, gjson.GetBytes(out, "choices.0.delta.tool_calls.0.id").Exists())
		require.False(t, gjson.GetBytes(out, "choices.0.delta.tool_calls.0.function.name").Exists())
		require.Equal(t, "x", gjson.GetBytes(out, "choices.0.delta.tool_calls.0.function.arguments").String())
		require.Less(t, allocated, uint64(16*len(payload)))
	})

	t.Run("normalizeCompletedImageGenerationStatus_many_outputs", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"type":"response.completed","response":{"output":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = fmt.Fprintf(&b, `{"type":"image_generation_call","id":"img_%d","status":"generating","result":"b64"}`, i)
		}
		_, _ = b.WriteString(`],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}}`)
		data := b.Bytes()

		var out []byte
		var changed bool
		allocated := measureTotalAllocBytes(func() {
			out, changed = normalizeCompletedImageGenerationStatus(data)
		})
		require.True(t, changed)
		require.True(t, gjson.ValidBytes(out))
		require.Equal(t, "completed", gjson.GetBytes(out, "response.output.0.status").String())
		require.Less(t, allocated, uint64(16*len(data)))
	})
}
