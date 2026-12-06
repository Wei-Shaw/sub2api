package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func directConvert(t *testing.T, body string) gjson.Result {
	t.Helper()
	var req apicompat.ChatCompletionsRequest
	require.NoError(t, json.Unmarshal([]byte(body), &req))
	stripChatReasoningReplayForGemini(&req)
	out, err := convertChatCompletionsToGeminiGenerateContent(&req)
	require.NoError(t, err)
	return gjson.ParseBytes(out)
}

// 旧链路：chat → Responses → Claude → Gemini（ForwardAsChatCompletions 关闭直转时的做法）。
func pivotConvert(t *testing.T, body string) gjson.Result {
	t.Helper()
	var req apicompat.ChatCompletionsRequest
	require.NoError(t, json.Unmarshal([]byte(body), &req))
	stripChatReasoningReplayForGemini(&req)
	rr, err := apicompat.ChatCompletionsToResponses(&req)
	require.NoError(t, err)
	ar, err := apicompat.ResponsesToAnthropicRequest(rr)
	require.NoError(t, err)
	cb, err := json.Marshal(ar)
	require.NoError(t, err)
	out, err := convertClaudeMessagesToGeminiGenerateContent(cb)
	require.NoError(t, err)
	return gjson.ParseBytes(out)
}

func roles(g gjson.Result) []string {
	var out []string
	for _, c := range g.Get("contents").Array() {
		out = append(out, c.Get("role").String())
	}
	return out
}

// 连续的 user 消息各自一个 content（旧链路会合成一个越来越长的 turn，Gemini 缓存因此不命中）。
func TestGeminiDirect_ConsecutiveUserMessagesStaySeparate(t *testing.T) {
	g := directConvert(t, `{"model":"m","messages":[
		{"role":"system","content":"watch logs"},
		{"role":"user","content":"event 1"},{"role":"user","content":"event 2"},{"role":"user","content":"event 3"}]}`)
	require.Equal(t, "watch logs", g.Get("systemInstruction.parts.0.text").String())
	require.Equal(t, []string{"user", "user", "user"}, roles(g))
	require.Equal(t, "event 2", g.Get("contents.1.parts.0.text").String())

	old := pivotConvert(t, `{"model":"m","messages":[
		{"role":"system","content":"watch logs"},
		{"role":"user","content":"event 1"},{"role":"user","content":"event 2"},{"role":"user","content":"event 3"}]}`)
	require.Len(t, old.Get("contents").Array(), 1, "旧链路把三条 user 合成一个 content（本测试记录这个缺陷）")
}

// 只有开头的 system/developer 进 systemInstruction，中途的留在原位。
func TestGeminiDirect_MidConversationSystemStaysInPlace(t *testing.T) {
	g := directConvert(t, `{"model":"m","messages":[
		{"role":"system","content":"base"},{"role":"developer","content":"rules"},
		{"role":"user","content":"hi"},{"role":"assistant","content":"hello"},
		{"role":"developer","content":"mode changed"},{"role":"user","content":"next"}]}`)
	require.Equal(t, "base\n\nrules", g.Get("systemInstruction.parts.0.text").String())
	require.Equal(t, []string{"user", "model", "user", "user"}, roles(g))
	require.Equal(t, "mode changed", g.Get("contents.2.parts.0.text").String())
}

// 前缀不变量：对话只在末尾追加时，上一轮转出的 systemInstruction、tools 不变，contents 是下一轮的前缀。
func TestGeminiDirect_PrefixStableAsConversationGrows(t *testing.T) {
	turns := []string{
		`{"role":"system","content":"sys"}`,
		`{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}`,
		`{"role":"assistant","content":"calling","tool_calls":[{"id":"c1","type":"function","function":{"name":"read","arguments":"{\"p\":1}"}},{"id":"c2","type":"function","function":{"name":"grep","arguments":"{}"}}]}`,
		`{"role":"tool","tool_call_id":"c1","content":"file body"}`,
		`{"role":"tool","tool_call_id":"c2","content":[{"type":"text","text":"shot"},{"type":"image_url","image_url":{"url":"data:image/png;base64,BBBB"}}]}`,
		`{"role":"user","content":"nudge"}`,
		`{"role":"developer","content":"env changed"}`,
		`{"role":"user","content":"event A"}`,
		`{"role":"user","content":"event B"}`,
		`{"role":"assistant","content":"done"}`,
		`{"role":"user","content":"again"}`,
	}
	tools := `[{"type":"function","function":{"name":"read","parameters":{"type":"object","properties":{"p":{"type":"integer"}}}}},{"type":"function","function":{"name":"grep"}}]`
	var prev gjson.Result
	for n := 2; n <= len(turns); n++ {
		// 调用和结果要成对出现，停在调用之后、结果之前的那一轮没有意义（调用会被当成未答复丢掉）。
		if n == 3 || n == 4 {
			continue
		}
		body := `{"model":"m","tools":` + tools + `,"messages":[` + strings.Join(turns[:n], ",") + `]}`
		cur := directConvert(t, body)
		if prev.Exists() {
			require.Equal(t, prev.Get("systemInstruction").Raw, cur.Get("systemInstruction").Raw, "turn %d", n)
			require.Equal(t, prev.Get("tools").Raw, cur.Get("tools").Raw, "turn %d", n)
			pc, cc := prev.Get("contents").Array(), cur.Get("contents").Array()
			require.LessOrEqual(t, len(pc), len(cc), "turn %d", n)
			for i := range pc {
				require.Equal(t, pc[i].Raw, cc[i].Raw, "turn %d content %d", n, i)
			}
		}
		prev = cur
	}
}

func TestGeminiDirect_ToolPairing(t *testing.T) {
	g := directConvert(t, `{"model":"m","messages":[
		{"role":"user","content":"go"},
		{"role":"assistant","content":null,"tool_calls":[
			{"id":"a","type":"function","function":{"name":"one","arguments":"{\"x\":1}"}},
			{"id":"b","type":"function","function":{"name":"two","arguments":"not json"}},
			{"id":"unanswered","type":"function","function":{"name":"three","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"b","content":""},
		{"role":"tool","tool_call_id":"a","content":[{"type":"text","text":"img"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QQ=="}}]},
		{"role":"tool","tool_call_id":"orphan","content":"lost"},
		{"role":"user","content":"thanks"}]}`)
	require.Equal(t, []string{"user", "model", "user", "user"}, roles(g))
	calls := g.Get("contents.1.parts").Array()
	require.Len(t, calls, 2, "没有结果的调用被丢掉")
	require.Equal(t, "one", calls[0].Get("functionCall.name").String())
	require.Equal(t, int64(1), calls[0].Get("functionCall.args.x").Int())
	require.Equal(t, "{}", calls[1].Get("functionCall.args").Raw)
	require.Equal(t, geminiDummyThoughtSignature, calls[0].Get("thoughtSignature").String())
	res := g.Get("contents.2.parts").Array()
	require.Len(t, res, 3)
	require.Equal(t, "one", res[0].Get("functionResponse.name").String(), "按调用顺序排")
	require.Equal(t, "img", res[0].Get("functionResponse.response.content").String())
	require.Equal(t, "(empty)", res[1].Get("functionResponse.response.content").String())
	require.Equal(t, "image/png", res[2].Get("inlineData.mimeType").String(), "工具结果里的图片保留")
	require.NotContains(t, g.Raw, "lost")
}

// requireFunctionCallTurnsFollowUser 是 Gemini 的约束：带 functionCall 的 model turn 必须紧跟 user
// （含 functionResponse）turn，否则上游 400。
func requireFunctionCallTurnsFollowUser(t *testing.T, g gjson.Result) {
	t.Helper()
	contents := g.Get("contents").Array()
	for i, c := range contents {
		if c.Get("role").String() != "model" || !strings.Contains(c.Get("parts").Raw, `"functionCall"`) {
			continue
		}
		require.Greater(t, i, 0, "functionCall turn 不能在最前面")
		require.Equal(t, "user", contents[i-1].Get("role").String(), "contents[%d] 的 functionCall turn 前面不是 user", i)
	}
}

// 有的客户端把一次回复拆成几条 assistant：先正文、再 tool_calls。带调用的 turn 跟在 model turn 后面会被
// Gemini 400，所以只在这条带调用时把紧挨在前面的 model turn 并进来；不带调用的连续 assistant 照原样分开。
func TestGeminiDirect_ConsecutiveAssistantMergeOnlyForToolCalls(t *testing.T) {
	g := directConvert(t, `{"model":"m","messages":[
		{"role":"system","content":"sys"},
		{"role":"user","content":"go"},
		{"role":"assistant","content":"thinking"},
		{"role":"assistant","content":"let me check"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"one","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"a","content":"r1"},
		{"role":"assistant","content":"found it"},
		{"role":"assistant","content":"calling again","tool_calls":[{"id":"b","type":"function","function":{"name":"two","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"b","content":"r2"},
		{"role":"assistant","content":"done"},
		{"role":"assistant","content":"anything else?"},
		{"role":"user","content":"next"},
		{"role":"user","content":"and more"}]}`)
	require.Equal(t, []string{"user", "model", "user", "model", "user", "model", "model", "user", "user"}, roles(g))
	first := g.Get("contents.1.parts").Array()
	require.Len(t, first, 3, "调用前面两条纯文字一起并进来")
	require.Equal(t, "thinking", first[0].Get("text").String())
	require.Equal(t, "let me check", first[1].Get("text").String())
	require.Equal(t, "one", first[2].Get("functionCall.name").String())
	second := g.Get("contents.3.parts").Array()
	require.Len(t, second, 3)
	require.Equal(t, "found it", second[0].Get("text").String())
	require.Equal(t, "calling again", second[1].Get("text").String())
	require.Equal(t, "two", second[2].Get("functionCall.name").String())
	require.Equal(t, "done", g.Get("contents.5.parts.0.text").String(), "不带调用的连续 assistant 不合并")
	require.Equal(t, "anything else?", g.Get("contents.6.parts.0.text").String())
	require.Equal(t, "and more", g.Get("contents.8.parts.0.text").String(), "连续 user 仍然分开")
	requireFunctionCallTurnsFollowUser(t, g)
}

// 调用没有结果时不输出 functionCall，也就不需要合并。
func TestGeminiDirect_UnansweredCallDoesNotMerge(t *testing.T) {
	g := directConvert(t, `{"model":"m","messages":[
		{"role":"user","content":"go"},
		{"role":"assistant","content":"a"},
		{"role":"assistant","content":"b","tool_calls":[{"id":"x","type":"function","function":{"name":"one","arguments":"{}"}}]},
		{"role":"user","content":"stop"}]}`)
	require.Equal(t, []string{"user", "model", "model", "user"}, roles(g))
	require.NotContains(t, g.Raw, "functionCall")
}

func TestGeminiDirect_GenerationConfig(t *testing.T) {
	g := directConvert(t, `{"model":"m","messages":[{"role":"user","content":"x"}]}`)
	require.False(t, g.Get("generationConfig").Exists(), "没给的参数一个都不写，不再默认 8192")

	g = directConvert(t, `{"model":"m","max_tokens":10,"temperature":0.2,"top_p":0.9,"stop":"END","messages":[{"role":"user","content":"x"}]}`)
	require.Equal(t, int64(128), g.Get("generationConfig.maxOutputTokens").Int())
	require.Equal(t, 0.2, g.Get("generationConfig.temperature").Float())
	require.Equal(t, 0.9, g.Get("generationConfig.topP").Float())
	require.Equal(t, `["END"]`, g.Get("generationConfig.stopSequences").Raw)

	g = directConvert(t, `{"model":"m","max_tokens":100,"max_completion_tokens":5000,"stop":["a","","b"],"messages":[{"role":"user","content":"x"}]}`)
	require.Equal(t, int64(5000), g.Get("generationConfig.maxOutputTokens").Int())
	require.Equal(t, `["a","b"]`, g.Get("generationConfig.stopSequences").Raw)
}

func TestGeminiDirect_ToolsAndMedia(t *testing.T) {
	g := directConvert(t, `{"model":"m",
		"tools":[{"type":"function","function":{"name":"web_search","description":"client side","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}},
			{"type":"web_search"},{"type":"code_execution"},{"type":"function","function":{"name":"noparams"}}],
		"functions":[{"name":"legacy","parameters":{"type":"object","properties":{}}}],
		"messages":[{"role":"user","content":[
			{"type":"text","text":"see"},{"type":"text","text":"  "},
			{"type":"image_url","image_url":{"url":"https://example.com/a.jpg"}},
			{"type":"file","file":{"filename":"x.pdf","file_data":"data:application/pdf;base64,JVBERi0="}},
			{"type":"file","file":{"file_id":"file_1"}},
			{"type":"file","file":{"filename":"x.docx","file_data":"data:application/vnd.openxmlformats-officedocument.wordprocessingml.document;base64,UEsD"}}]}]}`)
	decls := g.Get("tools.0.functionDeclarations").Array()
	require.Len(t, decls, 3)
	require.Equal(t, "web_search", decls[0].Get("name").String(), "叫 web_search 的函数仍是客户端函数")
	require.Equal(t, "OBJECT", decls[1].Get("parameters.type").String(), "没给 schema 的函数补空 object（cleanToolSchema 转大写）")
	require.Equal(t, "legacy", decls[2].Get("name").String())
	require.True(t, g.Get("tools.1.googleSearch").Exists())
	parts := g.Get("contents.0.parts").Array()
	require.Len(t, parts, 3, "纯空白文本、只有 file_id 的文件、Gemini 不支持的 docx 都被跳过")
	require.Equal(t, "https://example.com/a.jpg", parts[1].Get("fileData.fileUri").String())
	require.Equal(t, "application/pdf", parts[2].Get("inlineData.mimeType").String())
}

func TestGeminiDirect_LegacyFunctionCall(t *testing.T) {
	g := directConvert(t, `{"model":"m","messages":[
		{"role":"user","content":"go"},
		{"role":"assistant","content":null,"function_call":{"name":"lookup","arguments":"{\"k\":\"v\"}"}},
		{"role":"function","name":"lookup","content":"found"}]}`)
	require.Equal(t, []string{"user", "model", "user"}, roles(g))
	require.Equal(t, "lookup", g.Get("contents.1.parts.0.functionCall.name").String())
	require.Equal(t, "found", g.Get("contents.2.parts.0.functionResponse.response.content").String())
}

// 普通的交替对话（没有连续同角色、没有中途 system、带了 max_tokens）：直转和旧链路逐字节相同，
// 灰度时除了要修的那几处不会冒出别的差异。
func TestGeminiDirect_MatchesPivotOnOrdinaryConversations(t *testing.T) {
	bodies := []string{
		`{"model":"m","max_tokens":4096,"temperature":0.7,"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"},{"role":"assistant","content":"hello"},{"role":"user","content":"bye"}]}`,
		`{"model":"m","max_tokens":4096,"tools":[{"type":"function","function":{"name":"read","description":"r","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],
			"messages":[{"role":"system","content":"agent"},{"role":"user","content":"open a"},
			{"role":"assistant","content":"ok","tool_calls":[{"id":"c1","type":"function","function":{"name":"read","arguments":"{\"path\":\"a\"}"}}]},
			{"role":"tool","tool_call_id":"c1","content":"A"},{"role":"assistant","content":"A it is"},{"role":"user","content":"thanks"}]}`,
		`{"model":"m","max_tokens":2048,"messages":[{"role":"user","content":[{"type":"text","text":"what"},{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,/9j/"}}]}]}`,
		`{"model":"m","max_tokens":2048,"messages":[{"role":"user","content":"q"},{"role":"assistant","content":"a","reasoning_content":"secret thoughts"},{"role":"user","content":"q2"}]}`,
	}
	for i, b := range bodies {
		d, p := directConvert(t, b), pivotConvert(t, b)
		require.JSONEq(t, p.Get("contents").Raw, d.Get("contents").Raw, "body %d contents", i)
		require.Equal(t, p.Get("systemInstruction").Raw, d.Get("systemInstruction").Raw, "body %d system", i)
		require.Equal(t, p.Get("tools").Raw, d.Get("tools").Raw, "body %d tools", i)
		require.JSONEq(t, p.Get("generationConfig").Raw, d.Get("generationConfig").Raw, "body %d generationConfig", i)
	}
}

func TestGeminiForwardAsChatCompletions_DirectConversionGate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := `{"model":"gemini-4-neon","stop":["END"],"response_format":{"type":"json_object"},"messages":[{"role":"system","content":"s"},{"role":"user","content":"e1"},{"role":"user","content":"e2"}]}`
	run := func(direct bool) gjson.Result {
		stub := &geminiCompatHTTPUpstreamStub{response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"{}"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`)),
		}}
		svc := &GeminiMessagesCompatService{httpUpstream: stub, cfg: &config.Config{}}
		creds := map[string]any{"api_key": "k"}
		if direct {
			creds["gemini_direct_chat_conversion"] = true
		}
		account := &Account{ID: 401, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: creds, Concurrency: 1}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(body)))
		_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(body))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		sent, err := io.ReadAll(stub.lastReq.Body)
		require.NoError(t, err)
		return gjson.ParseBytes(sent)
	}

	on := run(true)
	require.Len(t, on.Get("contents").Array(), 2)
	require.Equal(t, `["END"]`, on.Get("generationConfig.stopSequences").Raw)
	require.False(t, on.Get("generationConfig.maxOutputTokens").Exists())
	require.Equal(t, "application/json", on.Get("generationConfig.responseMimeType").String(), "转换后的补充步骤照常生效")

	off := run(false)
	require.Len(t, off.Get("contents").Array(), 1, "没开开关的号仍走旧链路")
	require.Equal(t, int64(8192), off.Get("generationConfig.maxOutputTokens").Int())
}

// 旧链路读出图尺寸的来源（Claude 请求体里的 generationConfig.imageConfig）根本不存在，chat 入口一直是空；
// 直转保持一样，避免计费口径变化。
func TestGeminiCompatSources_ImageInputSizeEmptyForChat(t *testing.T) {
	body := `{"model":"gemini-3-pro-image-preview","messages":[{"role":"user","content":"draw"}],"extra_body":{"google":{"image_config":{"image_size":"2K"}}}}`
	var req apicompat.ChatCompletionsRequest
	require.NoError(t, json.Unmarshal([]byte(body), &req))
	rr, err := apicompat.ChatCompletionsToResponses(&req)
	require.NoError(t, err)
	ar, err := apicompat.ResponsesToAnthropicRequest(rr)
	require.NoError(t, err)
	cb, err := json.Marshal(ar)
	require.NoError(t, err)
	svc := &GeminiMessagesCompatService{}
	require.Equal(t, "", (&claudeGeminiCompatSource{body: cb}).imageInputSize(svc))
	require.Equal(t, "", (&chatGeminiCompatSource{req: &req}).imageInputSize(svc))
}
