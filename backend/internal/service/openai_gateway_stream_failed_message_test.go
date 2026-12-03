//go:build unit

package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	streamFailedCustomMessage = "响应中断，请重试"
	streamFailedInternalHint  = "route_internal_demo"
	streamFailedRequestID     = "demo_123"
)

// bindCustomMessagePassthroughRule 绑定一条只按关键词匹配、关闭「透传错误信息」并设置
// 自定义文案的规则（对应 issue #9396 的现场配置）。response_code 为 Validate() 的必填
// 项，虽然已提交的 SSE 响应无法再改状态码，但真实规则必须带上它。
func bindCustomMessagePassthroughRule(c *gin.Context, platform, keyword, customMessage string, passthroughBody bool) {
	message := customMessage
	responseCode := http.StatusBadGateway
	rule := &model.ErrorPassthroughRule{
		ID:              1,
		Name:            "custom-message-rule",
		Enabled:         true,
		Priority:        1,
		Platforms:       []string{platform},
		Keywords:        []string{keyword},
		MatchMode:       model.MatchModeAny,
		ResponseCode:    &responseCode,
		PassthroughBody: passthroughBody,
		CustomMessage:   &message,
	}
	svc := &ErrorPassthroughService{}
	svc.setLocalCache([]*model.ErrorPassthroughRule{rule})
	BindErrorPassthroughService(c, svc)
}

// bindErrorCodeCustomMessageRule 绑定一条只按语义状态码匹配、设置自定义文案的规则，
// 用于证明已提交帧的规则匹配仍复用 openAIStreamFailedEventSemanticStatus 的推断结果。
func bindErrorCodeCustomMessageRule(c *gin.Context, platform string, errorCode int, customMessage string) {
	message := customMessage
	responseCode := http.StatusBadGateway
	rule := &model.ErrorPassthroughRule{
		ID:              2,
		Name:            "error-code-custom-message-rule",
		Enabled:         true,
		Priority:        1,
		Platforms:       []string{platform},
		ErrorCodes:      []int{errorCode},
		MatchMode:       model.MatchModeAny,
		ResponseCode:    &responseCode,
		PassthroughBody: false,
		CustomMessage:   &message,
	}
	svc := &ErrorPassthroughService{}
	svc.setLocalCache([]*model.ErrorPassthroughRule{rule})
	BindErrorPassthroughService(c, svc)
}

// committedStreamPrefix 是失败到达前已经写出一段可见文本的流前缀，用来进入
// outputStarted 分支（该分支才无法改 HTTP 状态码，也是本修复针对的场景）。
func committedStreamPrefix() string {
	created := "event: response.created\n" +
		`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_demo","status":"in_progress"}}` + "\n\n"
	delta := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_demo","output_index":0,"content_index":0,"delta":"hello"}` + "\n\n"
	return created + delta
}

func internalHintErrorPayload(sequence int) string {
	return `{"type":"response.failed","sequence_number":` + strconv.Itoa(sequence) +
		`,"response":{"id":"resp_demo","status":"failed","error":{"type":"server_error","code":"server_error","message":"` +
		streamFailedInternalHint + `: vendor A aborted, request_id: ` + streamFailedRequestID + `"}}}`
}

func internalHintErrorEventPayload(sequence int) string {
	return `{"type":"error","sequence_number":` + strconv.Itoa(sequence) +
		`,"error":{"type":"server_error","code":"server_error","message":"` +
		streamFailedInternalHint + `: vendor A aborted, request_id: ` + streamFailedRequestID + `"}}`
}

// findSSEDataPayload 返回指定 type 的最后一个 SSE data payload（终止帧唯一，取最后即可）。
func findSSEDataPayload(t *testing.T, body, payloadType string) gjson.Result {
	t.Helper()
	var found gjson.Result
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data: "))
		if data == "" || data == "[DONE]" || !gjson.Valid(data) {
			continue
		}
		if gjson.Get(data, "type").String() == payloadType {
			found = gjson.Parse(data)
		}
	}
	require.True(t, found.Exists(), "missing SSE payload type %q in body:\n%s", payloadType, body)
	return found
}

func countSSEEventFrames(body, eventName string) int {
	count := 0
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == "event: "+eventName {
			count++
		}
	}
	return count
}

func runStreamScenario(t *testing.T, stream string, account *Account, passthrough bool, bind func(*gin.Context)) (*httptest.ResponseRecorder, *gin.Context, error) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	if bind != nil {
		bind(c)
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
	var err error
	if passthrough {
		_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-5.6", "gpt-5.6")
	} else {
		_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-5.6", "gpt-5.6")
	}
	return rec, c, err
}

// TestResponsesStreamFailedAfterOutputAppliesPassthroughCustomMessage 覆盖 issue #9396：
// 已经输出内容后，原生与 Passthrough 两条路径都必须应用规则的 custom_message，
// 同时保留 HTTP 200、SSE 事件结构与上游错误码，且不泄露上游内部信息。
func TestResponsesStreamFailedAfterOutputAppliesPassthroughCustomMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name         string
		passthrough  bool
		account      *Account
		stream       string
		terminalType string
		messagePath  string
		codePath     string
	}{
		{
			name:         "native_response_failed",
			account:      &Account{ID: 101, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
			stream:       committedStreamPrefix() + "event: response.failed\n" + "data: " + internalHintErrorPayload(2) + "\n\n",
			terminalType: "response.failed",
			messagePath:  "response.error.message",
			codePath:     "response.error.code",
		},
		{
			name:         "passthrough_response_failed",
			passthrough:  true,
			account:      &Account{ID: 102, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
			stream:       committedStreamPrefix() + "event: response.failed\n" + "data: " + internalHintErrorPayload(2) + "\n\n",
			terminalType: "response.failed",
			messagePath:  "response.error.message",
			codePath:     "response.error.code",
		},
		{
			name:         "native_error_event",
			account:      &Account{ID: 103, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
			stream:       committedStreamPrefix() + "event: error\n" + "data: " + internalHintErrorEventPayload(2) + "\n\n",
			terminalType: "error",
			messagePath:  "error.message",
			codePath:     "error.code",
		},
		{
			name:         "native_error_event_flat_message",
			account:      &Account{ID: 104, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
			stream:       committedStreamPrefix() + "event: error\n" + `data: {"type":"error","sequence_number":2,"code":"server_error","message":"` + streamFailedInternalHint + `: vendor A aborted, request_id: ` + streamFailedRequestID + `"}` + "\n\n",
			terminalType: "error",
			messagePath:  "message",
			codePath:     "code",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, _, err := runStreamScenario(t, tt.stream, tt.account, tt.passthrough, func(c *gin.Context) {
				bindCustomMessagePassthroughRule(c, PlatformOpenAI, streamFailedInternalHint, streamFailedCustomMessage, false)
			})
			require.Error(t, err)

			body := rec.Body.String()
			require.Equal(t, http.StatusOK, rec.Code, "committed SSE keeps the HTTP 200 status")
			require.Contains(t, body, `event: response.output_text.delta`, "prior output must stay on the wire")
			require.Contains(t, body, `"delta":"hello"`)
			require.Equal(t, 1, countSSEEventFrames(body, tt.terminalType), "the terminal frame must be written exactly once")

			terminal := findSSEDataPayload(t, body, tt.terminalType)
			require.Equal(t, streamFailedCustomMessage, terminal.Get(tt.messagePath).String())
			require.Equal(t, "server_error", terminal.Get(tt.codePath).String())
			require.Equal(t, int64(2), terminal.Get("sequence_number").Int(), "sequence_number must be preserved")
			require.NotContains(t, body, streamFailedInternalHint)
			require.NotContains(t, body, streamFailedRequestID)
			require.NotContains(t, body, "vendor A aborted")
		})
	}
}

// TestResponsesStreamBareErrorAfterOutputSynthesizesCustomMessage 覆盖 Codex 裸 error 被
// 抑制后由网关在 EOF 合成 response.failed 的分支：合成帧同样必须应用规则文案，
// 但 code/type 仍取上游原值。
func TestResponsesStreamBareErrorAfterOutputSynthesizesCustomMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name        string
		passthrough bool
		account     *Account
	}{
		{
			name:    "native",
			account: &Account{ID: 111, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
		},
		{
			name:        "passthrough",
			passthrough: true,
			account:     &Account{ID: 112, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stream := committedStreamPrefix() + "event: error\n" + "data: " + internalHintErrorEventPayload(2) + "\n\n"
			rec, _, err := runStreamScenario(t, stream, tt.account, tt.passthrough, func(c *gin.Context) {
				bindCustomMessagePassthroughRule(c, PlatformOpenAI, streamFailedInternalHint, streamFailedCustomMessage, false)
			})
			require.Error(t, err)

			body := rec.Body.String()
			require.Equal(t, http.StatusOK, rec.Code)
			// 裸 error 被抑制，客户端只应看到合成的 response.failed。
			require.Equal(t, 0, countSSEEventFrames(body, "error"), "the bare error frame must stay suppressed")
			require.Equal(t, 1, countSSEEventFrames(body, "response.failed"))
			terminal := findSSEDataPayload(t, body, "response.failed")
			require.Equal(t, streamFailedCustomMessage, terminal.Get("response.error.message").String())
			require.Equal(t, "server_error", terminal.Get("response.error.code").String())
			require.Equal(t, "server_error", terminal.Get("response.error.type").String())
			require.NotContains(t, body, streamFailedInternalHint)
			require.NotContains(t, body, streamFailedRequestID)
		})
	}
}

// TestResponsesStreamCommittedCapacityShedErrorCodeRuleMatchesRawPayload 证明规则匹配用的是
// sanitize 前的原始 payload：sanitize 会把 server_is_overloaded 改写成客户端可重试的
// server_error，如果按改写后的码匹配，按 503 配置的规则会在“已输出”后意外失效。
func TestResponsesStreamCommittedCapacityShedErrorCodeRuleMatchesRawPayload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stream := committedStreamPrefix() + "event: response.failed\n" +
		`data: {"type":"response.failed","sequence_number":2,"response":{"id":"resp_demo","status":"failed","error":{"type":"server_error","code":"server_is_overloaded","message":"boom"}}}` + "\n\n"

	rec, _, err := runStreamScenario(t, stream, &Account{ID: 131, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, false, func(c *gin.Context) {
		bindErrorCodeCustomMessageRule(c, PlatformOpenAI, http.StatusServiceUnavailable, streamFailedCustomMessage)
	})
	require.Error(t, err)
	require.Equal(t, http.StatusOK, rec.Code)

	terminal := findSSEDataPayload(t, rec.Body.String(), "response.failed")
	require.Equal(t, streamFailedCustomMessage, terminal.Get("response.error.message").String())
	// 码仍按容量降载既有逻辑改写成客户端可重试码，本 PR 不改这一行为。
	require.Equal(t, "server_error", terminal.Get("response.error.code").String())
}

// TestResponsesStreamCommittedCyberPolicyKeepsUpstreamMessage 保持 cyber policy 既有语义：
// 写路径用 !cyberHit 排除，合成终止帧也不能套用管理员文案。
func TestResponsesStreamCommittedCyberPolicyKeepsUpstreamMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stream := committedStreamPrefix() + "event: error\n" +
		`data: {"type":"error","error":{"code":"cyber_policy","message":"blocked by cyber policy"}}` + "\n\n"

	rec, c, err := runStreamScenario(t, stream, &Account{ID: 132, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, false, func(c *gin.Context) {
		bindCustomMessagePassthroughRule(c, PlatformOpenAI, "cyber_policy", streamFailedCustomMessage, false)
	})
	require.Error(t, err)

	body := rec.Body.String()
	terminal := findSSEDataPayload(t, body, "response.failed")
	require.Equal(t, "blocked by cyber policy", terminal.Get("response.error.message").String())
	require.NotContains(t, body, streamFailedCustomMessage)
	require.NotNil(t, GetOpsCyberPolicy(c), "cyber policy mark should still be recorded")
}

// TestResponsesStreamCommittedFailureKeepsOpsPayload 证明客户端文案被替换的同时，ops 上游错误
// 事件仍保留原始 payload/message（AC6）。
func TestResponsesStreamCommittedFailureKeepsOpsPayload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stream := committedStreamPrefix() + "event: response.failed\n" + "data: " + internalHintErrorPayload(2) + "\n\n"

	rec, c, err := runStreamScenario(t, stream, &Account{ID: 141, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, false, func(c *gin.Context) {
		bindCustomMessagePassthroughRule(c, PlatformOpenAI, streamFailedInternalHint, streamFailedCustomMessage, false)
	})
	require.Error(t, err)
	require.NotContains(t, rec.Body.String(), streamFailedInternalHint, "client must not see the upstream internal text")

	raw, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok, "post-output failure must record an ops upstream error event")
	events, ok := raw.([]*OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.NotEmpty(t, events)
	require.Contains(t, events[len(events)-1].Message, streamFailedInternalHint,
		"ops must keep the original upstream message for diagnostics")
}

// TestResponsesStreamCommittedFailurePassthroughBodyKeepsUpstreamMessage 证明显式
// passthrough_body=true 的规则不会改写文案（管理员要求透传原文）。
func TestResponsesStreamCommittedFailurePassthroughBodyKeepsUpstreamMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stream := committedStreamPrefix() + "event: response.failed\n" + "data: " + internalHintErrorPayload(2) + "\n\n"

	rec, _, err := runStreamScenario(t, stream, &Account{ID: 142, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, false, func(c *gin.Context) {
		bindCustomMessagePassthroughRule(c, PlatformOpenAI, streamFailedInternalHint, streamFailedCustomMessage, true)
	})
	require.Error(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	terminal := findSSEDataPayload(t, rec.Body.String(), "response.failed")
	require.Equal(t, streamFailedInternalHint+": vendor A aborted, request_id: "+streamFailedRequestID,
		terminal.Get("response.error.message").String())
}

// TestResponsesStreamFailedAfterOutputWithoutRuleKeepsUpstreamMessage 证明零行为变化：
// 没有绑定规则时不改写任何字节（本 PR 只补“规则已配置却失效”的缺口，不改变默认策略）。
func TestResponsesStreamFailedAfterOutputWithoutRuleKeepsUpstreamMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tt := range []struct {
		name        string
		passthrough bool
		account     *Account
	}{
		{"native", false, &Account{ID: 121, Platform: PlatformOpenAI, Type: AccountTypeOAuth}},
		{"passthrough", true, &Account{ID: 122, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stream := committedStreamPrefix() + "event: response.failed\n" + "data: " + internalHintErrorPayload(2) + "\n\n"
			rec, _, err := runStreamScenario(t, stream, tt.account, tt.passthrough, nil)
			require.Error(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			// 既有默认策略就是把上游文案写给客户端；本 PR 不改变它。
			terminal := findSSEDataPayload(t, rec.Body.String(), "response.failed")
			require.Equal(t, streamFailedInternalHint+": vendor A aborted, request_id: "+streamFailedRequestID,
				terminal.Get("response.error.message").String(), "without a rule the frame must stay byte-identical")
		})
	}
}

func TestOpenAIStreamFailedErrorPassthroughMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	payload := []byte(internalHintErrorPayload(2))

	t.Run("custom_message_matched", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		bindCustomMessagePassthroughRule(c, PlatformOpenAI, streamFailedInternalHint, streamFailedCustomMessage, false)
		message, ok := openAIStreamFailedErrorPassthroughMessage(c, &Account{Platform: PlatformOpenAI}, payload, "response.failed")
		require.True(t, ok)
		require.Equal(t, streamFailedCustomMessage, message)
	})

	t.Run("passthrough_body_keeps_upstream_text", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		bindCustomMessagePassthroughRule(c, PlatformOpenAI, streamFailedInternalHint, streamFailedCustomMessage, true)
		_, ok := openAIStreamFailedErrorPassthroughMessage(c, &Account{Platform: PlatformOpenAI}, payload, "response.failed")
		require.False(t, ok)
	})

	t.Run("no_rule_bound", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		_, ok := openAIStreamFailedErrorPassthroughMessage(c, &Account{Platform: PlatformOpenAI}, payload, "response.failed")
		require.False(t, ok)
	})

	t.Run("keyword_mismatch", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		bindCustomMessagePassthroughRule(c, PlatformOpenAI, "some_other_upstream", streamFailedCustomMessage, false)
		_, ok := openAIStreamFailedErrorPassthroughMessage(c, &Account{Platform: PlatformOpenAI}, payload, "response.failed")
		require.False(t, ok)
	})

	t.Run("platform_mismatch", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		bindCustomMessagePassthroughRule(c, PlatformAnthropic, streamFailedInternalHint, streamFailedCustomMessage, false)
		_, ok := openAIStreamFailedErrorPassthroughMessage(c, &Account{Platform: PlatformOpenAI}, payload, "response.failed")
		require.False(t, ok)
	})

	t.Run("empty_custom_message_ignored", func(t *testing.T) {
		// Validate() 拒绝这种规则，但数据库里可能存在绕过校验的历史配置；
		// 空文案不能把客户端消息改写成空串。
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		bindCustomMessagePassthroughRule(c, PlatformOpenAI, streamFailedInternalHint, "", false)
		_, ok := openAIStreamFailedErrorPassthroughMessage(c, &Account{Platform: PlatformOpenAI}, payload, "response.failed")
		require.False(t, ok)
	})

	t.Run("whitespace_custom_message_ignored", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		bindCustomMessagePassthroughRule(c, PlatformOpenAI, streamFailedInternalHint, "   ", false)
		_, ok := openAIStreamFailedErrorPassthroughMessage(c, &Account{Platform: PlatformOpenAI}, payload, "response.failed")
		require.False(t, ok)
	})

	t.Run("error_code_rule_matches_semantic_status", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		bindErrorCodeCustomMessageRule(c, PlatformOpenAI, http.StatusTooManyRequests, streamFailedCustomMessage)
		rateLimited := []byte(`{"type":"response.failed","response":{"status":"failed","error":{"type":"requests","code":"rate_limit_exceeded","message":"Rate limit reached"}}}`)
		message, ok := openAIStreamFailedErrorPassthroughMessage(c, &Account{Platform: PlatformOpenAI}, rateLimited, "response.failed")
		require.True(t, ok)
		require.Equal(t, streamFailedCustomMessage, message)
	})

	t.Run("non_terminal_event_ignored", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		bindCustomMessagePassthroughRule(c, PlatformOpenAI, streamFailedInternalHint, streamFailedCustomMessage, false)
		_, ok := openAIStreamFailedErrorPassthroughMessage(c, &Account{Platform: PlatformOpenAI}, payload, "response.output_text.delta")
		require.False(t, ok)
	})
}

func TestRewriteOpenAIStreamFailedErrorMessage(t *testing.T) {
	const custom = "响应中断，请重试"

	t.Run("response_failed_nested", func(t *testing.T) {
		payload := []byte(`{"type":"response.failed","sequence_number":2,"response":{"id":"resp_demo","status":"failed","error":{"type":"server_error","code":"server_error","message":"leak"}}}`)
		out, changed := rewriteOpenAIStreamFailedErrorMessage(payload, custom)
		require.True(t, changed)
		require.Equal(t, custom, gjson.GetBytes(out, "response.error.message").String())
		require.Equal(t, "server_error", gjson.GetBytes(out, "response.error.code").String())
		require.Equal(t, "response.failed", gjson.GetBytes(out, "type").String())
		require.Equal(t, int64(2), gjson.GetBytes(out, "sequence_number").Int())
	})

	t.Run("error_nested", func(t *testing.T) {
		payload := []byte(`{"type":"error","sequence_number":2,"error":{"type":"server_error","code":"server_error","message":"leak"}}`)
		out, changed := rewriteOpenAIStreamFailedErrorMessage(payload, custom)
		require.True(t, changed)
		require.Equal(t, custom, gjson.GetBytes(out, "error.message").String())
		require.Equal(t, "server_error", gjson.GetBytes(out, "error.code").String())
	})

	t.Run("flat_message", func(t *testing.T) {
		payload := []byte(`{"type":"error","code":"server_error","message":"leak"}`)
		out, changed := rewriteOpenAIStreamFailedErrorMessage(payload, custom)
		require.True(t, changed)
		require.Equal(t, custom, gjson.GetBytes(out, "message").String())
		require.Equal(t, "server_error", gjson.GetBytes(out, "code").String())
	})

	t.Run("duplicate_nested_and_flat_copies_all_rewritten", func(t *testing.T) {
		payload := []byte(`{"type":"error","error":{"message":"leak"},"detail":"leak","message":"leak"}`)
		out, changed := rewriteOpenAIStreamFailedErrorMessage(payload, custom)
		require.True(t, changed)
		require.Equal(t, custom, gjson.GetBytes(out, "error.message").String())
		require.Equal(t, custom, gjson.GetBytes(out, "detail").String())
		require.Equal(t, custom, gjson.GetBytes(out, "message").String())
	})

	t.Run("string_error_field", func(t *testing.T) {
		payload := []byte(`{"type":"error","code":"server_error","error":"leak"}`)
		out, changed := rewriteOpenAIStreamFailedErrorMessage(payload, custom)
		require.True(t, changed)
		require.Equal(t, custom, gjson.GetBytes(out, "error").String())
		require.Equal(t, "server_error", gjson.GetBytes(out, "code").String())
	})

	t.Run("detail_only", func(t *testing.T) {
		payload := []byte(`{"type":"error","detail":"leak"}`)
		out, changed := rewriteOpenAIStreamFailedErrorMessage(payload, custom)
		require.True(t, changed)
		require.Equal(t, custom, gjson.GetBytes(out, "detail").String())
	})

	t.Run("non_string_fields_keep_their_type", func(t *testing.T) {
		// null / 数组 / 对象字段不能被改写成字符串，否则会破坏客户端解析；未知结构
		// 宁可保持原文（运维侧仍有记录）。
		for _, payload := range []string{
			`{"type":"error","error":null,"detail":["leak"]}`,
			`{"type":"error","detail":{"message":"leak"}}`,
		} {
			out, changed := rewriteOpenAIStreamFailedErrorMessage([]byte(payload), custom)
			require.False(t, changed)
			require.JSONEq(t, payload, string(out))
		}
	})

	t.Run("no_known_message_field_is_unchanged", func(t *testing.T) {
		payload := []byte(`{"type":"response.failed","response":{"status":"failed"}}`)
		out, changed := rewriteOpenAIStreamFailedErrorMessage(payload, custom)
		require.False(t, changed)
		require.JSONEq(t, string(payload), string(out))
	})

	t.Run("already_equal_is_unchanged", func(t *testing.T) {
		payload := []byte(`{"type":"error","error":{"message":"响应中断，请重试"}}`)
		out, changed := rewriteOpenAIStreamFailedErrorMessage(payload, custom)
		require.False(t, changed)
		require.JSONEq(t, string(payload), string(out))
	})

	t.Run("invalid_json_is_unchanged", func(t *testing.T) {
		payload := []byte(`not json`)
		out, changed := rewriteOpenAIStreamFailedErrorMessage(payload, custom)
		require.False(t, changed)
		require.Equal(t, string(payload), string(out))
	})
}

// TestResponsesPreOutputFailedAfterKeepaliveEmitsSSEForPassthroughRule verifies
// that once keepalive bytes have committed HTTP 200 text/event-stream, a
// pre-output response.failed matching an error passthrough rule emits a valid
// SSE response.failed frame instead of appending bare JSON onto the stream.
func TestResponsesPreOutputFailedAfterKeepaliveEmitsSSEForPassthroughRule(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Non-failover response.failed payload (deterministic client error code).
	failedPayload := `{"type":"response.failed","sequence_number":1,"response":{"id":"resp_ka","status":"failed","error":{"type":"invalid_request_error","code":"invalid_prompt","message":"` + streamFailedInternalHint + `: rejected"}}}`
	stream := "event: response.created\n" +
		`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_ka","status":"in_progress"}}` + "\n\n" +
		"event: response.failed\n" +
		"data: " + failedPayload + "\n\n"

	for _, passthrough := range []bool{false, true} {
		name := "native"
		if passthrough {
			name = "passthrough"
		}
		t.Run(name, func(t *testing.T) {
			account := &Account{ID: 201, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
			rec, _, err := runStreamScenario(t, stream, account, passthrough, func(c *gin.Context) {
				bindCustomMessagePassthroughRule(c, PlatformOpenAI, streamFailedInternalHint, streamFailedCustomMessage, false)
				// Simulate a queue-wait or stream keepalive that already committed HTTP 200 SSE headers.
				c.Header("Content-Type", "text/event-stream")
				n, writeErr := c.Writer.Write([]byte(":\n\n"))
				require.NoError(t, writeErr)
				RecordOpenAIStreamKeepaliveBytes(c, n)
			})
			require.Error(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")

			body := rec.Body.String()
			require.True(t, strings.HasPrefix(body, ":\n\n"), "body: %q", body)
			for _, line := range strings.Split(body, "\n") {
				trimmed := strings.TrimSpace(line)
				require.False(t, strings.HasPrefix(trimmed, "{"), "bare JSON line appended to committed SSE stream: %q", body)
			}
			require.Equal(t, 1, countSSEEventFrames(body, "response.failed"), "body: %q", body)
			terminal := findSSEDataPayload(t, body, "response.failed")
			require.Equal(t, streamFailedCustomMessage, terminal.Get("response.error.message").String())
			require.NotContains(t, body, streamFailedInternalHint)
		})
	}
}

// TestPassthroughEOFResponseFailedSynthesisStopsKeepaliveBeforeWrite checks
// that EOF synthesis in handleStreamingResponsePassthrough stops the active
// keepalive goroutine before writing to the underlying ResponseWriter (verified
// cleanly under -race).
func TestPassthroughEOFResponseFailedSynthesisStopsKeepaliveBeforeWrite(t *testing.T) {
	gin.SetMode(gin.TestMode)

	pr, pw := io.Pipe()
	go func() {
		defer func() { _ = pw.Close() }()
		_, _ = io.WriteString(pw, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_race\",\"status\":\"in_progress\"}}\n\n")
		time.Sleep(1150 * time.Millisecond)
		// Send bare error followed by immediate EOF so ensureResponseFailedTerminal synthesizes response.failed.
		_, _ = io.WriteString(pw, "event: error\ndata: {\"type\":\"error\",\"code\":\"invalid_prompt\",\"message\":\"blocked\"}\n\n")
	}()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       pr,
	}
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		MaxLineSize:             defaultMaxLineSize,
		StreamKeepaliveInterval: 1,
	}}}
	account := &Account{ID: 202, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	_, err := svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-5.6", "gpt-5.6")
	require.Error(t, err)
	body := rec.Body.String()
	require.Contains(t, body, ":")
	require.Equal(t, 1, countSSEEventFrames(body, "response.failed"), "body: %q", body)
}
