package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGatewayEnsureForwardErrorResponse_WritesFallbackWhenNotWritten(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)

	h := &GatewayHandler{}
	wrote := h.ensureForwardErrorResponse(c, false)

	require.True(t, wrote)
	require.Equal(t, http.StatusBadGateway, w.Code)

	var parsed map[string]any
	err := json.Unmarshal(w.Body.Bytes(), &parsed)
	require.NoError(t, err)
	assert.Equal(t, "error", parsed["type"])
	errorObj, ok := parsed["error"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "upstream_error", errorObj["type"])
	assert.Equal(t, "Upstream request failed", errorObj["message"])
}

// Writer 已写后 ensureForwardErrorResponse 必须把错误以 SSE 形式追加，
// 而不是 silent EOF。非 /responses 路径走 legacy data:{"type":"error"} 分支。
func TestGatewayEnsureForwardErrorResponse_AppendsSSEAfterWritten(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.String(http.StatusTeapot, "already written")

	h := &GatewayHandler{}
	wrote := h.ensureForwardErrorResponse(c, false)

	require.True(t, wrote)
	require.Equal(t, http.StatusTeapot, w.Code)
	assert.Contains(t, w.Body.String(), "already written")
	assert.Contains(t, w.Body.String(), `data: {"type":"error"`)
}

func TestGatewayEnsureForwardErrorResponse_SkipsCommittedSSEError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, EndpointResponses, nil)
	c.Header("Content-Type", "text/event-stream")
	_, _ = c.Writer.WriteString("event: error\ndata: {\"type\":\"error\"}\n\n")
	service.MarkResponseCommitted(c)

	h := &GatewayHandler{}
	wrote := h.ensureForwardErrorResponse(c, true)

	require.False(t, wrote)
	require.Equal(t, 1, strings.Count(w.Body.String(), "event: error"))
}

// The fallback is sent only while the client has not got a complete event named error.
// Ops reads the fallback's data line in both cases, never the event line.
func TestGatewayEnsureForwardErrorResponse_OneErrorEvent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const fallback = "event: error\n" + `data: {"type":"error","error":{"type":"api_error","message":"Upstream request failed"}}` + "\n\n"
	const named = "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"
	unnamed := strings.TrimPrefix(named, "event: error\n")
	long := "data: {\"error\":\"" + strings.Repeat("x", opsTerminalSSEFrameProbeLimit) + "\"}\n\n"
	const recorded = "Upstream request failed"
	pool := opsCaptureWriterPool
	opsCaptureWriterPool = &deterministicOpsCaptureWriterStatePool{}
	t.Cleanup(func() { opsCaptureWriterPool = pool })
	for _, tc := range []struct {
		name       string
		written    string
		wrote      bool
		opsStatus  int
		opsMessage string
	}{
		{"ping", "event: ping\ndata: {\"type\": \"ping\"}\n\n", true, http.StatusBadGateway, recorded},
		{"error event", named, false, http.StatusBadGateway, recorded},
		{"error event, then a content event", named + "event: content_block_stop\ndata: {\"type\":\"content_block_stop\"}\n\n", false, http.StatusBadGateway, recorded},
		{"error event with CRLF line ends", strings.ReplaceAll(named, "\n", "\r\n"), false, http.StatusBadGateway, recorded},
		{"error event without a type in its data", "event: error\ndata: {\"error\":\"stream_read_error\"}\n\n", false, http.StatusBadGateway, recorded},
		{"error event past the probe limit", "event: error\n" + long, false, http.StatusBadGateway, "upstream stream failed"},
		{"unfinished error event past the probe limit", "event: error\n" + strings.TrimSuffix(long, "\n"), true, http.StatusBadGateway, "upstream stream failed"},
		{"error frame without an event line", unnamed, true, http.StatusBadGateway, recorded},
		{"error frame without an event line, then an error event", unnamed + named, false, http.StatusBadGateway, recorded},
		{"error frame without an event line, a frame past the probe limit, then an error event", unnamed + long + named, false, http.StatusServiceUnavailable, "Overloaded"},
		{"two spaces before the event name", strings.Replace(named, "event: error", "event:  error", 1), true, http.StatusBadGateway, recorded},
		{"space after the event name", strings.Replace(named, "event: error", "event: error ", 1), true, http.StatusBadGateway, recorded},
		{"longer event name", strings.Replace(named, "event: error", "event: errors", 1), true, http.StatusBadGateway, recorded},
		{"unfinished error event", strings.TrimSuffix(named, "\n"), true, http.StatusBadGateway, "upstream stream failed"},
		{"unfinished error event with CRLF line ends", strings.ReplaceAll(strings.TrimSuffix(named, "\n"), "\n", "\r\n"), true, http.StatusBadGateway, "upstream stream failed"},
		{"unfinished content event", "event: content_block_delta\ndata: {\"type\":\n", true, http.StatusOK, recorded},
	} {
		for _, size := range []int{len(tc.written), 1} {
			t.Run(fmt.Sprintf("%s, %d bytes a write", tc.name, size), func(t *testing.T) {
				setupOpsErrorLogTestQueue(t, 2)
				router := gin.New()
				router.Use(OpsErrorLoggerMiddleware(service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)))
				router.POST(EndpointMessages, func(c *gin.Context) {
					c.Header("Content-Type", "text/event-stream")
					for chunk := range slices.Chunk([]byte(tc.written), size) {
						_, _ = c.Writer.Write(chunk)
					}
					require.Equal(t, tc.wrote, (&GatewayHandler{}).ensureForwardErrorResponse(c, false))
				})
				rec := httptest.NewRecorder()

				router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, EndpointMessages, nil))

				want := tc.written
				if tc.wrote {
					want += fallback
				}
				require.Equal(t, want, rec.Body.String())
				require.Equal(t, int64(1), OpsErrorLogEnqueuedTotal())
				entry := (<-opsErrorLogQueue).entry
				require.Equal(t, tc.opsStatus, entry.StatusCode)
				require.Equal(t, tc.opsMessage, entry.ErrorMessage)
				if tc.opsMessage == recorded {
					require.Equal(t, "upstream_error", entry.ErrorType)
					require.Equal(t, "upstream", entry.ErrorPhase)
				}
			})
		}
	}
}

// 客户端已断开且响应未提交：不补写 502，标记 499 供访问日志与 ops 归类。
func TestGatewayEnsureForwardErrorResponse_SkipsCanceledClient(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	ctx, cancel := context.WithCancel(context.Background())
	c.Request = httptest.NewRequest(http.MethodPost, EndpointMessages, nil).WithContext(ctx)
	cancel()

	h := &GatewayHandler{}
	wrote := h.ensureForwardErrorResponse(c, false)

	require.False(t, wrote)
	require.Equal(t, statusClientClosedRequest, c.Writer.Status())
	require.Empty(t, w.Body.String())
}

// 客户端已断开但流已开始：状态码已固化为 200，不再向断开的连接追加错误帧。
func TestGatewayEnsureForwardErrorResponse_CanceledClientAfterStreamStartedAppendsNothing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	ctx, cancel := context.WithCancel(context.Background())
	c.Request = httptest.NewRequest(http.MethodPost, EndpointMessages, nil).WithContext(ctx)
	c.Header("Content-Type", "text/event-stream")
	_, _ = c.Writer.WriteString(":\n\n")
	cancel()

	h := &GatewayHandler{}
	wrote := h.ensureForwardErrorResponse(c, true)

	require.False(t, wrote)
	require.Equal(t, http.StatusOK, c.Writer.Status())
	require.Equal(t, ":\n\n", w.Body.String())
	require.Empty(t, service.GetOpsStreamErrors(c))
}

// case B 回归：Anthropic-backed /responses，Writer 已被写过时
// ensureForwardErrorResponse 仍要发 response.failed。
func TestGatewayEnsureForwardErrorResponse_ResponsesRouteAfterWrittenEmitsResponseFailed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, EndpointResponses, nil)
	_, _ = c.Writer.WriteString(":\n\n")

	h := &GatewayHandler{}
	wrote := h.ensureForwardErrorResponse(c, false)

	require.True(t, wrote)
	body := w.Body.String()
	assert.Contains(t, body, ":\n\n")
	assert.Contains(t, body, "event: response.failed\n")
	assert.Contains(t, body, `"type":"response.failed"`)
}

func TestGatewayForwardErrorAlreadyCommunicated(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("json error already written", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, EndpointMessages, nil)
		before := c.Writer.Size()
		c.JSON(http.StatusBadGateway, gin.H{
			"type": "error",
			"error": gin.H{
				"type":    "upstream_error",
				"message": "Your Claude Code version (2.1.39) is below the minimum required version (2.1.81). Please update: npm update -g @anthropic-ai/claude-code",
			},
		})

		reported := gatewayForwardErrorAlreadyCommunicated(c, before, errors.New("upstream error: 400 message=version too low"))

		require.True(t, reported)
		body := w.Body.String()
		assert.NotContains(t, body, `data: {"type":"error"`)
	})

	t.Run("sse ping still needs fallback", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, EndpointMessages, nil)
		c.Header("Content-Type", "text/event-stream")
		before := c.Writer.Size()
		_, _ = c.Writer.WriteString(":\n\n")

		reported := gatewayForwardErrorAlreadyCommunicated(c, before, errors.New("stream read error: unexpected EOF"))

		require.False(t, reported)
	})

	t.Run("no write still needs fallback", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, EndpointMessages, nil)

		reported := gatewayForwardErrorAlreadyCommunicated(c, c.Writer.Size(), errors.New("upstream request failed"))

		require.False(t, reported)
	})

	// apikey 场景核心回归：复刻 GatewayService.handleErrorResponse 的 case 400 ——
	// 原样透传上游 JSON body 后返回 err。此时错误已经完整告知客户端，
	// handler 不得再追加 data:{"type":"error"} 帧，否则响应被污染成「JSON + 一行 data:」。
	t.Run("upstream 400 json passthrough via c.Data", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, EndpointMessages, nil)
		before := c.Writer.Size()
		upstreamBody := []byte(`{"type":"error","error":{"type":"upstream_error","message":"Your Claude Code version (2.1.39) is below the minimum required version (2.1.81). Please update: npm update -g @anthropic-ai/claude-code"}}`)
		c.Data(http.StatusBadRequest, "application/json", upstreamBody)

		reported := gatewayForwardErrorAlreadyCommunicated(c, before, errors.New("upstream error: 400 message=version too low"))

		require.True(t, reported)
		body := w.Body.String()
		assert.NotContains(t, body, `data: {"type":"error"`)
		// 客户端只应收到上游那一份错误，没有被追加第二份。
		assert.Equal(t, 1, strings.Count(body, `"type":"error"`))
	})

	// 流式已开始（已 flush 真实 SSE 事件，不只是 ping）+ 上游中途 400：
	// HTTP 200 已固化，仍需 handler 补协议级终止帧，故不算「已完整告知」。
	t.Run("streaming 400 mid-stream still needs fallback", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, EndpointMessages, nil)
		c.Header("Content-Type", "text/event-stream")
		before := c.Writer.Size()
		_, _ = c.Writer.WriteString("event: message_start\ndata: {\"type\":\"message_start\"}\n\n")

		reported := gatewayForwardErrorAlreadyCommunicated(c, before, errors.New("upstream error: 400 message=version too low"))

		require.False(t, reported)
	})

	// 防御边界：err 为 nil 时永远不算「已告知」，避免在成功路径误吞兜底逻辑。
	t.Run("nil error never reports communicated", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, EndpointMessages, nil)
		c.JSON(http.StatusOK, gin.H{"ok": true})

		reported := gatewayForwardErrorAlreadyCommunicated(c, 0, nil)

		require.False(t, reported)
	})
}
