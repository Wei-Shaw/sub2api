package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRedactContentModerationSecrets_PreservesNormalURLsAndRedactsCredentials(t *testing.T) {
	input := strings.Join([]string{
		"访问 https://www.anthropic.com/legal/aup 与 https://platform.openai.com/docs/guides/safety/moderation/overview/quickstart 排查",
		"带参链接 https://claude.com/form/cyber-use-case?token=sec_tok_987654&utm_source=cli",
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
