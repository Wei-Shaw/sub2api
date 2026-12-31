//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func newGeminiVertexMessagesTestForward(t *testing.T, upstreamBody string) (*GeminiMessagesCompatService, *geminiCompatHTTPUpstreamStub, *gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc, httpStub := newGeminiVertexAPIKeyTestService()
	contentType := "application/json"
	if strings.HasPrefix(upstreamBody, "data:") {
		contentType = "text/event-stream"
	}
	httpStub.response = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	return svc, httpStub, c, rec
}

func geminiTestSSE(chunks ...string) string {
	var b strings.Builder
	for _, chunk := range chunks {
		b.WriteString("data: " + chunk + "\n\n")
	}
	return b.String()
}

// claudeTestSSEEvents 返回客户端 SSE 里每个 data 负载，按出现顺序。
func claudeTestSSEEvents(t *testing.T, body string) []gjson.Result {
	t.Helper()
	var events []gjson.Result
	for _, payload := range collectSSEDataPayloads(t, body) {
		events = append(events, gjson.Parse(payload))
	}
	return events
}

func claudeTestEventsOfType(events []gjson.Result, eventType string) []gjson.Result {
	var out []gjson.Result
	for _, event := range events {
		if event.Get("type").String() == eventType {
			out = append(out, event)
		}
	}
	return out
}

func claudeTestDeltas(events []gjson.Result, deltaType string) []gjson.Result {
	var out []gjson.Result
	for _, event := range claudeTestEventsOfType(events, "content_block_delta") {
		if event.Get("delta.type").String() == deltaType {
			out = append(out, event.Get("delta"))
		}
	}
	return out
}

func TestGeminiCompatForward_VertexStreamRendersSignaturesAndCacheUsage(t *testing.T) {
	const reqBody = `{"model":"gemini-4-neon","max_tokens":1024,"stream":true,"thinking":{"type":"adaptive"},"messages":[{"role":"user","content":"read the file"}]}`

	tests := []struct {
		name           string
		chunks         []string
		wantStop       string
		wantUsage      ClaudeUsage
		wantImageCount int
		check          func(t *testing.T, events []gjson.Result)
	}{
		{
			name: "signed function call, trailing text-part signature dropped, growing cache and thought usage",
			chunks: []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"Planning.","thought":true}]}}],"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":600,"thoughtsTokenCount":5}}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"Read","args":{"file_path":"/tmp/a.txt"}},"thoughtSignature":"SIG_CALL"}]}}],"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":800,"candidatesTokenCount":10,"thoughtsTokenCount":12}}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"","thoughtSignature":"SIG_TAIL"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":800,"candidatesTokenCount":12,"thoughtsTokenCount":12}}`,
			},
			wantStop:  "tool_use",
			wantUsage: ClaudeUsage{InputTokens: 200, OutputTokens: 24, CacheReadInputTokens: 800},
			check: func(t *testing.T, events []gjson.Result) {
				thinking := claudeTestDeltas(events, "thinking_delta")
				require.NotEmpty(t, thinking)
				require.Equal(t, "Planning.", thinking[0].Get("thinking").String())

				var toolUse gjson.Result
				for _, start := range claudeTestEventsOfType(events, "content_block_start") {
					if start.Get("content_block.type").String() == "tool_use" {
						toolUse = start.Get("content_block")
					}
				}
				require.True(t, toolUse.Exists(), "tool_use block missing")
				require.Equal(t, "Read", toolUse.Get("name").String())
				require.Equal(t, "SIG_CALL", toolUse.Get("signature").String())

				args := claudeTestDeltas(events, "input_json_delta")
				require.Len(t, args, 1)
				require.JSONEq(t, `{"file_path":"/tmp/a.txt"}`, args[0].Get("partial_json").String())

				require.Empty(t, claudeTestDeltas(events, "signature_delta"), "the trailing text-part signature does not reach the client")
				starts := claudeTestEventsOfType(events, "content_block_start")
				require.Equal(t, "tool_use", starts[len(starts)-1].Get("content_block.type").String())
			},
		},
		{
			name: "thought signature closes the thinking block and repeated text prefixes are kept",
			chunks: []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"Let me think.","thought":true,"thoughtSignature":"SIG_THOUGHT"}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"ab"}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"a"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":3,"thoughtsTokenCount":4}}`,
			},
			wantStop:  "max_tokens",
			wantUsage: ClaudeUsage{InputTokens: 50, OutputTokens: 7},
			check: func(t *testing.T, events []gjson.Result) {
				signatures := claudeTestDeltas(events, "signature_delta")
				require.Len(t, signatures, 1)
				require.Equal(t, geminiVertexThinkingSignatureMarker+"SIG_THOUGHT", signatures[0].Get("signature").String())

				var text strings.Builder
				for _, delta := range claudeTestDeltas(events, "text_delta") {
					text.WriteString(delta.Get("text").String())
				}
				require.Equal(t, "aba", text.String())
			},
		},
		{
			name: "web search grounding sources reach the client",
			chunks: []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"It is sunny."}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["weather today"],"groundingChunks":[{"web":{"title":"Weather","uri":"https://weather.example/today"}}]}}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":4}}`,
			},
			wantStop:  "end_turn",
			wantUsage: ClaudeUsage{InputTokens: 20, OutputTokens: 4},
			check: func(t *testing.T, events []gjson.Result) {
				var text strings.Builder
				for _, delta := range claudeTestDeltas(events, "text_delta") {
					text.WriteString(delta.Get("text").String())
				}
				require.Contains(t, text.String(), "weather today")
				require.Contains(t, text.String(), "[Weather](https://weather.example/today)")
			},
		},
		{
			name: "image output tokens and image count are billed from upstream usage",
			chunks: []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"aGVsbG8="}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1290,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1290}]}}`,
			},
			wantStop:       "end_turn",
			wantUsage:      ClaudeUsage{InputTokens: 10, OutputTokens: 1290, ImageOutputTokens: 1290},
			wantImageCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, httpStub, c, rec := newGeminiVertexMessagesTestForward(t, geminiTestSSE(tt.chunks...))

			result, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), []byte(reqBody))
			require.NoError(t, err)
			require.NotNil(t, result)
			require.True(t, strings.HasSuffix(httpStub.lastReq.URL.String(), ":streamGenerateContent?alt=sse"))

			events := claudeTestSSEEvents(t, rec.Body.String())
			require.Equal(t, "message_start", events[0].Get("type").String())
			require.Equal(t, "message_stop", events[len(events)-1].Get("type").String())
			messageDeltas := claudeTestEventsOfType(events, "message_delta")
			require.Len(t, messageDeltas, 1)
			final := messageDeltas[0]
			require.Equal(t, tt.wantStop, final.Get("delta.stop_reason").String())
			require.Equal(t, int64(tt.wantUsage.InputTokens), final.Get("usage.input_tokens").Int())
			require.Equal(t, int64(tt.wantUsage.OutputTokens), final.Get("usage.output_tokens").Int())
			require.Equal(t, int64(tt.wantUsage.CacheReadInputTokens), final.Get("usage.cache_read_input_tokens").Int())

			require.Equal(t, tt.wantUsage.InputTokens, result.Usage.InputTokens)
			require.Equal(t, tt.wantUsage.OutputTokens, result.Usage.OutputTokens)
			require.Equal(t, tt.wantUsage.CacheReadInputTokens, result.Usage.CacheReadInputTokens)
			require.Equal(t, tt.wantUsage.ImageOutputTokens, result.Usage.ImageOutputTokens)
			require.Equal(t, tt.wantImageCount, result.ImageCount)
			require.NotNil(t, result.FirstTokenMs)

			if tt.check != nil {
				tt.check(t, events)
			}
		})
	}
}

func TestGeminiCompatForward_VertexNonStreamRendersThinkingSignatureAndEmptyInput(t *testing.T) {
	const reqBody = `{"model":"gemini-4-neon","max_tokens":1024,"stream":false,"thinking":{"type":"adaptive"},"messages":[{"role":"user","content":"list todos"}]}`
	const upstream = `{"candidates":[{"content":{"role":"model","parts":[{"text":"Planning.","thought":true,"thoughtSignature":"SIG_THOUGHT"},{"functionCall":{"name":"TodoRead"},"thoughtSignature":"SIG_CALL"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":800,"candidatesTokenCount":7,"thoughtsTokenCount":3}}`

	svc, httpStub, c, rec := newGeminiVertexMessagesTestForward(t, upstream)
	result, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), []byte(reqBody))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)

	require.True(t, strings.HasSuffix(httpStub.lastReq.URL.String(), ":generateContent"))
	sent, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)
	require.True(t, gjson.GetBytes(sent, "generationConfig.thinkingConfig.includeThoughts").Bool(), "non-stream requests must ask for thoughts")

	var resp map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, "tool_use", resp["stop_reason"])
	content, ok := resp["content"].([]any)
	require.True(t, ok)
	require.Len(t, content, 2)

	thinking := content[0].(map[string]any)
	require.Equal(t, "thinking", thinking["type"])
	require.Equal(t, "Planning.", thinking["thinking"])
	require.Equal(t, geminiVertexThinkingSignatureMarker+"SIG_THOUGHT", thinking["signature"])

	toolUse := content[1].(map[string]any)
	require.Equal(t, "tool_use", toolUse["type"])
	require.Equal(t, "TodoRead", toolUse["name"])
	require.Equal(t, "SIG_CALL", toolUse["signature"])
	require.Contains(t, toolUse, "input")
	require.Equal(t, map[string]any{}, toolUse["input"])

	usage := resp["usage"].(map[string]any)
	require.Equal(t, float64(200), usage["input_tokens"])
	require.Equal(t, float64(10), usage["output_tokens"])
	require.Equal(t, float64(800), usage["cache_read_input_tokens"])

	require.Equal(t, 200, result.Usage.InputTokens)
	require.Equal(t, 10, result.Usage.OutputTokens)
	require.Equal(t, 800, result.Usage.CacheReadInputTokens)
}

func TestGeminiCompatForward_VertexEmptyStreamFailsOverBeforeWriting(t *testing.T) {
	const reqBody = `{"model":"gemini-4-neon","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	for name, upstream := range map[string]string{
		"done marker only": "data: [DONE]\n\n",
		"no parsable data": "data: {not json\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, c, rec := newGeminiVertexMessagesTestForward(t, upstream)
			result, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), []byte(reqBody))
			require.Nil(t, result)
			var failoverErr *UpstreamFailoverError
			require.True(t, errors.As(err, &failoverErr), "want UpstreamFailoverError, got %v", err)
			require.True(t, failoverErr.RetryableOnSameAccount)
			require.Zero(t, rec.Body.Len(), "nothing may reach the client before failover")
		})
	}
}

func TestGeminiCompatForward_NonVertexAccountsKeepGeminiEmitter(t *testing.T) {
	const reqBody = `{"model":"gemini-4-neon","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	upstream := geminiTestSSE(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"Read","args":{}},"thoughtSignature":"SIG_CALL"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`)
	aiStudio := &Account{
		ID:          812,
		Platform:    PlatformGemini,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "gemini-api-key"},
		Concurrency: 1,
	}

	svc, _, c, rec := newGeminiVertexMessagesTestForward(t, upstream)
	_, err := svc.Forward(context.Background(), c, aiStudio, []byte(reqBody))
	require.NoError(t, err)

	var toolUse gjson.Result
	for _, start := range claudeTestEventsOfType(claudeTestSSEEvents(t, rec.Body.String()), "content_block_start") {
		if start.Get("content_block.type").String() == "tool_use" {
			toolUse = start.Get("content_block")
		}
	}
	require.True(t, strings.HasPrefix(toolUse.Get("id").String(), "toolu_"), "AI Studio accounts keep the Gemini compat emitter")
	require.False(t, toolUse.Get("signature").Exists())
}

func TestGeminiCompatForward_VertexClientGoneBeforeUsageStaysUnbilled(t *testing.T) {
	reqBody := []byte(`{"model":"gemini-3-flash-preview","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	svc, c, _ := newGeminiAbortingStreamService(t, "/v1/messages", reqBody, geminiAbortTextChunk, true)

	result, err := svc.Forward(context.Background(), c, geminiVertexAPIKeyTestAccount(""), reqBody)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, result)
}
