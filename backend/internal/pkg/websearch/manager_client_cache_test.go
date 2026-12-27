package websearch

import (
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

type closeTrackingTransport struct {
	closes atomic.Int32
}

func (t *closeTrackingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("closeTrackingTransport should not be used for a request")
}

func (t *closeTrackingTransport) CloseIdleConnections() {
	t.closes.Add(1)
}

func TestGetOrCreateHTTPClientClosesIdleConnectionsOnCacheEviction(t *testing.T) {
	m := NewManager(nil, nil)
	transports := make([]*closeTrackingTransport, 0, maxCachedClients)
	for i := 0; i < maxCachedClients; i++ {
		transport := &closeTrackingTransport{}
		transports = append(transports, transport)
		m.clientCache[fmt.Sprintf("https://proxy-%d.invalid", i)] = &http.Client{Transport: transport}
	}

	client, err := m.getOrCreateHTTPClient("")
	require.NoError(t, err)
	require.NotNil(t, client)

	for i, transport := range transports {
		require.Equal(t, int32(1), transport.closes.Load(), "evicted client %d must close its idle connections exactly once", i)
	}
	require.Len(t, m.clientCache, 1)
	require.Same(t, client, m.clientCache[""])

	cached, err := m.getOrCreateHTTPClient("")
	require.NoError(t, err)
	require.Same(t, client, cached)
}

func TestGetOrCreateHTTPClientKeepsIdleConnectionsBelowCapacity(t *testing.T) {
	m := NewManager(nil, nil)
	transport := &closeTrackingTransport{}
	m.clientCache["https://existing-proxy.invalid"] = &http.Client{Transport: transport}

	_, err := m.getOrCreateHTTPClient("")
	require.NoError(t, err)

	require.Zero(t, transport.closes.Load(), "a cached client must not be closed before it is evicted")
	require.Len(t, m.clientCache, 2)
}
