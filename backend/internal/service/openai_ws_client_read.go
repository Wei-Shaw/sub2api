package service

import (
	"context"
	"errors"
	"time"

	coderws "github.com/coder/websocket"
)

type openAIWSClientReadResult struct {
	messageType coderws.MessageType
	payload     []byte
	err         error
}

type openAIWSClientRead struct {
	done   chan struct{}
	result openAIWSClientReadResult
}

// OpenAIWSIngressClientReader owns the pending read for a downstream connection.
// The ingress handler shares it across upstream attempts. Each relay hands
// ownership back before another relay or the between-turn reader takes over.
type OpenAIWSIngressClientReader struct {
	conn    *coderws.Conn
	pending *openAIWSClientRead
}

func NewOpenAIWSIngressClientReader(conn *coderws.Conn) *OpenAIWSIngressClientReader {
	return &OpenAIWSIngressClientReader{conn: conn}
}

func (r *OpenAIWSIngressClientReader) begin() *openAIWSClientRead {
	if r.pending == nil {
		read := &openAIWSClientRead{done: make(chan struct{})}
		r.pending = read
		go func() {
			kind, payload, err := r.conn.Read(context.Background())
			read.result = openAIWSClientReadResult{messageType: kind, payload: payload, err: err}
			close(read.done)
		}()
	}
	return r.pending
}

func (r *OpenAIWSIngressClientReader) take() openAIWSClientReadResult {
	result := r.pending.result
	r.pending = nil
	return result
}

// ReadOpenAIWSClientMessage keeps one reader alive while control events send
// their close frame, then closes the transport and joins that reader.
func ReadOpenAIWSClientMessage(
	controlCtx context.Context,
	conn *coderws.Conn,
	timeout time.Duration,
	timeoutStatus coderws.StatusCode,
	timeoutReason string,
) (coderws.MessageType, []byte, error) {
	return NewOpenAIWSIngressClientReader(conn).read(
		controlCtx,
		nil,
		timeout,
		timeoutStatus,
		timeoutReason,
		nil,
		nil,
	)
}

// read supports readers whose timeout
// starts after a state transition, such as a completed passthrough turn. When
// timeoutActive is nil, a positive timeout starts immediately.
func (r *OpenAIWSIngressClientReader) read(
	controlCtx context.Context,
	detachCtx context.Context,
	timeout time.Duration,
	timeoutStatus coderws.StatusCode,
	timeoutReason string,
	timeoutStart <-chan struct{},
	timeoutActive func() bool,
) (coderws.MessageType, []byte, error) {
	if r.conn == nil {
		return 0, nil, errors.New("openai websocket client connection is nil")
	}
	if controlCtx == nil {
		controlCtx = context.Background()
	}

	pending := r.begin()
	var detach <-chan struct{}
	if detachCtx != nil {
		detach = detachCtx.Done()
	}

	var timer *time.Timer
	var timeoutCh <-chan time.Time
	startTimeout := func() {
		if timeout <= 0 || (timeoutActive != nil && !timeoutActive()) {
			return
		}
		if timer == nil {
			timer = time.NewTimer(timeout)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(timeout)
		}
		timeoutCh = timer.C
	}
	if timeoutActive == nil || timeoutActive() {
		startTimeout()
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	closeAndJoin := func(status coderws.StatusCode, reason string, cause error) (coderws.MessageType, []byte, error) {
		_ = r.conn.Close(status, reason)
		_ = r.conn.CloseNow()
		<-pending.done
		r.take()
		return 0, nil, NewOpenAIWSClientCloseError(status, reason, cause)
	}

	closeForControl := func() (coderws.MessageType, []byte, error) {
		cause := context.Cause(controlCtx)
		if errors.Is(cause, ErrOpenAIWSIngressLeaseLost) {
			return closeAndJoin(coderws.StatusTryAgainLater, "websocket ingress capacity lease lost; please reconnect", cause)
		}
		return closeAndJoin(coderws.StatusGoingAway, "websocket request canceled", cause)
	}
	for {
		select {
		case <-pending.done:
			if detachCtx != nil && detachCtx.Err() != nil && controlCtx.Err() == nil {
				return 0, nil, detachCtx.Err()
			}
			result := r.take()
			return result.messageType, result.payload, result.err
		case <-timeoutStart:
			startTimeout()
		case <-timeoutCh:
			return closeAndJoin(timeoutStatus, timeoutReason, context.DeadlineExceeded)
		case <-controlCtx.Done():
			return closeForControl()
		case <-detach:
			if controlCtx.Err() != nil {
				return closeForControl()
			}
			return 0, nil, detachCtx.Err()
		}
	}
}
