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

func TestOpenAIPassthroughDiscoversUpstreamModel(t *testing.T) {
	key := os.Getenv("OPENAI_PASSTHROUGH_API_KEY")
	if key == "" {
		t.Skip("Set OPENAI_PASSTHROUGH_API_KEY for an unpinned OpenAI group with a passthrough account")
	}
	model := os.Getenv("OPENAI_UPSTREAM_MODEL")
	require.NotEmpty(t, model, "Set OPENAI_UPSTREAM_MODEL to a Codex-compatible upstream model absent from the built-in catalog and local mappings")

	for _, tc := range []struct{ path, field string }{
		{"/v1/models", "data.#.id"},
		{"/models", "data.#.id"},
		{"/v1/models?format=codex", "models.#.slug"},
		{"/backend-api/codex/models", "models.#.slug"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			resp, err := doRequest(t, http.MethodGet, tc.path, nil, key)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			count := 0
			for _, id := range gjson.GetBytes(body, tc.field).Array() {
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
