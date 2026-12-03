package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

func TestHTTPCompactedContextValidation(t *testing.T) {
	const tabs = `{"type":"function_call_output","id":"fco_tabs","namespace":"agent","name":"browser_tabs","output":"[]"}`
	const compact = `{"type":"compaction","id":"cmp_1","encrypted_content":"opaque"}`
	const message = `{"type":"message","role":"user","content":"continue"}`
	const ordinary = `{"type":"function_call_output","call_id":"call_1","output":"done"}`
	const reference = `{"type":"item_reference","id":"call_1"}`
	for _, tc := range []struct {
		name      string
		items     []string
		wantError string
	}{
		{"first continuation", []string{tabs, message, compact}, ""},
		{"later continuation", []string{tabs, message, compact, message}, ""},
		{"referenced output", []string{tabs, compact, ordinary, reference}, ""},
		{"unreferenced output", []string{tabs, compact, ordinary}, "requires item_reference"},
		{"ordinary orphan", []string{tabs, `{"type":"function_call_output","output":"bad"}`, compact}, "requires call_id"},
		{"no compaction", []string{tabs}, ""},
		{"new output after compaction", []string{tabs, compact, tabs}, ""},
		{"compaction trigger only", []string{tabs, `{"type":"compaction_trigger"}`}, ""},
		{"empty compaction", []string{tabs, `{"type":"compaction","encrypted_content":""}`}, ""},
		{"other tool", []string{strings.Replace(tabs, "browser_tabs", "another_tool", 1), compact}, ""},
		{"other namespace", []string{strings.Replace(tabs, "agent", "other", 1), compact}, "requires call_id"},
		{"missing item ID", []string{strings.Replace(tabs, `"id":"fco_tabs",`, "", 1), compact}, ""},
		{"missing output", []string{strings.Replace(tabs, `,"output":"[]"`, "", 1), compact}, "requires call_id"},
		{"explicit null call ID", []string{strings.Replace(tabs, `"output"`, `"call_id":null,"output"`, 1), compact}, "requires call_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"gpt-6-astra","input":[` + strings.Join(tc.items, ",") + `]}`)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			body, _ = normalizeCodexUntrustedContext(body)
			ok := (&OpenAIGatewayHandler{}).validateFunctionCallOutputRequest(c, body, zap.NewNop())
			if tc.wantError == "" {
				require.True(t, ok)
				require.False(t, c.Writer.Written())
				return
			}
			require.False(t, ok)
			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Contains(t, w.Body.String(), tc.wantError)
		})
	}
}

func TestHTTPCompactedAgentContextForwarded(t *testing.T) {
	for _, scenario := range []struct {
		model, name, output string
		followUp            bool
	}{
		{"gpt-6-astra", "browser_tabs", "Tab 1: https://example.com/", false},
		{"gpt-6.2-astra", "goal_objective", "Finish the example task.", true},
	} {
		for _, tc := range largeBodyCases() {
			t.Run(scenario.name+"/"+tc.name, func(t *testing.T) {
				input := []map[string]any{
					pageContextItem(scenario.name, scenario.output),
					{"type": "message", "role": "user", "content": "继续"},
					{"type": "compaction", "id": "cmp_history", "encrypted_content": "opaque"},
				}
				if scenario.followUp {
					input = append(input, map[string]any{"type": "message", "role": "user", "content": "请你继续"})
				}
				body, err := json.Marshal(map[string]any{"model": scenario.model, "stream": tc.stream, "input": input})
				require.NoError(t, err)
				h := newLargeBodyHarness(t, tc.account, tc.stream)
				t.Cleanup(h.stop)
				var forwarded bytes.Buffer
				h.upstream.captureBody = &forwarded
				w := h.serve(t, body)
				if tc.stream {
					require.Contains(t, w.Body.String(), "event: response.completed")
				} else {
					require.Equal(t, "completed", gjson.Get(w.Body.String(), "status").String())
				}
				items := gjson.GetBytes(forwarded.Bytes(), "input").Array()
				require.Len(t, items, len(input))
				require.Equal(t, "message", items[0].Get("type").String())
				require.Equal(t, "user", items[0].Get("role").String())
				require.Equal(t, "input_text", items[0].Get("content.0.type").String())
				require.Equal(t, "<external_"+scenario.name+">"+scenario.output+"</external_"+scenario.name+">", items[0].Get("content.0.text").String())
				require.False(t, items[0].Get("call_id").Exists())
				for i, item := range gjson.GetBytes(body, "input").Array()[1:] {
					require.JSONEq(t, item.Raw, items[i+1].Raw)
				}
			})
		}
	}
}
