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
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	antigravityMessagesTestProject  = "project-9101"
	antigravityMessagesTestReadTool = `{"name":"Read","description":"Read a file.","input_schema":{"type":"object",` +
		`"properties":{"file_path":{"type":"string"}},"required":["file_path"],"additionalProperties":false}}`
	antigravityMessagesTestMCPTool = `{"name":"mcp__ask__ask_user_question","description":"Ask the user to choose.",` +
		`"input_schema":{"type":"object","properties":{"question":{"type":"string"},` +
		`"options":{"type":"array","items":{"type":"string"}}},"required":["question"]}}`
)

func antigravityMessagesTestAccount() *Account {
	return &Account{
		ID:          9101,
		Name:        "antigravity-messages",
		Platform:    PlatformAntigravity,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Concurrency: 1,
		Credentials: map[string]any{
			"access_token": "token",
			"project_id":   antigravityMessagesTestProject,
			"model_mapping": map[string]any{
				"gemini-4-neon":     "gemini-4-neon",
				"claude-sonnet-4-6": "claude-sonnet-4-6",
			},
		},
	}
}

// antigravityMessagesTestContext 模拟分组默认值 mcp_xml_inject=true。
func antigravityMessagesTestContext() context.Context {
	return context.WithValue(context.Background(), ctxkey.Group, &Group{MCPXMLInject: true})
}

// antigravityMessagesTestSSE 把 Gemini 响应块包成 v1internal 流式响应。
func antigravityMessagesTestSSE(chunks ...string) *http.Response {
	wrapped := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		wrapped = append(wrapped, `{"response":`+chunk+`}`)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(geminiTestSSE(wrapped...))),
	}
}

func forwardAntigravityMessagesForTest(t *testing.T, body string, responses ...*http.Response) (string, *queuedHTTPUpstreamStub, *AntigravityGatewayService) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	upstream := &queuedHTTPUpstreamStub{responses: responses}
	svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
	c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/messages", []byte(body))
	_, err := svc.Forward(antigravityMessagesTestContext(), c, antigravityMessagesTestAccount(), []byte(body), false)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	return rec.Body.String(), upstream, svc
}

func TestAntigravityMessagesForward_GeminiMCPToolIsAFunctionDeclaration(t *testing.T) {
	body := `{"model":"gemini-4-neon","max_tokens":1024,"stream":true,"thinking":{"type":"adaptive"},` +
		`"system":[{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude."},{"type":"text","text":"Use the tools."}],` +
		`"messages":[{"role":"user","content":"ask me"}],` +
		`"tools":[` + antigravityMessagesTestReadTool + `,` + antigravityMessagesTestMCPTool + `]}`
	_, upstream, _ := forwardAntigravityMessagesForTest(t, body, antigravityCompatSuccessResponse())

	require.Len(t, upstream.requestBodies, 1)
	sent := upstream.requestBodies[0]
	require.Equal(t, antigravityMessagesTestProject, gjson.GetBytes(sent, "project").String())
	require.Equal(t, "gemini-4-neon", gjson.GetBytes(sent, "model").String())
	require.Equal(t, "agent", gjson.GetBytes(sent, "requestType").String())
	require.Equal(t, "antigravity", gjson.GetBytes(sent, "userAgent").String())
	require.True(t, strings.HasPrefix(gjson.GetBytes(sent, "requestId").String(), "agent-"))

	var names []string
	for _, name := range gjson.GetBytes(sent, "request.tools.0.functionDeclarations.#.name").Array() {
		names = append(names, name.String())
	}
	require.Equal(t, []string{"Read", "mcp__ask__ask_user_question"}, names)
	system := gjson.GetBytes(sent, "request.systemInstruction").Raw
	require.NotContains(t, system, "mcp__", "an MCP tool must not become a text protocol in the system prompt")
	require.NotContains(t, system, "MCP XML")
	require.Contains(t, system, "You are Antigravity")
	require.NotContains(t, system, "Claude Code")
	require.Contains(t, system, "Use the tools.")
	require.Equal(t, "ask me", gjson.GetBytes(sent, "request.contents.0.parts.0.text").String())
	require.True(t, gjson.GetBytes(sent, "request.generationConfig.thinkingConfig.includeThoughts").Bool())
}

func TestAntigravityMessagesForward_GeminiFunctionCallReturnsAsSignedToolUse(t *testing.T) {
	const turn = `{"responseId":"resp_call","candidates":[{"content":{"role":"model","parts":[` +
		`{"text":"plan","thought":true,"thoughtSignature":"SIG_THOUGHT"},` +
		`{"functionCall":{"name":"mcp__ask__ask_user_question","args":{"question":"Which year?"}},"thoughtSignature":"SIG_CALL"}]},` +
		`"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":5,"cachedContentTokenCount":30}}`
	request := func(stream bool) string {
		streamText := "false"
		if stream {
			streamText = "true"
		}
		return `{"model":"gemini-4-neon","max_tokens":1024,"stream":` + streamText + `,"thinking":{"type":"adaptive"},` +
			`"messages":[{"role":"user","content":"ask me"}],"tools":[` + antigravityMessagesTestMCPTool + `]}`
	}

	t.Run("stream", func(t *testing.T) {
		out, _, _ := forwardAntigravityMessagesForTest(t, request(true), antigravityMessagesTestSSE(turn))
		events := claudeTestSSEEvents(t, out)
		var toolUse gjson.Result
		for _, start := range claudeTestEventsOfType(events, "content_block_start") {
			if start.Get("content_block.type").String() == "tool_use" {
				toolUse = start.Get("content_block")
			}
		}
		require.True(t, toolUse.Exists(), out)
		require.Equal(t, "mcp__ask__ask_user_question", toolUse.Get("name").String())
		require.NotEmpty(t, toolUse.Get("id").String())
		require.Equal(t, "SIG_CALL", toolUse.Get("signature").String(), "a tool_use signature goes back raw")
		var input strings.Builder
		for _, delta := range claudeTestDeltas(events, "input_json_delta") {
			input.WriteString(delta.Get("partial_json").String())
		}
		require.JSONEq(t, `{"question":"Which year?"}`, input.String())
		signatures := claudeTestDeltas(events, "signature_delta")
		require.Len(t, signatures, 1)
		require.Equal(t, geminiVertexThinkingSignatureMarker+"SIG_THOUGHT", signatures[0].Get("signature").String())
		messageDelta := claudeTestEventsOfType(events, "message_delta")
		require.Len(t, messageDelta, 1)
		require.Equal(t, "tool_use", messageDelta[0].Get("delta.stop_reason").String())
		require.Equal(t, int64(30), messageDelta[0].Get("usage.cache_read_input_tokens").Int())
		require.NotContains(t, out, "<mcp__")
	})

	t.Run("non-stream", func(t *testing.T) {
		out, _, _ := forwardAntigravityMessagesForTest(t, request(false), antigravityMessagesTestSSE(turn))
		require.Equal(t, "tool_use", gjson.Get(out, "stop_reason").String(), out)
		var toolUse, thinking gjson.Result
		for _, block := range gjson.Get(out, "content").Array() {
			switch block.Get("type").String() {
			case "tool_use":
				toolUse = block
			case "thinking":
				thinking = block
			}
		}
		require.Equal(t, "mcp__ask__ask_user_question", toolUse.Get("name").String())
		require.Equal(t, "SIG_CALL", toolUse.Get("signature").String())
		require.JSONEq(t, `{"question":"Which year?"}`, toolUse.Get("input").Raw)
		require.Equal(t, geminiVertexThinkingSignatureMarker+"SIG_THOUGHT", thinking.Get("signature").String())
	})
}

func TestAntigravityMessagesForward_GeminiTextTurnEndsWithText(t *testing.T) {
	const turn = `{"candidates":[{"content":{"role":"model","parts":[` +
		`{"text":"plan","thought":true,"thoughtSignature":"SIG_THOUGHT"},` +
		`{"text":"PROBE_DONE","thoughtSignature":"SIG_TEXT"}]},"finishReason":"STOP"}],` +
		`"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`
	body := `{"model":"gemini-4-neon","max_tokens":1024,"stream":true,"thinking":{"type":"adaptive"},"messages":[{"role":"user","content":"report"}]}`
	out, _, _ := forwardAntigravityMessagesForTest(t, body, antigravityMessagesTestSSE(turn))

	require.Equal(t, []string{"thinking", "text"}, claudeTestStreamBlockTypes(t, out))
	require.NotContains(t, out, "SIG_TEXT", "a text-part signature must not reach the client in a trailing thinking block")
}

// 回放 Claude Code 2026-11-27 的真实请求（knowledge/sub2api/evidence/harness-capture/requests/neon-021-signatures-order-pdf.json
// 的 messages 2-9）：并行调用的结果乱序、is_error、tool_result 里的 PDF 与图片、redacted_thinking、tool_reference。
// SIG_PROBE_2 与 SIG_PROBE_4 改成本路径输出的带标记签名；SIG_PROBE_1 保持原样，代表不是本路径输出的签名。
func TestAntigravityMessagesForward_GeminiReplaysCapturedHistory(t *testing.T) {
	raw, err := os.ReadFile("testdata/antigravity_messages_capture_history.json")
	require.NoError(t, err)
	body := strings.NewReplacer(
		`"SIG_PROBE_2"`, `"`+geminiVertexThinkingSignatureMarker+`SIG_PROBE_2"`,
		`"SIG_PROBE_4"`, `"`+geminiVertexThinkingSignatureMarker+`SIG_PROBE_4"`,
	).Replace(string(raw))
	body, err = sjson.SetRaw(body, "tools", `[`+antigravityMessagesTestReadTool+`,`+antigravityMessagesTestMCPTool+`]`)
	require.NoError(t, err)
	_, upstream, _ := forwardAntigravityMessagesForTest(t, body, antigravityCompatSuccessResponse())

	require.Len(t, upstream.requestBodies, 1)
	sent := upstream.requestBodies[0]
	require.NotContains(t, string(sent), `"SIG_PROBE_1"`, "a thinking signature this path did not emit must not reach upstream")
	require.NotContains(t, string(sent), geminiVertexThinkingSignatureMarker)
	require.NotContains(t, string(sent), "REDACTED_PROBE_3")

	contents := gjson.GetBytes(sent, "request.contents").Array()
	roles := make([]string, 0, len(contents))
	for _, content := range contents {
		roles = append(roles, content.Get("role").String())
	}
	require.Equal(t, []string{"user", "model", "user", "model", "user", "model", "user", "model", "user", "user"}, roles)

	call := func(turn, part int) gjson.Result { return contents[turn].Get("parts").Array()[part] }
	require.Equal(t, "TOOLSIG_PROBE_1", call(1, 0).Get("thoughtSignature").String())
	require.Equal(t, "/tmp/sub2api-gemini-eval/work/probe-a.txt", call(1, 0).Get("functionCall.args.file_path").String())

	require.Equal(t, "Reading two files.", call(3, 0).Get("text").String())
	require.Equal(t, "SIG_PROBE_2", call(3, 0).Get("thoughtSignature").String(), "a thinking signature goes back on the part after it")
	require.Equal(t, geminiDummyThoughtSignature, call(3, 1).Get("thoughtSignature").String())
	require.Equal(t, geminiDummyThoughtSignature, call(3, 2).Get("thoughtSignature").String())
	require.Contains(t, call(4, 0).Get("functionResponse.response.content").String(), "PROBE_FILE_B")
	pdfTurn := contents[4].Get("parts").Array()
	require.Len(t, pdfTurn, 3)
	require.False(t, pdfTurn[1].Get("functionResponse.parts").Exists(), "application/pdf is not placed inside functionResponse.parts")
	require.Equal(t, "application/pdf", pdfTurn[2].Get("inlineData.mimeType").String(), "the PDF travels as a sibling inlineData part")

	require.Equal(t, "/tmp/sub2api-gemini-eval/work/probe.png", call(5, 0).Get("functionCall.args.file_path").String())
	require.Equal(t, "/tmp/sub2api-gemini-eval/work/missing.txt", call(5, 1).Get("functionCall.args.file_path").String())
	require.Equal(t, "image/png", call(6, 0).Get("functionResponse.parts.0.inlineData.mimeType").String(), "results follow the call order, not the client order")
	require.Contains(t, call(6, 1).Get("functionResponse.response.error").String(), "File does not exist")

	require.Equal(t, "ToolSearch", call(7, 0).Get("functionCall.name").String())
	require.Equal(t, "SIG_PROBE_4", call(7, 0).Get("thoughtSignature").String())
	require.Equal(t, "ToolSearch", call(8, 0).Get("functionResponse.name").String())
	require.Equal(t, "Tool loaded.", contents[9].Get("parts.0.text").String())
}

func TestAntigravityMessagesForward_GeminiSignatureRetryKeepsGeminiConverter(t *testing.T) {
	body := `{"model":"gemini-4-neon","max_tokens":1024,"stream":true,"thinking":{"type":"adaptive"},` +
		`"messages":[{"role":"user","content":"ask me"},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"` + geminiVertexThinkingSignatureMarker + `SIG_OLD"},` +
		`{"type":"tool_use","id":"toolu_1","name":"mcp__ask__ask_user_question","input":{"question":"Q?"},"signature":"SIG_OLD_CALL"}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"2025"}]}],` +
		`"tools":[` + antigravityMessagesTestMCPTool + `]}`
	rejected := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"code":400,"message":"Corrupted thought signature.","status":"INVALID_ARGUMENT"}}`)),
	}
	_, upstream, _ := forwardAntigravityMessagesForTest(t, body, rejected, antigravityCompatSuccessResponse())

	require.Len(t, upstream.requestBodies, 2)
	require.Contains(t, string(upstream.requestBodies[0]), "SIG_OLD")
	retry := upstream.requestBodies[1]
	require.NotContains(t, string(retry), "SIG_OLD\"", "the retry drops the thinking signature")
	require.Equal(t, "mcp__ask__ask_user_question", gjson.GetBytes(retry, "request.tools.0.functionDeclarations.0.name").String())
	require.NotContains(t, gjson.GetBytes(retry, "request.systemInstruction").Raw, "MCP XML", "the retry stays on the Gemini converter")
	require.NotContains(t, string(retry), geminiVertexThinkingSignatureMarker)
	require.Equal(t, "gemini-4-neon", gjson.GetBytes(retry, "model").String())
}

func TestAntigravityMessagesForward_ClaudeModelKeepsAntigravityTransformer(t *testing.T) {
	body := `{"model":"claude-sonnet-4-6","max_tokens":1024,"stream":true,"thinking":{"type":"adaptive"},` +
		`"metadata":{"user_id":"session-9101"},` +
		`"system":[{"type":"text","text":"Use the tools."}],` +
		`"messages":[{"role":"user","content":"ask me"},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"CLAUDE_SIG"},{"type":"text","text":"Asking."}]},` +
		`{"role":"user","content":"go on"}],` +
		`"tools":[` + antigravityMessagesTestReadTool + `,` + antigravityMessagesTestMCPTool + `]}`
	const turn = `{"candidates":[{"content":{"role":"model","parts":[{"text":"plan","thought":true,"thoughtSignature":"CLAUDE_THOUGHT"},` +
		`{"text":"Done."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`
	out, upstream, svc := forwardAntigravityMessagesForTest(t, body, antigravityMessagesTestSSE(turn))

	var claudeReq antigravity.ClaudeRequest
	require.NoError(t, json.Unmarshal([]byte(body), &claudeReq))
	opts := svc.getClaudeTransformOptions(antigravityMessagesTestContext())
	opts.EnableIdentityPatch = true
	want, err := antigravity.TransformClaudeToGeminiWithOptions(&claudeReq, antigravityMessagesTestProject, "claude-sonnet-4-6", opts)
	require.NoError(t, err)
	require.Len(t, upstream.requestBodies, 1)
	sent := upstream.requestBodies[0]
	require.Contains(t, string(sent), "MCP XML", "control: the group flag is on, so the antigravity transformer adds its MCP protocol")
	withoutRequestID := func(b []byte) string {
		out, err := sjson.DeleteBytes(b, "requestId")
		require.NoError(t, err)
		return string(out)
	}
	require.JSONEq(t, withoutRequestID(want), withoutRequestID(sent))

	require.NotContains(t, out, geminiVertexThinkingSignatureMarker)
	signatures := claudeTestDeltas(claudeTestSSEEvents(t, out), "signature_delta")
	require.Len(t, signatures, 1)
	require.Equal(t, "CLAUDE_THOUGHT", signatures[0].Get("signature").String())
}
