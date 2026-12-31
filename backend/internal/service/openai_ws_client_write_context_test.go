//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

type openAIWSRequestValueKey struct{}

func TestOpenAIWSConnPool_IdleConnReleasesLastRequestContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			if _, _, err := conn.Read(r.Context()); err != nil {
				return
			}
			if err := conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.completed"}`)); err != nil {
				return
			}
		}
	}))
	defer server.Close()

	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 5
	pool := newOpenAIWSConnPool(cfg)
	defer pool.Close()
	req := openAIWSAcquireRequest{
		Account: &Account{ID: 312, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		WSURL:   "ws" + strings.TrimPrefix(server.URL, "http"),
	}

	serveRequest := func() (weak.Pointer[[1 << 20]byte], string) {
		value := new([1 << 20]byte)
		ctx, cancel := context.WithCancel(context.WithValue(context.Background(), openAIWSRequestValueKey{}, value))
		defer cancel()
		lease, err := pool.Acquire(ctx, req)
		require.NoError(t, err)
		defer lease.Release()
		require.NoError(t, lease.WriteJSONWithContextTimeout(ctx, map[string]any{"type": "response.create"}, 5*time.Second))
		_, err = lease.ReadMessageWithContextTimeout(ctx, 5*time.Second)
		require.NoError(t, err)
		return weak.Make(value), lease.ConnID()
	}

	firstValue, connID := serveRequest()
	require.Eventually(t, func() bool {
		runtime.GC()
		return firstValue.Value() == nil
	}, 5*time.Second, 10*time.Millisecond, "the idle connection still references the finished request")

	_, reusedConnID := serveRequest()
	require.Equal(t, connID, reusedConnID)
}
