package repository

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// closingServer is an HTTP/1.1 server whose connections the test can close at a
// chosen moment. It closes the connection of a request for /close or /reset
// after reading the request and without answering it.
type closingServer struct {
	url string

	mu     sync.Mutex
	conns  map[string]net.Conn
	bodies map[string][]string
	// A request for /together is announced on arrived and answered after release.
	arrived chan struct{}
	release chan struct{}
}

func newClosingServer(t *testing.T) *closingServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &closingServer{url: "http://" + ln.Addr().String(), conns: map[string]net.Conn{}, bodies: map[string][]string{},
		arrived: make(chan struct{}, 8), release: make(chan struct{})}
	t.Cleanup(func() {
		_ = ln.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, conn := range s.conns {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns[conn.RemoteAddr().String()] = conn
			s.mu.Unlock()
			go s.serve(conn)
		}
	}()
	return s
}

func (s *closingServer) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReader(conn)
	for {
		req, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		body, _ := io.ReadAll(req.Body)
		s.mu.Lock()
		s.bodies[req.URL.Path] = append(s.bodies[req.URL.Path], string(body))
		s.mu.Unlock()
		switch req.URL.Path {
		case "/close":
			return
		case "/reset":
			if tcp, ok := conn.(*net.TCPConn); ok {
				_ = tcp.SetLinger(0)
			}
			return
		case "/together":
			s.arrived <- struct{}{}
			<-s.release
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	}
}

func (s *closingServer) received(path string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bodies[path]...)
}

// closeWhenTaken closes every pooled connection a request takes before the
// request is written to it, and counts them in taken.
func (s *closingServer) closeWhenTaken(taken *int) context.Context {
	return httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if !info.Reused {
			return
		}
		*taken++
		s.mu.Lock()
		_ = s.conns[info.Conn.LocalAddr().String()].Close()
		s.mu.Unlock()
		time.Sleep(200 * time.Millisecond)
	}})
}

func postUpstream(ctx context.Context, upstream service.HTTPUpstream, url, body string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	resp, err := upstream.Do(req, "", 1, 4)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	reply, err := io.ReadAll(resp.Body)
	return string(reply), err
}

// pool leaves n idle connections to the server in upstream's pool. It is called
// once per server.
func (s *closingServer) pool(t *testing.T, upstream service.HTTPUpstream, n int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	release := sync.OnceFunc(func() { close(s.release) })
	defer release()
	replies := make(chan error, n)
	for range n {
		go func() {
			_, err := postUpstream(ctx, upstream, s.url+"/together", "a")
			replies <- err
		}()
	}
	for range n {
		select {
		case <-s.arrived:
		case err := <-replies:
			t.Fatalf("a request for the pool ended early: %v", err)
		case <-ctx.Done():
			t.Fatal("the requests for the pool did not reach the server")
		}
	}
	release()
	for range n {
		require.NoError(t, <-replies)
	}
}

func TestHTTPUpstreamResendsUntilAConnectionIsOpen(t *testing.T) {
	server, upstream := newClosingServer(t), NewHTTPUpstream(&config.Config{})
	server.pool(t, upstream, maxClosedIdleResends)

	taken := 0
	reply, err := postUpstream(server.closeWhenTaken(&taken), upstream, server.url+"/second", "the whole body")

	require.NoError(t, err)
	require.Equal(t, "ok", reply)
	require.Equal(t, maxClosedIdleResends, taken)
	require.Equal(t, []string{"the whole body"}, server.received("/second"))
}

func TestHTTPUpstreamStopsResendingAtTheLimit(t *testing.T) {
	server, upstream := newClosingServer(t), NewHTTPUpstream(&config.Config{})
	server.pool(t, upstream, maxClosedIdleResends+1)

	taken := 0
	_, err := postUpstream(server.closeWhenTaken(&taken), upstream, server.url+"/second", "b")

	require.ErrorContains(t, err, "server closed idle connection")
	require.Equal(t, maxClosedIdleResends+1, taken)
	require.Empty(t, server.received("/second"))
}

func TestHTTPUpstreamResendsWithoutABody(t *testing.T) {
	server, upstream := newClosingServer(t), NewHTTPUpstream(&config.Config{})
	server.pool(t, upstream, 1)

	taken := 0
	req, err := http.NewRequestWithContext(server.closeWhenTaken(&taken), http.MethodDelete, server.url+"/second", nil)
	require.NoError(t, err)
	resp, err := upstream.Do(req, "", 1, 4)

	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, 1, taken)
	require.Len(t, server.received("/second"), 1)
}

func TestHTTPUpstreamResendsTheGrokFallback(t *testing.T) {
	upstream := NewHTTPUpstream(&config.Config{})
	svc, ok := upstream.(*httpUpstreamService)
	require.True(t, ok)
	entry, err := svc.getOrCreateClient("", 1, 4)
	require.NoError(t, err)
	var hosts []string
	entry.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		hosts = append(hosts, req.URL.Hostname())
		reply := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: req}
		switch len(hosts) {
		case 1:
			reply.StatusCode, reply.Body = http.StatusForbidden, io.NopCloser(strings.NewReader(`{"error":"Access denied"}`))
		case 2:
			return nil, errors.New("http: server closed idle connection")
		}
		return reply, nil
	})
	req, err := http.NewRequest(http.MethodPost, "https://"+grokCLIProxyHost+"/v1/responses", strings.NewReader("{}"))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer token")

	resp, err := upstream.Do(req, "", 1, 4)

	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, []string{grokCLIProxyHost, grokOfficialAPIHost, grokOfficialAPIHost}, hosts)
}

func TestHTTPUpstreamDoesNotResendWhatTheServerRead(t *testing.T) {
	for _, path := range []string{"/close", "/reset"} {
		server, upstream := newClosingServer(t), NewHTTPUpstream(&config.Config{})
		server.pool(t, upstream, 1)

		_, err := postUpstream(context.Background(), upstream, server.url+path, "b")

		require.Error(t, err)
		require.Equal(t, []string{"b"}, server.received(path))
	}
}
