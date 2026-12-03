package service

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// lastMessageDeltaUsage returns the usage object of the message_delta event in an Anthropic SSE body.
func lastMessageDeltaUsage(t *testing.T, raw string) map[string]any {
	t.Helper()
	var usage map[string]any
	for _, line := range strings.Split(raw, "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var ev map[string]any
		if json.Unmarshal([]byte(payload), &ev) != nil || ev["type"] != "message_delta" {
			continue
		}
		u, ok := ev["usage"].(map[string]any)
		require.True(t, ok, "message_delta must carry a usage object")
		usage = u
	}
	require.NotNil(t, usage, "no message_delta event in stream")
	return usage
}

func TestGeminiMessagesStreamReportsCacheReadInMessageDelta(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name       string
		meta       string
		wantInput  float64
		wantCached float64
		wantOutput float64
	}{
		// Fully cached turn: Gemini reports prompt == cached. input_tokens is 0 and must
		// still be present next to cache_read_input_tokens, or the biller re-estimates.
		{"fully cached", `{"promptTokenCount":68640,"cachedContentTokenCount":68640,"candidatesTokenCount":1291}`, 0, 68640, 1291},
		{"partially cached", `{"promptTokenCount":61670,"cachedContentTokenCount":17754,"candidatesTokenCount":320}`, 43916, 17754, 320},
		{"no cache", `{"promptTokenCount":34183,"candidatesTokenCount":1176}`, 34183, 0, 1176},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `data: {"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":` + tc.meta + "}\n\n" + "data: [DONE]\n\n"
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)

			res, err := (&GeminiMessagesCompatService{}).handleStreamingResponse(c, resp, time.Now(), "gemini-4-neon")
			require.NoError(t, err)
			require.Equal(t, int(tc.wantCached), res.usage.CacheReadInputTokens)

			usage := lastMessageDeltaUsage(t, rec.Body.String())
			require.Equal(t, tc.wantInput, usage["input_tokens"])
			require.Equal(t, tc.wantCached, usage["cache_read_input_tokens"])
			require.Equal(t, tc.wantOutput, usage["output_tokens"])
			require.Equal(t, float64(0), usage["cache_creation_input_tokens"])
		})
	}
}

func TestConvertGeminiToClaudeMessageReportsCacheRead(t *testing.T) {
	raw := []byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":80,"candidatesTokenCount":5}}`)
	var geminiResp map[string]any
	require.NoError(t, json.Unmarshal(raw, &geminiResp))

	resp, usage := convertGeminiToClaudeMessage(geminiResp, "gemini-4-neon", raw, false)
	require.Equal(t, 80, usage.CacheReadInputTokens)

	got := resp["usage"].(map[string]any)
	require.Equal(t, 20, got["input_tokens"])
	require.Equal(t, 80, got["cache_read_input_tokens"])
	require.Equal(t, 5, got["output_tokens"])
}
