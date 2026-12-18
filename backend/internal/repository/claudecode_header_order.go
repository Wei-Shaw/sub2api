package repository

import (
	"bytes"
	"context"
	"crypto/tls"
	"net"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claudecode"
)

// claudeAlignedConn wraps a TLS connection so every HTTP/1.1 request head written through it is
// rewritten into the official Claude Code CLI 2.1.332 header order and casing (see
// claudecode.RewriteClaudeRequestHead). Request bodies pass through untouched; framing state
// (content-length / chunked / keep-alive reuse) is tracked so later requests on the same
// connection are rewritten as well. Structurally identical to geminiAlignedConn — the official
// clients differ only in header order/casing.
type claudeAlignedConn struct {
	net.Conn
	state     claudeAlignedState
	pending   []byte
	remaining int64
}

type claudeAlignedState uint8

const (
	claudeAlignedHead claudeAlignedState = iota
	claudeAlignedBody
	claudeAlignedPassthrough
)

const claudeAlignedHeadTerminator = "\r\n\r\n"
const claudeAlignedMaxHeadBytes = 1 << 20

// ConnectionState lets net/http still fill Response.TLS for custom TLS connections.
func (connection *claudeAlignedConn) ConnectionState() tls.ConnectionState {
	if stater, ok := connection.Conn.(interface{ ConnectionState() tls.ConnectionState }); ok {
		return stater.ConnectionState()
	}
	return tls.ConnectionState{}
}

func (connection *claudeAlignedConn) Write(payload []byte) (int, error) {
	total := len(payload)
	for len(payload) > 0 {
		switch connection.state {
		case claudeAlignedPassthrough:
			if _, err := connection.Conn.Write(payload); err != nil {
				return 0, err
			}
			return total, nil
		case claudeAlignedBody:
			chunk := payload[:min(int64(len(payload)), connection.remaining)]
			if _, err := connection.Conn.Write(chunk); err != nil {
				return 0, err
			}
			connection.remaining -= int64(len(chunk))
			payload = payload[len(chunk):]
			if connection.remaining == 0 {
				connection.state = claudeAlignedHead
			}
		default:
			connection.pending = append(connection.pending, payload...)
			payload = nil
			end := bytes.Index(connection.pending, []byte(claudeAlignedHeadTerminator))
			if end < 0 {
				if len(connection.pending) > claudeAlignedMaxHeadBytes {
					buffered := connection.pending
					connection.pending, connection.state = nil, claudeAlignedPassthrough
					if _, err := connection.Conn.Write(buffered); err != nil {
						return 0, err
					}
				}
				return total, nil
			}
			head := connection.pending[:end+len(claudeAlignedHeadTerminator)]
			rest := connection.pending[end+len(claudeAlignedHeadTerminator):]
			connection.pending = nil
			rewritten := claudecode.RewriteClaudeRequestHead(head)
			if bytes.Equal(rewritten, head) {
				// Chunked or unfixed-length framing: pass through until connection close/reuse.
				connection.state = claudeAlignedPassthrough
			} else if length, ok := headContentLength(head); ok && length > 0 {
				connection.state, connection.remaining = claudeAlignedBody, length
			}
			first := 0
			if connection.state == claudeAlignedBody {
				first = int(min(int64(len(rest)), connection.remaining))
				connection.remaining -= int64(first)
				if connection.remaining == 0 {
					connection.state = claudeAlignedHead
				}
			} else if connection.state == claudeAlignedPassthrough {
				first = len(rest)
			}
			if _, err := connection.Conn.Write(append(rewritten, rest[:first]...)); err != nil {
				return 0, err
			}
			payload = rest[first:]
		}
	}
	return total, nil
}

// wrapClaudeAlignedDialTLS decorates a TLS dialer so the returned connections rewrite request
// heads into the official Claude Code order/casing. Only HTTP/1.1 heads are rewritten (the
// Bun-profile ALPN offers http/1.1 only, so h2 is never negotiated on these connections).
func wrapClaudeAlignedDialTLS(dial func(ctx context.Context, network, addr string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
	return WrapClaudeAlignedDialTLS(dial)
}

// WrapClaudeAlignedDialTLS 是 wrapClaudeAlignedDialTLS 的导出形式,
// 供独立差分测试包(claudewire)复用。
func WrapClaudeAlignedDialTLS(dial func(ctx context.Context, network, addr string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &claudeAlignedConn{Conn: conn}, nil
	}
}

// headContentLength 解析 HTTP/1.1 请求头块里的 Content-Length。
func headContentLength(head []byte) (int64, bool) {
	for _, line := range bytes.Split(head, []byte("\r\n")) {
		name, value, ok := bytes.Cut(line, []byte(":"))
		if !ok || !bytes.EqualFold(bytes.TrimSpace(name), []byte("content-length")) {
			continue
		}
		length, err := strconv.ParseInt(strings.TrimSpace(string(value)), 10, 64)
		if err != nil || length < 0 {
			return 0, false
		}
		return length, true
	}
	return 0, false
}
