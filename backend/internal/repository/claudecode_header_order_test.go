package repository

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"
)

// TestClaudeAlignedConnRewritesHead 校验 aligned conn 把 Go canonical 头序重写为
// 官方 2.1.332 Bun 栈线缆序(基线 conn5),且 body 分帧后继续复用。
func TestClaudeAlignedConnRewritesHead(t *testing.T) {
	var wire bytes.Buffer
	base := &writeCaptureConn{buf: &wire}
	conn := &claudeAlignedConn{Conn: base}

	// Go net/http 典型写入:request head + body 分两次 Write。
	head := "POST /v1/messages?beta=true HTTP/1.1\r\n" +
		"Host: api.anthropic.com\r\n" +
		"User-Agent: claude-cli/2.1.332 (external, cli)\r\n" +
		"Content-Type: application/json\r\n" +
		"Accept: application/json\r\n" +
		"Content-Length: 2\r\n" +
		"\r\n"
	if _, err := conn.Write([]byte(head)); err != nil {
		t.Fatalf("write head: %v", err)
	}
	if _, err := conn.Write([]byte("{}")); err != nil {
		t.Fatalf("write body: %v", err)
	}

	got := wire.String()
	if !bytes.Contains([]byte(got), []byte("Accept: application/json\r\nContent-Type: application/json\r\nUser-Agent:")) {
		t.Fatalf("official head order not applied:\n%s", got)
	}
	// Host 大写且在官方尾段(Connection→Host→Accept-Encoding→Content-Length)。
	if !bytes.Contains([]byte(got), []byte("Host: api.anthropic.com\r\nContent-Length: 2\r\n")) {
		t.Fatalf("Host must precede Content-Length in the official tail:\n%s", got)
	}
	if !bytes.HasSuffix([]byte(got), []byte("{}")) {
		t.Fatalf("body must pass through untouched:\n%s", got)
	}

	// 同连接第二个请求(keep-alive 复用)同样重写。
	wire.Reset()
	head2 := "POST /v1/messages?beta=true HTTP/1.1\r\n" +
		"Host: api.anthropic.com\r\n" +
		"Accept: application/json\r\n" +
		"Content-Length: 0\r\n" +
		"\r\n"
	if _, err := conn.Write([]byte(head2)); err != nil {
		t.Fatalf("write head2: %v", err)
	}
	if !bytes.Contains(wire.Bytes(), []byte("Accept: application/json\r\nHost: api.anthropic.com\r\nContent-Length: 0\r\n")) {
		t.Fatalf("reused connection must rewrite as well:\n%s", wire.String())
	}
}

// TestWrapClaudeAlignedDialTLS 确认装饰器返回的连接执行头序重写。
func TestWrapClaudeAlignedDialTLS(t *testing.T) {
	wrapped := wrapClaudeAlignedDialTLS(func(ctx context.Context, network, addr string) (net.Conn, error) {
		return &writeCaptureConn{buf: &bytes.Buffer{}}, nil
	})
	conn, err := wrapped(context.Background(), "tcp", "api.anthropic.com:443")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, ok := conn.(*claudeAlignedConn); !ok {
		t.Fatalf("expected *claudeAlignedConn, got %T", conn)
	}
}

type writeCaptureConn struct {
	buf *bytes.Buffer
}

func (c *writeCaptureConn) Write(p []byte) (int, error)        { return c.buf.Write(p) }
func (c *writeCaptureConn) Read(p []byte) (int, error)         { return 0, net.ErrClosed }
func (c *writeCaptureConn) Close() error                       { return nil }
func (c *writeCaptureConn) LocalAddr() net.Addr                { return nil }
func (c *writeCaptureConn) RemoteAddr() net.Addr               { return nil }
func (c *writeCaptureConn) SetDeadline(t time.Time) error      { return nil }
func (c *writeCaptureConn) SetWriteDeadline(t time.Time) error { return nil }
func (c *writeCaptureConn) SetReadDeadline(t time.Time) error  { return nil }
