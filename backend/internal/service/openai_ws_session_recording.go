package service

import (
	"context"
	"net/http"
	"sync/atomic"

	openaiwsv2 "github.com/Wei-Shaw/sub2api/internal/service/openai_ws_v2"
	"github.com/Wei-Shaw/sub2api/internal/sessiontrace"
	coderws "github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

// Passthrough has one writer and one reader; overlapping response.create is
// rejected by its existing lifecycle guard. Observe the post-policy frame and
// original upstream events before any client-specific rewriting.
type recordingFrameConn struct {
	openaiwsv2.FrameConn
	ctx                context.Context
	account            int64
	url                string
	headers, handshake http.Header
	attempt            atomic.Pointer[sessiontrace.Frame]
}

func (c *recordingFrameConn) WriteFrame(ctx context.Context, t coderws.MessageType, data []byte) error {
	if gjson.GetBytes(data, "type").String() == "response.create" {
		c.attempt.Store(sessiontrace.SendFrame(c.ctx, c.account, c.url, c.headers, c.handshake, data))
	}
	err := c.FrameConn.WriteFrame(ctx, t, data)
	if err != nil {
		c.attempt.Load().Receive(nil, err)
	}
	return err
}

func (c *recordingFrameConn) ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error) {
	t, data, err := c.FrameConn.ReadFrame(ctx)
	c.attempt.Load().Receive(data, err)
	return t, data, err
}
