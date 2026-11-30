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

func TestConvertClaudeMessagesToGeminiRequest_MarkedThinkingSignatures(t *testing.T) {
	marked := func(sig string) string { return geminiVertexThinkingSignatureMarker + sig }
	tests := []struct {
		name        string
		blocks      string
		wantVertex  []string
		wantDefault []string
	}{
		{
			name:        "Claude-origin thinking before a call falls back to the dummy",
			blocks:      `{"type":"thinking","thinking":"plan","signature":"EqANTHROPIC"},{"type":"tool_use","id":"a","name":"Read","input":{}}`,
			wantVertex:  []string{geminiDummyThoughtSignature},
			wantDefault: []string{"EqANTHROPIC"},
		},
		{
			name:        "Claude-origin thinking before text is not carried",
			blocks:      `{"type":"thinking","thinking":"plan","signature":"EqANTHROPIC"},{"type":"text","text":"Answer"}`,
			wantVertex:  []string{""},
			wantDefault: []string{"EqANTHROPIC"},
		},
		{
			name:        "a marked signature is carried without its marker",
			blocks:      `{"type":"thinking","thinking":"plan","signature":"` + marked("GEM_T") + `"},{"type":"tool_use","id":"a","name":"Read","input":{}}`,
			wantVertex:  []string{"GEM_T"},
			wantDefault: []string{marked("GEM_T")},
		},
		{
			name:       "a marked signature block after text goes back to the text",
			blocks:     `{"type":"text","text":"Answer"},{"type":"thinking","thinking":"","signature":"` + marked("GEM_TEXT") + `"}`,
			wantVertex: []string{"GEM_TEXT"},
		},
		{
			name:        "tool_use.signature is not touched",
			blocks:      `{"type":"tool_use","id":"a","name":"Read","input":{},"signature":"GEM_CALL"}`,
			wantVertex:  []string{"GEM_CALL"},
			wantDefault: []string{"GEM_CALL"},
		},
		{
			name:       "a marker in front of the dummy or of nothing is not carried",
			blocks:     `{"type":"thinking","thinking":"a","signature":"` + marked(geminiDummyThoughtSignature) + `"},{"type":"text","text":"One"},{"type":"thinking","thinking":"b","signature":"` + marked("") + `"},{"type":"text","text":"Two"}`,
			wantVertex: []string{"", ""},
		},
	}
	signatures := func(t *testing.T, out []byte) []string {
		var got []string
		for _, part := range gjson.GetBytes(out, "contents.1.parts").Array() {
			got = append(got, part.Get("thoughtSignature").String())
		}
		return got
	}
	for _, tt := range tests {
		body := []byte(`{"messages":[{"role":"user","content":"go"},{"role":"assistant","content":[` + tt.blocks + `]}]}`)
		t.Run("vertex/"+tt.name, func(t *testing.T) {
			out, err := convertClaudeMessagesToGeminiRequest(body, "gemini-4-neon", true)
			require.NoError(t, err)
			require.Equal(t, tt.wantVertex, signatures(t, out))
		})
		if tt.wantDefault != nil {
			t.Run("default/"+tt.name, func(t *testing.T) {
				out, err := convertClaudeMessagesToGeminiGenerateContent(body, "gemini-4-neon")
				require.NoError(t, err)
				require.Equal(t, tt.wantDefault, signatures(t, out))
			})
		}
	}
}

func TestGeminiCompatForward_VertexSendsOnlyItsOwnThinkingSignatures(t *testing.T) {
	reqBody := `{"model":"gemini-4-neon","max_tokens":64,"stream":true,"messages":[
		{"role":"user","content":"read a"},
		{"role":"assistant","content":[
			{"type":"thinking","thinking":"Claude planned this.","signature":"EqANTHROPIC"},
			{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_path":"/a"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"A"}]},
		{"role":"assistant","content":[
			{"type":"text","text":"Read it."},
			{"type":"thinking","thinking":"","signature":"` + geminiVertexThinkingSignatureMarker + `GEM_TEXT"}]},
		{"role":"user","content":"next"}]}`
	upstream := geminiTestSSE(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Next.","thought":true,"thoughtSignature":"GEM_NEXT"},{"text":"Done.","thoughtSignature":"GEM_DONE"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":30,"candidatesTokenCount":2}}`)
	svc, httpStub, c, rec := newGeminiVertexMessagesTestForward(t, upstream)

	_, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), []byte(reqBody))
	require.NoError(t, err)

	sent, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)
	contents := gjson.GetBytes(sent, "contents").Array()
	require.Equal(t, geminiDummyThoughtSignature, contents[1].Get("parts.0.thoughtSignature").String(), "an Anthropic signature must not reach Vertex")
	require.NotContains(t, string(sent), "EqANTHROPIC")
	require.Equal(t, "GEM_TEXT", contents[3].Get("parts.0.thoughtSignature").String())
	require.NotContains(t, string(sent), geminiVertexThinkingSignatureMarker)

	signatures := claudeTestDeltas(claudeTestSSEEvents(t, rec.Body.String()), "signature_delta")
	require.Len(t, signatures, 1)
	require.Equal(t, geminiVertexThinkingSignatureMarker+"GEM_NEXT", signatures[0].Get("signature").String())
	require.NotContains(t, rec.Body.String(), "GEM_DONE", "a text-part signature does not reach the client")
}

func TestGeminiCompatForward_AIStudioSendsNoThinkingSignatureFromHistory(t *testing.T) {
	reqBody := `{"model":"gemini-4-neon","max_tokens":64,"stream":true,"messages":[
		{"role":"user","content":"read a"},
		{"role":"assistant","content":[
			{"type":"thinking","thinking":"Claude planned this.","signature":"EqANTHROPIC_CALL"},
			{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_path":"/a"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"A"}]},
		{"role":"assistant","content":[
			{"type":"thinking","thinking":"Claude answered.","signature":"EqANTHROPIC_TEXT"},
			{"type":"text","text":"Read it."}]},
		{"role":"user","content":"next"}]}`
	upstream := geminiTestSSE(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Done."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":30,"candidatesTokenCount":2}}`)
	aiStudio := &Account{
		ID:          813,
		Platform:    PlatformGemini,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "gemini-api-key"},
		Concurrency: 1,
	}
	svc, httpStub, c, _ := newGeminiVertexMessagesTestForward(t, upstream)

	_, err := svc.Forward(context.Background(), c, aiStudio, []byte(reqBody))
	require.NoError(t, err)

	sent, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)
	require.NotContains(t, string(sent), "EqANTHROPIC", "an Anthropic signature must not reach Gemini")
	contents := gjson.GetBytes(sent, "contents").Array()
	require.Len(t, contents, 5)
	require.Equal(t, geminiDummyThoughtSignature, contents[1].Get("parts.0.thoughtSignature").String())
	require.Equal(t, "Read it.", contents[3].Get("parts.0.text").String())
	require.False(t, contents[3].Get("parts.0.thoughtSignature").Exists())
}

func TestAntigravityClaudeStreamKeepsRawThinkingSignatures(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newAntigravityTestService(&config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	upstream := geminiTestSSE(`{"candidates":[{"content":{"role":"model","parts":[{"text":"plan","thought":true,"thoughtSignature":"GEM_THOUGHT"},{"functionCall":{"name":"Read","args":{}},"thoughtSignature":"GEM_CALL"}]},"finishReason":"STOP"}]}`)
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(upstream))}

	_, err := svc.handleClaudeStreamingResponse(c, resp, time.Now(), "gemini-4-neon", antigravity.ResponseTransformOptions{})
	require.NoError(t, err)
	body := rec.Body.String()
	require.NotContains(t, body, geminiVertexThinkingSignatureMarker)
	signatures := claudeTestDeltas(claudeTestSSEEvents(t, body), "signature_delta")
	require.Len(t, signatures, 1)
	require.Equal(t, "GEM_THOUGHT", signatures[0].Get("signature").String())
	require.Contains(t, body, `"signature":"GEM_CALL"`)
}
