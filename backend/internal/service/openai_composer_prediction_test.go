package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestIsCodexComposerPredictionRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newCtx := func(header string) *gin.Context {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		if header != "" {
			req.Header.Set(openAIWSTurnMetadataHeader, header)
		}
		c.Request = req
		return c
	}

	require.True(t, IsCodexComposerPredictionRequest(newCtx(`{"thread_source":"composer_predictions"}`), nil))
	require.True(t, IsCodexComposerPredictionRequest(newCtx(`{"turn_trigger":" COMPOSER_PREDICTIONS "}`), nil))
	require.True(t, IsCodexComposerPredictionRequest(newCtx(""), []byte(`{"client_metadata":{"x-codex-turn-metadata":"{\"thread_source\":\"composer_predictions\",\"turn_trigger\":\"composer_predictions\"}"}}`)))
	require.False(t, IsCodexComposerPredictionRequest(newCtx(`{"thread_source":"user","turn_trigger":"turn"}`), nil))
	require.False(t, IsCodexComposerPredictionRequest(newCtx(`{malformed`), nil))
	require.False(t, IsCodexComposerPredictionRequest(newCtx(""), nil))
	require.False(t, IsCodexComposerPredictionRequest(nil, nil))
}

func TestRequestTypeComposerPrediction(t *testing.T) {
	rt, err := ParseUsageRequestType(" COMPOSER_PREDICTION ")
	require.NoError(t, err)
	require.Equal(t, RequestTypeComposerPrediction, rt)
	require.Equal(t, rt, RequestTypeFromInt16(6))
	require.True(t, rt.IsValid())
	require.Equal(t, "composer_prediction", rt.String())
	log := &UsageLog{RequestType: rt, Stream: true, OpenAIWSMode: true}
	log.SyncRequestTypeAndLegacyFields()
	require.Equal(t, rt, log.EffectiveRequestType())
	require.True(t, log.Stream)
	require.True(t, log.OpenAIWSMode)
}

func TestOpenAIGatewayServiceRecordUsage_ComposerPredictionFreeBilling(t *testing.T) {
	for _, tc := range []struct {
		name                                         string
		enabled, prediction, subscription, cyber, ws bool
		candidate                                    string
		apiKey, stale, cold                          bool
		wantType                                     RequestType
		free                                         bool
	}{
		{name: "disabled HTTP", prediction: true, candidate: "official", wantType: RequestTypeComposerPrediction},
		{name: "disabled WS", prediction: true, candidate: "official", ws: true, wantType: RequestTypeComposerPrediction},
		{name: "enabled balance", enabled: true, prediction: true, candidate: "official", ws: true, wantType: RequestTypeComposerPrediction, free: true},
		{name: "enabled subscription", enabled: true, prediction: true, candidate: "official", subscription: true, wantType: RequestTypeComposerPrediction, free: true},
		{name: "label only", enabled: true, prediction: true, wantType: RequestTypeComposerPrediction},
		{name: "non-OAuth account", enabled: true, prediction: true, candidate: "official", apiKey: true, wantType: RequestTypeComposerPrediction},
		{name: "custom prompt", enabled: true, prediction: true, candidate: "custom", wantType: RequestTypeComposerPrediction},
		{name: "stale prompt", enabled: true, prediction: true, candidate: "official", stale: true, wantType: RequestTypeComposerPrediction},
		{name: "cold fetch failure", enabled: true, prediction: true, candidate: "official", cold: true, wantType: RequestTypeComposerPrediction},
		{name: "normal WS", enabled: true, ws: true, wantType: RequestTypeWSV2},
		{name: "cyber takes priority", prediction: true, candidate: "official", cyber: true, wantType: RequestTypeCyberBlocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			userRepo := &openAIRecordUsageUserRepoStub{}
			subRepo := &openAIRecordUsageSubRepoStub{}
			quota := &openAIRecordUsageAPIKeyQuotaStub{}
			svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, subRepo, nil)
			svc.settingService = NewSettingService(&codexPolicyMigrationRepoStub{values: map[string]string{
				SettingKeyFreeCodexComposerPredictions: strconv.FormatBool(tc.enabled),
			}}, &config.Config{})
			group := &Group{ID: 4, Platform: PlatformOpenAI, RateMultiplier: 1}
			cache := newEmptyChannelCache()
			cache.channelByGroupID[group.ID] = &Channel{ID: 1, Status: StatusActive, ApplyPricingToAccountStats: true}
			cache.groupPlatform[group.ID] = group.Platform
			cache.loadedAt = time.Now()
			svc.channelService = &ChannelService{}
			svc.channelService.cache.Store(cache)
			svc.resolver = NewModelPricingResolver(svc.channelService, svc.billingService)
			user := &User{ID: 1}
			input := &OpenAIRecordUsageInput{
				Result:             &OpenAIForwardResult{RequestID: "rid-cp", Model: "gpt-5.1", Usage: OpenAIUsage{InputTokens: 2000, OutputTokens: 120}, Stream: true, OpenAIWSMode: tc.ws},
				APIKey:             &APIKey{ID: 2, User: user, GroupID: &group.ID, Group: group, Quota: 100, RateLimit5h: 10},
				APIKeyService:      quota,
				User:               user,
				Account:            &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
				ComposerPrediction: CodexPrediction{marked: tc.prediction, candidate: tc.candidate},
				CyberBlocked:       tc.cyber,
			}
			if tc.apiKey {
				input.Account.Type = AccountTypeAPIKey
			}
			entry := predictionEntry{config: &predictionConfig{Prompt: "official", fetched: time.Now()}, retryAt: time.Now().Add(time.Minute)}
			if tc.stale {
				entry.err = errPredictionConfig
			}
			if !tc.cold {
				svc.predictions.store(group.ID, entry)
			}
			if tc.subscription {
				group.SubscriptionType = SubscriptionTypeSubscription
				input.Subscription = &UserSubscription{ID: 5}
			}
			require.NoError(t, svc.RecordUsage(context.Background(), input))
			log := usageRepo.lastLog
			require.NotNil(t, log)
			require.Equal(t, tc.wantType, log.EffectiveRequestType())
			require.Equal(t, tc.ws, log.OpenAIWSMode)
			require.Equal(t, 2000, log.InputTokens)
			require.Equal(t, 120, log.OutputTokens)
			require.Positive(t, log.TotalCost)
			require.NotNil(t, log.AccountStatsCost)
			require.Equal(t, log.TotalCost, *log.AccountStatsCost)
			if tc.subscription {
				require.Equal(t, BillingTypeSubscription, log.BillingType)
			}
			if tc.free {
				require.Zero(t, log.ActualCost)
				require.Zero(t, userRepo.deductCalls)
				require.Zero(t, subRepo.incrementCalls)
				require.Zero(t, quota.quotaCalls)
				require.Zero(t, quota.rateLimitCalls)
			} else {
				require.Positive(t, log.ActualCost)
				require.Equal(t, 1, userRepo.deductCalls)
				require.Equal(t, log.ActualCost, userRepo.lastAmount)
				require.Equal(t, 1, quota.quotaCalls)
				require.Equal(t, 1, quota.rateLimitCalls)
			}
		})
	}
}
