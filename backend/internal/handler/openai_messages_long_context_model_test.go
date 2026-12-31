//go:build unit

package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIMessagesStripsLongContextModelSuffix(t *testing.T) {
	mapped := preContentAccounts(1)
	mapped[0].Credentials["model_mapping"] = map[string]any{"glm-5.3": "glm-5.3-upstream"}

	for _, tt := range []struct {
		name         string
		accounts     []service.Account
		composite    string
		model        string
		wantUpstream string
		wantResponse string
	}{
		{"oauth", usageLimitOAuthAccounts(1), "", "gpt-6.3-astra[1m]", "gpt-6.3-astra", "gpt-6.3-astra"},
		{"api key", preContentAccounts(1), "", "gpt-5.4[1M]", "gpt-5.4", "gpt-5.4"},
		{"duplicated suffix", preContentAccounts(1), "", "gpt-5.4[1M][1m]", "gpt-5.4", "gpt-5.4"},
		{"model mapping", mapped, "", "glm-5.3[1m]", "glm-5.3-upstream", "glm-5.3"},
		{"suffix in the middle", preContentAccounts(1), "", "gpt-5.4[1m]-preview", "gpt-5.4[1m]-preview", "gpt-5.4[1m]-preview"},
		{"only a space before the suffix", preContentAccounts(1), "", " [1m]", "[1m]", " [1m]"},
		{"composite group", preContentAccounts(1), service.PlatformOpenAI, "gpt-5.4[1m]", "gpt-5.4[1m]", "gpt-5.4[1m]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec, upstream := serveMessagesScenario(t, preContentFailoverScenario{
				accounts:       tt.accounts,
				targetPlatform: tt.composite,
				requestBody:    `{"model":"` + tt.model + `","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":true}`,
				respond: func(int) (*http.Response, error) {
					return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerSuccess))), nil
				},
			})

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, tt.wantUpstream, gjson.GetBytes(upstream.lastBody, "model").String())
			_, start, found := strings.Cut(rec.Body.String(), "event: message_start\ndata: ")
			require.True(t, found, rec.Body.String())
			require.Equal(t, tt.wantResponse, gjson.Get(start, "message.model").String())
		})
	}
}
