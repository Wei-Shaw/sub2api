//go:build unit

package handler

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// partialStreamUsageBody 先吐完 SSE 数据，再以 io.ErrUnexpectedEOF 结束读流，
// 模拟上游/代理在正文之后掐断连接（客户端仍在线）的形态。
type partialStreamUsageBody struct{ data *bytes.Reader }

func (b *partialStreamUsageBody) Read(p []byte) (int, error) {
	n, err := b.data.Read(p)
	if err == io.EOF {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func (b *partialStreamUsageBody) Close() error { return nil }

type partialStreamUsageUpstream struct {
	service.HTTPUpstream
	sse   string
	calls int
}

func (u *partialStreamUsageUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls++
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       &partialStreamUsageBody{data: bytes.NewReader([]byte(u.sse))},
	}, nil
}

const partialStreamUsageSSE = `data: {"candidates":[{"content":{"parts":[{"text":"hello"}],"role":"model"}}]}` + "\n\n" +
	`data: {"candidates":[{"content":{"parts":[{"text":" world"}],"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15}}` + "\n\n"

// 上游在正文与 usageMetadata 都已经下发后掐断流：客户端只看到截断的响应，
// 但这次请求在上游是计量的，必须留下一条用量记录（此前会完全不入账）。
func TestGeminiV1BetaModels_UpstreamReadErrorAfterOutputRecordsUsage(t *testing.T) {
	env := newCachedBillingEnv(t, 500, 900)
	upstream := &partialStreamUsageUpstream{sse: partialStreamUsageSSE}
	env.h.geminiCompatService = service.NewGeminiMessagesCompatService(&cachedBillingAccountRepo{accounts: env.accounts},
		nil, nil, nil, nil, nil, upstream, nil, &config.Config{})

	rec := env.serve(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent",
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		gin.Params{{Key: "modelAction", Value: "/gemini-2.5-pro:streamGenerateContent"}}, env.h.GeminiV1BetaModels)

	require.Equal(t, 1, upstream.calls)
	require.Contains(t, rec.Body.String(), "hello", "已下发的正文保持原样")

	env.waitForUsage(t, 1)
	log := env.usage.first()
	require.Equal(t, 10, log.InputTokens)
	require.Equal(t, 5, log.OutputTokens)
}
