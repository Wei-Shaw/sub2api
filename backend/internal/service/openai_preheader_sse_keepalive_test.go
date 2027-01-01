package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const preHeaderKeepaliveComment = ": keepalive\n\n"

func TestEnsureOpenAIHeaderWaitSSEKeepalive_StartsAndStops(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := ensureOpenAIHeaderWaitSSEKeepalive(c, keepaliveTestInterval)
	waitForKeepaliveBeats()

	require.True(t, openAISSEKeepaliveRunning(c))
	// 只有心跳字节时，调整后的写出量仍应是「未写出」哨兵，pre-output failover 不受影响。
	require.Less(t, OpenAICompactKeepaliveAdjustedWrittenSize(c), 0)
	stop()

	require.False(t, openAISSEKeepaliveRunning(c))
	require.True(t, StopOpenAICompactSSEKeepaliveCommitted(c))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	require.Contains(t, rec.Body.String(), preHeaderKeepaliveComment)
}

func TestEnsureOpenAIHeaderWaitSSEKeepalive_NoopWhenIntervalDisabled(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := ensureOpenAIHeaderWaitSSEKeepalive(c, 0)
	waitForKeepaliveBeats()
	stop()
	require.Zero(t, rec.Body.Len())
	require.False(t, openAISSEKeepaliveRunning(c))
	require.False(t, StopOpenAICompactSSEKeepaliveCommitted(c))
}

// 请求级已有活跃心跳（compact 路径）时必须复用，不能用新实例覆盖 context：
// 旧 goroutine 仍在写，覆盖后会出现两个心跳并发写同一 writer，且这里的 stop
// 不能误停外层心跳。
func TestEnsureOpenAIHeaderWaitSSEKeepalive_ReusesActiveHeartbeat(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	outerStop := startOpenAISSEKeepalive(c, keepaliveTestInterval)
	defer outerStop()
	waitForKeepaliveBeats()
	require.True(t, openAISSEKeepaliveRunning(c))

	outerValue, _ := c.Get(openAICompactSSEKeepaliveKey)
	outerK, _ := outerValue.(*openAICompactSSEKeepalive)
	sizeBefore := c.Writer.Size()
	innerStop := ensureOpenAIHeaderWaitSSEKeepalive(c, keepaliveTestInterval)
	innerStop()

	require.True(t, openAISSEKeepaliveRunning(c), "复用外层心跳时 inner stop 不得停掉外层")
	currentValue, _ := c.Get(openAICompactSSEKeepaliveKey)
	currentK, _ := currentValue.(*openAICompactSSEKeepalive)
	require.True(t, outerK == currentK, "不得覆盖活跃心跳实例")
	waitForKeepaliveBeats()
	require.Greater(t, c.Writer.Size(), sizeBefore, "外层心跳应继续写出")

	outerStop()
	require.False(t, openAISSEKeepaliveRunning(c))
	require.Contains(t, rec.Body.String(), preHeaderKeepaliveComment)
}

// 排队等待的 ping 会通过 wrapper.Write/Header 的 suspend 停掉 compact 心跳，
// 但包装器仍挂在 c.Writer 上。此时不在其之上再叠新心跳实例，交给 compact 既有
// 机制处理；普通流式请求不会出现这种 wrapper。
func TestEnsureOpenAIHeaderWaitSSEKeepalive_SkipsSuspendedCompactWrapper(t *testing.T) {
	c, _ := newCompactBridgeTestContext(t, false)
	outerStop := startOpenAISSEKeepalive(c, keepaliveTestInterval)
	defer outerStop()
	waitForKeepaliveBeats()

	// 模拟排队 ping：写响应头会 suspend 心跳，但 c.Writer 仍指向 wrapper。
	c.Header("Content-Type", "text/event-stream")
	require.False(t, openAISSEKeepaliveRunning(c))
	_, wrappedBefore := c.Writer.(*openAICompactKeepaliveWriter)
	require.True(t, wrappedBefore, "前提：suspend 后旧包装器仍在 c.Writer 上")
	sizeBefore := c.Writer.Size()

	stopNew := ensureOpenAIHeaderWaitSSEKeepalive(c, keepaliveTestInterval)
	waitForKeepaliveBeats()
	stopNew()
	require.False(t, openAISSEKeepaliveRunning(c), "已停用 wrapper 上不应叠加新的心跳实例")
	require.Equal(t, sizeBefore, c.Writer.Size(), "不应再有心跳字节写出")
	_, stillWrapped := c.Writer.(*openAICompactKeepaliveWriter)
	require.True(t, stillWrapped)
}

// 心跳/排队 ping 注释不构成语义输出，不能阻止 request-filtered 换号重放；
// 一旦写出真实 SSE 事件，则必须拒绝重放。
func TestOpenAIRequestFilteredReplaySafe_IgnoresHeartbeatBytes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	body := []byte(`{"model":"example","store":false,"input":"hello"}`)

	stop := startOpenAISSEKeepalive(c, keepaliveTestInterval)
	waitForKeepaliveBeats()
	stop()
	require.True(t, OpenAIRequestFilteredReplaySafe(c, body),
		"仅心跳字节时 filtered 换号重放仍应安全: body=%q", rec.Body.String())

	_, err := c.Writer.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\n"))
	require.NoError(t, err)
	require.False(t, OpenAIRequestFilteredReplaySafe(c, body),
		"写出语义 SSE 输出后必须拒绝重放")
}

// 已提交 SSE 流上的 passthrough 错误 message 必须脱敏（账号凭据与自定义
// upstream 主机名），不能因改走流内错误帧而绕过既有脱敏边界。
func TestWriteOpenAIPassthroughErrorEnvelope_CommittedSSESanitizesMessage(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	account := &Account{Credentials: map[string]any{
		"api_key":  "sk-secret-123456",
		"base_url": "https://upstream.example",
	}}
	stop := startOpenAISSEKeepalive(c, keepaliveTestInterval)
	waitForKeepaliveBeats()
	writeOpenAIPassthroughErrorEnvelope(c, account, http.StatusBadGateway, nil,
		"upstream.example rejected sk-secret-123456")
	stop()

	body := rec.Body.String()
	require.Contains(t, body, "event: response.failed")
	require.NotContains(t, body, "upstream.example")
	require.NotContains(t, body, "sk-secret-123456")
	require.Contains(t, body, "[upstream]")
	require.Contains(t, body, "[redacted]")
}
