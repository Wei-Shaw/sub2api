//go:build unit

package websearch

import "net/http"

// NewManagerWithClientForTest sends the searches that use no proxy through client.
func NewManagerWithClientForTest(configs []ProviderConfig, client *http.Client) *Manager {
	m := NewManager(configs, nil)
	m.clientCache[""] = client
	return m
}
