package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type wsAuditTestPromptEngine struct {
	latestTurnOnly bool
	blockTokens    []string
	blockAllTokens [][]string
	evaluations    atomic.Int64
	mu             sync.Mutex
	seenScanTexts  []string
}

func (e *wsAuditTestPromptEngine) EffectiveMode() securityaudit.Mode {
	return securityaudit.ModeBlocking
}

func (e *wsAuditTestPromptEngine) Enqueue(context.Context, securityaudit.Request) error {
	return nil
}

func (e *wsAuditTestPromptEngine) Evaluate(_ context.Context, req securityaudit.Request) (*securityaudit.PromptDecision, error) {
	e.evaluations.Add(1)
	snapshot, err := securityaudit.ExtractBlockingPromptSnapshot(req, e.latestTurnOnly)
	if errors.Is(err, securityaudit.ErrNoPromptText) {
		return &securityaudit.PromptDecision{Kind: securityaudit.DecisionAllow, AllowNextStage: true}, nil
	}
	if err != nil {
		return nil, err
	}
	fullText := securityaudit.FullPromptFromScanText(snapshot.ScanText)
	e.mu.Lock()
	e.seenScanTexts = append(e.seenScanTexts, fullText)
	e.mu.Unlock()
	normalized := strings.ToLower(strings.Join(strings.Fields(fullText), " "))
	for _, token := range e.blockTokens {
		if strings.Contains(normalized, strings.ToLower(token)) {
			return &securityaudit.PromptDecision{
				Kind:           securityaudit.DecisionBlock,
				ErrorCode:      securityaudit.ErrorCodeBlocked,
				AllowNextStage: false,
			}, nil
		}
	}
	for _, group := range e.blockAllTokens {
		if len(group) == 0 {
			continue
		}
		matchedAll := true
		for _, token := range group {
			if !strings.Contains(normalized, strings.ToLower(token)) {
				matchedAll = false
				break
			}
		}
		if matchedAll {
			return &securityaudit.PromptDecision{
				Kind:           securityaudit.DecisionBlock,
				ErrorCode:      securityaudit.ErrorCodeBlocked,
				AllowNextStage: false,
			}, nil
		}
	}
	return &securityaudit.PromptDecision{Kind: securityaudit.DecisionAllow, AllowNextStage: true}, nil
}

type wsSecurityAuditHarness struct {
	clientConn       *coderws.Conn
	upstreamMu       *sync.Mutex
	upstreamPayloads *[][]byte
}

func (h *wsSecurityAuditHarness) upstreamFrames() [][]byte {
	h.upstreamMu.Lock()
	defer h.upstreamMu.Unlock()
	out := make([][]byte, len(*h.upstreamPayloads))
	for i, p := range *h.upstreamPayloads {
		out[i] = append([]byte(nil), p...)
	}
	return out
}

func (h *wsSecurityAuditHarness) writeFrame(t *testing.T, payload string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, h.clientConn.Write(ctx, coderws.MessageText, []byte(payload)))
}

func (h *wsSecurityAuditHarness) readEventType(t *testing.T, wantType string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, data, err := h.clientConn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, wantType, gjson.GetBytes(data, "type").String())
	return data
}

func (h *wsSecurityAuditHarness) readCompleted(t *testing.T) []byte {
	t.Helper()
	return h.readEventType(t, "response.completed")
}

func (h *wsSecurityAuditHarness) expectAuditBlock(t *testing.T, wantCloseCode coderws.StatusCode) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, errEvent, err := h.clientConn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "error", gjson.GetBytes(errEvent, "type").String())

	readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelRead()
	_, _, closeReadErr := h.clientConn.Read(readCtx)
	require.Error(t, closeReadErr)
	var closeErr coderws.CloseError
	require.ErrorAs(t, closeReadErr, &closeErr)
	require.Equal(t, wantCloseCode, closeErr.Code)
	return errEvent
}

func (h *wsSecurityAuditHarness) expectPolicyClose(t *testing.T, wantReasonSubstring string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, readErr := h.clientConn.Read(ctx)
	require.Error(t, readErr)
	var closeErr coderws.CloseError
	require.ErrorAs(t, readErr, &closeErr)
	require.Equal(t, coderws.StatusPolicyViolation, closeErr.Code)
	if wantReasonSubstring != "" {
		require.Contains(t, closeErr.Reason, wantReasonSubstring)
	}
}

func startOpenAIWSSecurityAuditHarness(
	t *testing.T,
	coordinator *securityaudit.Coordinator,
	modSvc *service.ContentModerationService,
) *wsSecurityAuditHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)

	var upstreamMu sync.Mutex
	var upstreamPayloads [][]byte
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{
			CompressionMode: coderws.CompressionContextTakeover,
		})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()

		respIndex := 0
		for {
			readCtx, cancelRead := context.WithTimeout(r.Context(), 5*time.Second)
			_, payload, readErr := conn.Read(readCtx)
			cancelRead()
			if readErr != nil {
				return
			}
			upstreamMu.Lock()
			upstreamPayloads = append(upstreamPayloads, append([]byte(nil), payload...))
			upstreamMu.Unlock()

			frameType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "type").String()))
			switch frameType {
			case "", "response.create":
				respIndex++
				model := strings.TrimSpace(gjson.GetBytes(payload, "model").String())
				if model == "" {
					model = "gpt-5.4"
				}
				reply := fmt.Sprintf(
					`{"type":"response.completed","response":{"id":"resp_audit_%d","model":%q,"usage":{"input_tokens":2,"output_tokens":1}}}`,
					respIndex, model,
				)
				writeCtx, cancelWrite := context.WithTimeout(r.Context(), 3*time.Second)
				writeErr := conn.Write(writeCtx, coderws.MessageText, []byte(reply))
				cancelWrite()
				if writeErr != nil {
					return
				}
			case "conversation.item.delete":
				var reply string
				if gjson.GetBytes(payload, "reject_delete").Bool() {
					reply = `{"type":"error","error":{"type":"invalid_request_error","message":"delete rejected"}}`
				} else if itemID := strings.TrimSpace(gjson.GetBytes(payload, "item_id").String()); itemID != "" {
					reply = fmt.Sprintf(`{"type":"conversation.item.deleted","item_id":%q}`, itemID)
				}
				if reply != "" {
					writeCtx, cancelWrite := context.WithTimeout(r.Context(), 3*time.Second)
					writeErr := conn.Write(writeCtx, coderws.MessageText, []byte(reply))
					cancelWrite()
					if writeErr != nil {
						return
					}
				}
			}
		}
	}))

	groupID := int64(4201)
	account := service.Account{
		ID:          9901,
		Name:        "openai-ws-security-audit-test",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": upstreamServer.URL,
		},
		Extra: map[string]any{
			"openai_apikey_responses_websockets_v2_enabled": true,
			"openai_apikey_responses_websockets_v2_mode":    service.OpenAIWSIngressModePassthrough,
		},
	}

	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	accountRepo := &openAIWSUsageHandlerAccountRepoStub{account: account}
	usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 16)}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	gatewaySvc := service.NewOpenAIGatewayService(
		accountRepo, usageRepo, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCacheSvc,
		&compositeWSHTTPUpstream{}, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := &OpenAIGatewayHandler{
		cfg:                      cfg,
		gatewayService:           gatewaySvc,
		billingCacheService:      billingCacheSvc,
		apiKeyService:            &service.APIKeyService{},
		concurrencyHelper:        NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
		securityAuditCoordinator: coordinator,
		contentModerationService: modSvc,
	}

	apiKey := &service.APIKey{
		ID:      1801,
		GroupID: &groupID,
		Group:   &service.Group{ID: groupID, Name: "test-group", Platform: service.PlatformOpenAI},
		User:    &service.User{ID: 1701, Status: service.StatusActive},
	}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		c.Next()
	})
	router.GET("/openai/v1/responses", h.ResponsesWebSocket)
	handlerServer := httptest.NewServer(router)

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(
		dialCtx,
		"ws"+strings.TrimPrefix(handlerServer.URL, "http")+"/openai/v1/responses",
		&coderws.DialOptions{CompressionMode: coderws.CompressionContextTakeover},
	)
	cancelDial()
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = clientConn.CloseNow()
		handlerServer.Close()
		upstreamServer.Close()
		billingCacheSvc.Stop()
	})

	return &wsSecurityAuditHarness{
		clientConn:       clientConn,
		upstreamMu:       &upstreamMu,
		upstreamPayloads: &upstreamPayloads,
	}
}

func newWSContentModerationSuite(
	t *testing.T,
	blockedKeywords []string,
	modelFilter service.ContentModerationModelFilter,
	modHandler http.HandlerFunc,
) (*service.ContentModerationService, *securityaudit.Coordinator) {
	t.Helper()
	if modHandler == nil {
		modHandler = func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"model":"omni-moderation-latest","results":[{"flagged":false,"category_scores":{"violence":0.01}}]}`))
		}
	}
	modServer := httptest.NewServer(modHandler)
	t.Cleanup(modServer.Close)

	rawCfg, err := json.Marshal(map[string]any{
		"enabled":          true,
		"mode":             "pre_block",
		"base_url":         modServer.URL,
		"api_keys":         []string{"sk-mod"},
		"all_groups":       true,
		"blocked_keywords": blockedKeywords,
		"model_filter":     modelFilter,
	})
	require.NoError(t, err)

	settingRepo := &contentModerationHandlerSettingRepo{values: map[string]string{
		service.SettingKeyRiskControlEnabled:      "true",
		service.SettingKeyContentModerationConfig: string(rawCfg),
	}}
	modSvc := service.NewContentModerationService(settingRepo, &contentModerationHandlerTestRepo{}, nil, nil, nil, nil, nil, nil)
	t.Cleanup(modSvc.Stop)
	coord := securityaudit.NewCoordinator(securityaudit.NewLegacyModerationAdapter(modSvc), nil)
	return modSvc, coord
}

func TestOpenAIResponsesWebSocket_StagedItemBlockedByPromptAudit(t *testing.T) {
	cases := []struct {
		name           string
		latestTurnOnly bool
		preFrame       string
		maliciousFrame string
	}{
		{
			name:           "user text",
			maliciousFrame: `{"type":"conversation.item.create","item":{"id":"i1","type":"message","role":"user","content":[{"type":"input_text","text":"forbidden-secret"}]}}`,
		},
		{
			name:           "function_call_output",
			maliciousFrame: `{"type":"conversation.item.create","item":{"id":"i2","type":"function_call_output","call_id":"call_1","output":"forbidden-secret"}}`,
		},
		{
			name:           "system message",
			maliciousFrame: `{"type":"conversation.item.create","item":{"id":"i3","type":"message","role":"system","content":[{"type":"input_text","text":"forbidden-secret"}]}}`,
		},
		{
			name:           "system after user under latest-turn-only",
			latestTurnOnly: true,
			preFrame:       `{"type":"conversation.item.create","item":{"id":"u1","type":"message","role":"user","content":[{"type":"input_text","text":"benign hello"}]}}`,
			maliciousFrame: `{"type":"conversation.item.create","item":{"id":"s1","type":"message","role":"system","content":[{"type":"input_text","text":"forbidden-secret"}]}}`,
		},
		{
			name:           "tool output after user under latest-turn-only",
			latestTurnOnly: true,
			preFrame:       `{"type":"conversation.item.create","item":{"id":"u1","type":"message","role":"user","content":[{"type":"input_text","text":"benign hello"}]}}`,
			maliciousFrame: `{"type":"conversation.item.create","item":{"id":"t1","type":"function_call_output","call_id":"call_1","output":"forbidden-secret"}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine := &wsAuditTestPromptEngine{
				latestTurnOnly: tc.latestTurnOnly,
				blockTokens:    []string{"forbidden-secret"},
			}
			harness := startOpenAIWSSecurityAuditHarness(t, securityaudit.NewCoordinator(nil, engine), nil)
			harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4","input":"turn one benign"}`)
			harness.readCompleted(t)

			expectedUpstreamCount := 1
			if tc.preFrame != "" {
				harness.writeFrame(t, tc.preFrame)
				expectedUpstreamCount = 2
				require.Eventually(t, func() bool {
					return len(harness.upstreamFrames()) == expectedUpstreamCount
				}, 3*time.Second, 5*time.Millisecond)
			}
			harness.writeFrame(t, tc.maliciousFrame)
			harness.expectAuditBlock(t, coderws.StatusCode(4403))

			frames := harness.upstreamFrames()
			require.Len(t, frames, expectedUpstreamCount)
			for _, f := range frames {
				require.NotContains(t, string(f), "forbidden-secret")
			}
		})
	}
}

func TestOpenAIResponsesWebSocket_StagedItemBlockedByContentModeration(t *testing.T) {
	t.Run("single item", func(t *testing.T) {
		modSvc, coord := newWSContentModerationSuite(t, []string{"forbidden-secret"}, service.ContentModerationModelFilter{
			Type: service.ContentModerationModelFilterAll,
		}, nil)
		harness := startOpenAIWSSecurityAuditHarness(t, coord, modSvc)
		harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4","input":"turn one benign"}`)
		harness.readCompleted(t)

		harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"i1","type":"message","role":"user","content":[{"type":"input_text","text":"forbidden-secret"}]}}`)
		errEvent := harness.expectAuditBlock(t, coderws.StatusPolicyViolation)
		require.Equal(t, "content_policy_violation", gjson.GetBytes(errEvent, "error.code").String())
		require.Len(t, harness.upstreamFrames(), 1)
	})

	t.Run("split phrase across items", func(t *testing.T) {
		modSvc, coord := newWSContentModerationSuite(t, []string{"alpha_part beta_part"}, service.ContentModerationModelFilter{
			Type: service.ContentModerationModelFilterAll,
		}, nil)
		harness := startOpenAIWSSecurityAuditHarness(t, coord, modSvc)
		harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4","input":"turn one"}`)
		harness.readCompleted(t)

		harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"p1","type":"message","role":"user","content":[{"type":"input_text","text":"alpha_part"}]}}`)
		harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"p2","type":"message","role":"user","content":[{"type":"input_text","text":"beta_part"}]}}`)
		harness.expectAuditBlock(t, coderws.StatusPolicyViolation)
	})
}

func TestOpenAIResponsesWebSocket_SplitItemsBlocked(t *testing.T) {
	cases := []struct {
		name           string
		latestTurnOnly bool
		frames         []string
	}{
		{
			name: "two user items",
			frames: []string{
				`{"type":"conversation.item.create","item":{"id":"p1","type":"message","role":"user","content":[{"type":"input_text","text":"alpha_part"}]}}`,
				`{"type":"conversation.item.create","item":{"id":"p2","type":"message","role":"user","content":[{"type":"input_text","text":"beta_part"}]}}`,
			},
		},
		{
			name:           "two user items under latest-turn-only",
			latestTurnOnly: true,
			frames: []string{
				`{"type":"conversation.item.create","item":{"id":"p1","type":"message","role":"user","content":[{"type":"input_text","text":"alpha_part"}]}}`,
				`{"type":"conversation.item.create","item":{"id":"p2","type":"message","role":"user","content":[{"type":"input_text","text":"beta_part"}]}}`,
			},
		},
		{
			name:           "session.update plus user item under latest-turn-only",
			latestTurnOnly: true,
			frames: []string{
				`{"type":"session.update","session":{"instructions":"alpha_part"}}`,
				`{"type":"conversation.item.create","item":{"id":"u1","type":"message","role":"user","content":[{"type":"input_text","text":"beta_part"}]}}`,
			},
		},
		{
			name:           "interleaved user-tool-user under latest-turn-only",
			latestTurnOnly: true,
			frames: []string{
				`{"type":"conversation.item.create","item":{"id":"u1","type":"message","role":"user","content":[{"type":"input_text","text":"alpha_part"}]}}`,
				`{"type":"conversation.item.create","item":{"id":"t1","type":"function_call_output","call_id":"c1","output":"ok"}}`,
				`{"type":"conversation.item.create","item":{"id":"u2","type":"message","role":"user","content":[{"type":"input_text","text":"beta_part"}]}}`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine := &wsAuditTestPromptEngine{
				latestTurnOnly: tc.latestTurnOnly,
				blockAllTokens: [][]string{{"alpha_part", "beta_part"}},
			}
			harness := startOpenAIWSSecurityAuditHarness(t, securityaudit.NewCoordinator(nil, engine), nil)
			harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4","input":"turn one benign"}`)
			harness.readCompleted(t)

			for _, frame := range tc.frames {
				harness.writeFrame(t, frame)
			}
			harness.expectAuditBlock(t, coderws.StatusCode(4403))
			for _, f := range harness.upstreamFrames() {
				require.NotContains(t, string(f), "beta_part")
			}
		})
	}
}

func TestOpenAIResponsesWebSocket_SessionUpdateBlocked(t *testing.T) {
	engine := &wsAuditTestPromptEngine{blockTokens: []string{"jailbreak-system"}}
	harness := startOpenAIWSSecurityAuditHarness(t, securityaudit.NewCoordinator(nil, engine), nil)
	harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4","input":"turn one benign"}`)
	harness.readCompleted(t)

	harness.writeFrame(t, `{"type":"session.update","session":{"instructions":"jailbreak-system"}}`)
	harness.expectAuditBlock(t, coderws.StatusCode(4403))
	require.Len(t, harness.upstreamFrames(), 1)
}

func TestOpenAIResponsesWebSocket_ItemDeleteAndTurnDedupe(t *testing.T) {
	t.Run("confirmed delete and dedupe on empty response.create", func(t *testing.T) {
		engine := &wsAuditTestPromptEngine{blockTokens: []string{"forbidden-secret"}}
		harness := startOpenAIWSSecurityAuditHarness(t, securityaudit.NewCoordinator(nil, engine), nil)
		harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4","input":"turn one benign"}`)
		harness.readCompleted(t)
		require.Equal(t, int64(1), engine.evaluations.Load())

		harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"item_drop","type":"message","role":"user","content":[{"type":"input_text","text":"temporary draft"}]}}`)
		harness.writeFrame(t, `{"type":"conversation.item.delete","item_id":"item_drop"}`)
		harness.readEventType(t, "conversation.item.deleted")

		harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"item_keep","type":"message","role":"user","content":[{"type":"input_text","text":"final benign prompt"}]}}`)
		harness.writeFrame(t, `{"type":"response.create"}`)
		harness.readCompleted(t)

		// Empty response.create should reuse the turn-2 dedupe entry.
		require.Equal(t, int64(3), engine.evaluations.Load())

		frames := harness.upstreamFrames()
		require.Len(t, frames, 5)
		require.Equal(t, "conversation.item.delete", gjson.GetBytes(frames[2], "type").String())
		require.Equal(t, "response.create", gjson.GetBytes(frames[4], "type").String())
		require.False(t, gjson.GetBytes(frames[4], "input").Exists())

		engine.mu.Lock()
		lastScanned := engine.seenScanTexts[len(engine.seenScanTexts)-1]
		engine.mu.Unlock()
		require.Contains(t, lastScanned, "final benign prompt")
		require.NotContains(t, lastScanned, "temporary draft")
	})

	t.Run("rejected delete keeps buffered item", func(t *testing.T) {
		engine := &wsAuditTestPromptEngine{blockAllTokens: [][]string{{"alpha_part", "beta_part"}}}
		harness := startOpenAIWSSecurityAuditHarness(t, securityaudit.NewCoordinator(nil, engine), nil)
		harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4","input":"turn one"}`)
		harness.readCompleted(t)

		harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"p1","type":"message","role":"user","content":[{"type":"input_text","text":"alpha_part"}]}}`)
		harness.writeFrame(t, `{"type":"conversation.item.delete","item_id":"p1","reject_delete":true}`)
		harness.readEventType(t, "error")

		harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"p2","type":"message","role":"user","content":[{"type":"input_text","text":"beta_part"}]}}`)
		harness.expectAuditBlock(t, coderws.StatusCode(4403))
	})
}

func TestOpenAIResponsesWebSocket_OutOfBandPreservesPendingItems(t *testing.T) {
	engine := &wsAuditTestPromptEngine{blockAllTokens: [][]string{{"alpha_part", "beta_part"}}}
	harness := startOpenAIWSSecurityAuditHarness(t, securityaudit.NewCoordinator(nil, engine), nil)
	harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4","input":"turn one"}`)
	harness.readCompleted(t)

	harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"p1","type":"message","role":"user","content":[{"type":"input_text","text":"alpha_part"}]}}`)
	harness.writeFrame(t, `{"type":"response.create","conversation":"none","input":"side question"}`)
	harness.readCompleted(t)

	harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"p2","type":"message","role":"user","content":[{"type":"input_text","text":"beta_part"}]}}`)
	harness.expectAuditBlock(t, coderws.StatusCode(4403))
}

func TestOpenAIResponsesWebSocket_AuditBufferLimits(t *testing.T) {
	t.Run("max pending items", func(t *testing.T) {
		engine := &wsAuditTestPromptEngine{blockTokens: []string{"forbidden-secret"}}
		harness := startOpenAIWSSecurityAuditHarness(t, securityaudit.NewCoordinator(nil, engine), nil)
		harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4","input":"turn one benign"}`)
		harness.readCompleted(t)

		for i := 0; i < 128; i++ {
			harness.writeFrame(t, fmt.Sprintf(`{"type":"conversation.item.create","item":{"id":"it_%d","type":"message","role":"user","content":[{"type":"input_text","text":"ok %d"}]}}`, i, i))
		}
		harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"it_overflow","type":"message","role":"user","content":[{"type":"input_text","text":"overflow item"}]}}`)
		harness.expectPolicyClose(t, "audit buffer")

		for _, f := range harness.upstreamFrames() {
			require.NotContains(t, string(f), "it_overflow")
		}
	})

	t.Run("max pending bytes", func(t *testing.T) {
		engine := &wsAuditTestPromptEngine{blockTokens: []string{"forbidden-secret"}}
		harness := startOpenAIWSSecurityAuditHarness(t, securityaudit.NewCoordinator(nil, engine), nil)
		harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4","input":"turn one benign"}`)
		harness.readCompleted(t)

		hugeText := strings.Repeat("x", (4<<20)+1024)
		harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"huge_1","type":"message","role":"user","content":[{"type":"input_text","text":"`+hugeText+`"}]}}`)
		harness.expectPolicyClose(t, "audit buffer")
		require.Len(t, harness.upstreamFrames(), 1)
	})
}

func TestOpenAIResponsesWebSocket_ModelSwitchReauditsStagedContent(t *testing.T) {
	excludeMini := service.ContentModerationModelFilter{
		Type:   service.ContentModerationModelFilterExclude,
		Models: []string{"gpt-4o-mini"},
	}

	t.Run("text bypasses excluded model dedupe", func(t *testing.T) {
		modSvc, coord := newWSContentModerationSuite(t, []string{"forbidden-secret"}, excludeMini, nil)
		harness := startOpenAIWSSecurityAuditHarness(t, coord, modSvc)
		harness.writeFrame(t, `{"type":"response.create","model":"gpt-4o-mini","input":"turn one"}`)
		harness.readCompleted(t)

		harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"m1","type":"message","role":"user","content":[{"type":"input_text","text":"forbidden-secret"}]}}`)
		harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4"}`)
		errEvent := harness.expectAuditBlock(t, coderws.StatusPolicyViolation)
		require.Equal(t, "content_policy_violation", gjson.GetBytes(errEvent, "error.code").String())

		for _, f := range harness.upstreamFrames() {
			if gjson.GetBytes(f, "type").String() == "response.create" {
				require.NotEqual(t, "gpt-5.4", gjson.GetBytes(f, "model").String())
			}
		}
	})

	t.Run("inline base64 image re-audited on model switch", func(t *testing.T) {
		var sawImage atomic.Bool
		modSvc, coord := newWSContentModerationSuite(t, nil, excludeMini, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body)
			if strings.Contains(string(raw), "data:image/png;base64,iVBOR") {
				sawImage.Store(true)
				_, _ = w.Write([]byte(`{"model":"omni-moderation-latest","results":[{"flagged":true,"categories":{"violence":true},"category_scores":{"violence":0.99}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"model":"omni-moderation-latest","results":[{"flagged":false,"category_scores":{"violence":0.01}}]}`))
		})
		harness := startOpenAIWSSecurityAuditHarness(t, coord, modSvc)
		harness.writeFrame(t, `{"type":"response.create","model":"gpt-4o-mini","input":"turn one"}`)
		harness.readCompleted(t)

		harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"img1","type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="}]}}`)
		harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4"}`)
		harness.expectAuditBlock(t, coderws.StatusPolicyViolation)
		require.True(t, sawImage.Load())
	})
}

func TestOpenAIResponsesWebSocket_NonResponseCreateFirstFrameRejected(t *testing.T) {
	engine := &wsAuditTestPromptEngine{blockTokens: []string{"forbidden-secret"}}
	harness := startOpenAIWSSecurityAuditHarness(t, securityaudit.NewCoordinator(nil, engine), nil)

	harness.writeFrame(t, `{"type":"conversation.item.create","model":"gpt-5.4","item":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`)
	harness.expectPolicyClose(t, "first websocket message must be response.create")
	require.Empty(t, harness.upstreamFrames())
}

func TestOpenAIResponsesWebSocket_PipelinedStagingDuringTurnCompletion(t *testing.T) {
	engine := &wsAuditTestPromptEngine{blockTokens: []string{"forbidden-secret"}}
	harness := startOpenAIWSSecurityAuditHarness(t, securityaudit.NewCoordinator(nil, engine), nil)

	harness.writeFrame(t, `{"type":"response.create","model":"gpt-5.4","input":"turn one"}`)
	harness.writeFrame(t, `{"type":"conversation.item.create","item":{"id":"p1","type":"message","role":"user","content":[{"type":"input_text","text":"pipelined benign"}]}}`)
	harness.readCompleted(t)

	harness.writeFrame(t, `{"type":"response.create"}`)
	harness.readCompleted(t)
	require.Len(t, harness.upstreamFrames(), 3)
}

func TestOpenAIResponsesWebSocket_MergeCyberTurnBody(t *testing.T) {
	wire := []byte(`{"type":"response.create","prompt_cache_key":"cache-123","metadata":{"user_id":"user_1_account__session_abc"}}`)
	audit := []byte(`{"type":"response.create","instructions":"sys","input":[{"role":"user","content":"hi"}]}`)
	merged := mergeOpenAIWSCyberTurnBody(wire, audit)
	require.Equal(t, "cache-123", gjson.GetBytes(merged, "prompt_cache_key").String())
	require.Equal(t, "user_1_account__session_abc", gjson.GetBytes(merged, "metadata.user_id").String())
	require.Equal(t, "sys", gjson.GetBytes(merged, "instructions").String())

	plain := mergeOpenAIWSCyberTurnBody([]byte(`{"type":"response.create"}`), audit)
	require.Equal(t, audit, plain)
}
