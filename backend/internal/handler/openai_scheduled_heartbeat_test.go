package handler

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

const reportHeartbeat = `<heartbeat>
  <automation_id>report-2</automation_id>
  <current_time_iso>2026-12-01T06:25:16.391Z</current_time_iso>
  <instructions>
读取 <UTCend> & 输出 | 模型 | PV | 的 Markdown 表格。
  </instructions>
</heartbeat>`

func TestScheduledHeartbeatReplay(t *testing.T) {
	tick := map[string]any{"type": "function_call_output", "id": "fco_tick", "namespace": "codex_app", "name": "automation_update", "output": reportHeartbeat}
	call := map[string]any{"type": "function_call", "call_id": "call_read", "name": "read_report", "arguments": "{}"}
	output := map[string]any{"type": "function_call_output", "call_id": "call_read", "output": "9"}
	compact := map[string]any{"type": "compaction", "encrypted_content": "opaque"}
	manual := map[string]any{"type": "message", "role": "user", "content": "继续"}
	for _, tt := range []struct {
		name  string
		items []any
	}{
		{"history", []any{call, output, tick}}, {"compacted", []any{compact, tick}}, {"manual follow-up", []any{compact, tick, tick, manual}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before, err := json.Marshal(map[string]any{"model": "gpt-6.1-sol", "input": tt.items})
			require.NoError(t, err)
			body, changed := normalizeCodexAutomationBootstrap(before)
			require.True(t, changed)
			result := gjson.GetBytes(body, "input").Array()
			require.Len(t, result, len(tt.items))
			for i, item := range tt.items {
				if item.(map[string]any)["namespace"] == "codex_app" {
					require.Equal(t, "user", result[i].Get("role").String())
					require.Equal(t, reportHeartbeat, result[i].Get("content.0.text").String())
					continue
				}
				want, err := json.Marshal(item)
				require.NoError(t, err)
				require.JSONEq(t, string(want), result[i].Raw)
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			require.True(t, (&OpenAIGatewayHandler{}).validateFunctionCallOutputRequest(c, body, zap.NewNop()))
			again, changed := normalizeCodexAutomationBootstrap(body)
			require.False(t, changed)
			require.Equal(t, body, again)
		})
	}
}

func TestScheduledHeartbeatBoundaries(t *testing.T) {
	for _, tc := range []struct{ old, new string }{{"report-2", "../bad"}, {"2026-12-01T06:25:16.391Z", "today"}, {"<instructions>", "<instructions priority=\"1\">"}, {"</instructions>", "</instructions><extra/>"}, {"</heartbeat>", "</heartbeat>trailing"}, {"读取 <UTCend> & 输出 | 模型 | PV | 的 Markdown 表格。", " "}} {
		require.False(t, isScheduledHeartbeat(strings.Replace(reportHeartbeat, tc.old, tc.new, 1)))
	}
	for _, patch := range []map[string]any{{"call_id": "call_real"}, {"call_id": nil}, {"namespace": "other"}, {"name": "other"}, {"type": "custom_tool_call_output"}} {
		item := map[string]any{"type": "function_call_output", "name": "automation_update", "namespace": "codex_app", "output": reportHeartbeat}
		for k, v := range patch {
			item[k] = v
		}
		require.False(t, normalizeScheduledHeartbeats([]any{item}))
	}
}
