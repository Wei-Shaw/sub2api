//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGatewayService_Forward_BackgroundStateBillingBlock(t *testing.T) {
	gin.SetMode(gin.TestMode)
	raw, err := os.ReadFile("testdata/background_state_system_prompt.txt")
	require.NoError(t, err)

	prompt := map[string]any{"type": "text", "text": string(raw), "cache_control": map[string]any{"type": "ephemeral"}}
	supplement := map[string]any{"type": "text", "text": "HANDED OVER FOR THE USER'S OWN MERGE OR REVIEW"}
	billing := map[string]any{"type": "text", "text": "x-anthropic-billing-header: cc_version=2.1.351.abc; cc_entrypoint=sdk-cli;"}
	identity := map[string]any{"type": "text", "text": claudeCodeSystemPrompt}

	tests := []struct {
		name        string
		accountType string
		system      []any
		wantAdded   bool
	}{
		{name: "oauth without block", accountType: AccountTypeOAuth, system: []any{prompt, supplement}, wantAdded: true},
		{name: "setup token without block", accountType: AccountTypeSetupToken, system: []any{prompt}, wantAdded: true},
		{name: "block already present", accountType: AccountTypeOAuth, system: []any{billing, prompt, supplement}},
		{name: "main conversation without block", accountType: AccountTypeOAuth, system: []any{identity}},
		{name: "api key account", accountType: AccountTypeAPIKey, system: []any{prompt}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"model":      "claude-sonnet-4-6",
				"max_tokens": 3072,
				"system":     tt.system,
				"messages":   []any{map[string]any{"role": "user", "content": "Current state: working"}},
				"metadata":   map[string]any{"user_id": claudeCodeMetadataUserIDJSON},
			})
			require.NoError(t, err)

			account := &Account{
				ID: 72, Platform: PlatformAnthropic, Type: tt.accountType,
				Status: StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"access_token": "token", "api_key": "token"},
			}
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
			var wireBody []byte
			svc := &GatewayService{
				cfg: cfg,
				httpUpstream: &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
					wireBody, err = io.ReadAll(req.Body)
					require.NoError(t, err)
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"{}"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)),
					}, nil
				}},
			}

			c, _ := newForwardTestContext()
			c.Request.Header.Set("User-Agent", "claude-cli/2.1.351 (external, cli)")
			parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
			require.NoError(t, err)
			_, err = svc.Forward(context.Background(), c, account, parsed)
			require.NoError(t, err)

			got := gjson.GetBytes(wireBody, "system").Array()
			if tt.wantAdded {
				want, err := buildBillingAttributionText(body, "2.1.351")
				require.NoError(t, err)
				require.Equal(t, want, got[0].Get("text").String())
				require.False(t, got[0].Get("cache_control").Exists())
				got = got[1:]
			}
			require.Len(t, got, len(tt.system))
			for i, entry := range tt.system {
				want, err := json.Marshal(entry)
				require.NoError(t, err)
				require.JSONEq(t, string(want), got[i].Raw)
			}
		})
	}
}
