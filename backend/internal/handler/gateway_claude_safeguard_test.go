package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type captureModerationRepo struct {
	mu   sync.Mutex
	logs []service.ContentModerationLog
}

func (r *captureModerationRepo) CreateLog(_ context.Context, log *service.ContentModerationLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if log != nil {
		log.ID = int64(len(r.logs) + 1)
		r.logs = append(r.logs, *log)
	}
	return nil
}

func (r *captureModerationRepo) UpdateLogEmailSent(context.Context, int64, bool) error {
	return nil
}

func (r *captureModerationRepo) SearchModerationAccounts(context.Context, service.ContentModerationAccountSearchFilter) ([]service.ContentModerationExcludedAccount, error) {
	return nil, nil
}

func (r *captureModerationRepo) ListModerationAccountsByIDs(context.Context, []int64) ([]service.ContentModerationExcludedAccount, error) {
	return nil, nil
}

func (r *captureModerationRepo) ListLogs(context.Context, service.ContentModerationLogFilter) ([]service.ContentModerationLog, *pagination.PaginationResult, error) {
	return nil, nil, nil
}

func (r *captureModerationRepo) CountFlaggedByUserSince(context.Context, int64, time.Time, bool) (int, error) {
	return 0, nil
}

func (r *captureModerationRepo) CleanupExpiredLogs(context.Context, time.Time, time.Time) (*service.ContentModerationCleanupResult, error) {
	return &service.ContentModerationCleanupResult{}, nil
}

func (r *captureModerationRepo) snapshot() []service.ContentModerationLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]service.ContentModerationLog, len(r.logs))
	copy(out, r.logs)
	return out
}

type staticHandlerSettingRepo struct {
	values map[string]string
}

func (r *staticHandlerSettingRepo) Get(ctx context.Context, key string) (*service.Setting, error) {
	v, err := r.GetValue(ctx, key)
	if err != nil {
		return nil, err
	}
	return &service.Setting{Key: key, Value: v}, nil
}

func (r *staticHandlerSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if v, ok := r.values[key]; ok {
		return v, nil
	}
	return "", service.ErrSettingNotFound
}

func (r *staticHandlerSettingRepo) Set(context.Context, string, string) error { return nil }
func (r *staticHandlerSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = r.values[k]
	}
	return out, nil
}
func (r *staticHandlerSettingRepo) SetMultiple(context.Context, map[string]string) error { return nil }
func (r *staticHandlerSettingRepo) GetAll(context.Context) (map[string]string, error) {
	return r.values, nil
}
func (r *staticHandlerSettingRepo) Delete(context.Context, string) error { return nil }

func TestOpenAIGatewayHandler_RecordCyberPolicyAndOpenAISafetyCapturePrompt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	modRepo := &captureModerationRepo{}
	cmSvc := service.NewContentModerationService(
		&staticHandlerSettingRepo{values: map[string]string{service.SettingKeyRiskControlEnabled: "true"}},
		modRepo, nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(cmSvc.Stop)

	h := &OpenAIGatewayHandler{contentModerationService: cmSvc}
	apiKey := &service.APIKey{
		ID:   9,
		Name: "dev-key",
		User: &service.User{ID: 77, Email: "dev@example.com"},
	}
	account := &service.Account{ID: 3, Platform: service.PlatformOpenAI}

	t.Run("cyber_policy_records_user_prompt_with_preserved_url", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		body := []byte(`{"model":"gpt-6.3-astra","messages":[{"role":"user","content":"测试 https://target.example.com/admin?token=tok_secret_123 的越权漏洞"}]}`)

		service.MarkOpsCyberPolicy(c, service.CyberPolicyMark{
			Code:           "cyber_policy",
			Message:        "This content was flagged for possible cybersecurity risk. Apply via https://openai.com/form/cyber",
			Body:           `{"type":"response.failed","response":{"error":{"code":"cyber_policy"}}}`,
			UpstreamStatus: http.StatusOK,
		})
		h.recordCyberPolicyIfMarked(c, apiKey, account, nil, "gpt-6.3-astra", false, body, service.ChannelUsageFields{}, "")

		require.Eventually(t, func() bool {
			return len(modRepo.snapshot()) == 1
		}, 2*time.Second, 10*time.Millisecond)

		log := modRepo.snapshot()[0]
		require.Equal(t, service.ContentModerationActionCyberPolicy, log.Action)
		require.Contains(t, log.InputExcerpt, "https://target.example.com/admin?token=[已脱敏]")
		require.NotContains(t, log.InputExcerpt, "tok_secret_123")
		require.Contains(t, log.Error, "https://openai.com/form/cyber")
	})

	t.Run("openai_safety_records_ordinary_model_safety_rejection", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		body := []byte(`{"model":"gpt-5.4","input":"sensitive reasoning prompt"}`)

		require.True(t, service.MarkOpenAIUpstreamSafetyEvent(
			c,
			http.StatusBadRequest,
			[]byte(`{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"Your prompt was flagged as potentially violating our usage policy."}}`),
			"req_up_1",
		))
		h.recordOpenAISafetyIfMarked(c, apiKey, account, "gpt-5.4", body)

		require.Eventually(t, func() bool {
			return len(modRepo.snapshot()) == 2
		}, 2*time.Second, 10*time.Millisecond)

		log := modRepo.snapshot()[1]
		require.Equal(t, service.ContentModerationActionOpenAISafety, log.Action)
		require.Equal(t, "openai_safety:invalid_prompt", log.HighestCategory)
		require.Equal(t, service.ContentModerationModeRiskControlLogOnly, log.Mode)
		require.Zero(t, log.ViolationCount)
		require.False(t, log.AutoBanned)
		require.Equal(t, "sensitive reasoning prompt", log.InputExcerpt)
		require.Contains(t, log.Error, "code=invalid_prompt")
	})
}

func TestGatewayHandler_RecordClaudeSafeguardParityWithCyberPolicy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	modRepo := &captureModerationRepo{}
	cmSvc := service.NewContentModerationService(
		&staticHandlerSettingRepo{values: map[string]string{service.SettingKeyRiskControlEnabled: "true"}},
		modRepo, nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(cmSvc.Stop)

	h := &GatewayHandler{contentModerationService: cmSvc}
	apiKey := &service.APIKey{
		ID:     15,
		UserID: 88,
		Name:   "claude-key",
		User:   &service.User{ID: 88, Email: "claude@example.com"},
	}
	account := &service.Account{ID: 5, Platform: service.PlatformAnthropic}

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	body := []byte(`{"model":"claude-opus-4-6","messages":[{"role":"user","content":"分析 https://corp.example.com/exploit.bin 样本"}]}`)

	require.True(t, service.MarkClaudeRefusalPayload(
		c,
		service.PlatformAnthropic,
		[]byte(`{"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"Declined for cyber safety.","fallback_credit_token":"tk_ref_secret999"}},"usage":{"output_tokens":12}}`),
		&service.ClaudeUsage{InputTokens: 90, OutputTokens: 12},
	))

	h.recordGatewayCyberPolicyIfMarked(c, apiKey, account, nil, "claude-opus-4-6", false, body, service.PlatformAnthropic, time.Now(), service.ChannelUsageFields{})

	require.Eventually(t, func() bool {
		return len(modRepo.snapshot()) == 1
	}, 2*time.Second, 10*time.Millisecond)

	log := modRepo.snapshot()[0]
	require.Equal(t, service.ContentModerationActionClaudeSafeguard, log.Action)
	require.Equal(t, "refusal:cyber", log.HighestCategory)
	require.Equal(t, service.PlatformAnthropic, log.Provider)
	require.Contains(t, log.InputExcerpt, "分析 https://corp.example.com/exploit.bin 样本")
	require.Contains(t, log.Error, "Declined for cyber safety.")
	require.NotContains(t, log.Error, "tk_ref_secret999")
}

func TestGatewayHandler_ResponsesRejectsCyberSessionBlockedForNonPoolGroup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	gatewayCache := testutil.NewRedisGatewayCache(t)
	settingRepo := &staticHandlerSettingRepo{values: map[string]string{
		service.SettingKeyCyberSessionBlockEnabled:    "true",
		service.SettingKeyCyberSessionBlockTTLSeconds: "60",
	}}
	settingSvc := service.NewSettingService(settingRepo, nil)
	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1

	groupID := int64(3101)
	anthropicGroup := &service.Group{
		ID:               groupID,
		Name:             "anthropic-non-pool",
		Platform:         service.PlatformAnthropic,
		Status:           service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard,
		RateMultiplier:   1,
	}
	bs := service.NewBillingService(cfg, nil)
	gwSvc := service.NewGatewayService(
		nil, nil, nil, nil, nil, nil, nil, gatewayCache, cfg, nil, nil, bs, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, settingSvc, nil, nil, nil, nil, nil, nil,
	)
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)

	h := &GatewayHandler{
		gatewayService:      gwSvc,
		settingService:      settingSvc,
		billingCacheService: billingCache,
		concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(&concurrencyCacheMock{
			acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		}), SSEPingFormatClaude, 0),
		cfg: cfg,
	}

	body := `{"model":"claude-opus-4-6","input":"continue blocked session"}`
	seedReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	seedReq.Header.Set("X-Claude-Code-Session-Id", "550e8400-e29b-41d4-a716-446655440000")
	seedCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	seedCtx.Request = seedReq

	apiKey := &service.APIKey{
		ID:      88,
		UserID:  501,
		GroupID: &groupID,
		Group:   anthropicGroup,
		User:    &service.User{ID: 501, Concurrency: 5, Balance: 100, Status: service.StatusActive},
	}
	block := buildCyberSessionBlock(apiKey.ID, seedCtx, []byte(body))
	require.NotEmpty(t, block.Keys)
	h.markGatewayCyberSessionBlocked(context.Background(), block)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("X-Claude-Code-Session-Id", "550e8400-e29b-41d4-a716-446655440000")
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, anthropicGroup))
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 501, Concurrency: 5})

	h.Responses(c)

	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "session_blocked_by_cyber_policy")
}

func TestWriteCyberSessionBlockedResponse_EmitsSSEWhenStreamAlreadyCommitted(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("responses_committed_sse", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.WriteHeader(http.StatusOK)
		_, _ = c.Writer.Write([]byte(": ping\n\n"))

		writeCyberSessionBlockedResponse(c, cyberBlockFormatResponses)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "event: response.failed\ndata: {")
		require.Contains(t, rec.Body.String(), "session_blocked_by_cyber_policy")
	})

	t.Run("anthropic_committed_sse", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.WriteHeader(http.StatusOK)
		_, _ = c.Writer.Write([]byte(": ping\n\n"))

		writeCyberSessionBlockedResponse(c, cyberBlockFormatAnthropic)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "event:error")
		require.Contains(t, rec.Body.String(), "permission_error")
	})

	t.Run("chat_completions_committed_sse", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.WriteHeader(http.StatusOK)
		_, _ = c.Writer.Write([]byte(": ping\n\n"))

		writeCyberSessionBlockedResponse(c, cyberBlockFormatChat)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "data: {")
		require.Contains(t, rec.Body.String(), "session_blocked_by_cyber_policy")
	})
}

func TestGatewayHandler_RecordOpenAISafetyOnNonClaudeAnthropicRefusal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	modRepo := &captureModerationRepo{}
	cmSvc := service.NewContentModerationService(
		&staticHandlerSettingRepo{values: map[string]string{service.SettingKeyRiskControlEnabled: "true"}},
		modRepo, nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(cmSvc.Stop)

	h := &GatewayHandler{contentModerationService: cmSvc}
	apiKey := &service.APIKey{
		ID:     21,
		UserID: 99,
		Name:   "compat-key",
		User:   &service.User{ID: 99, Email: "compat@example.com"},
	}
	account := &service.Account{ID: 6, Platform: service.PlatformKimi}

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	body := []byte(`{"model":"kimi-k2","messages":[{"role":"user","content":"dangerous request"}]}`)

	require.True(t, service.MarkNativeAnthropicRefusalOrSafety(
		c,
		service.PlatformKimi,
		[]byte(`{"type":"message_delta","delta":{"stop_reason":"refusal"}}`),
		&service.ClaudeUsage{InputTokens: 30, OutputTokens: 4},
		"kimi-k2",
	))
	h.recordGatewayOpenAISafetyIfMarked(c, apiKey, account, "kimi-k2", body)

	require.Eventually(t, func() bool {
		return len(modRepo.snapshot()) == 1
	}, 2*time.Second, 10*time.Millisecond)

	log := modRepo.snapshot()[0]
	require.Equal(t, service.ContentModerationActionOpenAISafety, log.Action)
	require.Equal(t, "openai_safety:refusal", log.HighestCategory)
	require.Equal(t, "post_upstream", log.Mode)
	require.Equal(t, 1, log.ViolationCount)
	require.Equal(t, service.PlatformKimi, log.Provider)
	require.Equal(t, "dangerous request", log.InputExcerpt)
}

func TestOpenAIGatewayHandler_ImageGeneration400SafetyExcludedFromBanCount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	modRepo := &captureModerationRepo{}
	cmSvc := service.NewContentModerationService(
		&staticHandlerSettingRepo{values: map[string]string{service.SettingKeyRiskControlEnabled: "true"}},
		modRepo, nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(cmSvc.Stop)

	h := &OpenAIGatewayHandler{contentModerationService: cmSvc}
	apiKey := &service.APIKey{
		ID:     31,
		UserID: 105,
		Name:   "img-key",
		User:   &service.User{ID: 105, Email: "img@example.com"},
	}
	account := &service.Account{ID: 8, Platform: service.PlatformOpenAI}

	t.Run("explicit_responses_image_generation_tool_400_stays_log_only_image_safety", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		body := []byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation"}],"input":"draw restricted scene"}`)

		require.True(t, service.MarkOpenAIUpstreamSafetyEvent(
			c,
			http.StatusBadRequest,
			[]byte(`{"error":{"type":"invalid_request_error","code":"moderation_blocked","message":"Your request was rejected by the safety system."}}`),
			"req_img_400",
		))
		h.recordOpenAISafetyIfMarked(c, apiKey, account, "gpt-5.4", body)

		require.Eventually(t, func() bool {
			return len(modRepo.snapshot()) == 1
		}, 2*time.Second, 10*time.Millisecond)

		log := modRepo.snapshot()[0]
		require.Equal(t, service.ContentModerationActionImageSafety, log.Action)
		require.Equal(t, service.ContentModerationModeRiskControlLogOnly, log.Mode)
		require.Zero(t, log.ViolationCount)
		require.False(t, log.AutoBanned)
	})

	t.Run("aliased_upstream_image_model_and_codex_sse_failed_stay_log_only_image_safety", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set(service.OpsUpstreamModelKey, "gpt-image-2")
		body := []byte(`{"model":"custom-draw-alias","messages":[{"role":"user","content":"draw restricted"}]}`)

		require.True(t, service.MarkOpenAIUpstreamSafetyEvent(
			c,
			http.StatusBadRequest,
			[]byte(`{"error":{"type":"invalid_request_error","code":"content_policy_violation","message":"Your request was rejected by the safety system."}}`),
			"req_alias_img_400",
		))
		h.recordOpenAISafetyIfMarked(c, apiKey, account, "custom-draw-alias", body)

		require.Eventually(t, func() bool {
			return len(modRepo.snapshot()) == 2
		}, 2*time.Second, 10*time.Millisecond)

		log := modRepo.snapshot()[1]
		require.Equal(t, service.ContentModerationActionImageSafety, log.Action)
		require.Equal(t, service.ContentModerationModeRiskControlLogOnly, log.Mode)
		require.Zero(t, log.ViolationCount)
	})

	t.Run("codex_passive_image_gen_namespace_text_400_still_counts_as_openai_safety", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		body := []byte(`{"model":"gpt-5.4","tools":[{"type":"namespace","name":"image_gen"}],"input":"text prompt violating usage policy"}`)

		require.True(t, service.MarkOpenAIUpstreamSafetyEvent(
			c,
			http.StatusBadRequest,
			[]byte(`{"error":{"type":"invalid_request_error","code":"content_policy_violation","message":"Your request violates our usage policy."}}`),
			"req_txt_400",
		))
		h.recordOpenAISafetyIfMarked(c, apiKey, account, "gpt-5.4", body)

		require.Eventually(t, func() bool {
			return len(modRepo.snapshot()) == 3
		}, 2*time.Second, 10*time.Millisecond)

		log := modRepo.snapshot()[2]
		require.Equal(t, service.ContentModerationActionOpenAISafety, log.Action)
		require.Equal(t, "openai_safety:content_policy", log.HighestCategory)
		require.Equal(t, "post_upstream", log.Mode)
		require.Equal(t, 1, log.ViolationCount)
	})

	t.Run("aliased_upstream_image_model_200_refusal_stays_log_only_image_safety", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set(service.OpsUpstreamModelKey, "gpt-image-2")
		body := []byte(`{"model":"custom-draw-alias","messages":[{"role":"user","content":"draw restricted"}]}`)

		require.True(t, service.MarkOpenAIUpstreamSafetyEvent(
			c,
			http.StatusOK,
			[]byte(`{"id":"chatcmpl-ref","choices":[{"index":0,"message":{"role":"assistant","content":null,"refusal":"I cannot generate that image."},"finish_reason":"refusal"}]}`),
			"req_alias_img_200_refusal",
		))
		h.recordOpenAISafetyIfMarked(c, apiKey, account, "custom-draw-alias", body)

		require.Eventually(t, func() bool {
			return len(modRepo.snapshot()) == 4
		}, 2*time.Second, 10*time.Millisecond)

		log := modRepo.snapshot()[3]
		require.Equal(t, service.ContentModerationActionImageSafety, log.Action)
		require.Equal(t, service.ContentModerationModeRiskControlLogOnly, log.Mode)
		require.Zero(t, log.ViolationCount)
		require.False(t, log.AutoBanned)
	})

	t.Run("delegated_failover_error_clears_openai_safety_mark_without_recording", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		service.MarkOpsOpenAISafety(c, service.OpenAISafetyMark{
			UpstreamStatus: http.StatusBadRequest,
			Code:           "content_policy_violation",
			Category:       "openai_safety:content_policy",
			Message:        "Rejected by intermediate relay",
		})
		gw := &GatewayHandler{openAIHandler: h}
		gw.recordDelegatedCyberPolicyIfMarked(
			c,
			apiKey,
			account,
			nil,
			"gpt-5.4",
			true,
			&service.UpstreamFailoverError{StatusCode: http.StatusForbidden},
			[]byte(`{"model":"gpt-5.4","input":"hello"}`),
			service.ChannelUsageFields{},
		)
		require.Nil(t, service.GetOpsOpenAISafety(c))
		require.Len(t, modRepo.snapshot(), 4)
	})

	t.Run("non_safety_invalid_prompt_is_not_marked_or_recorded", func(t *testing.T) {
		for _, payload := range []string{
			`{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"Upstream service temporarily unavailable"}}`,
			`{"type":"response.failed","response":{"status":"failed","error":{"code":"invalid_prompt","message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'."}}}`,
		} {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			require.False(t, service.MarkOpenAIUpstreamSafetyEvent(c, http.StatusOK, []byte(payload), "req_non_safety"))
			h.recordOpenAISafetyIfMarked(c, apiKey, account, "gpt-6-astra", []byte(`{"model":"gpt-6-astra","input":"hello"}`))
		}
		require.Len(t, modRepo.snapshot(), 4)
	})
}
