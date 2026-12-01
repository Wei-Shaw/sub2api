//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// testdata/gemini_responses/codex_0169_request.json 是 codex-cli 0.169.0（`codex exec`，
// 模型 gemini-4-hydrogen）发出的 /v1/responses 请求，结构原样保留，只删短了提示词、
// 工具描述和 namespace 子工具数量，去掉了会话 ID 等本机信息。

const geminiResponsesTestSigA = "sig-A-from-gemini"

func loadCodexResponsesFixture(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("testdata/gemini_responses/codex_0169_request.json")
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body))
	return body
}

func newGeminiResponsesTestService(status int, contentType, upstreamBody string) (*GeminiMessagesCompatService, *geminiCompatHTTPUpstreamStub) {
	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{contentType}},
			Body:       io.NopCloser(strings.NewReader(upstreamBody)),
		},
	}
	svc := &GeminiMessagesCompatService{
		httpUpstream:     httpStub,
		cfg:              geminiResponsesTestConfig(),
		rateLimitService: NewRateLimitService(&errorPolicyRepoStub{}, nil, &config.Config{}, nil, nil),
	}
	return svc, httpStub
}

func newGeminiResponsesTestContext(body []byte) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	return c, rec
}

func geminiResponsesTestAccount(id int64) *Account {
	acc := geminiPoolModeAPIKeyAccount()
	acc.ID = id
	return acc
}

// Gemini 一轮：一段思考摘要，然后三次并行工具调用——两次同名 exec_command（只有第一个带
// thoughtSignature，Gemini 并行调用就是这样给的），一次 namespace 下的 MCP 工具。
const geminiResponsesParallelToolsSSE = `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"先看看目录","thought":true}]}}]}

data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"exec_command","args":{"cmd":"ls"}},"thoughtSignature":"` + geminiResponsesTestSigA + `"},{"functionCall":{"name":"exec_command","args":{"cmd":"pwd"}}},{"functionCall":{"name":"mcp__node_repl__js","args":{"code":"1+1"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":120,"candidatesTokenCount":30,"thoughtsTokenCount":10}}

`

type responsesSSEEvent struct {
	Type string
	Data gjson.Result
}

func parseResponsesSSE(t *testing.T, raw string) []responsesSSEEvent {
	t.Helper()
	var events []responsesSSEEvent
	for _, frame := range strings.Split(raw, "\n\n") {
		var typ, data string
		for _, line := range strings.Split(frame, "\n") {
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				typ = v
			}
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				data = v
			}
		}
		if data == "" {
			continue
		}
		require.True(t, gjson.Valid(data), "invalid SSE data: %s", data)
		events = append(events, responsesSSEEvent{Type: typ, Data: gjson.Parse(data)})
	}
	return events
}

func doneItems(events []responsesSSEEvent) []gjson.Result {
	var items []gjson.Result
	for _, evt := range events {
		if evt.Type == "response.output_item.done" {
			items = append(items, evt.Data.Get("item"))
		}
	}
	return items
}

func TestGeminiForwardAsResponses_CodexStreamingToolCalls(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, httpStub := newGeminiResponsesTestService(http.StatusOK, "text/event-stream", geminiResponsesParallelToolsSSE)
	body, err := json.Marshal(loadCodexResponsesFixture(t))
	require.NoError(t, err)
	c, rec := newGeminiResponsesTestContext(body)

	result, err := svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(700), body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 120, result.Usage.InputTokens)
	require.True(t, result.Stream)

	// 上游请求：流式 generateContent、开发者消息进 systemInstruction、namespace 工具被摊平、
	// web_search 变 googleSearch、思考强度带上、不加 8192 的输出上限。
	require.NotNil(t, httpStub.lastReq)
	require.Contains(t, httpStub.lastReq.URL.String(), "/v1beta/models/gemini-4-hydrogen:streamGenerateContent")
	sent, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)
	up := gjson.ParseBytes(sent)
	require.Contains(t, up.Get("systemInstruction").Raw, "You are Codex")
	var declared []string
	for _, fn := range up.Get("tools.#.functionDeclarations|@flatten").Array() {
		declared = append(declared, fn.Get("name").String())
	}
	require.Contains(t, declared, "exec_command")
	require.Contains(t, declared, "mcp__node_repl__js")
	require.Contains(t, declared, "multi_agent_v1__close_agent")
	// AI Studio REST 下 googleSearch 会被规范成 google_search（normalizeGeminiRequestForAIStudio）
	require.True(t, up.Get(`tools.#(google_search)`).Exists() || up.Get(`tools.#(googleSearch)`).Exists(),
		"web_search should become googleSearch: %s", up.Get("tools").Raw)
	require.Equal(t, "high", up.Get("generationConfig.thinkingConfig.thinkingLevel").String())
	require.False(t, up.Get("generationConfig.maxOutputTokens").Exists())

	events := parseResponsesSSE(t, rec.Body.String())
	require.Equal(t, "response.created", events[0].Type)
	require.Equal(t, "response.completed", events[len(events)-1].Type)

	items := doneItems(events)
	require.Len(t, items, 5)
	// 思考摘要
	require.Equal(t, "reasoning", items[0].Get("type").String())
	require.Equal(t, "先看看目录", items[0].Get("summary.0.text").String())
	// 签名 reasoning 项：summary 是空数组（Codex 必填），encrypted_content 是我们的签名包
	require.Equal(t, "reasoning", items[1].Get("type").String())
	require.True(t, items[1].Get("summary").IsArray())
	require.Len(t, items[1].Get("summary").Array(), 0)
	sig, ok := decodeGeminiResponsesSignature(items[1].Get("encrypted_content").String())
	require.True(t, ok)
	require.Equal(t, geminiResponsesTestSigA, sig.Signature)
	require.Equal(t, items[2].Get("call_id").String(), sig.ToolID)
	require.NotContains(t, items[1].Get("encrypted_content").String(), "700")
	// 两次同名并行调用不能合成一次
	require.Equal(t, "function_call", items[2].Get("type").String())
	require.Equal(t, "exec_command", items[2].Get("name").String())
	require.JSONEq(t, `{"cmd":"ls"}`, items[2].Get("arguments").String())
	require.Equal(t, "exec_command", items[3].Get("name").String())
	require.JSONEq(t, `{"cmd":"pwd"}`, items[3].Get("arguments").String())
	require.NotEqual(t, items[2].Get("call_id").String(), items[3].Get("call_id").String())
	// namespace 工具还原成 Codex 认的 namespace + name
	require.Equal(t, "js", items[4].Get("name").String())
	require.Equal(t, "mcp__node_repl", items[4].Get("namespace").String())

	completed := events[len(events)-1].Data.Get("response")
	require.Equal(t, "completed", completed.Get("status").String())
	var namespaces []string
	for _, item := range completed.Get("output").Array() {
		if item.Get("type").String() == "function_call" {
			namespaces = append(namespaces, item.Get("namespace").String())
		}
	}
	require.Equal(t, []string{"", "", "mcp__node_repl"}, namespaces)
	// 输出 token 含思考 token（30 + 10），与其他 Gemini 链路的计费口径一致
	require.Equal(t, int64(40), completed.Get("usage.output_tokens").Int())
}

func TestGeminiForwardAsResponses_SignatureOnlyReasoningHasNoSummaryDoneEvent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, _ := newGeminiResponsesTestService(http.StatusOK, "text/event-stream", geminiResponsesParallelToolsSSE)
	body := []byte(`{"model":"gemini-4-hydrogen","stream":true,"input":"hi"}`)
	c, rec := newGeminiResponsesTestContext(body)

	_, err := svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(700), body)
	require.NoError(t, err)

	events := parseResponsesSSE(t, rec.Body.String())
	summaryDone := 0
	for _, evt := range events {
		if evt.Type == "response.reasoning_summary_text.done" {
			summaryDone++
		}
	}
	// 只有带摘要的那个 reasoning 项发 summary_text.done
	require.Equal(t, 1, summaryDone)
}

// 把第一轮的输出原样放回 input（Codex store=false 的做法），再接上工具结果，看第二轮发给
// Gemini 的请求里签名回没回来。
func codexSecondTurnBody(t *testing.T, firstTurnSSE string) []byte {
	t.Helper()
	fixture := loadCodexResponsesFixture(t)
	input := fixture["input"].([]any)
	for _, item := range doneItems(parseResponsesSSE(t, firstTurnSSE)) {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(item.Raw), &m))
		delete(m, "id") // Codex 回放时不带 id
		input = append(input, m)
		if m["type"] == "function_call" {
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": m["call_id"],
				"output":  "ok",
			})
		}
	}
	fixture["input"] = input
	fixture["stream"] = false
	body, err := json.Marshal(fixture)
	require.NoError(t, err)
	return body
}

const geminiResponsesTextAnswerJSON = `{"candidates":[{"content":{"role":"model","parts":[{"text":"done"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":200,"candidatesTokenCount":2}}`

func firstTurnSSE(t *testing.T, accountID int64) string {
	t.Helper()
	svc, _ := newGeminiResponsesTestService(http.StatusOK, "text/event-stream", geminiResponsesParallelToolsSSE)
	body, err := json.Marshal(loadCodexResponsesFixture(t))
	require.NoError(t, err)
	c, rec := newGeminiResponsesTestContext(body)
	_, err = svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(accountID), body)
	require.NoError(t, err)
	return rec.Body.String()
}

func secondTurnFunctionCallParts(t *testing.T, firstAccount, secondAccount int64) []gjson.Result {
	t.Helper()
	body := codexSecondTurnBody(t, firstTurnSSE(t, firstAccount))
	svc, httpStub := newGeminiResponsesTestService(http.StatusOK, "application/json", geminiResponsesTextAnswerJSON)
	c, rec := newGeminiResponsesTestContext(body)
	_, err := svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(secondAccount), body)
	require.NoError(t, err, rec.Body.String())
	require.Equal(t, "done", gjson.Get(rec.Body.String(), `output.#(type=="message").content.0.text`).String())

	sent, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)
	var calls []gjson.Result
	for _, content := range gjson.GetBytes(sent, "contents").Array() {
		for _, part := range content.Get("parts").Array() {
			if part.Get("functionCall").Exists() {
				calls = append(calls, part)
			}
		}
	}
	return calls
}

func TestGeminiForwardAsResponses_SignatureRoundTripsOnSameAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	calls := secondTurnFunctionCallParts(t, 700, 700)
	require.Len(t, calls, 3)
	require.Equal(t, "exec_command", calls[0].Get("functionCall.name").String())
	require.Equal(t, geminiResponsesTestSigA, calls[0].Get("thoughtSignature").String())
	require.Equal(t, geminiDummyThoughtSignature, calls[1].Get("thoughtSignature").String())
	// namespace 调用在回放里是 namespace + name，发给 Gemini 时要摊平成声明过的名字
	require.Equal(t, "mcp__node_repl__js", calls[2].Get("functionCall.name").String())
}

func TestGeminiForwardAsResponses_SignatureDroppedAfterAccountSwitch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	calls := secondTurnFunctionCallParts(t, 700, 701)
	require.Len(t, calls, 3)
	for _, call := range calls {
		require.Equal(t, geminiDummyThoughtSignature, call.Get("thoughtSignature").String())
	}
}

func TestGeminiForwardAsResponses_NonStreamingKeepsSignatureAndNamespace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"mcp__node_repl__js","args":{"code":"2"}},"thoughtSignature":"sig-B"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":5}}`
	svc, httpStub := newGeminiResponsesTestService(http.StatusOK, "application/json", upstream)
	fixture := loadCodexResponsesFixture(t)
	fixture["stream"] = false
	body, err := json.Marshal(fixture)
	require.NoError(t, err)
	c, rec := newGeminiResponsesTestContext(body)

	result, err := svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(700), body)
	require.NoError(t, err)
	require.False(t, result.Stream)
	require.Contains(t, httpStub.lastReq.URL.String(), ":generateContent")

	out := gjson.Parse(rec.Body.String())
	require.Equal(t, "gemini-4-hydrogen", out.Get("model").String())
	items := out.Get("output").Array()
	require.Len(t, items, 2)
	require.Equal(t, "reasoning", items[0].Get("type").String())
	require.True(t, items[0].Get("summary").IsArray())
	sig, ok := decodeGeminiResponsesSignature(items[0].Get("encrypted_content").String())
	require.True(t, ok)
	require.Equal(t, "sig-B", sig.Signature)
	require.Equal(t, items[1].Get("call_id").String(), sig.ToolID)
	require.Equal(t, "js", items[1].Get("name").String())
	require.Equal(t, "mcp__node_repl", items[1].Get("namespace").String())
}

func TestGeminiForwardAsResponses_RejectsPreviousResponseID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, httpStub := newGeminiResponsesTestService(http.StatusOK, "application/json", geminiResponsesTextAnswerJSON)
	body := []byte(`{"model":"gemini-4-hydrogen","input":"hi","previous_response_id":"resp_123"}`)
	c, rec := newGeminiResponsesTestContext(body)

	_, err := svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(700), body)
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
	require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "previous_response_id")
	require.Equal(t, 0, httpStub.calls)
}

func TestGeminiForwardAsResponses_KeepsClientOutputLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, httpStub := newGeminiResponsesTestService(http.StatusOK, "application/json", geminiResponsesTextAnswerJSON)
	body := []byte(`{"model":"gemini-4-hydrogen","input":"hi","max_output_tokens":300}`)
	c, _ := newGeminiResponsesTestContext(body)

	_, err := svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(700), body)
	require.NoError(t, err)
	sent, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)
	require.Equal(t, int64(300), gjson.GetBytes(sent, "generationConfig.maxOutputTokens").Int())
}

func TestGeminiForwardAsResponses_UpstreamErrorUsesResponsesFormat(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, _ := newGeminiResponsesTestService(http.StatusBadRequest, "application/json",
		`{"error":{"code":400,"message":"Invalid JSON payload received.","status":"INVALID_ARGUMENT"}}`)
	body := []byte(`{"model":"gemini-4-hydrogen","input":"hi"}`)
	c, rec := newGeminiResponsesTestContext(body)

	_, err := svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(700), body)
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	errObj := gjson.Get(rec.Body.String(), "error")
	require.Equal(t, "invalid_request_error", errObj.Get("type").String())
	require.Equal(t, "invalid_request_error", errObj.Get("code").String())
	require.Contains(t, errObj.Get("message").String(), "Invalid JSON payload")
}

func geminiResponsesTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.JWT.Secret = "test-jwt-secret"
	return cfg
}

func TestGeminiResponsesSignature_BoundToAccountAndTamperProof(t *testing.T) {
	cfg := geminiResponsesTestConfig()
	s700 := newGeminiResponsesSigner(cfg, &Account{ID: 700})
	s701 := newGeminiResponsesSigner(cfg, &Account{ID: 701})
	enc := s700.encode("toolu_1", "sig-x")

	got, ok := s700.verify(enc)
	require.True(t, ok)
	require.Equal(t, "toolu_1", got.ToolID)
	require.Equal(t, "sig-x", got.Signature)

	// 别的账号验不过；内容里也看不出账号 ID
	_, ok = s701.verify(enc)
	require.False(t, ok)
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(enc, geminiResponsesSignaturePrefix))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "700")

	// 改过签名或工具 ID 都验不过；客户端也没法替任何账号伪造
	tampered, _ := json.Marshal(geminiResponsesSignature{ToolID: got.ToolID, Signature: "forged", MAC: got.MAC})
	_, ok = s700.verify(geminiResponsesSignaturePrefix + base64.RawURLEncoding.EncodeToString(tampered))
	require.False(t, ok)
	other := newGeminiResponsesSigner(&config.Config{JWT: config.JWTConfig{Secret: "attacker-guess"}}, &Account{ID: 700})
	_, ok = s700.verify(other.encode("toolu_1", "forged"))
	require.False(t, ok)

	// 不是我们的内容
	_, ok = s700.verify("gAAAAABopenai-encrypted-reasoning")
	require.False(t, ok)
	_, ok = s700.verify(geminiResponsesSignaturePrefix + "!!!")
	require.False(t, ok)

	// 没配 JWT secret：不签发
	require.Nil(t, newGeminiResponsesSigner(&config.Config{}, &Account{ID: 700}))
}

func TestGeminiForwardAsResponses_NoSecretMeansNoSignatureRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, _ := newGeminiResponsesTestService(http.StatusOK, "text/event-stream", geminiResponsesParallelToolsSSE)
	svc.cfg = &config.Config{}
	body, err := json.Marshal(loadCodexResponsesFixture(t))
	require.NoError(t, err)
	c, rec := newGeminiResponsesTestContext(body)
	_, err = svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(700), body)
	require.NoError(t, err)
	require.NotContains(t, rec.Body.String(), geminiResponsesSignaturePrefix)
	items := doneItems(parseResponsesSSE(t, rec.Body.String()))
	require.Equal(t, "function_call", items[len(items)-1].Get("type").String())
}

func TestParseResponsesRouteRequest(t *testing.T) {
	body := []byte(`{"model":"gemini-4-hydrogen","reasoning":{"effort":"High"},"max_output_tokens":10,"text":{"format":{"type":"json_schema"}},"tools":[{"type":"function","name":"web_search"},{"type":"web_search","external_web_access":false}]}`)
	req := ParseResponsesRouteRequest(body, true)
	require.Equal(t, "high", req.Thinking)
	require.True(t, req.Stream)
	require.ElementsMatch(t, []string{RouteCapResponseSchema, RouteCapOutputLimits, RouteCapGoogleSearch}, req.Needs)

	plain := ParseResponsesRouteRequest([]byte(`{"tools":[{"type":"function","name":"web_search"}]}`), false)
	require.Empty(t, plain.Needs)
}

// Chat 链路同样受益：两次同名并行调用以前会被拼成一个参数非法的调用。
func TestGeminiChatCompletionsStreaming_ParallelSameNameCallsStaySeparate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(geminiResponsesParallelToolsSSE)),
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	svc := &GeminiMessagesCompatService{}
	_, err := svc.handleChatCompletionsStreamingResponseFromGemini(c, resp, time.Now(), "gemini-test", false, false)
	require.NoError(t, err)

	args := map[int64]string{}
	names := map[int64]string{}
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || payload == "[DONE]" {
			continue
		}
		for _, tc := range gjson.Get(payload, "choices.0.delta.tool_calls").Array() {
			idx := tc.Get("index").Int()
			args[idx] += tc.Get("function.arguments").String()
			if n := tc.Get("function.name").String(); n != "" {
				names[idx] = n
			}
		}
	}
	require.Len(t, args, 3)
	require.Equal(t, "exec_command", names[0])
	require.JSONEq(t, `{"cmd":"ls"}`, args[0])
	require.Equal(t, "exec_command", names[1])
	require.JSONEq(t, `{"cmd":"pwd"}`, args[1])
	// Chat 链路没有签名往返：不应出现任何 reasoning / 签名内容
	require.NotContains(t, rec.Body.String(), geminiResponsesSignaturePrefix)
}

// Codex 的 apply_patch 是 custom（freeform）工具：发给 Gemini 时降成只有一个 input 字符串参数的函数，
// 回包要还原成 custom_tool_call（Codex 只按这个类型路由），下一轮回放的 custom_tool_call /
// custom_tool_call_output 再变回 functionCall / functionResponse。
const geminiResponsesApplyPatchSSE = `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"apply_patch","args":{"input":"*** Begin Patch\n*** Add File: hello.txt\n+hi\n*** End Patch"}},"thoughtSignature":"sig-patch"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}

`

func geminiResponsesApplyPatchBody(t *testing.T, input []any, stream bool) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"model":  "gemini-4-hydrogen",
		"stream": stream,
		"store":  false,
		"tools": []any{
			map[string]any{"type": "custom", "name": "apply_patch", "description": "edit files",
				"format": map[string]any{"type": "grammar", "syntax": "lark", "definition": "start: /.+/"}},
		},
		"input": input,
	})
	require.NoError(t, err)
	return body
}

func TestGeminiForwardAsResponses_CustomToolRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	user := map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "create hello.txt"}}}

	svc, httpStub := newGeminiResponsesTestService(http.StatusOK, "text/event-stream", geminiResponsesApplyPatchSSE)
	body := geminiResponsesApplyPatchBody(t, []any{user}, true)
	c, rec := newGeminiResponsesTestContext(body)
	_, err := svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(700), body)
	require.NoError(t, err)

	sent, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)
	decl := gjson.GetBytes(sent, `tools.0.functionDeclarations.#(name=="apply_patch")`)
	require.True(t, decl.Exists())
	require.Equal(t, "STRING", decl.Get("parameters.properties.input.type").String())

	events := parseResponsesSSE(t, rec.Body.String())
	sawInputDone := false
	for _, evt := range events {
		require.NotEqual(t, "response.function_call_arguments.delta", evt.Type, "custom tool must not stream as function_call")
		if evt.Type == "response.custom_tool_call_input.done" {
			sawInputDone = true
		}
	}
	require.True(t, sawInputDone)
	items := doneItems(events)
	require.Len(t, items, 2)
	require.Equal(t, "reasoning", items[0].Get("type").String())
	require.Equal(t, "custom_tool_call", items[1].Get("type").String())
	require.Equal(t, "apply_patch", items[1].Get("name").String())
	require.Equal(t, "*** Begin Patch\n*** Add File: hello.txt\n+hi\n*** End Patch", items[1].Get("input").String())
	sig, ok := decodeGeminiResponsesSignature(items[0].Get("encrypted_content").String())
	require.True(t, ok)
	require.Equal(t, items[1].Get("call_id").String(), sig.ToolID)

	// 第二轮：Codex 回放 reasoning + custom_tool_call + custom_tool_call_output
	history := []any{user}
	for _, item := range items {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(item.Raw), &m))
		delete(m, "id")
		history = append(history, m)
	}
	history = append(history, map[string]any{"type": "custom_tool_call_output", "call_id": items[1].Get("call_id").String(), "output": "Success. Updated the following files:\nA hello.txt\n"})
	svc2, httpStub2 := newGeminiResponsesTestService(http.StatusOK, "application/json", geminiResponsesTextAnswerJSON)
	body2 := geminiResponsesApplyPatchBody(t, history, false)
	c2, rec2 := newGeminiResponsesTestContext(body2)
	_, err = svc2.ForwardAsResponses(context.Background(), c2, geminiResponsesTestAccount(700), body2)
	require.NoError(t, err, rec2.Body.String())
	sent2, err := io.ReadAll(httpStub2.lastReq.Body)
	require.NoError(t, err)
	var call, resp gjson.Result
	for _, content := range gjson.GetBytes(sent2, "contents").Array() {
		for _, part := range content.Get("parts").Array() {
			if part.Get("functionCall").Exists() {
				call = part
			}
			if part.Get("functionResponse").Exists() {
				resp = part
			}
		}
	}
	require.Equal(t, "apply_patch", call.Get("functionCall.name").String())
	require.Equal(t, "*** Begin Patch\n*** Add File: hello.txt\n+hi\n*** End Patch", call.Get("functionCall.args.input").String())
	require.Equal(t, "sig-patch", call.Get("thoughtSignature").String())
	require.Equal(t, "apply_patch", resp.Get("functionResponse.name").String())
	require.Contains(t, resp.Get("functionResponse.response").Raw, "Updated the following files")
}

// 思考摘要只给客户端看：Codex 下一轮把带 summary 的 reasoning 项原样带回来时，摘要文字不能
// 以任何形式（正文、<thinking> 标签）进入发给 Gemini 的请求——Chat 链路以前就栽在这上面。
func TestGeminiForwardAsResponses_ReplayedReasoningSummaryNeverReachesModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const summary = "SECRET-SUMMARY-TEXT I should list the directory first"
	input := []any{
		map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "list files"}}},
		map[string]any{"type": "reasoning", "summary": []any{map[string]any{"type": "summary_text", "text": summary}}},
		map[string]any{"type": "reasoning", "summary": []any{}, "content": []any{map[string]any{"type": "reasoning_text", "text": summary}}, "encrypted_content": "gAAAAB-openai-opaque"},
		map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Listing now."}}},
		map[string]any{"type": "function_call", "call_id": "toolu_1", "name": "exec_command", "arguments": `{"cmd":"ls"}`},
		map[string]any{"type": "function_call_output", "call_id": "toolu_1", "output": "a.txt"},
	}
	body, err := json.Marshal(map[string]any{
		"model": "gemini-4-hydrogen", "input": input, "reasoning": map[string]any{"effort": "medium", "summary": "auto"},
		"tools": []any{map[string]any{"type": "function", "name": "exec_command", "parameters": map[string]any{"type": "object", "properties": map[string]any{"cmd": map[string]any{"type": "string"}}}}},
	})
	require.NoError(t, err)
	svc, httpStub := newGeminiResponsesTestService(http.StatusOK, "application/json", geminiResponsesTextAnswerJSON)
	c, rec := newGeminiResponsesTestContext(body)
	_, err = svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(700), body)
	require.NoError(t, err, rec.Body.String())

	sent, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)
	require.NotContains(t, string(sent), "SECRET-SUMMARY-TEXT")
	require.NotContains(t, string(sent), "<thinking")
	require.NotContains(t, string(sent), "gAAAAB")
	require.Contains(t, string(sent), "Listing now.")
	// 不是我们签发的 encrypted_content：工具调用用占位签名
	require.Equal(t, geminiDummyThoughtSignature, gjson.GetBytes(sent, "contents.1.parts.#(functionCall).thoughtSignature").String())
	// reasoning.summary=auto → 请上游回思考摘要；effort=medium → thinkingLevel
	require.True(t, gjson.GetBytes(sent, "generationConfig.thinkingConfig.includeThoughts").Bool())
	require.Equal(t, "medium", gjson.GetBytes(sent, "generationConfig.thinkingConfig.thinkingLevel").String())
}

func TestGeminiForwardAsResponses_NoThoughtSummaryWhenNotRequested(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, reasoning := range []string{`{}`, `{"summary":"none"}`, `{"effort":"low"}`} {
		svc, httpStub := newGeminiResponsesTestService(http.StatusOK, "application/json", geminiResponsesTextAnswerJSON)
		body := []byte(`{"model":"gemini-4-hydrogen","input":"hi","reasoning":` + reasoning + `}`)
		c, _ := newGeminiResponsesTestContext(body)
		_, err := svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(700), body)
		require.NoError(t, err)
		sent, err := io.ReadAll(httpStub.lastReq.Body)
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(sent, "generationConfig.thinkingConfig.includeThoughts").Exists(), reasoning)
	}
}

// 上游不认 thinkingConfig：先降强度，再不认就连我们补的 includeThoughts 一起撤掉，同号重试成功。
func TestGeminiForwardAsResponses_ThinkingConfigRejectedDropsAddedIncludeThoughts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	httpStub := &geminiCompatHTTPUpstreamSeqStub{responses: []geminiStubResponse{
		{status: http.StatusBadRequest, body: `{"error":{"code":400,"message":"Invalid JSON payload received. Unknown name \"includeThoughts\" at 'generation_config.thinking_config': Cannot find field.","status":"INVALID_ARGUMENT"}}`},
		{status: http.StatusOK, body: geminiResponsesTextAnswerJSON},
	}}
	svc := &GeminiMessagesCompatService{
		httpUpstream:     httpStub,
		cfg:              geminiResponsesTestConfig(),
		rateLimitService: NewRateLimitService(&errorPolicyRepoStub{}, nil, &config.Config{}, nil, nil),
	}
	body := []byte(`{"model":"gemini-4-hydrogen","input":"hi","reasoning":{"summary":"auto"}}`)
	c, rec := newGeminiResponsesTestContext(body)
	_, err := svc.ForwardAsResponses(context.Background(), c, geminiResponsesTestAccount(700), body)
	require.NoError(t, err, rec.Body.String())
	require.Len(t, httpStub.bodies, 2)
	require.True(t, gjson.GetBytes(httpStub.bodies[0], "generationConfig.thinkingConfig.includeThoughts").Bool())
	require.False(t, gjson.GetBytes(httpStub.bodies[1], "generationConfig.thinkingConfig").Exists(), string(httpStub.bodies[1]))
	require.Equal(t, "done", gjson.Get(rec.Body.String(), `output.0.content.0.text`).String())
}

type geminiStubResponse struct {
	status int
	body   string
}

type geminiCompatHTTPUpstreamSeqStub struct {
	responses []geminiStubResponse
	bodies    [][]byte
}

func (s *geminiCompatHTTPUpstreamSeqStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	s.bodies = append(s.bodies, body)
	r := s.responses[min(len(s.bodies)-1, len(s.responses)-1)]
	return &http.Response{StatusCode: r.status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(r.body))}, nil
}

func (s *geminiCompatHTTPUpstreamSeqStub) DoWithTLS(req *http.Request, p string, id int64, cc int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, p, id, cc)
}

func TestStripGeminiIncludeThoughts(t *testing.T) {
	out := stripGeminiIncludeThoughts([]byte(`{"generationConfig":{"thinkingConfig":{"includeThoughts":true},"temperature":1}}`))
	require.False(t, gjson.GetBytes(out, "generationConfig.thinkingConfig").Exists(), string(out))
	require.Equal(t, int64(1), gjson.GetBytes(out, "generationConfig.temperature").Int())
}

// 1131 / 1135 这类上游要求显式开启「内置工具 + 函数调用」：Codex 每次都带 web_search，
// 第一次 400 后同号带上开关重试成功；之后同一个号的混合请求直接带开关。
func TestGeminiForwardAsResponses_MixedBuiltinToolsRetryWithServerSideInvocations(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const mixedErr = `{"error":{"code":400,"message":"Please enable tool_config.include_server_side_tool_invocations to use Built-in tools with Function calling.","status":"INVALID_ARGUMENT"}}`
	newSvc := func(responses ...geminiStubResponse) (*GeminiMessagesCompatService, *geminiCompatHTTPUpstreamSeqStub) {
		stub := &geminiCompatHTTPUpstreamSeqStub{responses: responses}
		return &GeminiMessagesCompatService{
			httpUpstream:     stub,
			cfg:              geminiResponsesTestConfig(),
			rateLimitService: NewRateLimitService(&errorPolicyRepoStub{}, nil, &config.Config{}, nil, nil),
		}, stub
	}
	body, err := json.Marshal(loadCodexResponsesFixture(t)) // exec_command 等函数 + web_search
	require.NoError(t, err)
	account := geminiResponsesTestAccount(77001)

	svc, stub := newSvc(geminiStubResponse{status: http.StatusBadRequest, body: mixedErr}, geminiStubResponse{status: http.StatusOK, body: geminiResponsesTextAnswerJSON})
	c, rec := newGeminiResponsesTestContext(body)
	_, err = svc.ForwardAsResponses(context.Background(), c, account, body)
	require.NoError(t, err, rec.Body.String())
	require.Len(t, stub.bodies, 2)
	require.False(t, gjson.GetBytes(stub.bodies[0], "toolConfig.includeServerSideToolInvocations").Exists())
	require.True(t, gjson.GetBytes(stub.bodies[1], "toolConfig.includeServerSideToolInvocations").Bool(), string(stub.bodies[1][:200]))

	// 同一个号的下一次请求：第一次就带上
	svc2, stub2 := newSvc(geminiStubResponse{status: http.StatusOK, body: geminiResponsesTextAnswerJSON})
	c2, rec2 := newGeminiResponsesTestContext(body)
	_, err = svc2.ForwardAsResponses(context.Background(), c2, account, body)
	require.NoError(t, err, rec2.Body.String())
	require.Len(t, stub2.bodies, 1)
	require.True(t, gjson.GetBytes(stub2.bodies[0], "toolConfig.includeServerSideToolInvocations").Bool())

	// 别的号不受影响；没有内置工具的请求也不加
	svc3, stub3 := newSvc(geminiStubResponse{status: http.StatusOK, body: geminiResponsesTextAnswerJSON})
	c3, _ := newGeminiResponsesTestContext(body)
	_, err = svc3.ForwardAsResponses(context.Background(), c3, geminiResponsesTestAccount(77002), body)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(stub3.bodies[0], "toolConfig.includeServerSideToolInvocations").Exists())
	plain := []byte(`{"model":"gemini-4-hydrogen","input":"hi","tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}]}`)
	svc4, stub4 := newSvc(geminiStubResponse{status: http.StatusOK, body: geminiResponsesTextAnswerJSON})
	c4, _ := newGeminiResponsesTestContext(plain)
	_, err = svc4.ForwardAsResponses(context.Background(), c4, account, plain)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(stub4.bodies[0], "toolConfig.includeServerSideToolInvocations").Exists())
}

// 1135 这类中转：补了开关仍然同样 400 → 去掉内置搜索、只留函数再试；之后这个号直接按这一步发。
func TestGeminiForwardAsResponses_MixedBuiltinToolsDropSearchWhenFlagIgnored(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const mixedErr = `{"error":{"code":400,"message":"Please enable tool_config.include_server_side_tool_invocations to use Built-in tools with Function calling.","status":"INVALID_ARGUMENT"}}`
	newSvc := func(responses ...geminiStubResponse) (*GeminiMessagesCompatService, *geminiCompatHTTPUpstreamSeqStub) {
		stub := &geminiCompatHTTPUpstreamSeqStub{responses: responses}
		return &GeminiMessagesCompatService{
			httpUpstream:     stub,
			cfg:              geminiResponsesTestConfig(),
			rateLimitService: NewRateLimitService(&errorPolicyRepoStub{}, nil, &config.Config{}, nil, nil),
		}, stub
	}
	hasSearch := func(body []byte) bool {
		for _, tool := range gjson.GetBytes(body, "tools").Array() {
			if tool.Get("googleSearch").Exists() || tool.Get("google_search").Exists() {
				return true
			}
		}
		return false
	}
	body, err := json.Marshal(loadCodexResponsesFixture(t))
	require.NoError(t, err)
	account := geminiResponsesTestAccount(77003)

	svc, stub := newSvc(
		geminiStubResponse{status: http.StatusBadRequest, body: mixedErr},
		geminiStubResponse{status: http.StatusBadRequest, body: mixedErr},
		geminiStubResponse{status: http.StatusOK, body: geminiResponsesTextAnswerJSON},
	)
	c, rec := newGeminiResponsesTestContext(body)
	_, err = svc.ForwardAsResponses(context.Background(), c, account, body)
	require.NoError(t, err, rec.Body.String())
	require.Len(t, stub.bodies, 3)
	require.True(t, hasSearch(stub.bodies[0]))
	require.True(t, hasSearch(stub.bodies[1]))
	require.True(t, gjson.GetBytes(stub.bodies[1], "toolConfig.includeServerSideToolInvocations").Bool())
	require.False(t, hasSearch(stub.bodies[2]))
	require.False(t, gjson.GetBytes(stub.bodies[2], "toolConfig.includeServerSideToolInvocations").Exists())
	require.True(t, gjson.GetBytes(stub.bodies[2], `tools.#(functionDeclarations).functionDeclarations.#(name=="exec_command")`).Exists())

	svc2, stub2 := newSvc(geminiStubResponse{status: http.StatusOK, body: geminiResponsesTextAnswerJSON})
	c2, rec2 := newGeminiResponsesTestContext(body)
	_, err = svc2.ForwardAsResponses(context.Background(), c2, account, body)
	require.NoError(t, err, rec2.Body.String())
	require.Len(t, stub2.bodies, 1)
	require.False(t, hasSearch(stub2.bodies[0]))
}

// 中转把一次调用分段下发：先空参数、再完整参数，同一个调用不能拆成两个。
func TestGeminiChatCompletionsStreaming_StagedArgsStayOneCall(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sse := `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"exec_command"}}]}}]}

data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"exec_command","args":{"cmd":"ls"}}}]},"finishReason":"STOP"}]}

`
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	_, err := (&GeminiMessagesCompatService{}).handleChatCompletionsStreamingResponseFromGemini(c, resp, time.Now(), "gemini-test", false, false)
	require.NoError(t, err)
	args := map[int64]string{}
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || payload == "[DONE]" {
			continue
		}
		for _, tc := range gjson.Get(payload, "choices.0.delta.tool_calls").Array() {
			args[tc.Get("index").Int()] += tc.Get("function.arguments").String()
		}
	}
	require.Len(t, args, 1, rec.Body.String())
	require.JSONEq(t, `{"cmd":"ls"}`, args[0])
}

// 没有参数的调用照旧拿到 `{}`。
func TestGeminiChatCompletionsStreaming_NoArgsCallGetsEmptyObject(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sse := `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"list_mcp_resources"}}]},"finishReason":"STOP"}]}

`
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	_, err := (&GeminiMessagesCompatService{}).handleChatCompletionsStreamingResponseFromGemini(c, resp, time.Now(), "gemini-test", false, false)
	require.NoError(t, err)
	got := ""
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if payload, ok := strings.CutPrefix(line, "data: "); ok && payload != "[DONE]" {
			for _, tc := range gjson.Get(payload, "choices.0.delta.tool_calls").Array() {
				got += tc.Get("function.arguments").String()
			}
		}
	}
	require.JSONEq(t, `{}`, got)
}
