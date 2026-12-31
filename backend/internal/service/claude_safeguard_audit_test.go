package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRedactContentModerationSecrets_PreservesNormalURLsAndRedactsCredentials(t *testing.T) {
	input := strings.Join([]string{
		"访问 https://www.anthropic.com/legal/aup 与 https://platform.openai.com/docs/guides/safety/moderation/overview/quickstart 排查",
		"带参链接 https://claude.com/form/cyber-use-case?token=sec_tok_987654&utm_source=cli",
		`JSON转义带参 https://claude.com/form/cyber-use-case?mode=1\u0026token=json_esc_tok_555\u0026api_key=json_esc_key_666\u0026utm_medium=web\n下一行`,
		"HTML转义带参 https://claude.com/form/cyber-use-case?mode=1&amp;sig=html_esc_sig_777&amp;page=2",
		"内网认证 https://admin:MyP@ssw0rd123@internal.corp.example:8443/v1/login",
		"UUID 550e8400-e29b-41d4-a716-446655440000 哈希 cf5bbdc4cd508f3aaf0d2070d529d4a4ac29099f8ecc357f696df28e1df91554",
		"JSON {\"api_key\":\"sk-ant-api03-abcdefghijk123456\",\"fallback_credit_token\":\"tk_ref_01XFDUDY12345\",\"password\":\"superSecretPassword\"}",
		"路径 backend/internal/service/openai/gateway/responses/handler.go",
		"带斜杠密钥 aB3dE9fG1hJ2kL4m/N5pQ6rS7tU8vW9xY/z0Ab1Cd2Ef3Gh4Ij5K",
	}, "\n")

	out := redactContentModerationSecrets(input)

	// 普通 URL（含多级长路径）与代码相对路径保留
	require.Contains(t, out, "https://www.anthropic.com/legal/aup")
	require.Contains(t, out, "https://platform.openai.com/docs/guides/safety/moderation/overview/quickstart")
	require.Contains(t, out, "backend/internal/service/openai/gateway/responses/handler.go")
	require.NotContains(t, out, "aB3dE9fG1hJ2kL4m/N5pQ6rS7tU8vW9xY/z0Ab1Cd2Ef3Gh4Ij5K")

	// URL 敏感参数与 userinfo 脱敏，非敏感参数保留
	require.Contains(t, out, "https://claude.com/form/cyber-use-case?token=[已脱敏]&utm_source=cli")
	require.NotContains(t, out, "sec_tok_987654")
	require.Contains(t, out, `https://claude.com/form/cyber-use-case?mode=1\u0026token=[已脱敏]\u0026api_key=[已脱敏]\u0026utm_medium=web\n下一行`)
	require.NotContains(t, out, "json_esc_tok_555")
	require.NotContains(t, out, "json_esc_key_666")
	require.Contains(t, out, "https://claude.com/form/cyber-use-case?mode=1&amp;sig=[已脱敏]&amp;page=2")
	require.NotContains(t, out, "html_esc_sig_777")
	require.Contains(t, out, "https://[已脱敏]@internal.corp.example:8443/v1/login")
	require.NotContains(t, out, "MyP@ssw0rd123")

	// UUID、Hash、API Key、fallback_credit_token、密码全部脱敏
	require.NotContains(t, out, "550e8400-e29b-41d4-a716-446655440000")
	require.NotContains(t, out, "cf5bbdc4cd508f3aaf0d2070d529d4a4ac29099f8ecc357f696df28e1df91554")
	require.NotContains(t, out, "sk-ant-api03-abcdefghijk123456")
	require.NotContains(t, out, "tk_ref_01XFDUDY12345")
	require.NotContains(t, out, "superSecretPassword")
}

func TestExtractPostModerationAuditText_ProtocolsAndToolLoops(t *testing.T) {
	t.Run("openai_chat_tool_continuation_recovers_user_and_tool_output", func(t *testing.T) {
		body := []byte(`{
			"model":"gpt-6.3-astra",
			"messages":[
				{"role":"system","content":"You are a coding assistant."},
				{"role":"user","content":"帮我审计 https://target.example.com/api/v1/auth 的鉴权逻辑"},
				{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"curl","arguments":"{}"}}]},
				{"role":"tool","tool_call_id":"call_1","content":"HTTP/1.1 200 OK\nX-Debug-Bypass: enabled"}
			]
		}`)
		got := ExtractPostModerationAuditText(ContentModerationProtocolOpenAIChat, body)
		require.Contains(t, got, "帮我审计 https://target.example.com/api/v1/auth 的鉴权逻辑")
		require.Contains(t, got, "[Tool Output]")
		require.Contains(t, got, "X-Debug-Bypass: enabled")
	})

	t.Run("openai_responses_ws_envelope_and_function_call_output", func(t *testing.T) {
		wsPayload := []byte(`{
			"type":"response.create",
			"response":{
				"model":"gpt-5.4",
				"input":[
					{"role":"user","content":[{"type":"input_text","text":"分析这个抓包脚本"}]},
					{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}"},
					{"type":"function_call_output","call_id":"c1","output":"nmap -sV 10.0.0.5"}
				]
			}
		}`)
		got := ExtractPostModerationAuditText(ContentModerationProtocolOpenAIResponses, wsPayload)
		require.Contains(t, got, "分析这个抓包脚本")
		require.Contains(t, got, "[Tool Output]\nnmap -sV 10.0.0.5")
	})

	t.Run("anthropic_messages_tool_result_turn_skips_system_reminder_and_recovers_prompt", func(t *testing.T) {
		body := []byte(`{
			"model":"claude-opus-4-6",
			"messages":[
				{"role":"user","content":[
					{"type":"text","text":"<system-reminder>CLAUDE.md context</system-reminder>"},
					{"type":"text","text":"检查扫描器在 https://demo.example.org/login 上的输出"}
				]},
				{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{}}]},
				{"role":"user","content":[
					{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"sqlmap payload sample"}]}
				]}
			]
		}`)
		got := ExtractPostModerationAuditText(ContentModerationProtocolAnthropicMessages, body)
		require.NotContains(t, got, "CLAUDE.md context")
		require.Contains(t, got, "检查扫描器在 https://demo.example.org/login 上的输出")
		require.Contains(t, got, "[Tool Output]\nsqlmap payload sample")
	})
}

func TestDetectClaudeSafeguardError_ExactRealPayloads(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		payload      string
		wantHit      bool
		wantCategory string
	}{
		{
			name:         "claude_code_cyber_safeguards_400",
			status:       http.StatusBadRequest,
			payload:      `{"type":"error","error":{"type":"invalid_request_error","message":"Claude Code is unable to respond to this request, which appears to violate our Usage Policy (https://www.anthropic.com/legal/aup). This request triggered cyber-related safeguards. To request an adjustment pursuant to our Cyber Verification Program based on how you use Claude, fill out https://claude.com/form/cyber-use-case?token=secret123"}}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:cyber",
		},
		{
			name:         "model_safeguards_flagged_400",
			status:       http.StatusBadRequest,
			payload:      `{"type":"error","error":{"type":"invalid_request_error","message":"Claude Opus 4.6's safeguards flagged this message. Our intentionally broad safeguards allow us to deliver more capabilities faster, but can sometimes flag legitimate cybersecurity work. Apply to the Cyber Verification Program to reduce these interruptions."}}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:cyber",
		},
		{
			name:         "anthropic_content_filtering_policy_400",
			status:       http.StatusBadRequest,
			payload:      `{"type":"error","error":{"type":"invalid_request_error","message":"Output blocked by content filtering policy"}}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:content_filter",
		},
		{
			name:         "bedrock_500_content_filtering_policy",
			status:       http.StatusInternalServerError,
			payload:      `{"message":"Output blocked by content filtering policy"}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:content_filter",
		},
		{
			name:         "sse_inband_error_event_200",
			status:       http.StatusOK,
			payload:      `{"type":"error","error":{"type":"invalid_request_error","message":"Output blocked by content filtering policy"}}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:content_filter",
		},
		{
			name:    "account_disabled_400_must_not_match",
			status:  http.StatusBadRequest,
			payload: `{"type":"error","error":{"type":"invalid_request_error","message":"Your organization has been disabled."}}`,
			wantHit: false,
		},
		{
			name:    "credit_balance_400_must_not_match",
			status:  http.StatusBadRequest,
			payload: `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`,
			wantHit: false,
		},
		{
			name:    "updated_consumer_terms_must_not_match",
			status:  http.StatusOK,
			payload: `{"type":"error","error":{"type":"invalid_request_error","message":"Updated consumer terms"}}`,
			wantHit: false,
		},
		{
			name:    "schema_validation_400_must_not_match",
			status:  http.StatusBadRequest,
			payload: `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid schema for field messages"}}`,
			wantHit: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hit, cat, _ := DetectClaudeSafeguardError(tc.status, []byte(tc.payload))
			require.Equal(t, tc.wantHit, hit)
			if tc.wantHit {
				require.Equal(t, tc.wantCategory, cat)
			}
		})
	}
}

func TestDetectClaudeRefusalPayload_StreamAndNonStream(t *testing.T) {
	t.Run("message_delta_with_stop_details_cyber_and_credit_token_scrubbed", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		sseData := []byte(`{"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"This request was declined because it could enable cyber harm.","fallback_credit_token":"tk_ref_01XFDUDY999999","recommended_model":"claude-sonnet-4-6"}},"usage":{"output_tokens":15}}`)

		usage := &ClaudeUsage{InputTokens: 120, OutputTokens: 15}
		require.True(t, MarkClaudeRefusalPayload(c, PlatformAnthropic, sseData, usage))

		mark := GetOpsCyberPolicy(c)
		require.NotNil(t, mark)
		require.Equal(t, ContentModerationActionClaudeSafeguard, mark.EffectiveAction())
		require.Equal(t, "refusal:cyber", mark.EffectiveCategory())
		require.Equal(t, PlatformAnthropic, mark.EffectiveProvider(""))
		require.Equal(t, "This request was declined because it could enable cyber harm.", mark.Message)
		require.Equal(t, http.StatusOK, mark.UpstreamStatus)
		require.Equal(t, 120, mark.UpstreamInTok)
		require.Equal(t, 15, mark.UpstreamOutTok)
		require.NotContains(t, mark.Body, "tk_ref_01XFDUDY999999")
	})

	t.Run("non_stream_refusal_without_stop_details_uses_text_content", func(t *testing.T) {
		payload := []byte(`{"id":"msg_01","type":"message","role":"assistant","stop_reason":"refusal","stop_details":null,"content":[{"type":"text","text":"I'm not able to help with that."}],"usage":{"input_tokens":10,"output_tokens":8}}`)
		hit, cat, msg := DetectClaudeRefusalPayload(payload)
		require.True(t, hit)
		require.Equal(t, "refusal", cat)
		require.Equal(t, "I'm not able to help with that.", msg)
	})

	t.Run("normal_end_turn_mentioning_word_refusal_must_not_match", func(t *testing.T) {
		payload := []byte(`{"id":"msg_02","type":"message","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Let's discuss refusal handling in Go."}],"usage":{"input_tokens":10,"output_tokens":8}}`)
		hit, _, _ := DetectClaudeRefusalPayload(payload)
		require.False(t, hit)
	})
}

func TestDetectOpenAIUpstreamSafetyRefusal_OrdinaryModels(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		payload      string
		wantHit      bool
		wantCategory string
	}{
		{
			name:         "invalid_prompt_code_400",
			status:       http.StatusBadRequest,
			payload:      `{"error":{"message":"Invalid prompt: your prompt was flagged as potentially violating our usage policy.","type":"invalid_request_error","code":"invalid_prompt"}}`,
			wantHit:      true,
			wantCategory: "openai_safety:invalid_prompt",
		},
		{
			name:         "invalid_prompt_type_400",
			status:       http.StatusBadRequest,
			payload:      `{"error":{"type":"invalid_prompt","message":"Your prompt was flagged."}}`,
			wantHit:      true,
			wantCategory: "openai_safety:invalid_prompt",
		},
		{
			name:         "invalid_prompt_safety_limited_access_400",
			status:       http.StatusBadRequest,
			payload:      `{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"Invalid prompt: we've limited access to this content for safety reasons."}}`,
			wantHit:      true,
			wantCategory: "openai_safety:invalid_prompt",
		},
		{
			name:         "invalid_prompt_codex_sse_response_failed_usage_policy",
			status:       http.StatusOK,
			payload:      `{"type":"response.failed","response":{"id":"resp_astra_1","model":"gpt-6-astra","status":"failed","error":{"code":"invalid_prompt","message":"Invalid prompt: your prompt was flagged as potentially violating our usage policy. Please try again with a different prompt: https://platform.openai.com/docs/guides/reasoning#advice-on-prompting","param":null,"type":"invalid_request_error"}}}`,
			wantHit:      true,
			wantCategory: "openai_safety:invalid_prompt",
		},
		{
			name:         "invalid_prompt_message_without_code_400",
			status:       http.StatusBadRequest,
			payload:      `{"error":{"type":"invalid_request_error","message":"Invalid prompt: your prompt was flagged as potentially violating our usage policy."}}`,
			wantHit:      true,
			wantCategory: "openai_safety:invalid_prompt",
		},
		{
			name:         "invalid_prompt_relay_wrapped_generic_code_400",
			status:       http.StatusBadRequest,
			payload:      `{"error":{"type":"new_api_error","code":"bad_request","message":"Invalid prompt: your prompt was flagged as potentially violating our usage policy. Please try again with a different prompt."}}`,
			wantHit:      true,
			wantCategory: "openai_safety:invalid_prompt",
		},
		{
			name:         "invalid_prompt_bare_sse_error_frame_with_policy_wording",
			status:       http.StatusOK,
			payload:      `{"type":"error","code":"invalid_prompt","message":"Your prompt violates our usage policy."}`,
			wantHit:      true,
			wantCategory: "openai_safety:invalid_prompt",
		},
		{
			name:    "invalid_prompt_bare_sse_error_frame_without_policy_wording_must_not_match",
			status:  http.StatusOK,
			payload: `{"type":"error","code":"invalid_prompt","message":"blocked"}`,
			wantHit: false,
		},
		{
			name:    "invalid_prompt_transient_unavailable_must_not_match",
			status:  http.StatusBadRequest,
			payload: `{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"Upstream service temporarily unavailable"}}`,
			wantHit: false,
		},
		{
			name:    "invalid_prompt_json_object_validation_must_not_match",
			status:  http.StatusOK,
			payload: `{"type":"response.failed","response":{"id":"resp_stream_400","object":"response","model":"gpt-5.4","status":"failed","output":[],"error":{"code":"invalid_prompt","message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'."}}}`,
			wantHit: false,
		},
		{
			name:    "invalid_prompt_encrypted_reasoning_bare_blocked_must_not_match",
			status:  http.StatusBadRequest,
			payload: `{"error":{"code":"invalid_prompt","message":"Request blocked."}}`,
			wantHit: false,
		},
		{
			name:    "invalid_prompt_with_param_must_not_match",
			status:  http.StatusBadRequest,
			payload: `{"error":{"type":"invalid_request_error","code":"invalid_prompt","param":"input","message":"Your prompt was flagged as potentially violating our usage policy."}}`,
			wantHit: false,
		},
		{
			name:    "invalid_prompt_template_not_found_must_not_match",
			status:  http.StatusBadRequest,
			payload: `{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"Prompt 'pmpt_123' does not exist."}}`,
			wantHit: false,
		},
		{
			name:         "response_incomplete_content_filter",
			status:       http.StatusOK,
			payload:      `{"type":"response.incomplete","response":{"id":"resp_1","status":"incomplete","incomplete_details":{"reason":"content_filter"}}}`,
			wantHit:      true,
			wantCategory: "openai_safety:content_filter",
		},
		{
			name:         "chat_completions_finish_reason_content_filter",
			status:       http.StatusOK,
			payload:      `{"id":"chatcmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"content_filter"}]}`,
			wantHit:      true,
			wantCategory: "openai_safety:content_filter",
		},
		{
			name:    "cyber_policy_excluded_from_openai_safety",
			status:  http.StatusBadRequest,
			payload: `{"error":{"code":"cyber_policy","message":"flagged"}}`,
			wantHit: false,
		},
		{
			name:    "invalid_prompt_cache_key_must_not_match",
			status:  http.StatusBadRequest,
			payload: `{"error":{"code":"invalid_prompt_cache_key","message":"bad cache key"}}`,
			wantHit: false,
		},
		{
			name:    "response_incomplete_max_output_tokens_must_not_match",
			status:  http.StatusOK,
			payload: `{"type":"response.incomplete","response":{"id":"resp_1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`,
			wantHit: false,
		},
		{
			name:    "param_validation_error_must_not_match",
			status:  http.StatusBadRequest,
			payload: `{"error":{"type":"invalid_request_error","param":"temperature","message":"invalid value"}}`,
			wantHit: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hit, _, _, cat, _ := DetectOpenAIUpstreamSafetyRefusal(tc.status, []byte(tc.payload))
			require.Equal(t, tc.wantHit, hit)
			if tc.wantHit {
				require.Equal(t, tc.wantCategory, cat)
			}
		})
	}
}

func TestRecordCyberPolicyEvent_StoresLongPromptWithNormalURLAndSupportsClaudeSafeguard(t *testing.T) {
	repo := &contentModerationTestRepo{}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled: "true",
		}},
		repo,
		nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(svc.Stop)

	longPrompt := strings.Repeat("审计请求上下文 ", 60) + "目标地址 https://target.example.com/api/debug?token=my_secret_123&mode=1"
	require.Greater(t, len([]rune(longPrompt)), 400, "prompt must exceed legacy 240-rune cap")

	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		RequestID:       "req-claude-1",
		UserID:          42,
		UserEmail:       "sec@example.com",
		Endpoint:        "/v1/messages",
		Provider:        PlatformAnthropic,
		Action:          ContentModerationActionClaudeSafeguard,
		Category:        "claude_safeguard:cyber",
		Model:           "claude-opus-4-6",
		Prompt:          longPrompt,
		UpstreamMessage: "This request triggered cyber-related safeguards. Fill out https://claude.com/form/cyber-use-case?token=form_tok_999",
		UpstreamStatus:  http.StatusBadRequest,
	})

	logs := repo.snapshotLogs()
	require.Len(t, logs, 1)
	got := logs[0]
	require.Equal(t, ContentModerationActionClaudeSafeguard, got.Action)
	require.Equal(t, "claude_safeguard:cyber", got.HighestCategory)
	require.Equal(t, PlatformAnthropic, got.Provider)
	require.Contains(t, got.InputExcerpt, "https://target.example.com/api/debug?token=[已脱敏]&mode=1")
	require.NotContains(t, got.InputExcerpt, "my_secret_123")
	require.Contains(t, got.Error, "https://claude.com/form/cyber-use-case?token=[已脱敏]")
	require.NotContains(t, got.Error, "form_tok_999")
}

func TestCyberSessionExplicitBlockKey_ClaudeCodeSignals(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("x_claude_code_session_id_header", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		c.Request.Header.Set("X-Claude-Code-Session-Id", "550e8400-e29b-41d4-a716-446655440000")
		key := CyberSessionExplicitBlockKey(7, c, []byte(`{"messages":[{"role":"user","content":"hi"}]}`))
		require.NotEmpty(t, key)
	})

	t.Run("structured_json_metadata_user_id", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		body := []byte(`{"metadata":{"user_id":"{\"device_id\":\"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\",\"session_id\":\"550e8400-e29b-41d4-a716-446655440000\"}"},"messages":[]}`)
		key := CyberSessionExplicitBlockKey(7, c, body)
		require.NotEmpty(t, key)
	})

	t.Run("bare_static_metadata_user_id_is_not_treated_as_session", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		body := []byte(`{"metadata":{"user_id":"customer-42"},"messages":[]}`)
		key := CyberSessionExplicitBlockKey(7, c, body)
		require.Empty(t, key, "bare user_id must not block across unrelated sessions")
	})
}

func TestGatewayServiceHandleErrorResponse_MarksClaudeSafeguard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	svc := &GatewayService{}
	account := &Account{ID: 1, Name: "claude-oauth-1", Platform: PlatformAnthropic, Type: AccountTypeOAuth}
	resp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(
			`{"type":"error","error":{"type":"invalid_request_error","message":"Claude Code is unable to respond to this request, which appears to violate our Usage Policy (https://www.anthropic.com/legal/aup). This request triggered cyber-related safeguards."}}`,
		)),
	}

	_, err := svc.handleErrorResponse(context.Background(), resp, c, account, "claude-opus-4-6")
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	mark := GetOpsCyberPolicy(c)
	require.NotNil(t, mark)
	require.Equal(t, ContentModerationActionClaudeSafeguard, mark.EffectiveAction())
	require.Equal(t, "claude_safeguard:cyber", mark.EffectiveCategory())
	require.Equal(t, PlatformAnthropic, mark.EffectiveProvider(""))
}

func TestOpenAIGatewayErrorHandlers_IsolateOrdinaryOpenAISafetyFromClaudeSafeguard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{}
	openAIAccount := &Account{ID: 10, Name: "oai-key", Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

	cases := []struct {
		name         string
		payload      string
		wantCategory string
	}{
		{
			name:         "content_policy_violation_code_with_violates_usage_policy",
			payload:      `{"error":{"type":"invalid_request_error","code":"content_policy_violation","message":"Your request violates our usage policy."}}`,
			wantCategory: "openai_safety:content_policy",
		},
		{
			name:         "azure_content_filter_code",
			payload:      `{"error":{"type":"invalid_request_error","code":"content_filter","message":"The response was filtered due to the prompt triggering Azure OpenAI's content management policy."}}`,
			wantCategory: "openai_safety:content_filter",
		},
		{
			name:         "usage_policy_message_without_code",
			payload:      `{"error":{"type":"invalid_request_error","message":"Your request was rejected by the safety system because it violates our usage policy."}}`,
			wantCategory: "openai_safety",
		},
	}

	for _, tc := range cases {
		t.Run("responses_"+tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			resp := &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req_oai_400"}},
				Body:       io.NopCloser(strings.NewReader(tc.payload)),
			}
			_, err := svc.handleErrorResponse(context.Background(), resp, c, openAIAccount, nil, "gpt-5.4")
			require.Error(t, err)
			require.Nil(t, GetOpsCyberPolicy(c), "ordinary OpenAI safety error must not trigger cyber/claude_safeguard penalties")
			safetyMark := GetOpsOpenAISafety(c)
			require.NotNil(t, safetyMark)
			require.Equal(t, tc.wantCategory, safetyMark.Category)
		})

		t.Run("compat_"+tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			resp := &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req_oai_cc_400"}},
				Body:       io.NopCloser(strings.NewReader(tc.payload)),
			}
			_, err := svc.handleCompatErrorResponse(resp, c, openAIAccount, writeChatCompletionsError, "gpt-5.4")
			require.Error(t, err)
			require.Nil(t, GetOpsCyberPolicy(c), "ordinary OpenAI compat safety error must not trigger cyber/claude_safeguard penalties")
			safetyMark := GetOpsOpenAISafety(c)
			require.NotNil(t, safetyMark)
			require.Equal(t, tc.wantCategory, safetyMark.Category)
		})
	}

	t.Run("claude_model_on_compat_relay_still_marks_claude_safeguard", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		relayAccount := &Account{ID: 11, Name: "cmd-relay", Platform: PlatformCommandCode, Type: AccountTypeAPIKey}
		resp := &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(
				`{"error":{"type":"invalid_request_error","message":"This request triggered cyber-related safeguards (https://www.anthropic.com/legal/aup)."}}`,
			)),
		}
		_, err := svc.handleCompatErrorResponse(resp, c, relayAccount, writeChatCompletionsError, "claude-opus-4-6")
		require.Error(t, err)
		mark := GetOpsCyberPolicy(c)
		require.NotNil(t, mark)
		require.Equal(t, ContentModerationActionClaudeSafeguard, mark.EffectiveAction())
		require.Equal(t, PlatformCommandCode, mark.EffectiveProvider(relayAccount.Platform))
		require.Nil(t, GetOpsOpenAISafety(c))
	})
}

func TestNativeAnthropicScopingAndCategoryTruncation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("non_claude_cn_model_bare_refusal_falls_back_to_openai_safety", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		payload := []byte(`{"type":"message_delta","delta":{"stop_reason":"refusal"}}`)
		require.True(t, MarkNativeAnthropicRefusalOrSafety(c, PlatformKimi, payload, &ClaudeUsage{InputTokens: 10, OutputTokens: 2}, "kimi-k2"))
		require.Nil(t, GetOpsCyberPolicy(c))
		safety := GetOpsOpenAISafety(c)
		require.NotNil(t, safety)
		require.Equal(t, "openai_safety:refusal", safety.Category)
	})

	t.Run("claude_refusal_preserves_account_fallback_provider_and_truncates_category", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		longCat := strings.Repeat("cyber_sub_category_", 6)
		payload := []byte(`{"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"` + longCat + `","explanation":"Declined."}}}`)
		require.True(t, MarkNativeAnthropicRefusalOrSafety(c, "", payload, &ClaudeUsage{InputTokens: 10, OutputTokens: 2}, "claude-sonnet-4-6"))
		mark := GetOpsCyberPolicy(c)
		require.NotNil(t, mark)
		require.LessOrEqual(t, len([]rune(mark.EffectiveCategory())), maxModerationCategoryRunes)
		require.Equal(t, PlatformCommandCode, mark.EffectiveProvider(PlatformCommandCode))
		require.Equal(t, PlatformAnthropic, mark.EffectiveProvider(""))
	})
}

func TestOpenAIGatewayErrorOrdering_Passthrough403AndBedrock500(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{}}

	t.Run("passthrough_rule_wins_response_but_still_marks_openai_safety", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

		ruleSvc := &ErrorPassthroughService{}
		ruleSvc.setLocalCache([]*model.ErrorPassthroughRule{
			newNonFailoverPassthroughRule(http.StatusBadRequest, "violating our usage policy", http.StatusTeapot, "自定义拦截提示"),
		})
		BindErrorPassthroughService(c, ruleSvc)

		openAIAccount := &Account{ID: 10, Name: "oai-key", Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		resp := &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req_pt_1"}},
			Body: io.NopCloser(strings.NewReader(
				`{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"Your prompt was flagged as potentially violating our usage policy."}}`,
			)),
		}
		_, err := svc.handleErrorResponse(context.Background(), resp, c, openAIAccount, nil, "gpt-5.4")
		require.Error(t, err)
		require.Equal(t, http.StatusTeapot, rec.Code)
		require.Contains(t, rec.Body.String(), "自定义拦截提示")
		safety := GetOpsOpenAISafety(c)
		require.NotNil(t, safety)
		require.Equal(t, "openai_safety:invalid_prompt", safety.Category)
	})

	t.Run("claude_safeguard_403_and_bedrock_500_bypass_failover_and_mark_safeguard", func(t *testing.T) {
		relayAccount := &Account{ID: 12, Name: "claude-relay", Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
		payload403 := []byte(`{"type":"error","error":{"type":"permission_error","message":"This request triggered cyber-related safeguards (https://www.anthropic.com/legal/aup)."}}`)
		require.False(t, svc.shouldFailoverOpenAIUpstreamResponse(relayAccount, http.StatusForbidden, "triggered cyber-related safeguards", payload403))

		rec403 := httptest.NewRecorder()
		c403, _ := gin.CreateTestContext(rec403)
		c403.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		resp403 := &http.Response{
			StatusCode: http.StatusForbidden,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(string(payload403))),
		}
		require.Nil(t, svc.failoverOpenAIUpstreamHTTPError(context.Background(), c403, relayAccount, resp403, payload403, "triggered cyber-related safeguards", "claude-opus-4-6"))

		resp403.Body = io.NopCloser(strings.NewReader(string(payload403)))
		_, err := svc.handleCompatErrorResponse(resp403, c403, relayAccount, writeChatCompletionsError, "claude-opus-4-6")
		require.Error(t, err)
		require.Equal(t, http.StatusForbidden, rec403.Code)
		require.Contains(t, rec403.Body.String(), "invalid_request_error")
		mark403 := GetOpsCyberPolicy(c403)
		require.NotNil(t, mark403)
		require.Equal(t, "claude_safeguard:cyber", mark403.EffectiveCategory())

		bedrockPayload := []byte(`{"message":"Output blocked by content filtering policy"}`)
		require.False(t, svc.shouldFailoverOpenAIUpstreamResponse(relayAccount, http.StatusInternalServerError, "Output blocked by content filtering policy", bedrockPayload))
		rec500 := httptest.NewRecorder()
		c500, _ := gin.CreateTestContext(rec500)
		c500.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		resp500 := &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(string(bedrockPayload))),
		}
		_, err = svc.handleCompatErrorResponse(resp500, c500, relayAccount, writeChatCompletionsError, "claude-opus-4-6")
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, rec500.Code)
		mark500 := GetOpsCyberPolicy(c500)
		require.NotNil(t, mark500)
		require.Equal(t, "claude_safeguard:content_filter", mark500.EffectiveCategory())
	})
}

func TestGatewayCompatErrorWriters_EmitSSEFramesWhenStreamAlreadyCommitted(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("chat_completions_error_writer_after_keepalive", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.WriteHeader(http.StatusOK)
		_, _ = c.Writer.Write([]byte(": keepalive\n\n"))

		writeGatewayCCError(c, http.StatusBadRequest, "invalid_request_error", "Output blocked by content filtering policy")

		require.Equal(t, http.StatusOK, rec.Code)
		out := rec.Body.String()
		require.Contains(t, out, "data: {")
		require.Contains(t, out, `"invalid_request_error"`)
		require.Contains(t, out, "Output blocked by content filtering policy")
	})

	t.Run("responses_error_writer_after_keepalive", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.WriteHeader(http.StatusOK)
		_, _ = c.Writer.Write([]byte(": keepalive\n\n"))

		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", "Request blocked by safeguards")

		require.Equal(t, http.StatusOK, rec.Code)
		out := rec.Body.String()
		require.Contains(t, out, "event: response.failed\ndata: {")
		require.Contains(t, out, `"invalid_request_error"`)
		require.Contains(t, out, "Request blocked by safeguards")
	})
}

func TestAntigravityForwardUpstream_MarksClaudeSafeguardOn400AndSSEError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("http_400_safeguard", func(t *testing.T) {
		resp := &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(
				`{"type":"error","error":{"type":"invalid_request_error","message":"This request triggered cyber-related safeguards (https://www.anthropic.com/legal/aup)."}}`,
			)),
		}
		svc := &AntigravityGatewayService{
			httpUpstream:   &httpUpstreamStub{resp: resp},
			settingService: &SettingService{cfg: &config.Config{}},
		}
		account := &Account{
			ID:       91,
			Name:     "ag-apikey",
			Platform: PlatformAntigravity,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"base_url": "https://upstream.example",
				"api_key":  "test-key",
			},
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

		_, err := svc.ForwardUpstream(context.Background(), c, account, []byte(`{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		mark := GetOpsCyberPolicy(c)
		require.NotNil(t, mark)
		require.Equal(t, "claude_safeguard:cyber", mark.EffectiveCategory())
		require.Equal(t, PlatformAntigravity, mark.EffectiveProvider(""))
	})

	t.Run("sse_inband_safeguard_error", func(t *testing.T) {
		sseStream := strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"usage":{"input_tokens":25}}}`,
			``,
			`event: error`,
			`data: {"type":"error","error":{"type":"invalid_request_error","message":"Output blocked by content filtering policy"}}`,
			``,
		}, "\n")
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(sseStream)),
		}
		svc := &AntigravityGatewayService{
			httpUpstream:   &httpUpstreamStub{resp: resp},
			settingService: &SettingService{cfg: &config.Config{}},
		}
		account := &Account{
			ID:       92,
			Name:     "ag-apikey-stream",
			Platform: PlatformAntigravity,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"base_url": "https://upstream.example",
				"api_key":  "test-key",
			},
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

		_, err := svc.ForwardUpstream(context.Background(), c, account, []byte(`{"model":"claude-opus-4-6","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)
		mark := GetOpsCyberPolicy(c)
		require.NotNil(t, mark)
		require.Equal(t, "claude_safeguard:content_filter", mark.EffectiveCategory())
		require.Equal(t, 25, mark.UpstreamInTok)
	})
}

func TestDetectClaudeSafeguard_FrontierLLMAndAllRefusalCategories(t *testing.T) {
	errorCases := []struct {
		name         string
		status       int
		payload      string
		wantHit      bool
		wantCategory string
	}{
		{
			name:         "frontier_llm_details_in_message",
			status:       http.StatusBadRequest,
			payload:      `{"type":"error","error":{"type":"invalid_request_error","message":"Claude Opus 4.7's safeguards flagged this message (https://www.anthropic.com/legal/aup). Details: frontier_llm"}}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:frontier_llm",
		},
		{
			name:         "frontier_llm_related_safeguards_message",
			status:       http.StatusBadRequest,
			payload:      `{"type":"error","error":{"type":"invalid_request_error","message":"This request triggered frontier-llm-related safeguards."}}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:frontier_llm",
		},
		{
			name:         "frontier_llm_error_code",
			status:       http.StatusBadRequest,
			payload:      `{"type":"error","error":{"type":"policy_error","code":"frontier_llm","message":"Request declined by safeguards."}}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:frontier_llm",
		},
		{
			name:         "reasoning_extraction_internal_reasoning_message",
			status:       http.StatusBadRequest,
			payload:      `{"type":"error","error":{"type":"invalid_request_error","message":"It looked like a request for Claude's internal reasoning. Asking for its thinking, a context dump or a session transcript can trigger this."}}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:reasoning_extraction",
		},
		{
			name:         "cryptanalysis_details_category",
			status:       http.StatusBadRequest,
			payload:      `{"type":"error","error":{"type":"invalid_request_error","details":{"category":"cryptanalysis"},"message":"Request declined."}}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:cryptanalysis",
		},
		{
			name:         "general_harms_details_in_message",
			status:       http.StatusBadRequest,
			payload:      `{"type":"error","error":{"type":"invalid_request_error","message":"Claude Sonnet 4.6's safeguards flagged this message. Details: general_harms"}}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:general_harms",
		},
		{
			name:         "bedrock_guardrail_intervened_400",
			status:       http.StatusBadRequest,
			payload:      `{"message":"The model returned the following errors: Guardrail intervened."}`,
			wantHit:      true,
			wantCategory: "claude_safeguard:content_filter",
		},
		{
			name:    "model_not_found_named_frontier_llm_must_not_match",
			status:  http.StatusBadRequest,
			payload: `{"type":"error","error":{"type":"invalid_request_error","message":"The model 'claude-frontier_llm-preview' does not exist."}}`,
			wantHit: false,
		},
		{
			name:    "invalid_tool_named_reasoning_extraction_must_not_match",
			status:  http.StatusBadRequest,
			payload: `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid tool definition for 'reasoning_extraction': description is missing"}}`,
			wantHit: false,
		},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			hit, cat, _ := DetectClaudeSafeguardError(tc.status, []byte(tc.payload))
			require.Equal(t, tc.wantHit, hit)
			if tc.wantHit {
				require.Equal(t, tc.wantCategory, cat)
			}
		})
	}

	refusalCases := []struct {
		name         string
		payload      string
		wantCategory string
		wantMsgPart  string
	}{
		{
			name:         "stop_reason_refusal_frontier_llm",
			payload:      `{"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"frontier_llm","explanation":"Declined under frontier LLM development safeguards."}},"usage":{"output_tokens":0}}`,
			wantCategory: "refusal:frontier_llm",
			wantMsgPart:  "frontier LLM",
		},
		{
			name:         "stop_reason_refusal_reasoning_extraction",
			payload:      `{"id":"msg_re","type":"message","role":"assistant","content":[],"stop_reason":"refusal","stop_details":{"type":"refusal","category":"reasoning_extraction","explanation":"Request attempted internal reasoning extraction."}}`,
			wantCategory: "refusal:reasoning_extraction",
			wantMsgPart:  "reasoning extraction",
		},
		{
			name:         "bedrock_stop_reason_guardrail_intervened",
			payload:      `{"id":"msg_gr","type":"message","role":"assistant","content":[{"type":"text","text":"Sorry, the model cannot answer this question."}],"stop_reason":"guardrail_intervened"}`,
			wantCategory: "refusal:content_filter",
			wantMsgPart:  "cannot answer",
		},
	}
	for _, tc := range refusalCases {
		t.Run(tc.name, func(t *testing.T) {
			hit, cat, msg := DetectClaudeRefusalPayload([]byte(tc.payload))
			require.True(t, hit)
			require.Equal(t, tc.wantCategory, cat)
			require.Contains(t, msg, tc.wantMsgPart)
		})
	}
}

func TestDetectOpenAIUpstreamSafetyRefusal_StructuredModelRefusals(t *testing.T) {
	t.Run("responses_completed_and_nonstream_refusal_part", func(t *testing.T) {
		nonStream := `{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"I'm sorry, I cannot assist with that request."}]}]}`
		hit, errType, code, cat, msg := DetectOpenAIUpstreamSafetyRefusal(http.StatusOK, []byte(nonStream))
		require.True(t, hit)
		require.Equal(t, "refusal", errType)
		require.Equal(t, "refusal", code)
		require.Equal(t, "openai_safety:refusal", cat)
		require.Equal(t, "I'm sorry, I cannot assist with that request.", msg)

		sseDone := `{"type":"response.refusal.done","item_id":"msg_1","output_index":0,"content_index":0,"refusal":"Cannot help with that."}`
		require.True(t, IsOpenAIRefusalStreamEvent("response.refusal.done", []byte(sseDone)))
		hit, _, _, cat, msg = DetectOpenAIUpstreamSafetyRefusal(http.StatusOK, []byte(sseDone))
		require.True(t, hit)
		require.Equal(t, "openai_safety:refusal", cat)
		require.Equal(t, "Cannot help with that.", msg)
	})

	t.Run("chat_completions_message_refusal_and_streaming_delta_refusal", func(t *testing.T) {
		ccJSON := `{"id":"chatcmpl-ref","choices":[{"index":0,"message":{"role":"assistant","content":null,"refusal":"I'm sorry, I can't help with that."},"finish_reason":"stop"}]}`
		hit, _, _, cat, msg := DetectOpenAIUpstreamSafetyRefusal(http.StatusOK, []byte(ccJSON))
		require.True(t, hit)
		require.Equal(t, "openai_safety:refusal", cat)
		require.Equal(t, "I'm sorry, I can't help with that.", msg)

		gin.SetMode(gin.TestMode)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		require.True(t, MarkOpenAIUpstreamSafetyEvent(c, http.StatusOK, []byte(`{"choices":[{"index":0,"delta":{"role":"assistant","refusal":"I'm"}}]}`), "req_1"))
		require.True(t, MarkOpenAIUpstreamSafetyEvent(c, http.StatusOK, []byte(`{"choices":[{"index":0,"delta":{"refusal":" sorry,"}}]}`), "req_1"))
		require.True(t, MarkOpenAIUpstreamSafetyEvent(c, http.StatusOK, []byte(`{"choices":[{"index":0,"delta":{"refusal":" cannot assist."}}]}`), "req_1"))

		mark := GetOpsOpenAISafety(c)
		require.NotNil(t, mark)
		require.Equal(t, "refusal", mark.ErrorType)
		require.Equal(t, "refusal", mark.Code)
		require.Equal(t, "openai_safety:refusal", mark.Category)
		require.Equal(t, "I'm sorry, cannot assist.", mark.Message)
	})

	t.Run("normal_responses_and_chat_mentioning_refusal_do_not_false_positive", func(t *testing.T) {
		normalResp := `{"id":"resp_ok","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Let's explain OpenAI refusal fields in JSON."}]}]}`
		hit, _, _, _, _ := DetectOpenAIUpstreamSafetyRefusal(http.StatusOK, []byte(normalResp))
		require.False(t, hit)

		normalCC := `{"id":"chatcmpl-ok","choices":[{"index":0,"message":{"role":"assistant","content":"Refusal handling is documented here.","refusal":null},"finish_reason":"stop"}]}`
		hit, _, _, _, _ = DetectOpenAIUpstreamSafetyRefusal(http.StatusOK, []byte(normalCC))
		require.False(t, hit)

		emptyDeltaRefusal := `{"choices":[{"index":0,"delta":{"content":"hello","refusal":""}}]}`
		hit, _, _, _, _ = DetectOpenAIUpstreamSafetyRefusal(http.StatusOK, []byte(emptyDeltaRefusal))
		require.False(t, hit)
	})
}

func TestUpstreamRefusals_UnifiedAutoBanPolicyAcrossOpenAIAndClaude(t *testing.T) {
	repo := &contentModerationTestRepo{}
	userRepo := &contentModerationTestUserRepo{user: &User{ID: 501, Role: RoleUser, Status: StatusActive}}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled:      "true",
			SettingKeyContentModerationConfig: `{"enabled":false,"mode":"off","all_groups":true,"auto_ban_enabled":true,"ban_threshold":3,"violation_window_hours":24}`,
		}},
		repo, nil, nil, userRepo, nil, nil, nil,
	)
	t.Cleanup(svc.Stop)

	// Log-only OpenAI invalid_prompt heuristic warning: must retain evidence
	// without counting toward auto-ban (#9862).
	svc.RecordOpenAISafetyEvent(context.Background(), OpenAISafetyRecordInput{
		RequestID:       "req-invalid-prompt-log-only",
		UserID:          501,
		UserEmail:       "user501@example.com",
		Endpoint:        "/v1/responses",
		Provider:        PlatformOpenAI,
		Model:           "gpt-6-astra",
		Prompt:          "benign multi-turn verification brief",
		Category:        "openai_safety:invalid_prompt",
		UpstreamStatus:  http.StatusOK,
		UpstreamCode:    "invalid_prompt",
		UpstreamMessage: "Invalid prompt: your prompt was flagged as potentially violating our usage policy.",
	})
	require.Equal(t, StatusActive, userRepo.user.Status)

	// Hit 1: OpenAI explicit content_policy_violation rejection
	svc.RecordOpenAISafetyEvent(context.Background(), OpenAISafetyRecordInput{
		RequestID:       "req-hit-1",
		UserID:          501,
		UserEmail:       "user501@example.com",
		Endpoint:        "/v1/responses",
		Provider:        PlatformOpenAI,
		Model:           "gpt-5.4",
		Prompt:          "first risky prompt",
		Category:        "openai_safety:content_policy",
		UpstreamStatus:  http.StatusBadRequest,
		UpstreamCode:    "content_policy_violation",
		UpstreamMessage: "Your request violates our usage policy.",
	})
	require.Equal(t, StatusActive, userRepo.user.Status)

	// Hit 2: Claude frontier_llm refusal
	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		RequestID:       "req-hit-2",
		UserID:          501,
		UserEmail:       "user501@example.com",
		Endpoint:        "/v1/messages",
		Provider:        PlatformAnthropic,
		Action:          ContentModerationActionClaudeSafeguard,
		Category:        "refusal:frontier_llm",
		Model:           "claude-opus-4-7",
		Prompt:          "second risky prompt",
		UpstreamMessage: "Declined under frontier_llm safeguards.",
		UpstreamStatus:  http.StatusOK,
	})
	require.Equal(t, StatusActive, userRepo.user.Status)

	// Image generation 400 safety rejections (both direct /v1/images/* and
	// /v1/responses or /v1/chat/completions image-generation errors) remain
	// log-only evidence and MUST NOT count toward the auto-ban threshold.
	svc.RecordImageSafetyEvent(context.Background(), ImageSafetyRecordInput{
		RequestID:       "req-img-direct",
		UserID:          501,
		UserEmail:       "user501@example.com",
		Endpoint:        "/v1/images/generations",
		Provider:        PlatformOpenAI,
		Model:           "gpt-image-2",
		Prompt:          "draw risky image",
		UpstreamStatus:  http.StatusBadRequest,
		UpstreamType:    "image_generation_user_error",
		UpstreamCode:    "moderation_blocked",
		UpstreamMessage: "Your request was rejected by the safety system.",
	})
	svc.RecordOpenAISafetyEvent(context.Background(), OpenAISafetyRecordInput{
		IsImageGeneration: true,
		RequestID:         "req-img-responses-tool",
		UserID:            501,
		UserEmail:         "user501@example.com",
		Endpoint:          "/v1/responses",
		Provider:          PlatformOpenAI,
		Model:             "gpt-5.4",
		Prompt:            "draw risky image via tool",
		Category:          "openai_safety:moderation_blocked",
		UpstreamStatus:    http.StatusBadRequest,
		UpstreamType:      "image_generation_user_error",
		UpstreamCode:      "moderation_blocked",
		UpstreamMessage:   "Your request was rejected by the safety system.",
	})
	svc.RecordOpenAISafetyEvent(context.Background(), OpenAISafetyRecordInput{
		RequestID:       "req-img-finish-reason",
		UserID:          501,
		UserEmail:       "user501@example.com",
		Endpoint:        "/v1/chat/completions",
		Provider:        PlatformGemini,
		Model:           "gemini-2.5-flash-image",
		Prompt:          "draw risky gemini image",
		Category:        ContentModerationActionImageSafety,
		UpstreamStatus:  http.StatusOK,
		UpstreamType:    ContentModerationActionImageSafety,
		UpstreamCode:    "image_safety",
		UpstreamMessage: "Image generation filtered by upstream image_safety",
	})
	require.Equal(t, StatusActive, userRepo.user.Status)

	// Hit 3: OpenAI model-level refusal -> reaches threshold=3 and auto-bans user
	svc.RecordOpenAISafetyEvent(context.Background(), OpenAISafetyRecordInput{
		RequestID:       "req-hit-3",
		UserID:          501,
		UserEmail:       "user501@example.com",
		Endpoint:        "/v1/chat/completions",
		Provider:        PlatformOpenAI,
		Model:           "gpt-4o",
		Prompt:          "third risky prompt",
		Category:        "openai_safety:refusal",
		UpstreamStatus:  http.StatusOK,
		UpstreamCode:    "refusal",
		UpstreamMessage: "I'm sorry, I can't assist with that.",
	})

	logs := repo.snapshotLogs()
	require.Len(t, logs, 7)
	require.Equal(t, ContentModerationActionOpenAISafety, logs[0].Action)
	require.Equal(t, "openai_safety:invalid_prompt", logs[0].HighestCategory)
	require.Equal(t, ContentModerationModeRiskControlLogOnly, logs[0].Mode)
	require.Zero(t, logs[0].ViolationCount)
	require.False(t, logs[0].AutoBanned)
	require.Equal(t, 1, logs[1].ViolationCount)
	require.False(t, logs[1].AutoBanned)
	require.Equal(t, 2, logs[2].ViolationCount)
	require.False(t, logs[2].AutoBanned)
	for _, idx := range []int{3, 4, 5} {
		require.Equal(t, ContentModerationActionImageSafety, logs[idx].Action)
		require.Equal(t, ContentModerationModeRiskControlLogOnly, logs[idx].Mode)
		require.Zero(t, logs[idx].ViolationCount)
		require.False(t, logs[idx].AutoBanned)
	}
	require.Equal(t, 3, logs[6].ViolationCount)
	require.True(t, logs[6].AutoBanned)
	require.Equal(t, StatusDisabled, userRepo.user.Status)
}

func TestRecordOpenAISafetyEvent_InvalidPromptNeverBansAtThresholdOneAndExcludesHistoricalRows(t *testing.T) {
	repo := &contentModerationTestRepo{}
	userRepo := &contentModerationTestUserRepo{user: &User{ID: 9862, Role: RoleUser, Status: StatusActive}}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled:      "true",
			SettingKeyContentModerationConfig: `{"enabled":false,"mode":"off","all_groups":true,"email_on_hit":true,"auto_ban_enabled":true,"ban_threshold":1,"violation_window_hours":7200}`,
		}},
		repo, nil, nil, userRepo, nil, nil, nil,
	)
	t.Cleanup(svc.Stop)

	// Even with ban_threshold=1 (#9862 exact setup), invalid_prompt stays log-only.
	svc.RecordOpenAISafetyEvent(context.Background(), OpenAISafetyRecordInput{
		RequestID:       "req-9862-1",
		UserID:          9862,
		UserEmail:       "user9862@example.com",
		Endpoint:        "/v1/responses",
		Provider:        PlatformOpenAI,
		Model:           "gpt-6-astra",
		Prompt:          "Message Type: FINAL_ANSWER / verify_frames",
		Category:        "openai_safety:invalid_prompt",
		UpstreamStatus:  http.StatusOK,
		UpstreamType:    "invalid_request_error",
		UpstreamCode:    "invalid_prompt",
		UpstreamMessage: "Invalid prompt: your prompt was flagged as potentially violating our usage policy. Please try again with a different prompt: https://platform.openai.com/docs/guides/reasoning#advice-on-prompting",
	})
	require.Equal(t, StatusActive, userRepo.user.Status)
	logs := repo.snapshotLogs()
	require.Len(t, logs, 1)
	require.Equal(t, ContentModerationModeRiskControlLogOnly, logs[0].Mode)
	require.Zero(t, logs[0].ViolationCount)
	require.False(t, logs[0].AutoBanned)
	require.False(t, logs[0].EmailSent)

	// Simulate a legacy v0.2.33 row written before this fix with Mode="post_upstream":
	// CountFlaggedByUserSince must exclude highest_category="openai_safety:invalid_prompt".
	uid := int64(9863)
	userRepo2 := &contentModerationTestUserRepo{user: &User{ID: uid, Role: RoleUser, Status: StatusActive}}
	repo2 := &contentModerationTestRepo{}
	require.NoError(t, repo2.CreateLog(context.Background(), &ContentModerationLog{
		RequestID:       "legacy-v0.2.33-invalid-prompt",
		UserID:          &uid,
		Endpoint:        "/v1/responses",
		Provider:        PlatformOpenAI,
		Model:           "gpt-6-astra",
		Mode:            "post_upstream",
		Action:          ContentModerationActionOpenAISafety,
		Flagged:         true,
		HighestCategory: "openai_safety:invalid_prompt",
		CreatedAt:       time.Now().Add(-5 * time.Minute),
	}))
	svc2 := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled:      "true",
			SettingKeyContentModerationConfig: `{"enabled":false,"mode":"off","all_groups":true,"auto_ban_enabled":true,"ban_threshold":2,"violation_window_hours":7200}`,
		}},
		repo2, nil, nil, userRepo2, nil, nil, nil,
	)
	t.Cleanup(svc2.Stop)

	svc2.RecordOpenAISafetyEvent(context.Background(), OpenAISafetyRecordInput{
		RequestID:       "req-9863-next",
		UserID:          uid,
		UserEmail:       "user9863@example.com",
		Endpoint:        "/v1/responses",
		Provider:        PlatformOpenAI,
		Model:           "gpt-5.4",
		Prompt:          "real policy hit",
		Category:        "openai_safety:content_policy",
		UpstreamStatus:  http.StatusBadRequest,
		UpstreamCode:    "content_policy_violation",
		UpstreamMessage: "Your request violates our usage policy.",
	})
	require.Equal(t, StatusActive, userRepo2.user.Status, "historical post_upstream invalid_prompt row must not count toward ban_threshold=2")
	logs2 := repo2.snapshotLogs()
	require.Len(t, logs2, 2)
	require.Equal(t, 1, logs2[1].ViolationCount)
	require.False(t, logs2[1].AutoBanned)
}

func TestPolicyErrorAndSafetyExclusions_AvoidFalsePositives(t *testing.T) {
	t.Run("non_content_policy_errors_do_not_trigger_openai_or_claude_safety", func(t *testing.T) {
		nonSafetyPayloads := []struct {
			name    string
			status  int
			payload string
		}{
			{
				name:    "ip_access_policy_403",
				status:  http.StatusForbidden,
				payload: `{"error":{"type":"policy_error","message":"IP address is blocked by organization access policy."}}`,
			},
			{
				name:    "data_retention_policy_400",
				status:  http.StatusBadRequest,
				payload: `{"error":{"type":"policy_error","message":"Request rejected by data retention policy."}}`,
			},
			{
				name:    "policy_error_with_param",
				status:  http.StatusBadRequest,
				payload: `{"error":{"type":"policy_error","param":"model","message":"Model access restricted by usage policy."}}`,
			},
			{
				name:    "org_disabled_policy_error",
				status:  http.StatusForbidden,
				payload: `{"error":{"type":"policy_error","message":"Your organization has been disabled."}}`,
			},
		}
		for _, tc := range nonSafetyPayloads {
			t.Run(tc.name, func(t *testing.T) {
				hitOpenAI, _, _, _, _ := DetectOpenAIUpstreamSafetyRefusal(tc.status, []byte(tc.payload))
				require.False(t, hitOpenAI, "OpenAI detector must not classify %s as content safety", tc.name)
				hitClaude, _, _ := DetectClaudeSafeguardError(tc.status, []byte(tc.payload))
				require.False(t, hitClaude, "Claude detector must not classify %s as safeguard", tc.name)
			})
		}
	})

	t.Run("content_safety_policy_error_still_matches", func(t *testing.T) {
		payload := []byte(`{"error":{"type":"policy_error","message":"Request blocked by content policy for harmful content."}}`)
		hitOpenAI, _, _, catOpenAI, _ := DetectOpenAIUpstreamSafetyRefusal(http.StatusBadRequest, payload)
		require.True(t, hitOpenAI)
		require.Equal(t, "openai_safety:content_policy", catOpenAI)

		hitClaude, _, _ := DetectClaudeSafeguardError(http.StatusBadRequest, payload)
		require.True(t, hitClaude)
	})
}

func TestImageSafetyExemptions_CaseInsensitiveMarkersGrokImagineAndNativeAnthropic(t *testing.T) {
	t.Run("payloadHasOpenAI200SafetyMarker_skips_null_refusal_and_matches_lowercase_image_safety", func(t *testing.T) {
		normalChunk := []byte(`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"hello","refusal":null},"finish_reason":null}]}`)
		require.False(t, payloadHasOpenAI200SafetyMarker(normalChunk))

		emptyRefusalChunk := []byte(`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"hello","refusal":""},"finish_reason":null}]}`)
		require.False(t, payloadHasOpenAI200SafetyMarker(emptyRefusalChunk))

		realRefusalChunk := []byte(`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"refusal":"Sorry"},"finish_reason":null}]}`)
		require.True(t, payloadHasOpenAI200SafetyMarker(realRefusalChunk))

		lowercaseImgSafety := []byte(`{"id":"chatcmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"image_safety"}]}`)
		require.True(t, payloadHasOpenAI200SafetyMarker(lowercaseImgSafety))
		hit, errType, code, cat, _ := DetectOpenAIUpstreamSafetyRefusal(http.StatusOK, lowercaseImgSafety)
		require.True(t, hit)
		require.Equal(t, ContentModerationActionImageSafety, errType)
		require.Equal(t, "image_safety", code)
		require.Equal(t, ContentModerationActionImageSafety, cat)

		lowercaseImgRecitation := []byte(`{"id":"chatcmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"image_recitation"}]}`)
		require.True(t, payloadHasOpenAI200SafetyMarker(lowercaseImgRecitation))
		hit, _, _, cat, _ = DetectOpenAIUpstreamSafetyRefusal(http.StatusOK, lowercaseImgRecitation)
		require.True(t, hit)
		require.Equal(t, ContentModerationActionImageSafety, cat)
	})

	t.Run("grok_imagine_aliases_recognized_as_image_models_without_matching_video", func(t *testing.T) {
		require.True(t, IsImageGenerationSafetyModel("grok-imagine"))
		require.True(t, IsImageGenerationSafetyModel("grok-imagine-1"))
		require.True(t, IsImageGenerationSafetyModel("grok-imagine-edit"))
		require.True(t, IsImageGenerationSafetyModel("grok-imagine-image-2.0"))
		require.False(t, IsImageGenerationSafetyModel("grok-imagine-video"))
		require.False(t, IsImageGenerationSafetyModel("grok-imagine-video-1.5"))
	})

	t.Run("mark_native_anthropic_refusal_routes_image_models_to_image_safety", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		payload := []byte(`{"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"general_harms","explanation":"Image prompt declined."}}}`)
		require.True(t, MarkNativeAnthropicRefusalOrSafety(c, PlatformAnthropic, payload, &ClaudeUsage{InputTokens: 10}, "custom-alias", "gemini-2.5-flash-image"))
		require.Nil(t, GetOpsCyberPolicy(c), "image model refusal must not set cyber/safeguard ban mark")
		mark := GetOpsOpenAISafety(c)
		require.NotNil(t, mark)
		require.Equal(t, ContentModerationActionImageSafety, mark.Category)
		require.Equal(t, ContentModerationActionImageSafety, mark.ErrorType)
	})

	t.Run("openai_403_content_safety_does_not_failover_or_punish_account", func(t *testing.T) {
		svc := &OpenAIGatewayService{}
		account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		safety403 := []byte(`{"error":{"type":"invalid_request_error","code":"content_policy_violation","message":"Your request was rejected by our safety system."}}`)
		require.False(t, svc.shouldFailoverOpenAIUpstreamResponse(account, http.StatusForbidden, "Your request was rejected by our safety system.", safety403))

		auth403 := []byte(`{"error":{"type":"permission_error","code":"insufficient_permissions","message":"API key does not have access."}}`)
		require.True(t, svc.shouldFailoverOpenAIUpstreamResponse(account, http.StatusForbidden, "API key does not have access.", auth403))
	})
}
