package service

import (
	"bytes"
	"context"
	"errors"

	openaiwsv2 "github.com/Wei-Shaw/sub2api/internal/service/openai_ws_v2"
	coderws "github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

// openAIWSAttemptPrelude holds notifications that are scoped to a connection
// attempt. The first response event (including response.created) commits the
// attempt immediately.
type openAIWSAttemptPrelude struct {
	messages  [][]byte
	size      int64
	committed bool
}

func (p *openAIWSAttemptPrelude) stage(payload []byte, kind string) bool {
	if p.committed || (kind != "codex.rate_limits" && kind != "codex.response.metadata") ||
		p.size+int64(len(payload)) > openAIFirstOutputStageMaxBytes || !gjson.ValidBytes(payload) {
		return false
	}
	for _, field := range gjson.GetManyBytes(payload, "response", "response_id", "usage", "error") {
		if field.Exists() {
			return false
		}
	}
	if kind == "codex.rate_limits" {
		limit := gjson.GetManyBytes(payload, "limit_reached", "rate_limits.limit_reached", "allowed", "rate_limits.allowed")
		if limit[0].Bool() || limit[1].Bool() || limit[2].Type == gjson.False || limit[3].Type == gjson.False {
			return false
		}
	}
	p.messages = append(p.messages, bytes.Clone(payload))
	p.size += int64(len(payload))
	return true
}

func (p *openAIWSAttemptPrelude) commit() [][]byte {
	p.committed = true
	messages := p.messages
	p.messages = nil
	return messages
}

// A normal transport close still fails a response without a terminal event.
type openAIWSUpstreamNormalCloseError struct{ cause error }

func (e *openAIWSUpstreamNormalCloseError) Error() string { return e.cause.Error() }
func (e *openAIWSUpstreamNormalCloseError) Unwrap() error { return e.cause }

// IsOpenAIWSUpstreamNormalClose preserves the direction of a 1000 close at the
// ingress handler, where a downstream client's 1000 is otherwise benign.
func IsOpenAIWSUpstreamNormalClose(err error) bool {
	var upstream *openAIWSUpstreamNormalCloseError
	return errors.As(err, &upstream)
}

func openAIWSMarkUpstreamNormalClose(err error) error {
	if coderws.CloseStatus(err) != coderws.StatusNormalClosure || IsOpenAIWSUpstreamNormalClose(err) {
		return err
	}
	return &openAIWSUpstreamNormalCloseError{cause: err}
}

// The initial passthrough attempt starts its downstream reader after the
// first delivery. Holding its prelude makes a replacement upstream safe;
// following turns retain the existing passthrough recovery rules.
type openAIWSPassthroughPreludeConn struct {
	openaiwsv2.FrameConn
	prelude    openAIWSAttemptPrelude
	pending    [][]byte
	commitKind coderws.MessageType
	commitData []byte
}

func (c *openAIWSPassthroughPreludeConn) ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error) {
	if len(c.pending) > 0 {
		payload := c.pending[0]
		c.pending[0] = nil
		c.pending = c.pending[1:]
		return coderws.MessageText, payload, nil
	}
	if c.commitKind != 0 {
		kind, data := c.commitKind, c.commitData
		c.commitKind, c.commitData = 0, nil
		return kind, data, nil
	}
	for {
		kind, payload, err := c.FrameConn.ReadFrame(ctx)
		if err != nil {
			return kind, payload, openAIWSMarkUpstreamNormalClose(err)
		}
		if c.prelude.committed {
			return kind, payload, nil
		}
		if kind == coderws.MessageText && c.prelude.stage(payload, gjson.GetBytes(payload, "type").String()) {
			continue
		}
		staged := c.prelude.commit()
		if len(staged) == 0 {
			return kind, payload, nil
		}
		c.pending, c.commitKind, c.commitData = staged[1:], kind, payload
		return coderws.MessageText, staged[0], nil
	}
}
