package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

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

func TestOpenAIGatewayServiceRecordUsage_ComposerPredictionFreeBilling(t *testing.T) {
	usage := OpenAIUsage{InputTokens: 2000, OutputTokens: 120}

	t.Run("default disabled bills normally", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		userRepo := &openAIRecordUsageUserRepoStub{}
		subRepo := &openAIRecordUsageSubRepoStub{}
		svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, subRepo, nil)
		svc.cfg.Gateway.FreeCodexComposerPredictions = false

		err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result:             &OpenAIForwardResult{RequestID: "rid-cp-off", Model: "gpt-5.1", Usage: usage, Stream: true},
			APIKey:             &APIKey{ID: 2, User: &User{ID: 1}},
			User:               &User{ID: 1},
			Account:            &Account{ID: 3, Platform: PlatformOpenAI},
			ComposerPrediction: true,
		})
		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		require.Greater(t, usageRepo.lastLog.TotalCost, 0.0)
		require.Greater(t, usageRepo.lastLog.ActualCost, 0.0)
		require.Equal(t, 1, userRepo.deductCalls)
		require.Greater(t, userRepo.lastAmount, 0.0)
	})

	t.Run("enabled zeros actual_cost while keeping tokens and total_cost", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		userRepo := &openAIRecordUsageUserRepoStub{}
		subRepo := &openAIRecordUsageSubRepoStub{}
		svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, subRepo, nil)
		svc.cfg = &config.Config{
			Default: config.DefaultConfig{RateMultiplier: 1.0},
			Gateway: config.GatewayConfig{FreeCodexComposerPredictions: true},
		}

		err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result:             &OpenAIForwardResult{RequestID: "rid-cp-on", Model: "gpt-5.1", Usage: usage, Stream: true},
			APIKey:             &APIKey{ID: 2, User: &User{ID: 1}},
			User:               &User{ID: 1},
			Account:            &Account{ID: 3, Platform: PlatformOpenAI},
			ComposerPrediction: true,
		})
		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		require.Equal(t, 2000, usageRepo.lastLog.InputTokens)
		require.Equal(t, 120, usageRepo.lastLog.OutputTokens)
		require.Greater(t, usageRepo.lastLog.TotalCost, 0.0)
		require.Zero(t, usageRepo.lastLog.ActualCost)
		require.Zero(t, userRepo.lastAmount)
	})
}
