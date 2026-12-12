//go:build e2e

package integration

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAnthropicPassthroughDiscoversUpstreamModel(t *testing.T) {
	key := os.Getenv("ANTHROPIC_PASSTHROUGH_API_KEY")
	if key == "" {
		t.Skip("Set ANTHROPIC_PASSTHROUGH_API_KEY for an unpinned Anthropic group with an API key passthrough account")
	}
	model := os.Getenv("ANTHROPIC_UPSTREAM_MODEL")
	require.NotEmpty(t, model, "Set ANTHROPIC_UPSTREAM_MODEL to an upstream model absent from the built-in catalog and local mappings")

	for _, path := range []string{"/v1/models", "/models"} {
		t.Run(path, func(t *testing.T) {
			resp, err := doRequest(t, http.MethodGet, path, nil, key)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			count := 0
			for _, id := range gjson.GetBytes(body, "data.#.id").Array() {
				if id.String() == model {
					count++
				}
			}
			require.Equal(t, 1, count, "expected a single entry for %q", model)
		})
	}
	resp, err := doRequest(t, http.MethodGet, "/v1/models/"+url.PathEscape(model), nil, key)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, model, gjson.GetBytes(body, "id").String())
}
