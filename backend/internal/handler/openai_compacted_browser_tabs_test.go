package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestHTTPCompactedBrowserTabs(t *testing.T) {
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
		{"no compaction", []string{tabs}, "requires call_id"},
		{"new output after compaction", []string{tabs, compact, tabs}, "requires call_id"},
		{"compaction trigger only", []string{tabs, `{"type":"compaction_trigger"}`}, "requires call_id"},
		{"empty compaction", []string{tabs, `{"type":"compaction","encrypted_content":""}`}, "requires call_id"},
		{"other tool", []string{strings.Replace(tabs, "browser_tabs", "another_tool", 1), compact}, "requires call_id"},
		{"other namespace", []string{strings.Replace(tabs, "agent", "other", 1), compact}, "requires call_id"},
		{"missing item ID", []string{strings.Replace(tabs, `"id":"fco_tabs",`, "", 1), compact}, "requires call_id"},
		{"missing output", []string{strings.Replace(tabs, `,"output":"[]"`, "", 1), compact}, "requires call_id"},
		{"explicit null call ID", []string{strings.Replace(tabs, `"output"`, `"call_id":null,"output"`, 1), compact}, "requires call_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"gpt-6-astra","input":[` + strings.Join(tc.items, ",") + `]}`)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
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

func TestHTTPCompactedBrowserTabsForwarded(t *testing.T) {
	const input = `[{"type":"function_call_output","namespace":"agent","name":"browser_tabs","id":"fco_tabs","output":"[]"},
		{"type":"compaction","id":"cmp_history","encrypted_content":"opaque"},
		{"type":"message","role":"user","content":"continue"}]`
	for _, tc := range largeBodyCases() {
		t.Run(tc.name, func(t *testing.T) {
			h := newLargeBodyHarness(t, tc.account, tc.stream)
			t.Cleanup(h.stop)
			body := fmt.Sprintf(`{"model":"gpt-6-astra","stream":%t,"input":%s}`, tc.stream, input)
			w := h.serve(t, []byte(body))
			require.Contains(t, w.Body.String(), "resp_large")
		})
	}
}
