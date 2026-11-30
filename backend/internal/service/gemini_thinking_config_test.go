//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiThinkingIntentFromChatBody(t *testing.T) {
	cases := []struct {
		name string
		body string
		want geminiThinkingIntent
	}{
		{"none", `{"model":"gemini-3.8-flash"}`, geminiThinkingIntent{}},
		{"reasoning_effort low", `{"reasoning_effort":"low"}`, geminiThinkingIntent{Level: "low"}},
		{"reasoning_effort minimal", `{"reasoning_effort":"minimal"}`, geminiThinkingIntent{Level: "minimal"}},
		{"reasoning_effort xhigh", `{"reasoning_effort":"xhigh"}`, geminiThinkingIntent{Level: "high"}},
		{"reasoning_effort max", `{"reasoning_effort":"max"}`, geminiThinkingIntent{Level: "high"}},
		{"reasoning.effort", `{"reasoning":{"effort":"medium"}}`, geminiThinkingIntent{Level: "medium"}},
		{"unknown effort ignored", `{"reasoning_effort":"turbo"}`, geminiThinkingIntent{}},
		{"extra_body level", `{"extra_body":{"google":{"thinking_config":{"thinking_level":"low","include_thoughts":true}}}}`, geminiThinkingIntent{Level: "low"}},
		{"extra_body budget", `{"extra_body":{"google":{"thinking_config":{"thinking_budget":4096}}}}`, geminiThinkingIntent{Budget: intPtr(4096)}},
		{"reasoning_effort wins over extra_body", `{"reasoning_effort":"high","extra_body":{"google":{"thinking_config":{"thinking_level":"low"}}}}`, geminiThinkingIntent{Level: "high"}},
		{"invalid json", `{`, geminiThinkingIntent{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, geminiThinkingIntentFromChatBody([]byte(tc.body)))
		})
	}
}

func TestGeminiThinkingIntentFromClaudeBody(t *testing.T) {
	cases := []struct {
		name string
		body string
		want geminiThinkingIntent
	}{
		{"none", `{"model":"gemini-3.8-flash"}`, geminiThinkingIntent{}},
		{"output_config effort", `{"output_config":{"effort":"low"}}`, geminiThinkingIntent{Level: "low"}},
		{"output_config max", `{"output_config":{"effort":"max"},"thinking":{"type":"enabled","budget_tokens":32768}}`, geminiThinkingIntent{Level: "high"}},
		{"thinking disabled", `{"thinking":{"type":"disabled"}}`, geminiThinkingIntent{Level: "minimal"}},
		{"thinking budget", `{"thinking":{"type":"enabled","budget_tokens":1024}}`, geminiThinkingIntent{Budget: intPtr(1024)}},
		{"thinking adaptive without budget", `{"thinking":{"type":"adaptive"}}`, geminiThinkingIntent{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, geminiThinkingIntentFromClaudeBody([]byte(tc.body)))
		})
	}
}

func TestGeminiThinkingConfigFor(t *testing.T) {
	require.Nil(t, geminiThinkingConfigFor("gemini-3.8-flash", geminiThinkingIntent{}))
	require.Equal(t, map[string]any{"thinkingLevel": "minimal"}, geminiThinkingConfigFor("gemini-3.8-flash", geminiThinkingIntent{Level: "minimal"}))
	require.Equal(t, map[string]any{"thinkingLevel": "low"}, geminiThinkingConfigFor("gemini-4-neon", geminiThinkingIntent{Level: "low"}))
	require.Equal(t, map[string]any{"thinkingLevel": "high"}, geminiThinkingConfigFor("gemini-flash-latest", geminiThinkingIntent{Level: "high"}))
	// Pro 不能 minimal
	require.Equal(t, map[string]any{"thinkingLevel": "low"}, geminiThinkingConfigFor("gemini-3.1-pro-preview", geminiThinkingIntent{Level: "minimal"}))
	// 只给预算：3.x 按区间换档
	require.Equal(t, map[string]any{"thinkingLevel": "low"}, geminiThinkingConfigFor("gemini-3.8-flash", geminiThinkingIntent{Budget: intPtr(1024)}))
	require.Equal(t, map[string]any{"thinkingLevel": "medium"}, geminiThinkingConfigFor("gemini-3.8-flash", geminiThinkingIntent{Budget: intPtr(8000)}))
	require.Equal(t, map[string]any{"thinkingLevel": "high"}, geminiThinkingConfigFor("gemini-3.8-flash", geminiThinkingIntent{Budget: intPtr(30000)}))
	require.Equal(t, map[string]any{"thinkingLevel": "minimal"}, geminiThinkingConfigFor("gemini-3.8-flash", geminiThinkingIntent{Budget: intPtr(0)}))
	require.Nil(t, geminiThinkingConfigFor("gemini-3.8-flash", geminiThinkingIntent{Budget: intPtr(-1)}))
	// 2.x 用预算
	require.Equal(t, map[string]any{"thinkingBudget": 1024}, geminiThinkingConfigFor("gemini-2.5-flash", geminiThinkingIntent{Level: "low"}))
	require.Equal(t, map[string]any{"thinkingBudget": 4096}, geminiThinkingConfigFor("gemini-2.5-pro", geminiThinkingIntent{Budget: intPtr(4096)}))
	require.Equal(t, map[string]any{"thinkingBudget": 24576}, geminiThinkingConfigFor("models/gemini-2.5-flash", geminiThinkingIntent{Level: "high"}))
	// 关思考：2.5 Flash 发 0，2.5 Pro 不能关发 128；和直接给预算 0 一致
	require.Equal(t, map[string]any{"thinkingBudget": 0}, geminiThinkingConfigFor("gemini-2.5-flash", geminiThinkingIntent{Level: "minimal"}))
	require.Equal(t, map[string]any{"thinkingBudget": 0}, geminiThinkingConfigFor("gemini-2.5-flash", geminiThinkingIntent{Budget: intPtr(0)}))
	require.Equal(t, map[string]any{"thinkingBudget": 0}, geminiThinkingConfigFor("gemini-2.5-flash-lite", geminiThinkingIntent{Level: "minimal"}))
	require.Equal(t, map[string]any{"thinkingBudget": 128}, geminiThinkingConfigFor("gemini-2.5-pro", geminiThinkingIntent{Level: "minimal"}))
	// 1.x / 2.0 不支持思考：不加 thinkingConfig
	require.Nil(t, geminiThinkingConfigFor("gemini-2.0-flash", geminiThinkingIntent{Level: "low"}))
	require.Nil(t, geminiThinkingConfigFor("gemini-2.0-flash-lite-001", geminiThinkingIntent{Level: "high"}))
	require.Nil(t, geminiThinkingConfigFor("gemini-2.0", geminiThinkingIntent{Level: "high"}))
	require.Nil(t, geminiThinkingConfigFor("gemini-1.5-pro", geminiThinkingIntent{Budget: intPtr(1024)}))
	require.Nil(t, geminiThinkingConfigFor("models/gemini-1.0-pro", geminiThinkingIntent{Level: "low"}))
	// 3.x 名字里带 2 的数字不受影响
	require.Equal(t, map[string]any{"thinkingLevel": "low"}, geminiThinkingConfigFor("gemini-3.2-flash", geminiThinkingIntent{Level: "low"}))
}

func TestApplyAndStripGeminiThinkingConfig(t *testing.T) {
	req := []byte(`{"contents":[],"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"includeThoughts":true,"thinkingBudget":99}}}`)
	out := applyGeminiThinkingConfig(req, map[string]any{"thinkingLevel": "low"})
	require.Equal(t, "low", gjson.GetBytes(out, "generationConfig.thinkingConfig.thinkingLevel").String())
	require.False(t, gjson.GetBytes(out, "generationConfig.thinkingConfig.thinkingBudget").Exists())
	require.True(t, gjson.GetBytes(out, "generationConfig.thinkingConfig.includeThoughts").Bool())
	require.Equal(t, int64(10), gjson.GetBytes(out, "generationConfig.maxOutputTokens").Int())

	// 没有 generationConfig 也能写
	bare := applyGeminiThinkingConfig([]byte(`{"contents":[]}`), map[string]any{"thinkingLevel": "high"})
	require.Equal(t, "high", gjson.GetBytes(bare, "generationConfig.thinkingConfig.thinkingLevel").String())

	// nil 原样返回
	require.Equal(t, req, applyGeminiThinkingConfig(req, nil))

	stripped := stripGeminiThinkingStrength(bare)
	require.False(t, gjson.GetBytes(stripped, "generationConfig.thinkingConfig").Exists())
	kept := stripGeminiThinkingStrength(out)
	require.False(t, gjson.GetBytes(kept, "generationConfig.thinkingConfig.thinkingLevel").Exists())
	require.True(t, gjson.GetBytes(kept, "generationConfig.thinkingConfig.includeThoughts").Bool())
}

func TestIsGeminiThinkingConfigUnsupportedError(t *testing.T) {
	for _, body := range []string{
		`{"error":{"code":400,"message":"Thinking level is unsupported: THINKING_LEVEL_MINIMAL","status":"INVALID_ARGUMENT"}}`,
		`{"error":{"message":"thinking level minimal is not supported for this model, please retry with other thinking level"}}`,
		`{"error":{"message":"Invalid JSON payload received. Unknown name \"thinkingLevel\" at 'generation_config.thinking_config': Cannot find field."}}`,
		`{"error":{"message":"The thinking budget 99999 is invalid. Please choose a value between 128 and 32768."}}`,
		`{"error":{"message":"该模型不支持关闭思考"}}`,
	} {
		require.True(t, isGeminiThinkingConfigUnsupportedError([]byte(body)), body)
	}
	for _, body := range []string{
		``,
		`{"error":{"message":"Request contains an invalid argument."}}`,
		`{"error":{"message":"Cannot fetch content from the provided URL"}}`,
		`{"error":{"message":"Thought signature is not valid"}}`,
	} {
		require.False(t, isGeminiThinkingConfigUnsupportedError([]byte(body)), body)
	}
}

func TestGeminiThinkingPassthroughEnabled(t *testing.T) {
	require.True(t, geminiThinkingPassthroughEnabled(nil))
	require.True(t, geminiThinkingPassthroughEnabled(&Account{Credentials: map[string]any{}}))
	require.False(t, geminiThinkingPassthroughEnabled(&Account{Credentials: map[string]any{"gemini_thinking_passthrough": false}}))
	require.False(t, geminiThinkingPassthroughEnabled(&Account{Credentials: map[string]any{"gemini_thinking_passthrough": "false"}}))
	require.True(t, geminiThinkingPassthroughEnabled(&Account{Credentials: map[string]any{"gemini_thinking_passthrough": true}}))
}

// ---------------------------------------------------------------------------
// 端到端：chat / messages 入口真的把思考强度带到发给上游的 Gemini 请求里。
// ---------------------------------------------------------------------------

const geminiThinkingTestOKBody = `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`

// geminiSequenceHTTPUpstreamStub 依次返回预设响应，并留下每次发出的请求体。
type geminiSequenceHTTPUpstreamStub struct {
	statuses []int
	bodies   []string
	sent     [][]byte
}

func (s *geminiSequenceHTTPUpstreamStub) Do(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
	var sent []byte
	if req != nil && req.Body != nil {
		sent, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	i := len(s.sent)
	s.sent = append(s.sent, sent)
	if i >= len(s.statuses) {
		i = len(s.statuses) - 1
	}
	return &http.Response{
		StatusCode: s.statuses[i],
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(s.bodies[i])),
	}, nil
}

func (s *geminiSequenceHTTPUpstreamStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, accountConcurrency)
}

func newGeminiThinkingTestService(stub *geminiSequenceHTTPUpstreamStub) *GeminiMessagesCompatService {
	return &GeminiMessagesCompatService{
		httpUpstream:     stub,
		cfg:              &config.Config{},
		rateLimitService: NewRateLimitService(&errorPolicyRepoStub{}, nil, &config.Config{}, nil, nil),
	}
}

func geminiThinkingTestContext(path string, body []byte) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	return c
}

func TestGeminiForwardAsChatCompletions_SendsReasoningEffortAsThinkingLevel(t *testing.T) {
	stub := &geminiSequenceHTTPUpstreamStub{statuses: []int{200}, bodies: []string{geminiThinkingTestOKBody}}
	svc := newGeminiThinkingTestService(stub)
	body := []byte(`{"model":"gemini-3.8-flash","reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`)

	_, err := svc.ForwardAsChatCompletions(context.Background(), geminiThinkingTestContext("/v1/chat/completions", body), geminiPoolModeAPIKeyAccount(), body)
	require.NoError(t, err)
	require.Len(t, stub.sent, 1)
	require.Equal(t, "low", gjson.GetBytes(stub.sent[0], "generationConfig.thinkingConfig.thinkingLevel").String())
}

func TestGeminiForwardAsChatCompletions_NoEffortLeavesModelDefault(t *testing.T) {
	stub := &geminiSequenceHTTPUpstreamStub{statuses: []int{200}, bodies: []string{geminiThinkingTestOKBody}}
	svc := newGeminiThinkingTestService(stub)
	body := []byte(`{"model":"gemini-3.8-flash","messages":[{"role":"user","content":"hi"}]}`)

	_, err := svc.ForwardAsChatCompletions(context.Background(), geminiThinkingTestContext("/v1/chat/completions", body), geminiPoolModeAPIKeyAccount(), body)
	require.NoError(t, err)
	require.Len(t, stub.sent, 1)
	require.False(t, gjson.GetBytes(stub.sent[0], "generationConfig.thinkingConfig").Exists())
}

func TestGeminiForwardAsChatCompletions_RetriesWithoutUnsupportedThinkingLevel(t *testing.T) {
	stub := &geminiSequenceHTTPUpstreamStub{
		statuses: []int{400, 200},
		bodies: []string{
			`{"error":{"code":400,"message":"Thinking level is unsupported: THINKING_LEVEL_MINIMAL","status":"INVALID_ARGUMENT"}}`,
			geminiThinkingTestOKBody,
		},
	}
	svc := newGeminiThinkingTestService(stub)
	body := []byte(`{"model":"gemini-3.8-flash","reasoning_effort":"minimal","messages":[{"role":"user","content":"hi"}]}`)

	_, err := svc.ForwardAsChatCompletions(context.Background(), geminiThinkingTestContext("/v1/chat/completions", body), geminiPoolModeAPIKeyAccount(), body)
	require.NoError(t, err)
	require.Len(t, stub.sent, 2)
	require.Equal(t, "minimal", gjson.GetBytes(stub.sent[0], "generationConfig.thinkingConfig.thinkingLevel").String())
	// minimal 被拒先降成 low，不直接去掉（去掉会按模型默认重度思考）
	require.Equal(t, "low", gjson.GetBytes(stub.sent[1], "generationConfig.thinkingConfig.thinkingLevel").String())
}

func TestGeminiForwardAsChatCompletions_MinimalThenLowRejectedDropsStrength(t *testing.T) {
	rejectMinimal := `{"error":{"code":400,"message":"Thinking level is unsupported: THINKING_LEVEL_MINIMAL","status":"INVALID_ARGUMENT"}}`
	rejectLow := `{"error":{"code":400,"message":"Thinking level is unsupported: THINKING_LEVEL_LOW","status":"INVALID_ARGUMENT"}}`
	stub := &geminiSequenceHTTPUpstreamStub{statuses: []int{400, 400, 200}, bodies: []string{rejectMinimal, rejectLow, geminiThinkingTestOKBody}}
	svc := newGeminiThinkingTestService(stub)
	body := []byte(`{"model":"gemini-4-neon","reasoning_effort":"minimal","messages":[{"role":"user","content":"hi"}]}`)

	_, err := svc.ForwardAsChatCompletions(context.Background(), geminiThinkingTestContext("/v1/chat/completions", body), geminiPoolModeAPIKeyAccount(), body)
	require.NoError(t, err)
	require.Len(t, stub.sent, 3)
	require.Equal(t, "minimal", gjson.GetBytes(stub.sent[0], "generationConfig.thinkingConfig.thinkingLevel").String())
	require.Equal(t, "low", gjson.GetBytes(stub.sent[1], "generationConfig.thinkingConfig.thinkingLevel").String())
	require.False(t, gjson.GetBytes(stub.sent[2], "generationConfig.thinkingConfig").Exists())
}

func TestGeminiForwardMessages_DisabledThinkingFallsBackToLow(t *testing.T) {
	stub := &geminiSequenceHTTPUpstreamStub{
		statuses: []int{400, 200},
		bodies:   []string{`{"error":{"message":"thinking level minimal is not supported for this model, please retry with other thinking level"}}`, geminiThinkingTestOKBody},
	}
	svc := newGeminiThinkingTestService(stub)
	body := []byte(`{"model":"gemini-4-neon","max_tokens":100,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"hi"}]}`)

	_, err := svc.Forward(context.Background(), geminiThinkingTestContext("/v1/messages", body), geminiPoolModeAPIKeyAccount(), body)
	require.NoError(t, err)
	require.Len(t, stub.sent, 2)
	require.Equal(t, "minimal", gjson.GetBytes(stub.sent[0], "generationConfig.thinkingConfig.thinkingLevel").String())
	require.Equal(t, "low", gjson.GetBytes(stub.sent[1], "generationConfig.thinkingConfig.thinkingLevel").String())
}

func TestNextGeminiThinkingFallback(t *testing.T) {
	require.Equal(t, map[string]any{"thinkingLevel": "low"}, nextGeminiThinkingFallback(map[string]any{"thinkingLevel": "minimal"}))
	require.Nil(t, nextGeminiThinkingFallback(map[string]any{"thinkingLevel": "low"}))
	require.Nil(t, nextGeminiThinkingFallback(map[string]any{"thinkingLevel": "high"}))
	require.Nil(t, nextGeminiThinkingFallback(map[string]any{"thinkingBudget": 0}))
	require.Nil(t, nextGeminiThinkingFallback(nil))

	req := []byte(`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"minimal","includeThoughts":true}}}`)
	lowered := geminiRequestAfterThinkingFallback(req, map[string]any{"thinkingLevel": "low"})
	require.Equal(t, "low", gjson.GetBytes(lowered, "generationConfig.thinkingConfig.thinkingLevel").String())
	require.True(t, gjson.GetBytes(lowered, "generationConfig.thinkingConfig.includeThoughts").Bool())
	dropped := geminiRequestAfterThinkingFallback(req, nil)
	require.False(t, gjson.GetBytes(dropped, "generationConfig.thinkingConfig.thinkingLevel").Exists())
}

func TestGeminiForwardMessages_SendsOutputConfigEffortAsThinkingLevel(t *testing.T) {
	stub := &geminiSequenceHTTPUpstreamStub{statuses: []int{200}, bodies: []string{geminiThinkingTestOKBody}}
	svc := newGeminiThinkingTestService(stub)
	body := []byte(`{"model":"gemini-3.8-flash","max_tokens":100,"output_config":{"effort":"high"},"thinking":{"type":"enabled","budget_tokens":10240},"messages":[{"role":"user","content":"hi"}]}`)

	_, err := svc.Forward(context.Background(), geminiThinkingTestContext("/v1/messages", body), geminiPoolModeAPIKeyAccount(), body)
	require.NoError(t, err)
	require.Len(t, stub.sent, 1)
	require.Equal(t, "high", gjson.GetBytes(stub.sent[0], "generationConfig.thinkingConfig.thinkingLevel").String())
	require.Equal(t, int64(100), gjson.GetBytes(stub.sent[0], "generationConfig.maxOutputTokens").Int())
}

func TestGeminiForwardMessages_RetriesWithoutUnsupportedThinkingLevel(t *testing.T) {
	stub := &geminiSequenceHTTPUpstreamStub{
		statuses: []int{400, 200},
		bodies: []string{
			`{"error":{"message":"thinking level low is not supported for this model, please retry with other thinking level"}}`,
			geminiThinkingTestOKBody,
		},
	}
	svc := newGeminiThinkingTestService(stub)
	body := []byte(`{"model":"gemini-3.8-flash","max_tokens":100,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"}]}`)

	_, err := svc.Forward(context.Background(), geminiThinkingTestContext("/v1/messages", body), geminiPoolModeAPIKeyAccount(), body)
	require.NoError(t, err)
	require.Len(t, stub.sent, 2)
	require.Equal(t, "low", gjson.GetBytes(stub.sent[0], "generationConfig.thinkingConfig.thinkingLevel").String())
	require.False(t, gjson.GetBytes(stub.sent[1], "generationConfig.thinkingConfig").Exists())
}

func TestGeminiForwardMessages_PassthroughDisabledPerAccount(t *testing.T) {
	stub := &geminiSequenceHTTPUpstreamStub{statuses: []int{200}, bodies: []string{geminiThinkingTestOKBody}}
	svc := newGeminiThinkingTestService(stub)
	account := geminiPoolModeAPIKeyAccount()
	account.Credentials["gemini_thinking_passthrough"] = false
	body := []byte(`{"model":"gemini-3.8-flash","max_tokens":100,"output_config":{"effort":"low"},"messages":[{"role":"user","content":"hi"}]}`)

	_, err := svc.Forward(context.Background(), geminiThinkingTestContext("/v1/messages", body), account, body)
	require.NoError(t, err)
	require.Len(t, stub.sent, 1)
	require.False(t, gjson.GetBytes(stub.sent[0], "generationConfig.thinkingConfig").Exists())
}
