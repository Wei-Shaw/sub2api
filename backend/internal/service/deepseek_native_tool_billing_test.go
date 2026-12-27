//go:build unit

package service

// DeepSeek 原生三桥（Messages / Chat / Responses）×（缓冲 / 流式）六条生产
// 处理函数的 server_tool_use 按次计费回归：usage.server_tool_use 的
// tool_search/tool_fetch/tool_image_search（各 ¥5/千次，走 CalculateSearchCost
// 通道）必须穿透各 handler 返回的 OpenAIUsage.ServerToolUseCalls 并计入真实
// 金额；展示字段（web_search_requests / web_fetch_requests / safety_tokens）
// 不参与计费。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 输入口径：tool_search:2 + tool_fetch:1 + tool_image_search:4 = 7 次计费；
// web_search_requests / web_fetch_requests 与 safety_tokens 仅展示。
const deepseekToolBillingServerToolUseJSON = `{"web_search_requests":9,"web_fetch_requests":5,"tool_search":2,"tool_fetch":1,"tool_image_search":4}`

// 缓冲 JSON 响应（Messages 桥非流式路径输入）。
const deepseekToolBillingBufferedBody = `{
  "id": "msg_billing_1",
  "type": "message",
  "role": "assistant",
  "model": "deepseek-v3.2",
  "content": [{"type": "text", "text": "ok"}],
  "usage": {
    "input_tokens": 100,
    "output_tokens": 50,
    "server_tool_use": ` + deepseekToolBillingServerToolUseJSON + `,
    "output_tokens_details": {"safety_tokens": 64}
  }
}`

// SSE 流：message_start 与 message_delta 重复上报同一累计 server_tool_use
// （各 7 次），桥必须取累计值而不是叠加成 14。
const deepseekToolBillingSSE = "event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_billing_2","type":"message","role":"assistant","content":[],"model":"deepseek-v3.2","usage":{"input_tokens":100,"output_tokens":1,"server_tool_use":` + deepseekToolBillingServerToolUseJSON + `}}}` + "\n" +
	"event: content_block_start\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n" +
	"event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}` + "\n" +
	"event: content_block_stop\ndata: " + `{"type":"content_block_stop","index":0}` + "\n" +
	"event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":50,"server_tool_use":` + deepseekToolBillingServerToolUseJSON + `,"output_tokens_details":{"safety_tokens":96}}}` + "\n" +
	"event: message_stop\ndata: " + `{"type":"message_stop"}` + "\n"

const wantDeepseekToolBillingCalls = 7

func newDeepseekToolBillingTestService() *OpenAIGatewayService {
	return &OpenAIGatewayService{
		cfg: &config.Config{
			Gateway: config.GatewayConfig{
				StreamDataIntervalTimeout: 5,
				MaxLineSize:               defaultMaxLineSize,
			},
		},
	}
}

// 六条生产处理函数表驱动：三桥 ×（缓冲 / 流式）。
func deepseekToolBillingHandlers(t *testing.T) map[string]func(c *gin.Context, body string) (*OpenAIForwardResult, error) {
	t.Helper()
	start := time.Now()
	return map[string]func(c *gin.Context, body string) (*OpenAIForwardResult, error){
		"messages/buffered": func(c *gin.Context, body string) (*OpenAIForwardResult, error) {
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}
			return newDeepseekToolBillingTestService().handleNativeAnthropicBufferedResponse(
				context.Background(), resp, c, &Account{}, "deepseek-v3.2", "claude-sonnet-4", "deepseek-v3.2", nil, start)
		},
		"messages/streaming": func(c *gin.Context, body string) (*OpenAIForwardResult, error) {
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}
			return newDeepseekToolBillingTestService().handleNativeAnthropicStreamingResponse(
				context.Background(), resp, c, &Account{}, "deepseek-v3.2", "claude-sonnet-4", "deepseek-v3.2", nil, start)
		},
		"chat/buffered": func(c *gin.Context, body string) (*OpenAIForwardResult, error) {
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
			return newDeepseekToolBillingTestService().handleCCBufferedFromNativeAnthropic(
				resp, c, "deepseek-v3.2", "claude-sonnet-4", "deepseek-v3.2", nil, start)
		},
		"chat/streaming": func(c *gin.Context, body string) (*OpenAIForwardResult, error) {
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
			return newDeepseekToolBillingTestService().handleCCStreamingFromNativeAnthropic(
				resp, c, "deepseek-v3.2", "claude-sonnet-4", "deepseek-v3.2", nil, start)
		},
		"responses/buffered": func(c *gin.Context, body string) (*OpenAIForwardResult, error) {
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
			return newDeepseekToolBillingTestService().handleResponsesBufferedFromNativeAnthropic(
				resp, c, "deepseek-v3.2", "claude-sonnet-4", "deepseek-v3.2", nil, start, apicompat.ResponsesClientToolMapping{})
		},
		"responses/streaming": func(c *gin.Context, body string) (*OpenAIForwardResult, error) {
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
			return newDeepseekToolBillingTestService().handleResponsesStreamingFromNativeAnthropic(
				resp, c, "deepseek-v3.2", "claude-sonnet-4", "deepseek-v3.2", nil, start, apicompat.ResponsesClientToolMapping{})
		},
	}
}

// 六条处理函数直调：各桥返回的 OpenAIUsage 必须携带 7 次计费调用
// （start/delta 重复上报取累计值），展示字段不进计费次数。
func TestDeepseekNativeToolBilling_SixBridgeHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name string
		body string
	}{
		{"messages/buffered", deepseekToolBillingBufferedBody},
		{"messages/streaming", deepseekToolBillingSSE},
		{"chat/buffered", deepseekToolBillingSSE},
		{"chat/streaming", deepseekToolBillingSSE},
		{"responses/buffered", deepseekToolBillingSSE},
		{"responses/streaming", deepseekToolBillingSSE},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)

			result, err := deepseekToolBillingHandlers(t)[tc.name](c, tc.body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, wantDeepseekToolBillingCalls, result.Usage.ServerToolUseCalls,
				"%s: ServerToolUseCalls 必须穿透到 7（tool_search 2 + tool_fetch 1 + tool_image_search 4，start/delta 重复上报取累计值）", tc.name)
			require.Equal(t, 50, result.Usage.OutputTokens)
			require.Equal(t, 100, result.Usage.InputTokens)
		})
	}
}

// 真实计费金额：把六条 handler 的实际返回用量逐条送入
// calculateOpenAIRecordUsageCost。已知定价与倍率：
//   - SearchPricePer1k = 10.0（$/千次），webSearchMultiplier = 1.0
//     → 7 次 = 7/1000*10 = 0.07
//   - claude-sonnet-4 fallback：Input $3/MTok、Output $15/MTok，multiplier = 1.0
//     → 100 in + 50 out = 0.0003 + 0.00075 = 0.00105
//   - 合计 0.07105；展示字段不计入（SearchCount 保持 0）。
func TestDeepseekNativeToolBilling_RecordUsageCostAmount(t *testing.T) {
	gin.SetMode(gin.TestMode)

	searchPrice := 10.0
	svc := &OpenAIGatewayService{billingService: newTestBillingService(), cfg: newDeepseekToolBillingTestService().cfg}
	apiKey := &APIKey{Group: &Group{SearchPricePer1k: &searchPrice}}

	for _, tc := range []struct {
		name string
		body string
	}{
		{"messages/buffered", deepseekToolBillingBufferedBody},
		{"messages/streaming", deepseekToolBillingSSE},
		{"chat/buffered", deepseekToolBillingSSE},
		{"chat/streaming", deepseekToolBillingSSE},
		{"responses/buffered", deepseekToolBillingSSE},
		{"responses/streaming", deepseekToolBillingSSE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)

			result, err := deepseekToolBillingHandlers(t)[tc.name](c, tc.body)
			require.NoError(t, err)
			require.Equal(t, wantDeepseekToolBillingCalls, result.Usage.ServerToolUseCalls)

			cost, err := svc.calculateOpenAIRecordUsageCost(
				context.Background(),
				result,
				apiKey,
				[]string{"claude-sonnet-4"},
				1.0,
				1.0,
				1.0,
				1.0,
				UsageTokens{InputTokens: result.Usage.InputTokens, OutputTokens: result.Usage.OutputTokens},
				"",
				boolPtr(false),
				false,
				time.Time{},
			)
			require.NoError(t, err, tc.name)
			require.NotNil(t, cost)
			require.InDelta(t, 0.07105, cost.ActualCost, 1e-9, "%s: token 0.00105 + 工具按次 0.07", tc.name)
			require.InDelta(t, 0.07105, cost.TotalCost, 1e-9, tc.name)
		})
	}
}
