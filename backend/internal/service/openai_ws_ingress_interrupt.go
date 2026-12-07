package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	coderws "github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

type openAIWSInterruptRequest struct {
	Type       string `json:"type"`
	ResponseID string `json:"response_id"`
	Mode       string `json:"mode"`
}

// An interrupt is scoped to the response that supplied the ID. Relay only
// the fields defined for the control message.
func parseOpenAIWSInterrupt(payload []byte) (openAIWSInterruptRequest, bool) {
	event := strings.TrimSpace(gjson.GetBytes(payload, "type").String())
	if event != "response.interrupt" || !gjson.ValidBytes(payload) {
		return openAIWSInterruptRequest{}, false
	}
	interrupt := openAIWSInterruptRequest{Type: event}
	if _, conflict := requestmodel.ConflictingField("application/json", payload); conflict {
		return interrupt, true
	}
	interrupt.ResponseID = gjson.GetBytes(payload, "response_id").String()
	interrupt.Mode = gjson.GetBytes(payload, "mode").String()
	return interrupt, true
}

func (r openAIWSInterruptRequest) reject(writeClient func([]byte) error, code string) error {
	payload, err := json.Marshal(struct {
		Type       string            `json:"type"`
		ResponseID string            `json:"response_id"`
		Error      map[string]string `json:"error"`
	}{"response.interrupt.failed", r.ResponseID, map[string]string{"code": code}})
	if err != nil {
		return err
	}
	return writeClient(payload)
}

type openAIWSActiveInterrupt struct {
	cancel context.CancelFunc
	done   chan struct{}
	sent   bool
}

// startOpenAIWSActiveInterrupt borrows the connection reader while a response
// can receive interruption requests. The first other frame stays pending for
// the normal ingress path, so it still goes through request admission.
func startOpenAIWSActiveInterrupt(
	ctx context.Context,
	reader *OpenAIWSIngressClientReader,
	responseID string,
	send func(openAIWSInterruptRequest) error,
	writeFailure func([]byte) error,
) *openAIWSActiveInterrupt {
	activeCtx, cancel := context.WithCancel(ctx)
	active := &openAIWSActiveInterrupt{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(active.done)
		for activeCtx.Err() == nil {
			pending := reader.begin()
			select {
			case <-activeCtx.Done():
				return
			case <-pending.done:
			}
			if activeCtx.Err() != nil {
				return
			}
			frame := pending.result
			if frame.err != nil || (frame.messageType != coderws.MessageText && frame.messageType != coderws.MessageBinary) {
				return
			}
			interrupt, ok := parseOpenAIWSInterrupt(frame.payload)
			if !ok {
				return
			}
			reader.take()
			switch {
			case interrupt.ResponseID == "" || interrupt.Mode != "discard_partial_items":
				if interrupt.reject(writeFailure, "invalid_interrupt") != nil {
					return
				}
			case interrupt.ResponseID != responseID:
				if interrupt.reject(writeFailure, "response_not_found") != nil {
					return
				}
			case send == nil:
				if interrupt.reject(writeFailure, "interrupt_not_supported") != nil {
					return
				}
			case !active.sent:
				if send(interrupt) != nil {
					return
				}
				active.sent = true
			}
		}
	}()
	return active
}

func (a *openAIWSActiveInterrupt) stop() bool {
	if a == nil {
		return false
	}
	a.cancel()
	<-a.done
	return a.sent
}

func isOpenAIWSInterruptAck(eventType string, payload []byte, responseID string) bool {
	switch eventType {
	case "response.interrupt.accepted", "response.interrupt.failed":
		return gjson.GetBytes(payload, "response_id").String() == responseID
	default:
		return false
	}
}

func relayOpenAIWSInterruptAck(
	ctx context.Context,
	lease *openAIWSConnLease,
	clientReader *OpenAIWSIngressClientReader,
	responseID string,
	timeout time.Duration,
	writeClient func([]byte) error,
) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	pending := clientReader.begin()
	go func() {
		select {
		case <-ctx.Done():
		case <-pending.done:
			if pending.result.err != nil {
				cancel()
			}
		}
	}()
	for {
		payload, err := lease.ReadMessageContext(ctx)
		if err != nil {
			return wrapOpenAIWSIngressTurnError("read_interrupt_ack", err, true)
		}
		if err := writeClient(payload); err != nil {
			return wrapOpenAIWSIngressTurnError("write_interrupt_ack", err, true)
		}
		if isOpenAIWSInterruptAck(gjson.GetBytes(payload, "type").String(), payload, responseID) {
			return nil
		}
	}
}
