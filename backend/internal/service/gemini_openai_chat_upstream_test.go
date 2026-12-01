//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func openAIChatUpstreamAccount() *Account {
	return &Account{
		ID:       900,
		Platform: PlatformGemini,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":                  "llm-test-key",
			"base_url":                 "https://api.llmapi.example",
			"upstream_protocol":        "openai_chat",
			"openai_chat_model_prefix": "google-vertex/",
		},
	}
}

func TestIsGeminiOpenAIChatUpstream(t *testing.T) {
	require.True(t, openAIChatUpstreamAccount().IsGeminiOpenAIChatUpstream())
	require.False(t, geminiPoolModeAPIKeyAccount().IsGeminiOpenAIChatUpstream())
	acc := openAIChatUpstreamAccount()
	acc.Platform = PlatformOpenAI
	require.False(t, acc.IsGeminiOpenAIChatUpstream())
}

func TestParseGeminiModelActionPathAndChatURL(t *testing.T) {
	u, _ := url.Parse("https://api.llmapi.example/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse")
	model, action, ok := parseGeminiModelActionPath(u)
	require.True(t, ok)
	require.Equal(t, "gemini-4-neon", model)
	require.Equal(t, "streamGenerateContent", action)
	require.Equal(t, "https://api.llmapi.example/v1/chat/completions", openAIChatCompletionsURL(u))

	u2, _ := url.Parse("https://gw.example/api/v1/v1beta/models/m:generateContent")
	require.Equal(t, "https://gw.example/api/v1/chat/completions", openAIChatCompletionsURL(u2))

	_, _, ok = parseGeminiModelActionPath(&url.URL{Path: "/v1beta/models"})
	require.False(t, ok)
}

func TestConvertGeminiRequestToOpenAIChat_FullConversation(t *testing.T) {
	body := `{
	  "systemInstruction":{"parts":[{"text":"You are a pirate."},{"text":"Answer in Chinese."}]},
	  "contents":[
	    {"role":"user","parts":[{"text":"天气？"},{"inlineData":{"mimeType":"image/png","data":"AAAA"}}]},
	    {"role":"model","parts":[{"text":"thinking...","thought":true},{"functionCall":{"name":"get_weather","args":{"city":"北京"}},"thoughtSignature":"SIG1"},{"functionCall":{"name":"get_weather","args":{"city":"上海"}}}]},
	    {"role":"user","parts":[
	      {"functionResponse":{"name":"get_weather","response":{"temp":12}}},
	      {"functionResponse":{"name":"get_weather","response":{"temp":15},"parts":[{"inlineData":{"mimeType":"image/png","data":"BBBB"}}]}},
	      {"text":"谢谢"}
	    ]}
	  ],
	  "tools":[{"functionDeclarations":[{"name":"get_weather","description":"weather","parameters":{"type":"OBJECT","properties":{"city":{"type":"STRING"}},"required":["city"]}}]},{"googleSearch":{}}],
	  "toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["get_weather"]}},
	  "generationConfig":{"temperature":0.2,"maxOutputTokens":512,"stopSequences":["END"],"responseMimeType":"application/json","responseSchema":{"type":"OBJECT","properties":{"a":{"type":"STRING"}}},"thinkingConfig":{"thinkingLevel":"low","includeThoughts":true}}
	}`
	out, err := convertGeminiRequestToOpenAIChat([]byte(body), "google-vertex/gemini-4-neon", true)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(out, &got))

	require.Equal(t, "google-vertex/gemini-4-neon", got["model"])
	require.Equal(t, true, got["stream"])
	require.Equal(t, map[string]any{"include_usage": true}, got["stream_options"])
	require.Equal(t, 0.2, got["temperature"])
	require.Equal(t, float64(512), got["max_tokens"])
	require.Equal(t, []any{"END"}, got["stop"])
	require.Equal(t, "low", got["reasoning_effort"])
	rf := got["response_format"].(map[string]any)
	require.Equal(t, "json_schema", rf["type"])
	schema := rf["json_schema"].(map[string]any)["schema"].(map[string]any)
	require.Equal(t, "object", schema["type"])
	require.Equal(t, map[string]any{"type": "function", "function": map[string]any{"name": "get_weather"}}, got["tool_choice"])

	tools := got["tools"].([]any)
	require.Len(t, tools, 1, "googleSearch 内置工具没有 OpenAI 写法，丢弃")
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	require.Equal(t, "string", fn["parameters"].(map[string]any)["properties"].(map[string]any)["city"].(map[string]any)["type"])

	msgs := got["messages"].([]any)
	require.Len(t, msgs, 6)
	require.Equal(t, map[string]any{"role": "system", "content": "You are a pirate.\nAnswer in Chinese."}, msgs[0])

	user := msgs[1].(map[string]any)
	require.Equal(t, "user", user["role"])
	parts := user["content"].([]any)
	require.Equal(t, "data:image/png;base64,AAAA", parts[1].(map[string]any)["image_url"].(map[string]any)["url"])

	asst := msgs[2].(map[string]any)
	require.Nil(t, asst["content"], "思考摘要不回传")
	calls := asst["tool_calls"].([]any)
	require.Len(t, calls, 2)
	c1 := calls[0].(map[string]any)
	require.Equal(t, "call_1", c1["id"])
	require.JSONEq(t, `{"city":"北京"}`, c1["function"].(map[string]any)["arguments"].(string))
	require.Equal(t, "SIG1", c1["extra_content"].(map[string]any)["google"].(map[string]any)["thought_signature"])
	require.Nil(t, calls[1].(map[string]any)["extra_content"])

	t1 := msgs[3].(map[string]any)
	t2 := msgs[4].(map[string]any)
	require.Equal(t, "tool", t1["role"])
	require.Equal(t, "call_1", t1["tool_call_id"], "functionResponse 按名字顺序对上 functionCall 的 id")
	require.Equal(t, "call_2", t2["tool_call_id"])
	require.JSONEq(t, `{"temp":15}`, t2["content"].(string))

	last := msgs[5].(map[string]any)
	require.Equal(t, "user", last["role"])
	lp := last["content"].([]any)
	require.Equal(t, "[images returned by the tool call above]", lp[0].(map[string]any)["text"])
	require.Equal(t, "data:image/png;base64,BBBB", lp[1].(map[string]any)["image_url"].(map[string]any)["url"], "工具结果里的图片挪到 user 消息")
	require.Equal(t, "谢谢", lp[2].(map[string]any)["text"])
}

// 有的客户端（google-genai Go SDK 写的 agent）把 functionResponse 放在 role=model 里，
// 官方 Gemini 接受；以前转换时整段丢掉，tool_calls 没有结果，llmapi 回 400 invalid request error。
func TestConvertGeminiRequestToOpenAIChat_FunctionResponseInModelRole(t *testing.T) {
	body := `{
	  "contents":[
	    {"role":"user","parts":[{"text":"列一下目录"}]},
	    {"role":"model","parts":[{"functionCall":{"name":"list_dir","args":{"path":"D:\\a"}},"thoughtSignature":"SIG1"}]},
	    {"role":"model","parts":[{"functionResponse":{"name":"list_dir","response":{"output":"x.lua"}}}]},
	    {"role":"model","parts":[{"text":"再看一个"},{"functionCall":{"name":"read_file","args":{"path":"x.lua"}}},{"functionResponse":{"name":"read_file","response":{"output":"print(1)"}}}]},
	    {"role":"user","parts":[{"functionCall":{"name":"read_file","args":{"path":"y.lua"}}}]},
	    {"role":"model","parts":[{"functionResponse":{"name":"read_file","response":{"output":"print(2)"}}}]}
	  ]
	}`
	out, err := convertGeminiRequestToOpenAIChat([]byte(body), "m", true)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(out, &got))
	msgs := got["messages"].([]any)

	roles := make([]string, 0, len(msgs))
	for _, m := range msgs {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	require.Equal(t, []string{"user", "assistant", "tool", "assistant", "tool", "assistant", "tool"}, roles,
		"functionResponse 不管写在哪个 role 下都拆成 tool 消息，functionCall 都归 assistant")

	a1 := msgs[1].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	require.Equal(t, "SIG1", a1["extra_content"].(map[string]any)["google"].(map[string]any)["thought_signature"])
	require.Equal(t, a1["id"], msgs[2].(map[string]any)["tool_call_id"])

	a2 := msgs[3].(map[string]any)
	require.Equal(t, "再看一个", a2["content"])
	require.Equal(t, a2["tool_calls"].([]any)[0].(map[string]any)["id"], msgs[4].(map[string]any)["tool_call_id"])
	require.JSONEq(t, `{"output":"print(1)"}`, msgs[4].(map[string]any)["content"].(string))

	a3 := msgs[5].(map[string]any)
	require.Equal(t, a3["tool_calls"].([]any)[0].(map[string]any)["id"], msgs[6].(map[string]any)["tool_call_id"],
		"写在 user 里的 functionCall 也不能丢")
}

func TestConvertGeminiRequestToOpenAIChat_TextOnlyUsesStringContent(t *testing.T) {
	out, err := convertGeminiRequestToOpenAIChat([]byte(`{"contents":[{"parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":20000}}}`), "m", false)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(out, &got))
	require.Equal(t, []any{map[string]any{"role": "user", "content": "hi"}}, got["messages"])
	require.Equal(t, "high", got["reasoning_effort"])
	_, hasStream := got["stream"]
	require.False(t, hasStream)

	_, err = convertGeminiRequestToOpenAIChat([]byte(`{"contents":[]}`), "m", false)
	require.Error(t, err)
}

func TestConvertOpenAIChatCompletionToGemini(t *testing.T) {
	raw := `{"id":"r1","model":"google-vertex/gemini-4-neon","choices":[{"finish_reason":"tool_calls","message":{"content":"ok","reasoning":"why","tool_calls":[{"id":"x","type":"function","function":{"name":"f","arguments":"{\"a\":1}"},"extra_content":{"google":{"thought_signature":"SIG"}}}]}}],
	  "usage":{"prompt_tokens":100,"completion_tokens":30,"total_tokens":130,"prompt_tokens_details":{"cached_tokens":40},"completion_tokens_details":{"reasoning_tokens":20}}}`
	out, err := convertOpenAIChatCompletionToGemini([]byte(raw), "gemini-4-neon", true)
	require.NoError(t, err)
	require.JSONEq(t, `{
	  "candidates":[{"content":{"role":"model","parts":[{"text":"why","thought":true},{"text":"ok"},{"functionCall":{"name":"f","args":{"a":1}},"thoughtSignature":"SIG"}]},"finishReason":"STOP","index":0}],
	  "modelVersion":"gemini-4-neon","responseId":"r1",
	  "usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":10,"thoughtsTokenCount":20,"cachedContentTokenCount":40,"totalTokenCount":130}
	}`, string(out))

	u := extractGeminiUsage(out)
	require.Equal(t, 60, u.InputTokens)
	require.Equal(t, 40, u.CacheReadInputTokens)
	require.Equal(t, 30, u.OutputTokens)
}

const llmapiStreamFixture = "data: {\"id\":\"s1\",\"model\":\"google-vertex/gemini-4-hydrogen\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":null,\"reasoning\":\"thinking\"},\"finish_reason\":null,\"index\":0}]}\n\n" +
	"data: {\"id\":\"s1\",\"model\":\"google-vertex/gemini-4-hydrogen\",\"choices\":[{\"delta\":{\"content\":\"Hello\"},\"finish_reason\":null,\"index\":0}]}\n\n" +
	"data: {\"id\":\"s1\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"t0\",\"type\":\"function\",\"function\":{\"name\":\"get_weather\",\"arguments\":\"{\\\"city\\\":\"},\"extra_content\":{\"google\":{\"thought_signature\":\"SIG\"}}}]},\"finish_reason\":null,\"index\":0}]}\n\n" +
	"data: {\"id\":\"s1\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"Beijing\\\"}\"}}]},\"finish_reason\":null,\"index\":0}]}\n\n" +
	"data: {\"usage\":{\"prompt_tokens\":81,\"completion_tokens\":70,\"total_tokens\":151,\"reasoning_tokens\":30,\"completion_tokens_details\":{\"reasoning_tokens\":30}},\"id\":\"s1\",\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\",\"index\":0}]}\n\n" +
	"data: [DONE]\n\n"

func readGeminiSSEChunks(t *testing.T, r io.Reader) []map[string]any {
	t.Helper()
	all, err := io.ReadAll(r)
	require.NoError(t, err)
	var chunks []map[string]any
	for _, line := range strings.Split(string(all), "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &m))
		chunks = append(chunks, m)
	}
	return chunks
}

func TestOpenAIChatSSEToGemini(t *testing.T) {
	rc := newOpenAIChatToGeminiSSE(io.NopCloser(strings.NewReader(llmapiStreamFixture)), "gemini-4-hydrogen", true)
	chunks := readGeminiSSEChunks(t, rc)
	require.NoError(t, rc.Close())
	require.Len(t, chunks, 3)

	part := func(c map[string]any) map[string]any {
		return c["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)[0].(map[string]any)
	}
	require.Equal(t, map[string]any{"text": "thinking", "thought": true}, part(chunks[0]))
	require.Equal(t, map[string]any{"text": "Hello"}, part(chunks[1]))
	require.Equal(t, "gemini-4-hydrogen", chunks[1]["modelVersion"])
	require.Equal(t, "s1", chunks[1]["responseId"])

	final := chunks[2]
	cand := final["candidates"].([]any)[0].(map[string]any)
	require.Equal(t, "STOP", cand["finishReason"])
	fc := part(final)
	require.Equal(t, "SIG", fc["thoughtSignature"])
	require.Equal(t, map[string]any{"name": "get_weather", "args": map[string]any{"city": "Beijing"}}, fc["functionCall"])
	usage := final["usageMetadata"].(map[string]any)
	require.Equal(t, float64(81), usage["promptTokenCount"])
	require.Equal(t, float64(40), usage["candidatesTokenCount"])
	require.Equal(t, float64(30), usage["thoughtsTokenCount"])
}

func TestConvertOpenAIChatCompletionToGemini_DropsThoughtsUnlessRequested(t *testing.T) {
	raw := `{"choices":[{"finish_reason":"stop","message":{"content":"ok","reasoning":"why"}}]}`
	out, err := convertOpenAIChatCompletionToGemini([]byte(raw), "m", false)
	require.NoError(t, err)
	require.NotContains(t, string(out), "why")
	require.True(t, geminiRequestIncludesThoughts([]byte(`{"generationConfig":{"thinkingConfig":{"includeThoughts":true}}}`)))
	require.False(t, geminiRequestIncludesThoughts([]byte(`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"low"}}}`)))
}

func TestOpenAIChatSSEToGemini_TruncatedStreamHasNoFakeFinish(t *testing.T) {
	src := "data: {\"id\":\"s1\",\"choices\":[{\"delta\":{\"content\":\"Hel\"},\"index\":0}]}\n\n"
	chunks := readGeminiSSEChunks(t, newOpenAIChatToGeminiSSE(io.NopCloser(strings.NewReader(src)), "m", false))
	require.Len(t, chunks, 1)
	_, has := chunks[0]["candidates"].([]any)[0].(map[string]any)["finishReason"]
	require.False(t, has)
}

func TestOpenAIErrorBodyToGemini(t *testing.T) {
	out := openAIErrorBodyToGemini(402, []byte(`{"error":{"message":"Insufficient credits","type":"insufficient_quota","code":"insufficient_quota"}}`))
	require.JSONEq(t, `{"error":{"code":402,"message":"Insufficient credits (insufficient_quota)","status":"PERMISSION_DENIED"}}`, string(out))
	out = openAIErrorBodyToGemini(503, []byte("upstream down"))
	require.JSONEq(t, `{"error":{"code":503,"message":"upstream down","status":"UNAVAILABLE"}}`, string(out))
}

func newOpenAIChatUpstreamService(status int, contentType, body string) (*GeminiMessagesCompatService, *geminiCompatHTTPUpstreamStub) {
	svc, stub := newGeminiSkippedWriteService(status, body)
	stub.response.Header.Set("Content-Type", contentType)
	stub.response.Header.Set("X-Request-Id", "llm-req-1")
	stub.response.Header.Set("X-Ratelimit-Limit-Requests", "30")
	return svc, stub
}

func requireOpenAIChatUpstreamRequest(t *testing.T, stub *geminiCompatHTTPUpstreamStub, wantModel string, wantStream bool) map[string]any {
	t.Helper()
	require.NotNil(t, stub.lastReq)
	require.Equal(t, "https://api.llmapi.example/v1/chat/completions", stub.lastReq.URL.String())
	require.Equal(t, "Bearer llm-test-key", stub.lastReq.Header.Get("Authorization"))
	require.Empty(t, stub.lastReq.Header.Get("x-goog-api-key"))
	sent, err := io.ReadAll(stub.lastReq.Body)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(sent, &got))
	require.Equal(t, wantModel, got["model"])
	if wantStream {
		require.Equal(t, true, got["stream"])
	}
	return got
}

func TestGeminiForwardNative_OpenAIChatUpstreamNonStream(t *testing.T) {
	svc, stub := newOpenAIChatUpstreamService(http.StatusOK, "application/json",
		`{"id":"r1","model":"google-vertex/gemini-4-neon","choices":[{"finish_reason":"stop","message":{"content":"pong"}}],"usage":{"prompt_tokens":37,"completion_tokens":19,"total_tokens":56,"completion_tokens_details":{"reasoning_tokens":17}}}`)
	c, rec := newGeminiNativeTestContext(t)

	res, err := svc.ForwardNative(context.Background(), c, openAIChatUpstreamAccount(), "gemini-4-neon", "generateContent", false,
		[]byte(`{"contents":[{"role":"user","parts":[{"text":"ping"}]}]}`))
	require.NoError(t, err)
	requireOpenAIChatUpstreamRequest(t, stub, "google-vertex/gemini-4-neon", false)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"text":"pong"`)
	require.Empty(t, rec.Header().Get("X-Ratelimit-Limit-Requests"), "上游网关自己的限流头不透给客户端")
	require.Equal(t, 37, res.Usage.InputTokens)
	require.Equal(t, 19, res.Usage.OutputTokens)
}

func TestGeminiForwardNative_OpenAIChatUpstreamStream(t *testing.T) {
	svc, stub := newOpenAIChatUpstreamService(http.StatusOK, "text/event-stream", llmapiStreamFixture)
	c, rec := newGeminiNativeTestContext(t)

	res, err := svc.ForwardNative(context.Background(), c, openAIChatUpstreamAccount(), "gemini-4-hydrogen", "streamGenerateContent", true,
		[]byte(`{"contents":[{"role":"user","parts":[{"text":"weather"}]}],"tools":[{"functionDeclarations":[{"name":"get_weather"}]}]}`))
	require.NoError(t, err)
	requireOpenAIChatUpstreamRequest(t, stub, "google-vertex/gemini-4-hydrogen", true)
	chunks := readGeminiSSEChunks(t, bytes.NewReader(rec.Body.Bytes()))
	require.Len(t, chunks, 2, "客户端没开 includeThoughts：思考摘要不下发")
	require.NotContains(t, rec.Body.String(), `"thought":true`)
	require.Contains(t, rec.Body.String(), `"thoughtSignature":"SIG"`)
	require.Equal(t, 81, res.Usage.InputTokens)
	require.Equal(t, 70, res.Usage.OutputTokens)
}

func TestGeminiForwardNative_OpenAIChatUpstream402FailsOver(t *testing.T) {
	svc, _ := newOpenAIChatUpstreamService(http.StatusPaymentRequired, "application/json",
		`{"error":{"message":"Insufficient credits","type":"insufficient_quota","code":"insufficient_quota"}}`)
	c, _ := newGeminiNativeTestContext(t)

	_, err := svc.ForwardNative(context.Background(), c, openAIChatUpstreamAccount(), "gemini-4-neon", "generateContent", false,
		[]byte(`{"contents":[{"role":"user","parts":[{"text":"ping"}]}]}`))
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
}

func TestGeminiForwardNative_OpenAIChatUpstreamCountTokensIsLocal(t *testing.T) {
	svc, stub := newOpenAIChatUpstreamService(http.StatusOK, "application/json", `{}`)
	c, rec := newGeminiNativeTestContext(t)

	_, err := svc.ForwardNative(context.Background(), c, openAIChatUpstreamAccount(), "gemini-4-neon", "countTokens", false,
		[]byte(`{"contents":[{"role":"user","parts":[{"text":"hello world"}]}]}`))
	require.NoError(t, err)
	require.Equal(t, 0, stub.calls)
	require.Contains(t, rec.Body.String(), "totalTokens")
}

func TestGeminiForwardAsChatCompletions_OpenAIChatUpstream(t *testing.T) {
	svc, stub := newOpenAIChatUpstreamService(http.StatusOK, "application/json",
		`{"id":"r1","model":"google-vertex/gemini-3.8-flash","choices":[{"finish_reason":"stop","message":{"content":"hi there"}}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`)
	c, rec := newGeminiEmptyTestContext("/v1/chat/completions")
	body := []byte(strings.Replace(geminiChatTestBody, "%s", "false", 1))

	_, err := svc.ForwardAsChatCompletions(context.Background(), c, openAIChatUpstreamAccount(), body)
	require.NoError(t, err)
	requireOpenAIChatUpstreamRequest(t, stub, "google-vertex/gemini-3.8-flash", false)
	require.Contains(t, rec.Body.String(), "hi there")
}

// 上游每帧一个并行调用：不带 index、或者 index 每帧从 0 重新数。以前按帧内位置归槽，
// 几个调用的参数被拼进同一个 functionCall（{...}{...}），解析失败变成 _raw_arguments。
func TestOpenAIChatSSEToGemini_ParallelToolCallsAcrossFrames(t *testing.T) {
	frame := func(tc string) string {
		return `data: {"id":"s1","choices":[{"delta":{"tool_calls":[` + tc + `]},"finish_reason":null,"index":0}]}` + "\n\n"
	}
	cases := map[string]string{
		"no index, with id": frame(`{"id":"a","function":{"name":"read_file","arguments":"{\"p\":\"a\"}"}}`) +
			frame(`{"id":"b","function":{"name":"read_file","arguments":"{\"p\":\"b\"}"}}`) +
			frame(`{"id":"c","function":{"name":"grep","arguments":"{\"q\":\"x\"}"}}`),
		"index resets to 0 each frame": frame(`{"index":0,"id":"a","function":{"name":"read_file","arguments":"{\"p\":\"a\"}"}}`) +
			frame(`{"index":0,"id":"b","function":{"name":"read_file","arguments":"{\"p\":\"b\"}"}}`) +
			frame(`{"index":0,"id":"c","function":{"name":"grep","arguments":"{\"q\":\"x\"}"}}`),
		"index 0 every frame, no id": frame(`{"index":0,"function":{"name":"read_file","arguments":"{\"p\":\"a\"}"}}`) +
			frame(`{"index":0,"function":{"name":"read_file","arguments":"{\"p\":\"b\"}"}}`) +
			frame(`{"index":0,"function":{"name":"grep","arguments":"{\"q\":\"x\"}"}}`),
		"index 0, name repeated on every fragment": frame(`{"index":0,"function":{"name":"read_file","arguments":"{\"p\":"}}`) +
			frame(`{"index":0,"function":{"name":"read_file","arguments":"\"a\"}"}}`) +
			frame(`{"index":1,"function":{"name":"read_file","arguments":"{\"p\":\"b\"}"}}`) +
			frame(`{"index":2,"function":{"name":"grep","arguments":"{\"q\":\"x\"}"}}`),
		"no index no id, name on every fragment": frame(`{"function":{"name":"read_file","arguments":"{\"p\":"}}`) +
			frame(`{"function":{"name":"read_file","arguments":"\"a\"}"}}`) +
			frame(`{"function":{"name":"read_file","arguments":"{\"p\":\"b\"}"}}`) +
			frame(`{"function":{"name":"grep","arguments":"{\"q\":\"x\"}"}}`),
		"no index no id, fragments": frame(`{"function":{"name":"read_file","arguments":"{\"p\":"}}`) +
			frame(`{"function":{"arguments":"\"a\"}"}}`) +
			frame(`{"function":{"name":"read_file","arguments":"{\"p\":\"b\"}"}}`) +
			frame(`{"function":{"name":"grep","arguments":"{\"q\":\"x\"}"}}`),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			body += `data: {"id":"s1","choices":[{"delta":{},"finish_reason":"tool_calls","index":0}]}` + "\n\ndata: [DONE]\n\n"
			chunks := readGeminiSSEChunks(t, newOpenAIChatToGeminiSSE(io.NopCloser(strings.NewReader(body)), "gemini-4-neon", false))
			last := chunks[len(chunks)-1]
			parts := last["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
			require.Len(t, parts, 3)
			want := []string{`{"name":"read_file","args":{"p":"a"}}`, `{"name":"read_file","args":{"p":"b"}}`, `{"name":"grep","args":{"q":"x"}}`}
			for i, p := range parts {
				b, _ := json.Marshal(p.(map[string]any)["functionCall"])
				require.JSONEq(t, want[i], string(b))
			}
		})
	}
}

// 无参工具（arguments 为空）后面紧跟同 index、不带 id 的另一个调用，也要分槽。
func TestOpenAIChatSSEToGemini_NoArgToolThenRepeatedIndex(t *testing.T) {
	frame := func(tc string) string {
		return `data: {"id":"s1","choices":[{"delta":{"tool_calls":[` + tc + `]},"finish_reason":null,"index":0}]}` + "\n\n"
	}
	body := frame(`{"index":0,"function":{"name":"now","arguments":""}}`) +
		frame(`{"index":0,"function":{"name":"read_file","arguments":"{\"p\":\"b\"}"}}`) +
		`data: {"id":"s1","choices":[{"delta":{},"finish_reason":"tool_calls","index":0}]}` + "\n\ndata: [DONE]\n\n"
	chunks := readGeminiSSEChunks(t, newOpenAIChatToGeminiSSE(io.NopCloser(strings.NewReader(body)), "gemini-4-neon", false))
	parts := chunks[len(chunks)-1]["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	require.Len(t, parts, 2)
	b0, _ := json.Marshal(parts[0].(map[string]any)["functionCall"])
	b1, _ := json.Marshal(parts[1].(map[string]any)["functionCall"])
	require.JSONEq(t, `{"name":"now","args":{}}`, string(b0))
	require.JSONEq(t, `{"name":"read_file","args":{"p":"b"}}`, string(b1))
}

// 标准流第一帧带 id、arguments 为空，后续分片不带 id 但重复 name：仍是同一个调用，不能多出一个无参调用。
func TestOpenAIChatSSEToGemini_IDFirstFrameEmptyArgsThenNameRepeatingFragments(t *testing.T) {
	frame := func(tc string) string {
		return `data: {"id":"s1","choices":[{"delta":{"tool_calls":[` + tc + `]},"finish_reason":null,"index":0}]}` + "\n\n"
	}
	for name, body := range map[string]string{
		"with index": frame(`{"index":0,"id":"call_1","function":{"name":"read_file","arguments":""}}`) +
			frame(`{"index":0,"function":{"name":"read_file","arguments":"{\"p\":"}}`) +
			frame(`{"index":0,"function":{"name":"read_file","arguments":"\"a\"}"}}`),
		"no index": frame(`{"id":"call_1","function":{"name":"read_file","arguments":""}}`) +
			frame(`{"function":{"name":"read_file","arguments":"{\"p\":"}}`) +
			frame(`{"function":{"name":"read_file","arguments":"\"a\"}"}}`),
	} {
		t.Run(name, func(t *testing.T) {
			body += `data: {"id":"s1","choices":[{"delta":{},"finish_reason":"tool_calls","index":0}]}` + "\n\ndata: [DONE]\n\n"
			chunks := readGeminiSSEChunks(t, newOpenAIChatToGeminiSSE(io.NopCloser(strings.NewReader(body)), "gemini-4-neon", false))
			parts := chunks[len(chunks)-1]["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
			require.Len(t, parts, 1)
			b, _ := json.Marshal(parts[0].(map[string]any)["functionCall"])
			require.JSONEq(t, `{"name":"read_file","args":{"p":"a"}}`, string(b))
		})
	}
}

// 不给 id 的流：第一帧参数为空、之后每个分片都重复 name，仍是一个调用（不能多出一个无参调用）；
// 空参数之后来的是另一个名字，才算新调用（前一个是无参工具）。
func TestOpenAIChatSSEToGemini_IDLessEmptyFirstArgsByName(t *testing.T) {
	frame := func(tc string) string {
		return `data: {"id":"s1","choices":[{"delta":{"tool_calls":[` + tc + `]},"finish_reason":null,"index":0}]}` + "\n\n"
	}
	cases := []struct {
		name string
		body string
		want []string
	}{
		{"index, same name continues", frame(`{"index":0,"function":{"name":"read_file","arguments":""}}`) +
			frame(`{"index":0,"function":{"name":"read_file","arguments":"{\"p\":\"a\"}"}}`),
			[]string{`{"name":"read_file","args":{"p":"a"}}`}},
		{"no index, same name continues", frame(`{"function":{"name":"read_file","arguments":""}}`) +
			frame(`{"function":{"name":"read_file","arguments":"{\"p\":"}}`) +
			frame(`{"function":{"name":"read_file","arguments":"\"a\"}"}}`),
			[]string{`{"name":"read_file","args":{"p":"a"}}`}},
		{"no index, other name after no-arg tool", frame(`{"function":{"name":"now","arguments":""}}`) +
			frame(`{"function":{"name":"read_file","arguments":"{\"p\":\"a\"}"}}`),
			[]string{`{"name":"now","args":{}}`, `{"name":"read_file","args":{"p":"a"}}`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := c.body + `data: {"id":"s1","choices":[{"delta":{},"finish_reason":"tool_calls","index":0}]}` + "\n\ndata: [DONE]\n\n"
			chunks := readGeminiSSEChunks(t, newOpenAIChatToGeminiSSE(io.NopCloser(strings.NewReader(body)), "gemini-4-neon", false))
			parts := chunks[len(chunks)-1]["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
			require.Len(t, parts, len(c.want))
			for i, w := range c.want {
				b, _ := json.Marshal(parts[i].(map[string]any)["functionCall"])
				require.JSONEq(t, w, string(b))
			}
		})
	}
}
