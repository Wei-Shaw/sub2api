//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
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

// requireReturnsWithin 在 limit 内等待 fn 返回；上游挂住且读循环不理会
// stream_data_interval_timeout 时，测试以失败结束而不是一直挂起。
func requireReturnsWithin(t *testing.T, limit time.Duration, fn func()) time.Duration {
	t.Helper()
	start := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
		return time.Since(start)
	case <-time.After(limit):
		t.Fatalf("stream did not end within %s; stream_data_interval_timeout was not applied", limit)
		return 0
	}
}

// newHangingUpstreamBody 返回先写出 frames、随后既不发数据也不断连的上游 body。
func newHangingUpstreamBody(t *testing.T, frames string) io.ReadCloser {
	t.Helper()
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	if frames != "" {
		go func() { _, _ = io.WriteString(pw, frames) }()
	}
	return pr
}

func ccIdleTimeoutTestConfig(intervalSeconds int) *config.Config {
	cfg := rawChatCompletionsTestConfig()
	cfg.Gateway.StreamDataIntervalTimeout = intervalSeconds
	return cfg
}

func TestScanCCStream_IdleTimeoutEndsHungStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	frames := `data: {"id":"chatcmpl_idle","object":"chat.completion.chunk","model":"deepseek-v4-pro","choices":[{"index":0,"delta":{"content":"he"},"finish_reason":null}]}` + "\n\n" +
		`data: {"id":"chatcmpl_idle","object":"chat.completion.chunk","model":"deepseek-v4-pro","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}}` + "\n\n"
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: newHangingUpstreamBody(t, frames)}
	svc := &OpenAIGatewayService{cfg: ccIdleTimeoutTestConfig(1)}

	var st ccStreamScanState
	emitted := 0
	elapsed := requireReturnsWithin(t, 10*time.Second, func() {
		st = svc.scanCCStream(c, resp, rawChatCompletionsTestAccount(), "deepseek-v4-pro", "test cc stream", "rid_idle", time.Now(),
			func(*apicompat.ChatCompletionsChunk) { emitted++ })
	})

	require.GreaterOrEqual(t, elapsed, 900*time.Millisecond, "do not shorten the configured idle interval")
	require.ErrorIs(t, st.Err, errAnthropicNativeStreamIdle)
	require.False(t, st.SawDone)
	require.Equal(t, 2, emitted)
	require.Equal(t, 4, st.Usage.InputTokens, "usage observed before the stall must be kept")
	require.Equal(t, 1, st.Usage.OutputTokens)
	require.NotNil(t, st.FirstTokenMs)
}

// 数据持续到达时间隔计时器逐行重置，总时长超过间隔的慢流不得被截断。
func TestScanCCStream_IdleTimeoutResetsOnEachLine(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	pr, pw := io.Pipe()
	go func() {
		defer func() { _ = pw.Close() }()
		for _, part := range []string{"a", "b", "c", "d"} {
			if _, err := io.WriteString(pw, rawStreamFlushTestEvent(part)); err != nil {
				return
			}
			time.Sleep(400 * time.Millisecond)
		}
		_, _ = io.WriteString(pw, "data: [DONE]\n\n")
	}()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}
	svc := &OpenAIGatewayService{cfg: ccIdleTimeoutTestConfig(1)}

	var st ccStreamScanState
	emitted := 0
	requireReturnsWithin(t, 10*time.Second, func() {
		st = svc.scanCCStream(c, resp, rawChatCompletionsTestAccount(), "gpt-5.4", "test cc stream", "rid_alive", time.Now(),
			func(*apicompat.ChatCompletionsChunk) { emitted++ })
	})

	require.NoError(t, st.Err)
	require.True(t, st.SawDone)
	require.Equal(t, 4, emitted)
}

// Responses → CC 回退：上游输出过一段后挂住，必须在间隔超时后结束，
// 不补发 response.completed，且已收到的 usage 随结果带回计费。
func TestForwardResponses_ChatFallbackStreamIdleTimeoutSkipsFinalize(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"gpt-5.4","input":"hello","stream":true}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	frames := strings.Join([]string{
		`data: {"id":"chatcmpl_idle","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`,
		"",
		`data: {"id":"chatcmpl_idle","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"he"},"finish_reason":null}]}`,
		"",
		`data: {"id":"chatcmpl_idle","object":"chat.completion.chunk","model":"gpt-5.4","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}}`,
		"",
		"",
	}, "\n")
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_resp_chat_idle"}},
		Body:       newHangingUpstreamBody(t, frames),
	}}
	svc := &OpenAIGatewayService{cfg: ccIdleTimeoutTestConfig(1), httpUpstream: upstream}

	var result *OpenAIForwardResult
	var err error
	requireReturnsWithin(t, 10*time.Second, func() {
		result, err = svc.Forward(context.Background(), c, forceChatResponsesFallbackAccount(), body)
	})

	require.Error(t, err)
	require.True(t, errors.Is(err, errAnthropicNativeStreamIdle), "got %v", err)
	require.Contains(t, err.Error(), "stream usage incomplete")
	require.NotNil(t, result)
	require.Equal(t, 4, result.Usage.InputTokens)
	require.Equal(t, 1, result.Usage.OutputTokens)
	out := rec.Body.String()
	require.Contains(t, out, `"delta":"he"`)
	require.NotContains(t, out, "event: response.completed")
}
