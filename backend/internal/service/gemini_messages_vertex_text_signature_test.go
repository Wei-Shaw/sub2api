//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// claudeTestStreamBlockTypes 返回客户端 SSE 里各内容块的类型，按出现顺序。
func claudeTestStreamBlockTypes(t *testing.T, body string) []string {
	t.Helper()
	var types []string
	for _, start := range claudeTestEventsOfType(claudeTestSSEEvents(t, body), "content_block_start") {
		types = append(types, start.Get("content_block.type").String())
	}
	return types
}

func TestGeminiCompatForward_VertexTextPartSignatures(t *testing.T) {
	const textTurn = `{"candidates":[{"content":{"role":"model","parts":[` +
		`{"text":"plan","thought":true,"thoughtSignature":"SIG_THOUGHT"},` +
		`{"text":"PROBE_","thoughtSignature":"SIG_TEXT"},{"text":"DONE"},{"text":"","thoughtSignature":"SIG_TAIL"}]},` +
		`"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3}}`
	const callTurn = `{"candidates":[{"content":{"role":"model","parts":[` +
		`{"text":"Reading.","thoughtSignature":"SIG_TEXT"},` +
		`{"functionCall":{"name":"Read","args":{"file_path":"/a"}},"thoughtSignature":"SIG_CALL"},` +
		`{"text":"","thoughtSignature":"SIG_TAIL"}]},` +
		`"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3}}`
	reqBody := func(stream bool) []byte {
		s := "false"
		if stream {
			s = "true"
		}
		return []byte(`{"model":"gemini-4-neon","max_tokens":64,"stream":` + s + `,"thinking":{"type":"adaptive"},"messages":[{"role":"user","content":"go"}]}`)
	}

	t.Run("stream text turn ends with the text block", func(t *testing.T) {
		svc, _, c, rec := newGeminiVertexMessagesTestForward(t, geminiTestSSE(textTurn))
		_, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), reqBody(true))
		require.NoError(t, err)
		body := rec.Body.String()
		require.Equal(t, []string{"thinking", "text"}, claudeTestStreamBlockTypes(t, body))
		var text strings.Builder
		for _, delta := range claudeTestDeltas(claudeTestSSEEvents(t, body), "text_delta") {
			text.WriteString(delta.Get("text").String())
		}
		require.Equal(t, "PROBE_DONE", text.String())
		signatures := claudeTestDeltas(claudeTestSSEEvents(t, body), "signature_delta")
		require.Len(t, signatures, 1)
		require.Equal(t, geminiVertexThinkingSignatureMarker+"SIG_THOUGHT", signatures[0].Get("signature").String())
		require.NotContains(t, body, "SIG_TEXT")
		require.NotContains(t, body, "SIG_TAIL")
	})

	t.Run("non-stream text turn ends with the text block", func(t *testing.T) {
		svc, _, c, rec := newGeminiVertexMessagesTestForward(t, textTurn)
		_, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), reqBody(false))
		require.NoError(t, err)
		content := gjson.Get(rec.Body.String(), "content").Array()
		require.Len(t, content, 2, rec.Body.String())
		require.Equal(t, "thinking", content[0].Get("type").String())
		require.Equal(t, geminiVertexThinkingSignatureMarker+"SIG_THOUGHT", content[0].Get("signature").String())
		require.Equal(t, "text", content[1].Get("type").String())
		require.Equal(t, "PROBE_DONE", content[1].Get("text").String())
		require.NotContains(t, rec.Body.String(), "SIG_TEXT")
		require.NotContains(t, rec.Body.String(), "SIG_TAIL")
	})

	t.Run("stream function call keeps tool_use.signature", func(t *testing.T) {
		svc, _, c, rec := newGeminiVertexMessagesTestForward(t, geminiTestSSE(callTurn))
		_, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), reqBody(true))
		require.NoError(t, err)
		body := rec.Body.String()
		require.Equal(t, []string{"text", "tool_use"}, claudeTestStreamBlockTypes(t, body))
		starts := claudeTestEventsOfType(claudeTestSSEEvents(t, body), "content_block_start")
		require.Equal(t, "SIG_CALL", starts[1].Get("content_block.signature").String())
		require.Empty(t, claudeTestDeltas(claudeTestSSEEvents(t, body), "signature_delta"))
	})

	t.Run("non-stream function call keeps tool_use.signature", func(t *testing.T) {
		svc, _, c, rec := newGeminiVertexMessagesTestForward(t, callTurn)
		_, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), reqBody(false))
		require.NoError(t, err)
		content := gjson.Get(rec.Body.String(), "content").Array()
		require.Len(t, content, 2, rec.Body.String())
		require.Equal(t, "text", content[0].Get("type").String())
		require.Equal(t, "tool_use", content[1].Get("type").String())
		require.Equal(t, "SIG_CALL", content[1].Get("signature").String())
		require.NotContains(t, rec.Body.String(), "SIG_TEXT")
	})
}

func TestAntigravityClaudeStreamKeepsTextSignatureCarrier(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newAntigravityTestService(&config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	upstream := geminiTestSSE(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Answer.","thoughtSignature":"GEM_TEXT"}]},"finishReason":"STOP"}]}`)
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(upstream))}

	_, err := svc.handleClaudeStreamingResponse(c, resp, time.Now(), "gemini-4-neon", antigravity.ResponseTransformOptions{})
	require.NoError(t, err)
	body := rec.Body.String()
	require.Equal(t, []string{"text", "thinking"}, claudeTestStreamBlockTypes(t, body))
	signatures := claudeTestDeltas(claudeTestSSEEvents(t, body), "signature_delta")
	require.Len(t, signatures, 1)
	require.Equal(t, "GEM_TEXT", signatures[0].Get("signature").String())
}
