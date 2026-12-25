package service

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

// issue #5281：stream=false 时上游仍可能回 SSE（其他 sub2api 实例、部分 OpenAI 兼容
// 上游），容量/限流错误经 HTTP 200 的终止事件回传。handleSSEToJSON 与
// handlePassthroughSSEToJSON 把所有终止事件塞进固定 502，而几百行外的流式读取器对
// 同一帧走 openAIStreamFailedEventShouldFailover / openAIStreamErrorEventShouldFailover
// 判定并换号——同一个上游、同一个事件，只因请求上的 stream 标志而结果相反。

func newNonStreamingFailoverContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	return c, rec
}

func newNonStreamingFailoverService() *OpenAIGatewayService {
	return &OpenAIGatewayService{cfg: &config.Config{}}
}

func newNonStreamingFailoverAccount() *Account {
	return &Account{
		ID:       1,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Name:     "pool-account",
		Credentials: map[string]any{
			"pool_mode": true,
		},
	}
}

func newNonStreamingSSEResponse() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type": []string{"text/event-stream"},
			"X-Request-Id": []string{"rid-nonstreaming-failed"},
		},
	}
}

func sseTerminalBody(eventType, data string) []byte {
	return []byte(strings.Join([]string{
		"event: " + eventType,
		"data: " + data,
		"",
		"data: [DONE]",
	}, "\n"))
}

// 主复现：issue 报告的容量错误，与流式兄弟用例
// TestOpenAIStreamingResponseFailedBeforeOutputCapacityErrorReturnsFailover 逐项对齐。
func TestNonStreamingSSEToJSON_CapacityFailedEventFailsOver(t *testing.T) {
	c, rec := newNonStreamingFailoverContext(t)
	svc := newNonStreamingFailoverService()
	body := sseTerminalBody("response.failed",
		`{"type":"response.failed","error":{"message":"Selected model is at capacity. Please try a different model.","type":"invalid_request_error"}}`)

	result, err := svc.handleSSEToJSON(newNonStreamingSSEResponse(), c, newNonStreamingFailoverAccount(), body, "model", "model")

	require.Nil(t, result)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
	// 容量降载是请求级信号，先在同账号有界重试——与流式路径同一套策略。
	require.True(t, failoverErr.RetryableOnSameAccount)
	require.Contains(t, string(failoverErr.ResponseBody), "Selected model is at capacity")
	// 换号的前提：一个字节都没写出去。
	require.False(t, c.Writer.Written())
	require.Empty(t, rec.Body.String())
}

// 行为翻转点：未被分类为不可重试的泛化 response.failed，此前回 502，现在换号。
// 与流式路径对齐的结果，显式钉住以免被当成回归。
func TestNonStreamingSSEToJSON_UnclassifiedFailedEventFailsOver(t *testing.T) {
	c, rec := newNonStreamingFailoverContext(t)
	svc := newNonStreamingFailoverService()
	payload := []byte(`{"type":"response.failed","error":{"message":"upstream rejected request"}}`)
	body := sseTerminalBody("response.failed", string(payload))

	// 前提：流式分类器对同一帧的裁决就是「换号」。翻转不是新政策，是补齐。
	require.True(t, openAIStreamFailedEventShouldFailover(nil, payload, "upstream rejected request"))

	result, err := svc.handleSSEToJSON(newNonStreamingSSEResponse(), c, newNonStreamingFailoverAccount(), body, "model", "model")

	require.Nil(t, result)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.False(t, c.Writer.Written())
	require.Empty(t, rec.Body.String())
}

// 明确不可重试的确定性客户端请求错误不得换号，且回写 400 invalid_request_error 与请求级 Ops 归因。
func TestNonStreamingSSEToJSON_NonRetryableFailedEventWritesDeterministicClientError(t *testing.T) {
	cases := []struct {
		name      string
		eventType string
		data      string
		wantCode  string
		wantParam string
		wantMsg   string
	}{
		{
			name:      "json_object_missing_word_bare_error",
			eventType: "error",
			data:      `{"type":"error","error":{"type":"invalid_request_error","message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'."}}`,
			wantMsg:   "Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'.",
		},
		{
			name:      "json_object_missing_word_response_failed",
			eventType: "response.failed",
			data:      `{"type":"response.failed","response":{"id":"resp_failed","status":"failed","output":[],"error":{"type":"invalid_request_error","code":"invalid_prompt","param":"input","message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'."}}}`,
			wantCode:  "invalid_prompt",
			wantParam: "input",
			wantMsg:   "Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'.",
		},
		{
			name:      "invalid_request",
			eventType: "response.failed",
			data:      `{"type":"response.failed","error":{"type":"invalid_request_error","code":"invalid_request","message":"unknown parameter foo"}}`,
			wantCode:  "invalid_request",
			wantMsg:   "unknown parameter foo",
		},
		{
			name:      "context_window",
			eventType: "response.failed",
			data:      `{"type":"response.failed","response":{"id":"resp_failed","status":"failed","output":[],"error":{"code":"upstream_error","message":"input exceeds the context window"}}}`,
			wantCode:  "context_length_exceeded",
			wantMsg:   "input exceeds the context window",
		},
		{
			name:      "content_policy",
			eventType: "response.failed",
			data:      `{"type":"response.failed","error":{"type":"content_policy_violation","message":"blocked by our content policy"}}`,
			wantCode:  "content_policy_violation",
			wantMsg:   "blocked by our content policy",
		},
		{
			name:      "flat_bare_error_with_code_and_param",
			eventType: "error",
			data:      `{"type":"error","code":"invalid_json_schema","param":"text.format","message":"Invalid schema for response_format"}`,
			wantCode:  "invalid_json_schema",
			wantParam: "text.format",
			wantMsg:   "Invalid schema for response_format",
		},
		{
			name:      "explicit_400_status_without_type_or_code",
			eventType: "error",
			data:      `{"type":"error","status":400,"error":{"message":"missing required field input"}}`,
			wantMsg:   "missing required field input",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"managed", "passthrough"} {
				t.Run(mode, func(t *testing.T) {
					c, rec := newNonStreamingFailoverContext(t)
					svc := newNonStreamingFailoverService()
					body := sseTerminalBody(tc.eventType, tc.data)

					var err error
					if mode == "managed" {
						var res *openaiNonStreamingResult
						res, err = svc.handleSSEToJSON(newNonStreamingSSEResponse(), c,
							newNonStreamingFailoverAccount(), body, "model", "model")
						require.Nil(t, res)
					} else {
						var res *openaiNonStreamingResultPassthrough
						res, err = svc.handlePassthroughSSEToJSON(newNonStreamingSSEResponse(), c,
							newNonStreamingFailoverAccount(), body, "model", "model")
						require.Nil(t, res)
					}

					require.Error(t, err)
					require.True(t, strings.HasPrefix(err.Error(), "non-streaming openai protocol error:"))
					var failoverErr *UpstreamFailoverError
					require.False(t, errors.As(err, &failoverErr), "不可重试的客户端错误不得换号")
					require.Equal(t, http.StatusBadRequest, rec.Code)
					require.True(t, IsOpsRequestScopedError(c))
					require.True(t, IsResponseCommitted(c))
					require.Contains(t, rec.Header().Get("Content-Type"), "application/json")

					respBody := rec.Body.String()
					require.Equal(t, "invalid_request_error", gjson.Get(respBody, "error.type").String())
					require.Equal(t, tc.wantMsg, gjson.Get(respBody, "error.message").String())
					if tc.wantCode != "" {
						require.Equal(t, tc.wantCode, gjson.Get(respBody, "error.code").String())
					} else {
						require.False(t, gjson.Get(respBody, "error.code").Exists())
					}
					if tc.wantParam != "" {
						require.Equal(t, tc.wantParam, gjson.Get(respBody, "error.param").String())
					} else {
						require.False(t, gjson.Get(respBody, "error.param").Exists())
					}
				})
			}
		})
	}
}

func TestNonStreamingSSEToJSON_DeterministicClientErrorSanitizesNonScalarAndHost(t *testing.T) {
	c, rec := newNonStreamingFailoverContext(t)
	svc := newNonStreamingFailoverService()
	account := &Account{
		ID:       7,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"base_url": "https://secret-relay.internal/v1",
			"api_key":  "sk-secret-value-12345",
		},
	}
	data := `{"type":"error","error":{"type":"invalid_request_error","code":{"leak":"obj"},"param":["arr"],"message":"bad request at secret-relay.internal with sk-secret-value-12345"}}`

	res, err := svc.handleSSEToJSON(newNonStreamingSSEResponse(), c, account, sseTerminalBody("error", data), "model", "model")
	require.Nil(t, res)
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	respBody := rec.Body.String()
	require.Equal(t, "invalid_request_error", gjson.Get(respBody, "error.type").String())
	require.False(t, gjson.Get(respBody, "error.code").Exists())
	require.False(t, gjson.Get(respBody, "error.param").Exists())
	require.NotContains(t, respBody, "secret-relay.internal")
	require.NotContains(t, respBody, "sk-secret-value-12345")
}

func TestNonStreamingSSEToJSON_DeterministicClientErrorRedactsAgentIdentitySecrets(t *testing.T) {
	c, rec := newNonStreamingFailoverContext(t)
	svc := newNonStreamingFailoverService()
	account := &Account{
		ID:       8,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode":          OpenAIAuthModeAgentIdentity,
			"agent_runtime_id":   "runtime-secret-id-777",
			"task_id":            "task-secret-id-888",
			"chatgpt_account_id": "acc-agent",
		},
	}
	data := `{"type":"error","error":{"type":"invalid_request_error","code":"invalid_prompt","message":"bad request for task-secret-id-888 AgentAssertion eyJhbGciOiJFUzI1NiJ9.SECRET.SIG"}}`

	res, err := svc.handleSSEToJSON(newNonStreamingSSEResponse(), c, account, sseTerminalBody("error", data), "model", "model")
	require.Nil(t, res)
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	respBody := rec.Body.String()
	require.NotContains(t, respBody, "task-secret-id-888")
	require.NotContains(t, respBody, "eyJhbGciOiJFUzI1NiJ9.SECRET.SIG")
	require.NotContains(t, err.Error(), "task-secret-id-888")
	require.NotContains(t, err.Error(), "eyJhbGciOiJFUzI1NiJ9.SECRET.SIG")
}

func TestNonStreamingSSEToJSON_DeterministicClientErrorAfterCompactKeepaliveCommitted(t *testing.T) {
	c, rec := newNonStreamingFailoverContext(t)
	MarkOpenAICompactClientStream(c)
	stop := StartOpenAICompactSSEKeepalive(c, keepaliveTestInterval)
	defer stop()
	waitForKeepaliveBeats()

	svc := newNonStreamingFailoverService()
	data := `{"type":"error","error":{"type":"invalid_request_error","code":"invalid_prompt","message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'."}}`

	res, err := svc.handleSSEToJSON(newNonStreamingSSEResponse(), c, newNonStreamingFailoverAccount(), sseTerminalBody("error", data), "model", "model")
	require.Nil(t, res)
	require.Error(t, err)
	require.True(t, IsOpsRequestScopedError(c))

	streamErr, ok := GetOpsStreamError(c)
	require.True(t, ok)
	require.True(t, streamErr.RequestScoped)
	require.Equal(t, http.StatusBadRequest, streamErr.IntendedStatus)
	require.Equal(t, "invalid_request_error", streamErr.ErrType)
	require.Equal(t, "invalid_prompt", streamErr.Code)

	body := rec.Body.String()
	require.Contains(t, body, "event: response.failed")
	require.Contains(t, body, `"code":"invalid_prompt"`)
	require.Contains(t, body, "json_object")
}

func TestIsOpenAIStreamDeterministicClientError_GuardsProviderAndTransientErrors(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		msg     string
		want    bool
	}{
		{
			name:    "capacity_shed_with_invalid_request_type_stays_non_client",
			payload: `{"type":"response.failed","error":{"type":"invalid_request_error","message":"Selected model is at capacity. Please try a different model."}}`,
			msg:     "Selected model is at capacity. Please try a different model.",
			want:    false,
		},
		{
			name:    "server_is_overloaded_with_status_400_stays_non_client",
			payload: `{"type":"error","status":400,"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded"}}`,
			msg:     "Our servers are currently overloaded",
			want:    false,
		},
		{
			name:    "rate_limit_with_invalid_request_type_stays_non_client",
			payload: `{"type":"response.failed","error":{"type":"invalid_request_error","code":"rate_limit_exceeded","message":"Rate limit reached"}}`,
			msg:     "Rate limit reached",
			want:    false,
		},
		{
			name:    "credential_auth_failure_stays_non_client",
			payload: `{"type":"error","status":401,"error":{"code":"invalid_api_key","message":"Incorrect API key"}}`,
			msg:     "Incorrect API key",
			want:    false,
		},
		{
			name:    "deactivated_workspace_stays_non_client",
			payload: `{"type":"error","error":{"type":"invalid_request_error","code":"deactivated_workspace","message":"Workspace deactivated"}}`,
			msg:     "Workspace deactivated",
			want:    false,
		},
		{
			name:    "unclassified_bare_error_stays_non_client",
			payload: `{"type":"error","error":{"message":"upstream rejected request"}}`,
			msg:     "upstream rejected request",
			want:    false,
		},
		{
			name:    "insufficient_quota_with_invalid_request_type_stays_non_client",
			payload: `{"type":"error","error":{"type":"invalid_request_error","code":"insufficient_quota","message":"You exceeded your current quota"}}`,
			msg:     "You exceeded your current quota",
			want:    false,
		},
		{
			name:    "billing_hard_limit_with_status_400_stays_non_client",
			payload: `{"type":"error","status":400,"error":{"code":"billing_hard_limit_reached","message":"Billing hard limit has been reached"}}`,
			msg:     "Billing hard limit has been reached",
			want:    false,
		},
		{
			name:    "usage_limit_reached_with_invalid_request_type_stays_non_client",
			payload: `{"type":"response.failed","error":{"type":"invalid_request_error","code":"usage_limit_reached","message":"Usage limit reached"}}`,
			msg:     "Usage limit reached",
			want:    false,
		},
		{
			name:    "model_not_found_with_invalid_request_type_stays_non_client",
			payload: `{"type":"error","error":{"type":"invalid_request_error","code":"model_not_found","message":"The model does not exist"}}`,
			msg:     "The model does not exist",
			want:    false,
		},
		{
			name:    "explicit_500_status_with_invalid_request_type_stays_non_client",
			payload: `{"type":"error","status":500,"error":{"type":"invalid_request_error","message":"internal error"}}`,
			msg:     "internal error",
			want:    false,
		},
		{
			name:    "explicit_402_status_with_invalid_request_type_stays_non_client",
			payload: `{"type":"error","status":402,"error":{"type":"invalid_request_error","message":"payment required"}}`,
			msg:     "payment required",
			want:    false,
		},
		{
			name:    "explicit_404_status_with_invalid_request_type_stays_non_client",
			payload: `{"type":"error","status":404,"error":{"type":"invalid_request_error","message":"not found"}}`,
			msg:     "not found",
			want:    false,
		},
		{
			name:    "unauthorized_message_under_invalid_request_type_stays_non_client",
			payload: `{"type":"error","error":{"type":"invalid_request_error","message":"Unauthorized: token expired"}}`,
			msg:     "Unauthorized: token expired",
			want:    false,
		},
		{
			name:    "retryable_temporary_error_with_status_400_stays_non_client",
			payload: `{"type":"error","status":400,"error":{"message":"Temporary upstream error, please try again"}}`,
			msg:     "Temporary upstream error, please try again",
			want:    false,
		},
		{
			name:    "server_error_code_with_status_400_stays_non_client",
			payload: `{"type":"error","status":400,"error":{"code":"server_error","message":"something went wrong"}}`,
			msg:     "something went wrong",
			want:    false,
		},
		{
			name:    "json_object_validation_is_client_error",
			payload: `{"type":"error","error":{"type":"invalid_request_error","message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'."}}`,
			msg:     "Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'.",
			want:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isOpenAIStreamDeterministicClientError([]byte(tc.payload), tc.msg))
		})
	}

	// Retryable bare error with status=400 must keep failing over.
	retryable400 := []byte(`{"type":"error","status":400,"error":{"message":"Temporary upstream error, please try again"}}`)
	require.True(t, openAIStreamErrorEventShouldFailover(nil, retryable400, "Temporary upstream error, please try again"))
}

// 裸 error 帧走的是更保守的那个分类器：只有正向识别为瞬时才换号。
// 这条用例证明两种终止事件确实被分派到了各自的判定，而不是共用一个。
func TestNonStreamingSSEToJSON_BareErrorEventUsesConservativeClassifier(t *testing.T) {
	t.Run("non_transient_stays_protocol_error", func(t *testing.T) {
		c, rec := newNonStreamingFailoverContext(t)
		svc := newNonStreamingFailoverService()
		data := `{"type":"error","error":{"message":"upstream rejected request"}}`

		// 同一条文案：failed 判换号，error 判不换号——差异就在分派。
		require.True(t, openAIStreamFailedEventShouldFailover(nil, []byte(data), "upstream rejected request"))
		require.False(t, openAIStreamErrorEventShouldFailover(nil, []byte(data), "upstream rejected request"))

		result, err := svc.handleSSEToJSON(newNonStreamingSSEResponse(), c,
			newNonStreamingFailoverAccount(), sseTerminalBody("error", data), "model", "model")

		require.Nil(t, result)
		require.Error(t, err)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(err, &failoverErr))
		require.Equal(t, http.StatusBadGateway, rec.Code)
	})

	t.Run("transient_fails_over", func(t *testing.T) {
		c, _ := newNonStreamingFailoverContext(t)
		svc := newNonStreamingFailoverService()
		data := `{"type":"error","error":{"message":"Temporary upstream failure, please retry"}}`

		result, err := svc.handleSSEToJSON(newNonStreamingSSEResponse(), c,
			newNonStreamingFailoverAccount(), sseTerminalBody("error", data), "model", "model")

		require.Nil(t, result)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.False(t, c.Writer.Written())
	})
}

// 透传路径必须与合成路径同步修复，否则又造出一处新的不对称。
func TestNonStreamingPassthroughSSEToJSON_CapacityFailedEventFailsOver(t *testing.T) {
	c, rec := newNonStreamingFailoverContext(t)
	svc := newNonStreamingFailoverService()
	body := sseTerminalBody("response.failed",
		`{"type":"response.failed","error":{"message":"Selected model is at capacity. Please try a different model.","type":"invalid_request_error"}}`)

	result, err := svc.handlePassthroughSSEToJSON(newNonStreamingSSEResponse(), c, newNonStreamingFailoverAccount(), body, "model", "model")

	require.Nil(t, result)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Contains(t, string(failoverErr.ResponseBody), "Selected model is at capacity")
	require.False(t, c.Writer.Written())
	require.Empty(t, rec.Body.String())
}

// 不变式：非流式的裁决必须与流式分类器逐项一致。任何一边以后改了判定，这条会红。
func TestNonStreamingSSEToJSON_MatchesStreamingClassifierVerdict(t *testing.T) {
	payloads := []string{
		`{"type":"response.failed","error":{"message":"Selected model is at capacity. Please try a different model.","type":"invalid_request_error"}}`,
		`{"type":"response.failed","error":{"message":"upstream rejected request"}}`,
		`{"type":"response.failed","error":{"type":"invalid_request_error","code":"invalid_request","message":"unknown parameter foo"}}`,
		`{"type":"response.failed","response":{"id":"r","status":"failed","output":[],"error":{"code":"upstream_error","message":"input exceeds the context window"}}}`,
		`{"type":"response.failed","error":{"type":"content_policy_violation","message":"blocked by our content policy"}}`,
	}

	for _, data := range payloads {
		t.Run(data[:min(len(data), 60)], func(t *testing.T) {
			payload := []byte(data)
			want := openAIStreamFailedEventShouldFailover(nil, payload, extractOpenAISSEErrorMessage(payload))

			c, _ := newNonStreamingFailoverContext(t)
			svc := newNonStreamingFailoverService()
			_, err := svc.handleSSEToJSON(newNonStreamingSSEResponse(), c,
				newNonStreamingFailoverAccount(), sseTerminalBody("response.failed", data), "model", "model")

			var failoverErr *UpstreamFailoverError
			require.Equal(t, want, errors.As(err, &failoverErr),
				"非流式裁决与流式分类器不一致：%s", data)
		})
	}
}

// 服务侧已显式提交响应后不得再提议换号；能否真正换号仍由 handler 的
// openAIForwardMayFailover 用 keepalive 调整后的写出量仲裁（#3887），此处不重复实现。
func TestNonStreamingSSEToJSON_CommittedResponseKeepsProtocolError(t *testing.T) {
	c, rec := newNonStreamingFailoverContext(t)
	svc := newNonStreamingFailoverService()
	MarkResponseCommitted(c)
	body := sseTerminalBody("response.failed",
		`{"type":"response.failed","error":{"message":"Selected model is at capacity. Please try a different model.","type":"invalid_request_error"}}`)

	result, err := svc.handleSSEToJSON(newNonStreamingSSEResponse(), c, newNonStreamingFailoverAccount(), body, "model", "model")

	require.Nil(t, result)
	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr))
	require.Equal(t, http.StatusBadGateway, rec.Code)
}

func TestNonStreamingTerminalFailureFailover_NilAccountProposesNothing(t *testing.T) {
	c, _ := newNonStreamingFailoverContext(t)
	svc := newNonStreamingFailoverService()
	payload := []byte(`{"type":"response.failed","error":{"message":"Selected model is at capacity. Please try a different model."}}`)

	require.Nil(t, svc.nonStreamingTerminalFailureFailover(
		c, newNonStreamingSSEResponse(), nil, false, "response.failed", payload,
		"Selected model is at capacity. Please try a different model."))
}

func TestOpenAICompatNonStreaming_DeterministicClientFailedResponseReturns400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	payloadCases := []struct {
		name       string
		ssePayload string
	}{
		{
			name: "response_failed_with_code",
			ssePayload: strings.Join([]string{
				`event: response.failed`,
				`data: {"type":"response.failed","response":{"id":"resp_json_err","object":"response","model":"gpt-5.4","status":"failed","output":[],"error":{"code":"invalid_prompt","message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'."}}}`,
				"",
				`data: [DONE]`,
				"",
			}, "\n"),
		},
		{
			name: "bare_error_with_nested_invalid_request_type",
			ssePayload: strings.Join([]string{
				`event: error`,
				`data: {"type":"error","error":{"type":"invalid_request_error","message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'."}}`,
				"",
				`data: [DONE]`,
				"",
			}, "\n"),
		},
	}

	oauthAccount := func() *Account {
		return &Account{
			ID:          21,
			Name:        "openai-oauth-test",
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Credentials: map[string]any{"access_token": "tok-test"},
		}
	}

	for _, pc := range payloadCases {
		for _, stream := range []bool{false, true} {
			mode := "non_streaming"
			if stream {
				mode = "streaming"
			}
			t.Run("chat_completions/"+pc.name+"/"+mode, func(t *testing.T) {
				streamFlag := "false"
				if stream {
					streamFlag = "true"
				}
				body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"response_format":{"type":"json_object"},"stream":` + streamFlag + `}`)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
				c.Request.Header.Set("Content-Type", "application/json")

				svc := &OpenAIGatewayService{
					cfg: &config.Config{},
					httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(pc.ssePayload)),
					}},
				}
				_, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, oauthAccount(), body, "", "")
				require.Error(t, err)
				var failoverErr *UpstreamFailoverError
				require.False(t, errors.As(err, &failoverErr))
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.True(t, IsOpsRequestScopedError(c))
				require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
				require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "json_object")
			})

			t.Run("anthropic_messages/"+pc.name+"/"+mode, func(t *testing.T) {
				streamFlag := "false"
				if stream {
					streamFlag = "true"
				}
				body := []byte(`{"model":"gpt-5.4","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":` + streamFlag + `}`)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(body)))
				c.Request.Header.Set("Content-Type", "application/json")

				svc := &OpenAIGatewayService{
					cfg: &config.Config{},
					httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(pc.ssePayload)),
					}},
				}
				_, err := svc.ForwardAsAnthropic(c.Request.Context(), c, oauthAccount(), body, "", "")
				require.Error(t, err)
				var failoverErr *UpstreamFailoverError
				require.False(t, errors.As(err, &failoverErr))
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.True(t, IsOpsRequestScopedError(c))
				require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
				require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "json_object")
			})
		}
	}
}
