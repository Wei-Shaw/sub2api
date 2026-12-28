package sessiontrace

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestReplyProtocols(t *testing.T) {
	for _, tt := range []struct {
		name, raw      string
		in, cache, out int64
	}{
		{"responses", `data: {"type":"response.output_text.delta","delta":"hi"}
data: {"type":"response.reasoning_summary_text.delta","delta":"summary"}
data: {"type":"response.completed","response":{"model":"m","output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]},{"type":"reasoning","summary":[{"text":"summary"}]},{"type":"function_call","name":"read","call_id":"a","arguments":"{\"path\":\"f\"}"}],"usage":{"input_tokens":12,"input_tokens_details":{"cached_tokens":2},"output_tokens":1}}}
data: [DONE]`, 10, 2, 1},
		{"anthropic", `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":8,"cache_creation_input_tokens":2,"cache_read_input_tokens":2}}}
data: {"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"summary"}}
data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}
data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","name":"read","id":"a","input":{}}}
data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}
data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"f\"}"}}
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":1}}`, 10, 2, 1},
		{"chat", `data: {"choices":[{"delta":{"reasoning_content":"summary","content":"hi","tool_calls":[{"index":0,"id":"a","function":{"name":"read","arguments":"{\"path\":"}}]}}]}
data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"f\"}"}}]}}]}
data: {"usage":{"prompt_tokens":12,"prompt_tokens_details":{"cached_tokens":2},"completion_tokens":1}}`, 10, 2, 1},
		{"gemini", `{"candidates":[{"content":{"parts":[{"thought":true,"text":"summary"},{"text":"hi"},{"functionCall":{"id":"a","name":"read","args":{"path":"f"}}}]}}],"usageMetadata":{"promptTokenCount":12,"cachedContentTokenCount":2,"candidatesTokenCount":1}}`, 10, 2, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			x := Exchange{Returned: Message{Body: tt.raw}}
			reply := x.finalizeReply()
			require.Equal(t, "hi", reply.Text)
			require.Equal(t, "summary", reply.Thinking)
			require.Equal(t, tt.in, reply.Input)
			require.Equal(t, tt.cache, reply.Cached)
			require.Equal(t, tt.out, reply.Output)
			require.Equal(t, []Tool{{ID: "a", Name: "read", Preview: "f", Arguments: `{"path":"f"}`}}, reply.Tools)
		})
	}
}

func TestConversationAndToolResults(t *testing.T) {
	id := Identity{UserID: 1, KeyID: 2, GroupID: 3, KeyName: "S-42 dev"}
	in := Message{Headers: http.Header{"User-Agent": {"claude-cli/2"}}, Body: `{"model":"a","metadata":{"user_id":"{\"session_id\":\"s1\"}"},"messages":[{"role":"user","content":[{"type":"text","text":"<system-reminder>x</system-reminder>hello"}]}]}`}
	s := Summary{Started: time.Now()}
	classify(&s, id, in)
	require.Equal(t, "Claude Code", s.Client)
	require.Equal(t, "S-42", s.Label)
	require.Equal(t, "hello", s.Prompt)
	require.Equal(t, scopedID(id, s.Client, "s1"), s.Session)
	id.KeyID++
	require.NotEqual(t, scopedID(id, s.Client, "s1"), s.Session)
	in.Headers.Set("X-Claude-Code-Agent-Id", "agent-abc")
	classify(&s, id, in)
	require.Empty(t, s.Prompt)
	require.Equal(t, "agent-abc", s.Agent)
	for _, body := range []string{
		`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":[{"type":"text","text":"ok"}]}]}]}`,
		`{"messages":[{"role":"tool","tool_call_id":"a","content":"ok"}]}`,
		`{"input":[{"type":"function_call_output","call_id":"a","output":"ok"}]}`,
		`{"contents":[{"parts":[{"functionResponse":{"id":"a","response":"ok"}}]}]}`,
	} {
		tools := []Tool{{ID: "a"}, {ID: "missing"}}
		matchResults(tools, body, "next")
		require.Equal(t, "ok", tools[0].Result)
		require.Equal(t, "next", tools[0].ResultID)
		require.Empty(t, tools[1].ResultID)
		_, p := prompt(conversation(gjson.Parse(body)))
		require.Empty(t, p)
	}
}

func TestSecretsRemovedFromAllSurfaces(t *testing.T) {
	var s scrubber
	h := s.headers(http.Header{"Authorization": {"Bearer synthetic-secret"}, "Cookie": {"sid=cookie-value"}, "X-Api-Key": {"another-key"}, "X-Test": {"synthetic-secret"}})
	raw := s.url("https://user:pass@test.invalid/v1/m?key=example-secret&test=1")
	r := s.replacer()
	cleanHeaders(r, h)
	v := cleanText(r, `{"password":"pass","api_key":"abc","input":"cookie-value synthetic-secret another-key example-secret"}`)
	require.Equal(t, `{"password":"[REDACTED]","api_key":"[REDACTED]","input":"[REDACTED] [REDACTED] [REDACTED] [REDACTED]"}`, v)
	require.NotContains(t, raw, "example-secret")
	require.NotContains(t, raw, "user:pass")
	require.Contains(t, raw, "test=1")
	require.Equal(t, masked, h.Get("X-Test"))
	require.NotEqual(t, h.Get("Authorization"), h.Get("X-Api-Key"))
}

func TestThreadMetadataAndBackgroundRequests(t *testing.T) {
	in := Message{Headers: http.Header{"User-Agent": {"codex/1.0"}}, Body: `{"model":"m","input":"work","client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"root\",\"thread_id\":\"child\",\"request_kind\":\"turn\"}"}}`}
	id := Identity{UserID: 1, KeyID: 2, Session: "root", KeyName: "S-10"}
	var row Summary
	classify(&row, id, in)
	require.Equal(t, "child", row.Agent)
	require.Empty(t, row.Prompt)
	require.Equal(t, "S-10", row.Label)
	require.Equal(t, "root", row.ClientSession)
	in.Headers.Set("X-Codex-Turn-Metadata", `{"session_id":"root","thread_id":"root","request_kind":"memory"}`)
	classify(&row, id, in)
	require.True(t, row.Auxiliary)
	require.Empty(t, row.Agent)
	require.Empty(t, row.Prompt)
}

func TestNestedCredentialHeadersAndFields(t *testing.T) {
	var s scrubber
	h := s.headers(http.Header{"X-Auth": {"custom-value"}, "X-Goog-Api-Key": {"synthetic-key"}, "X-Auth-Token": {"synthetic-key"}})
	require.Equal(t, h.Get("X-Goog-Api-Key"), h.Get("X-Auth-Token"))
	require.NotContains(t, h.Get("X-Auth"), "custom-value")
	text := cleanText(s.replacer(), `{"metadata":{"auth":"a","token":"b","clientSecret":"c","secret":"d","session_token":"e","x-auth-token":"f","privateKey":"g"},"message":"synthetic-key custom-value","output_tokens":123}`)
	require.Equal(t, `{"metadata":{"auth":"[REDACTED]","token":"[REDACTED]","clientSecret":"[REDACTED]","secret":"[REDACTED]","session_token":"[REDACTED]","x-auth-token":"[REDACTED]","privateKey":"[REDACTED]"},"message":"[REDACTED] [REDACTED]","output_tokens":123}`, text)
}
