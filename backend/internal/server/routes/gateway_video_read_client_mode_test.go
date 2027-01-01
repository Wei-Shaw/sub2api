package routes

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGatewayVideoReadClientModeReachesAPIKeyAccount(t *testing.T) {
	const request = `{"model":"gpt-6.3-astra","store":false,"include":["reasoning.encrypted_content"],"tools":[{"type":"video_read","execution":"client"}],"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"client","video_id":"checkout"},{"type":"input_text","text":"What happens?"}]}]}`
	const reply = `{"id":"resp_1","object":"response","status":"completed","model":"gpt-6.3-astra","output":[{"type":"video_read_call","id":"vrc_1","call_id":"call_1","execution":"client","status":"completed","video_id":"checkout","start_seconds":1,"end_seconds":3,"modalities":["frames"],"frames":{"fps":2}}],"usage":{"input_tokens":120,"output_tokens":20,"total_tokens":140}}`

	for name, bridge := range map[string]bool{"bridge off": false, "bridge on": true} {
		t.Run(name, func(t *testing.T) {
			account := service.Account{
				ID: 8900, Name: "official-key", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 4, Priority: 1, GroupIDs: []int64{7100},
				Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
			}
			if bridge {
				account.Extra = map[string]any{service.CodexVideoReadBridgeExtraKey: true}
			}
			h := newVideoRouteHarness(t, false, service.PlatformOpenAI, []service.Account{account})
			h.upstream.customReply = func(int64, *http.Request, []byte) *http.Response {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply))}
			}

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(request))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer sk-video-alice")
			h.router.ServeHTTP(w, req)

			t.Logf("HTTP %d, requests that reached the account: %d", w.Code, len(h.upstream.snapshot()))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Equal(t, "video_read_call", gjson.GetBytes(w.Body.Bytes(), "output.0.type").String())
			calls := h.upstream.snapshot()
			require.Len(t, calls, 1)
			require.Equal(t, int64(8900), calls[0].accountID)
			// The bridge must not rewrite or wrap client-execution reads.
			require.JSONEq(t, request, string(calls[0].body))
		})
	}
}
