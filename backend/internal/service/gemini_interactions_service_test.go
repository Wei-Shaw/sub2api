//go:build unit

package service

import (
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

type interactionsHTTPStub struct {
	calls    int
	lastReq  *http.Request
	lastBody []byte
	resp     *http.Response
	err      error
}

func (s *interactionsHTTPStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	s.calls++
	s.lastReq = req
	if req.Body != nil {
		s.lastBody, _ = io.ReadAll(req.Body)
	}
	return s.resp, s.err
}

func (s *interactionsHTTPStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestGeminiForwardInteractions_NonStreamSVGLayeringAnd8K(t *testing.T) {
	gin.SetMode(gin.TestMode)
	respJSON := `{
		"id": "v1_interaction_123",
		"object": "interaction",
		"model": "gemini-nano-banana-3",
		"status": "completed",
		"outputs": [
			{"type": "image", "mime_type": "image/svg+xml", "data": "PHN2Zz48L3N2Zz4="},
			{"type": "image", "mime_type": "image/png", "data": "` + geminiTestPNG + `"}
		],
		"usage": {
			"total_input_tokens": 120,
			"total_cached_tokens": 20,
			"total_output_tokens": 3000,
			"total_thought_tokens": 250,
			"output_tokens_by_modality": [
				{"modality": "image", "tokens": 2800}
			]
		}
	}`
	stub := &interactionsHTTPStub{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"req-int-1"}},
			Body:       io.NopCloser(strings.NewReader(respJSON)),
		},
	}
	svc := &GeminiMessagesCompatService{
		cfg:          &config.Config{},
		httpUpstream: stub,
	}
	account := &Account{
		ID:       42,
		Platform: PlatformGemini,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "test-gemini-key",
			"base_url": "https://generativelanguage.googleapis.com",
		},
	}

	reqBody := []byte(`{"model":"gemini-nano-banana-3","input":"logo","generation_config":{"image_config":{"task":"svg_layering","image_size":"8K","background":"auto"}}}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(string(reqBody)))

	result, interactionID, err := svc.ForwardInteractions(context.Background(), c, account, "gemini-nano-banana-3", false, reqBody)
	require.NoError(t, err)
	require.Equal(t, "v1_interaction_123", interactionID)
	require.Equal(t, 1, stub.calls)
	require.Equal(t, "https://generativelanguage.googleapis.com/v1beta/interactions", stub.lastReq.URL.String())
	require.Equal(t, "test-gemini-key", stub.lastReq.Header.Get("x-goog-api-key"))
	require.Equal(t, HTTPUpstreamProfileLongStream, HTTPUpstreamProfileFromContext(stub.lastReq.Context()))
	require.Equal(t, "svg_layering", gjson.GetBytes(stub.lastBody, "generation_config.image_config.task").String())
	require.Equal(t, "8K", gjson.GetBytes(stub.lastBody, "generation_config.image_config.image_size").String())

	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, respJSON, rec.Body.String())
	require.Equal(t, 100, result.Usage.InputTokens)
	require.Equal(t, 20, result.Usage.CacheReadInputTokens)
	require.Equal(t, 3250, result.Usage.OutputTokens)
	require.Equal(t, 2800, result.Usage.ImageOutputTokens)
	require.Equal(t, 1, result.ImageCount)
	require.Equal(t, ImageBillingSize8K, result.ImageSize)
	require.True(t, result.ImageEndpoint)
}

func TestGeminiForwardInteractions_StreamingRasterLayersSkipsThought(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sseBody := strings.Join([]string{
		"event: interaction.created",
		`data: {"event_type":"interaction.created","interaction":{"id":"v1_stream_1","model":"gemini-nano-banana-3","status":"in_progress"}}`,
		"",
		"event: interaction.completed",
		`data: {"event_type":"interaction.completed","interaction":{"id":"v1_stream_1","model":"gemini-nano-banana-3","status":"completed","steps":[{"type":"thought","outputs":[{"type":"image","mime_type":"image/png","data":"` + geminiTestPNG + `"}]},{"type":"model_output","outputs":[{"type":"image","mime_type":"image/png","data":"` + geminiTestPNG + `"},{"type":"image","mime_type":"image/png","data":"` + geminiTestPNG + `"},{"type":"image","mime_type":"image/png","data":"` + geminiTestPNG + `"}]}],"usage":{"total_input_tokens":50,"total_output_tokens":4000,"total_thought_tokens":100,"output_tokens_by_modality":[{"modality":"image","tokens":3900}]}}}`,
		"",
		"",
	}, "\n")
	stub := &interactionsHTTPStub{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader(sseBody)),
		},
	}
	svc := &GeminiMessagesCompatService{
		cfg:          &config.Config{},
		httpUpstream: stub,
	}
	account := &Account{
		ID:       43,
		Platform: PlatformGemini,
		Type:     AccountTypeServiceAccount,
		Credentials: map[string]any{
			"auth_mode":  "apikey",
			"api_key":    "vertex-key",
			"project_id": "proj-1",
			"location":   "us",
			"model_mapping": map[string]any{
				"my-nb3": "gemini-nano-banana-3",
			},
		},
	}

	reqBody := []byte(`{"model":"my-nb3","stream":true,"input":"decompose layers","generation_config":{"image_config":{"resolution":"4K"}}}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(string(reqBody)))

	result, interactionID, err := svc.ForwardInteractions(context.Background(), c, account, "my-nb3", true, reqBody)
	require.NoError(t, err)
	require.Equal(t, "v1_stream_1", interactionID)
	require.Equal(t, "https://aiplatform.googleapis.com/v1/projects/proj-1/locations/global/interactions", stub.lastReq.URL.String())
	require.Equal(t, "gemini-nano-banana-3", gjson.GetBytes(stub.lastBody, "model").String())
	require.Equal(t, 50, result.Usage.InputTokens)
	require.Equal(t, 4100, result.Usage.OutputTokens)
	require.Equal(t, 3900, result.Usage.ImageOutputTokens)
	require.Equal(t, 3, result.ImageCount)
	require.Equal(t, ImageBillingSize4K, result.ImageSize)
	require.Contains(t, rec.Body.String(), "event: interaction.completed")
}

func TestGeminiForwardInteractions_RejectsCodeAssistOAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
	codeAssist := &Account{
		ID:       44,
		Platform: PlatformGemini,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"project_id": "code-assist-proj",
		},
	}
	require.False(t, IsGeminiInteractionsSupportedAccount(codeAssist))
	require.True(t, IsGeminiInteractionsSupportedAccount(&Account{Platform: PlatformGemini, Type: AccountTypeOAuth}))
	require.True(t, IsGeminiInteractionsSupportedAccount(&Account{Platform: PlatformGemini, Type: AccountTypeAPIKey}))
	require.True(t, IsGeminiInteractionsSupportedAccount(&Account{Platform: PlatformGemini, Type: AccountTypeServiceAccount}))
	require.False(t, IsGeminiInteractionsSupportedAccount(&Account{Platform: PlatformAntigravity, Type: AccountTypeOAuth}))

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(`{"model":"gemini-nano-banana-3","input":"hi"}`))

	_, _, err := svc.ForwardInteractions(context.Background(), c, codeAssist, "gemini-nano-banana-3", false, []byte(`{"model":"gemini-nano-banana-3","input":"hi"}`))
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestGeminiInteractions_NoDoubleCountWhenOutputsAndStepsBothPresent(t *testing.T) {
	payload := []byte(`{
		"id": "v1_dup_1",
		"outputs": [
			{"type": "image", "mime_type": "image/svg+xml", "data": "PHN2Zz48L3N2Zz4="},
			{"type": "image", "mime_type": "image/png", "data": "` + geminiTestPNG + `"}
		],
		"steps": [
			{"type": "model_output", "outputs": [
				{"type": "image", "mime_type": "image/svg+xml", "data": "PHN2Zz48L3N2Zz4="},
				{"type": "image", "mime_type": "image/png", "data": "` + geminiTestPNG + `"}
			]}
		]
	}`)
	require.Equal(t, 1, countGeminiInteractionImageOutputs(payload))
}

func TestGeminiForwardInteractions_StreamingIncrementalDeltasSkipThoughtAndPreserveID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sseBody := strings.Join([]string{
		"event: interaction.created",
		`data: {"event_type":"interaction.created","interaction":{"id":"v1_real_id","model":"gemini-nano-banana-3","status":"in_progress"}}`,
		"",
		"event: step.start",
		`data: {"event_type":"step.start","id":"evt_0","index":0,"step":{"type":"thought"}}`,
		"",
		"event: step.delta",
		`data: {"event_type":"step.delta","id":"evt_1","index":0,"delta":{"type":"image","mime_type":"image/png","data":"` + geminiTestPNG + `"}}`,
		"",
		"event: step.start",
		`data: {"event_type":"step.start","id":"evt_2","index":1,"step":{"type":"model_output"}}`,
		"",
		"event: step.delta",
		`data: {"event_type":"step.delta","id":"evt_3","index":1,"content_index":0,"delta":{"type":"image","mime_type":"image/png","data":"` + geminiTestPNG + `"}}`,
		"",
		"event: step.delta",
		`data: {"event_type":"step.delta","id":"evt_4","index":1,"content_index":1,"delta":{"type":"image","mime_type":"image/png","data":"` + geminiTestPNG + `"}}`,
		"",
		"event: step.delta",
		`data: {"event_type":"step.delta","id":"evt_5","index":1,"content_index":2,"delta":{"type":"image","mime_type":"image/png","data":"` + geminiTestPNG + `"}}`,
		"",
		"event: interaction.completed",
		`data: {"event_type":"interaction.completed","interaction":{"id":"v1_real_id","model":"gemini-nano-banana-3","status":"completed","usage":{"total_input_tokens":30,"total_output_tokens":3000,"output_tokens_by_modality":[{"modality":"image","tokens":2900}]}}}`,
		"",
		"",
	}, "\n")
	stub := &interactionsHTTPStub{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader(sseBody)),
		},
	}
	svc := &GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: stub}
	account := &Account{
		ID:          46,
		Platform:    PlatformGemini,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "k", "base_url": "https://generativelanguage.googleapis.com"},
	}

	reqBody := []byte(`{"model":"gemini-nano-banana-3","stream":true,"input":"layers","image_config":{"image_size":"8K"}}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(string(reqBody)))

	result, interactionID, err := svc.ForwardInteractions(context.Background(), c, account, "gemini-nano-banana-3", true, reqBody)
	require.NoError(t, err)
	require.Equal(t, 3, result.ImageCount)
	require.Equal(t, ImageBillingSize8K, result.ImageSize)
	require.Equal(t, "v1_real_id", interactionID)
}

func TestGeminiInteractions_ContentModerationExtractsInput(t *testing.T) {
	strBody := []byte(`{"model":"gemini-nano-banana-3","input":"forbidden text prompt"}`)
	gotStr := extractContentModerationInputCore(ContentModerationProtocolGemini, strBody, false, true, nil)
	require.Equal(t, "forbidden text prompt", gotStr.Text)

	arrBody := []byte(`{"model":"gemini-nano-banana-3","input":[{"type":"text","text":"layer this"},{"type":"image","mime_type":"image/png","data":"` + geminiTestPNG + `"},{"type":"image","uri":"https://example.test/ref.png"}]}`)
	gotArr := extractContentModerationInputCore(ContentModerationProtocolGemini, arrBody, false, true, nil)
	require.Equal(t, "layer this", gotArr.Text)
	require.Contains(t, gotArr.Images, "data:image/png;base64,"+geminiTestPNG)
	require.Contains(t, gotArr.Images, "https://example.test/ref.png")

	turnBody := []byte(`{"model":"gemini-nano-banana-3","input":[{"role":"user","content":"earlier"},{"role":"model","content":"reply"},{"role":"user","content":[{"type":"text","text":"latest turn"}]}]}`)
	gotTurn := extractContentModerationInputCore(ContentModerationProtocolGemini, turnBody, false, true, nil)
	require.Equal(t, "latest turn", gotTurn.Text)
}

func TestGeminiForwardInteractions_CustomErrorCodePolicyFailoverAndMask(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rateLimitSvc := &RateLimitService{}

	t.Run("matched custom error code triggers failover", func(t *testing.T) {
		stub := &interactionsHTTPStub{
			resp: &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":400,"message":"upstream bad request"}}`)),
			},
		}
		svc := &GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: stub, rateLimitService: rateLimitSvc}
		account := &Account{
			ID:       47,
			Platform: PlatformGemini,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                    "k",
				"base_url":                   "https://generativelanguage.googleapis.com",
				"custom_error_codes_enabled": true,
				"custom_error_codes":         []any{float64(400)},
			},
			Extra: map[string]any{
				"custom_error_codes_enabled": true,
				"custom_error_codes":         []any{float64(400)},
			},
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", nil)

		_, _, err := svc.ForwardInteractions(context.Background(), c, account, "gemini-nano-banana-3", false, []byte(`{"model":"gemini-nano-banana-3","input":"hi"}`))
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusBadRequest, failoverErr.StatusCode)
	})

	t.Run("unmatched custom error code masks 500 without failover", func(t *testing.T) {
		stub := &interactionsHTTPStub{
			resp: &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":400,"message":"secret upstream msg"}}`)),
			},
		}
		svc := &GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: stub, rateLimitService: rateLimitSvc}
		account := &Account{
			ID:       48,
			Platform: PlatformGemini,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":                    "k",
				"base_url":                   "https://generativelanguage.googleapis.com",
				"custom_error_codes_enabled": true,
				"custom_error_codes":         []any{float64(503)},
			},
			Extra: map[string]any{
				"custom_error_codes_enabled": true,
				"custom_error_codes":         []any{float64(503)},
			},
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", nil)

		_, _, err := svc.ForwardInteractions(context.Background(), c, account, "gemini-nano-banana-3", false, []byte(`{"model":"gemini-nano-banana-3","input":"hi"}`))
		require.Error(t, err)
		var failoverErr *UpstreamFailoverError
		require.NotErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.NotContains(t, rec.Body.String(), "secret upstream msg")
	})
}

func TestGeminiForwardInteractions_ImageGenerationDisabledGroupRejects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &interactionsHTTPStub{}
	svc := &GeminiMessagesCompatService{
		cfg:          &config.Config{},
		httpUpstream: stub,
	}
	account := &Account{
		ID:       45,
		Platform: PlatformGemini,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "k",
		},
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", nil)
	withGeminiImageGateAPIKey(c, imageDisabledGroup())

	_, _, err := svc.ForwardInteractions(context.Background(), c, account, "gemini-nano-banana-3", false, []byte(`{"model":"gemini-nano-banana-3","input":"logo"}`))
	require.Error(t, err)
	require.Zero(t, stub.calls)
	requireGeminiImagePermissionError(t, rec, "INVALID_ARGUMENT")
}

func TestGeminiForwardInteractions_ResponseFormat8KBillingAndCamelCaseUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	respJSON := `{
		"id": "v1_rf_8k",
		"object": "interaction",
		"model": "gemini-nano-banana-3",
		"status": "completed",
		"outputs": [
			{"type": "image", "mimeType": "image/png", "data": "` + geminiTestPNG + `"}
		],
		"usage_metadata": {
			"totalInputTokens": 200,
			"totalCachedTokens": 50,
			"totalOutputTokens": 4500,
			"totalThoughtTokens": 300,
			"outputTokensByModality": [
				{"modality": "IMAGE", "tokenCount": 4200}
			]
		}
	}`
	stub := &interactionsHTTPStub{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(respJSON)),
		},
	}
	svc := &GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: stub}
	account := &Account{
		ID:          49,
		Platform:    PlatformGemini,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "k", "base_url": "https://generativelanguage.googleapis.com"},
	}

	reqBody := []byte(`{"model":"gemini-nano-banana-3","input":"upscale","response_format":{"type":"image","image_size":"8K"}}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(string(reqBody)))

	result, interactionID, err := svc.ForwardInteractions(context.Background(), c, account, "gemini-nano-banana-3", false, reqBody)
	require.NoError(t, err)
	require.Equal(t, "v1_rf_8k", interactionID)
	require.Equal(t, 1, result.ImageCount)
	require.Equal(t, ImageBillingSize8K, result.ImageSize)
	require.Equal(t, 150, result.Usage.InputTokens)
	require.Equal(t, 50, result.Usage.CacheReadInputTokens)
	require.Equal(t, 4800, result.Usage.OutputTokens)
	require.Equal(t, 4200, result.Usage.ImageOutputTokens)
}

func TestGeminiForwardInteractions_FailedStreamAndTextOnlyDoNotPhantomChargeImage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("sse error or failed interaction does not fall back to 1 image and records ops stream error", func(t *testing.T) {
		sseBody := strings.Join([]string{
			"event: interaction.created",
			`data: {"event_type":"interaction.created","interaction":{"id":"v1_fail_1","model":"gemini-nano-banana-3","status":"in_progress"}}`,
			"",
			"event: error",
			`data: {"event_type":"error","error":{"code":"invalid_request","message":"Unsupported SVG parameter combination"}}`,
			"",
			"",
		}, "\n")
		stub := &interactionsHTTPStub{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(sseBody)),
			},
		}
		svc := &GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: stub}
		account := &Account{
			ID:          50,
			Platform:    PlatformGemini,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k", "base_url": "https://generativelanguage.googleapis.com"},
		}
		reqBody := []byte(`{"model":"gemini-nano-banana-3","stream":true,"input":"bad","response_format":{"type":"image","image_size":"8K"}}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(string(reqBody)))

		result, interactionID, err := svc.ForwardInteractions(context.Background(), c, account, "gemini-nano-banana-3", true, reqBody)
		require.NoError(t, err)
		require.Empty(t, interactionID, "failed interaction must not be bound for continuation")
		require.Zero(t, result.ImageCount, "failed stream with 0 images must not trigger 1-image fallback")
		require.False(t, result.ImageEndpoint)

		streamErr, ok := GetOpsStreamError(c)
		require.True(t, ok)
		require.True(t, streamErr.RequestScoped)
		require.Equal(t, http.StatusBadRequest, streamErr.IntendedStatus)
		require.Contains(t, streamErr.Message, "Unsupported SVG parameter combination")
	})

	t.Run("completed text-only output on image model bills zero images", func(t *testing.T) {
		respJSON := `{
			"id": "v1_text_only",
			"object": "interaction",
			"model": "gemini-nano-banana-3",
			"status": "completed",
			"outputs": [
				{"type": "text", "text": "I can answer your text question without generating an image."}
			],
			"usage": {"total_input_tokens": 12, "total_output_tokens": 18}
		}`
		stub := &interactionsHTTPStub{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(respJSON)),
			},
		}
		svc := &GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: stub}
		account := &Account{
			ID:          51,
			Platform:    PlatformGemini,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k", "base_url": "https://generativelanguage.googleapis.com"},
		}
		reqBody := []byte(`{"model":"gemini-nano-banana-3","input":"hello"}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(string(reqBody)))

		result, interactionID, err := svc.ForwardInteractions(context.Background(), c, account, "gemini-nano-banana-3", false, reqBody)
		require.NoError(t, err)
		require.Equal(t, "v1_text_only", interactionID)
		require.Zero(t, result.ImageCount)
		require.False(t, result.ImageEndpoint)
		require.Equal(t, 12, result.Usage.InputTokens)
		require.Equal(t, 18, result.Usage.OutputTokens)
	})
}
