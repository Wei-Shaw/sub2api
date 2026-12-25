//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// firstTokenProbeWriter signals the first ping and the first non-ping payload
// written to the client.
type firstTokenProbeWriter struct {
	gin.ResponseWriter
	pingOnce sync.Once
	dataOnce sync.Once
	pinged   chan struct{}
	data     chan struct{}
}

func (w *firstTokenProbeWriter) observe(s string) {
	if strings.Contains(s, "ping") {
		w.pingOnce.Do(func() { close(w.pinged) })
	} else if strings.Contains(s, "{") {
		w.dataOnce.Do(func() { close(w.data) })
	}
}

func (w *firstTokenProbeWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.observe(string(p))
	return n, err
}

func (w *firstTokenProbeWriter) WriteString(s string) (int, error) {
	n, err := w.ResponseWriter.WriteString(s)
	w.observe(s)
	return n, err
}

func TestAnthropicStreamFirstTokenSkipsUpstreamPing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = "claude-sonnet-4"
	account := &Account{ID: 701}
	newConfig := func(keepaliveSec int) *config.Config {
		return &config.Config{Gateway: config.GatewayConfig{
			MaxLineSize:             defaultMaxLineSize,
			StreamKeepaliveInterval: keepaliveSec,
		}}
	}

	cases := []struct {
		name string
		// The passthrough holds upstream pings back until the stream is
		// committed, which its own keepalive does first.
		awaitKeepalive bool
		forwardsPing   bool
		run            func(*gin.Context, *http.Response, time.Time) (*int, error)
	}{
		{
			name:         "messages",
			forwardsPing: true,
			run: func(c *gin.Context, resp *http.Response, start time.Time) (*int, error) {
				svc := &GatewayService{cfg: newConfig(0), rateLimitService: &RateLimitService{}}
				result, err := svc.handleStreamingResponse(context.Background(), resp, c, account, start, model, model, false)
				if err != nil {
					return nil, err
				}
				return result.firstTokenMs, nil
			},
		},
		{
			name:           "messages passthrough",
			awaitKeepalive: true,
			forwardsPing:   true,
			run: func(c *gin.Context, resp *http.Response, start time.Time) (*int, error) {
				svc := &GatewayService{cfg: newConfig(1), rateLimitService: &RateLimitService{}}
				result, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, account, start, model)
				if err != nil {
					return nil, err
				}
				return result.firstTokenMs, nil
			},
		},
		{
			name: "messages to responses",
			run: func(c *gin.Context, resp *http.Response, start time.Time) (*int, error) {
				svc := &GatewayService{cfg: newConfig(0)}
				result, err := svc.handleResponsesStreamingResponse(resp, c, model, model, nil, start, apicompat.ResponsesClientToolMapping{})
				if err != nil {
					return nil, err
				}
				return result.FirstTokenMs, nil
			},
		},
		{
			name:         "native messages",
			forwardsPing: true,
			run: func(c *gin.Context, resp *http.Response, start time.Time) (*int, error) {
				svc := &OpenAIGatewayService{cfg: newConfig(0)}
				result, err := svc.handleNativeAnthropicStreamingResponse(context.Background(), resp, c, account, model, model, model, nil, start)
				if err != nil {
					return nil, err
				}
				return result.FirstTokenMs, nil
			},
		},
		{
			name: "native messages to responses",
			run: func(c *gin.Context, resp *http.Response, start time.Time) (*int, error) {
				svc := &OpenAIGatewayService{cfg: newConfig(0)}
				result, err := svc.handleResponsesStreamingFromNativeAnthropic(resp, c, model, model, model, nil, start, apicompat.ResponsesClientToolMapping{})
				if err != nil {
					return nil, err
				}
				return result.FirstTokenMs, nil
			},
		},
		{
			name: "native messages to chat completions",
			run: func(c *gin.Context, resp *http.Response, start time.Time) (*int, error) {
				svc := &OpenAIGatewayService{cfg: newConfig(0)}
				result, err := svc.handleCCStreamingFromNativeAnthropic(resp, c, model, model, model, nil, start)
				if err != nil {
					return nil, err
				}
				return result.FirstTokenMs, nil
			},
		},
		{
			name:         "antigravity upstream",
			forwardsPing: true,
			run: func(c *gin.Context, resp *http.Response, start time.Time) (*int, error) {
				beginUpstreamResponseModelObservation(c)
				svc := newAntigravityTestService(newConfig(0))
				return svc.streamUpstreamResponse(c, resp, start).firstTokenMs, nil
			},
		},
	}

	for _, tc := range cases {
		for _, withPing := range []bool{true, false} {
			name := tc.name + "/without ping"
			if withPing {
				name = tc.name + "/ping before message_start"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				writer := &firstTokenProbeWriter{
					ResponseWriter: c.Writer,
					pinged:         make(chan struct{}),
					data:           make(chan struct{}),
				}
				c.Writer = writer

				pr, pw := io.Pipe()
				defer func() { _ = pr.Close() }()
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}
				await := func(ch <-chan struct{}) {
					select {
					case <-ch:
					case <-time.After(10 * time.Second):
					}
				}

				start := time.Now()
				var sentAt, seenAt time.Duration
				upstreamDone := make(chan struct{})
				go func() {
					defer close(upstreamDone)
					defer func() { _ = pw.Close() }()
					if withPing {
						if tc.awaitKeepalive {
							await(writer.pinged)
						}
						_, _ = io.WriteString(pw, ":\n\nevent: ping\ndata: {\"type\": \"ping\"}\n\n")
						time.Sleep(100 * time.Millisecond)
					}
					sentAt = time.Since(start)
					_, _ = io.WriteString(pw, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4\",\"content\":[],\"usage\":{\"input_tokens\":3}}}\n\n")
					await(writer.data)
					seenAt = time.Since(start)
					_, _ = io.WriteString(pw, strings.Join([]string{
						"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
						"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n",
						"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
						"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n",
						"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
					}, ""))
				}()

				firstTokenMs, err := tc.run(c, resp, start)
				require.NoError(t, err)
				<-upstreamDone
				require.NotNil(t, firstTokenMs)
				require.GreaterOrEqual(t, int64(*firstTokenMs), sentAt.Milliseconds())
				require.LessOrEqual(t, int64(*firstTokenMs), seenAt.Milliseconds())
				if withPing && tc.forwardsPing {
					pings := strings.Count(rec.Body.String(), "event: ping\ndata: {\"type\": \"ping\"}\n\n")
					if tc.awaitKeepalive {
						require.GreaterOrEqual(t, pings, 2)
					} else {
						require.Equal(t, 1, pings)
					}
				}
			})
		}
	}
}
