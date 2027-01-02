//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 按需压缩（compaction: {"type":"summarize"}）的响应：顶层计数全为 0，真实用量只在
// usage.iterations 的 compaction 条目里。
const onDemandCompactionUsage = `{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,` +
	`"iterations":[{"type":"compaction","input_tokens":394,"output_tokens":362,"cache_read_input_tokens":8437,"cache_creation_input_tokens":0}]}`

// 阈值压缩：顶层等于 message 迭代，compaction 迭代另计，message 迭代不能重复计数。
const thresholdCompactionUsage = `{"input_tokens":23000,"output_tokens":1000,"cache_read_input_tokens":500,` +
	`"iterations":[{"type":"compaction","input_tokens":180000,"output_tokens":3500},` +
	`{"type":"message","input_tokens":23000,"output_tokens":1000,"cache_read_input_tokens":500}]}`

func TestParseClaudeUsageFromResponseBody_AddsCompactionIterations(t *testing.T) {
	usage := parseClaudeUsageFromResponseBody([]byte(`{"type":"message","usage":` + onDemandCompactionUsage + `}`))
	require.Equal(t, 394, usage.InputTokens)
	require.Equal(t, 362, usage.OutputTokens)
	require.Equal(t, 8437, usage.CacheReadInputTokens)
	require.Equal(t, 0, usage.CacheCreationInputTokens)

	usage = parseClaudeUsageFromResponseBody([]byte(`{"type":"message","usage":` + thresholdCompactionUsage + `}`))
	require.Equal(t, 203000, usage.InputTokens)
	require.Equal(t, 4500, usage.OutputTokens)
	require.Equal(t, 500, usage.CacheReadInputTokens)
}

func TestParseClaudeUsageFromResponseBody_IterationsWithoutCompactionUnchanged(t *testing.T) {
	// 开启 compaction beta 后每个响应都带 iterations；没有触发压缩时顶层已经准确。
	usage := parseClaudeUsageFromResponseBody([]byte(`{"usage":{"input_tokens":12,"output_tokens":7,` +
		`"iterations":[{"type":"message","input_tokens":12,"output_tokens":7}]}}`))
	require.Equal(t, 12, usage.InputTokens)
	require.Equal(t, 7, usage.OutputTokens)
}

func TestSSEUsageParsers_AddCompactionIterations(t *testing.T) {
	for name, parse := range messageStartUsageParsers() {
		t.Run(name+"/on_demand", func(t *testing.T) {
			usage := &ClaudeUsage{}
			parse(`{"type":"message_start","message":{"usage":{"input_tokens":0,"output_tokens":0}}}`, usage)
			parse(`{"type":"message_delta","delta":{"stop_reason":"compaction"},"usage":`+onDemandCompactionUsage+`}`, usage)

			require.Equal(t, 394, usage.InputTokens)
			require.Equal(t, 362, usage.OutputTokens)
			require.Equal(t, 8437, usage.CacheReadInputTokens)
		})
		t.Run(name+"/threshold", func(t *testing.T) {
			usage := &ClaudeUsage{}
			parse(`{"type":"message_start","message":{"usage":{"input_tokens":23000,"output_tokens":1}}}`, usage)
			parse(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":`+thresholdCompactionUsage+`}`, usage)
			// message_delta 的计数是累计值：重复收到同一事件也不能叠加。
			parse(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":`+thresholdCompactionUsage+`}`, usage)

			require.Equal(t, 203000, usage.InputTokens)
			require.Equal(t, 4500, usage.OutputTokens)
			require.Equal(t, 500, usage.CacheReadInputTokens)
		})
		t.Run(name+"/delta_without_input_keeps_message_start_input", func(t *testing.T) {
			usage := &ClaudeUsage{}
			parse(`{"type":"message_start","message":{"usage":{"input_tokens":40}}}`, usage)
			parse(`{"type":"message_delta","usage":{"output_tokens":0,"iterations":[{"type":"compaction","input_tokens":394,"output_tokens":362}]}}`, usage)

			require.Equal(t, 40, usage.InputTokens)
			require.Equal(t, 362, usage.OutputTokens)
		})
	}
}

func TestFoldAnthropicCompactionUsageMap_DoesNotMutateEvent(t *testing.T) {
	usageObj := map[string]any{
		"input_tokens":  float64(0),
		"output_tokens": float64(0),
		"iterations": []any{
			map[string]any{"type": "compaction", "input_tokens": float64(394), "output_tokens": float64(362)},
		},
	}
	folded := foldAnthropicCompactionUsageMap(usageObj, true)

	require.Equal(t, float64(394), folded["input_tokens"])
	require.Equal(t, float64(362), folded["output_tokens"])
	require.Equal(t, float64(0), usageObj["input_tokens"], "the event forwarded to the client must keep upstream usage")
	require.Equal(t, float64(0), usageObj["output_tokens"])
}

func TestHandleNonStreamingResponse_BillsCompactionIterationsWithoutRewritingBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	body := []byte(`{"id":"msg_1","type":"message","stop_reason":"compaction","content":[{"type":"compaction","content":"summary"}],"usage":` + onDemandCompactionUsage + `}`)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
	svc := &GatewayService{cfg: &config.Config{}, rateLimitService: &RateLimitService{}}

	usage, err := svc.handleNonStreamingResponse(context.Background(), resp, c, &Account{ID: 1}, "claude-haiku-5-5", "claude-haiku-5-5")

	require.NoError(t, err)
	require.Equal(t, 394, usage.InputTokens)
	require.Equal(t, 362, usage.OutputTokens)
	require.Equal(t, 8437, usage.CacheReadInputTokens)
	require.JSONEq(t, string(body), rec.Body.String())
}
