//go:build unit

package repository

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// ollama_cloud 空 mapping 的出站白名单（extra.allowed_models）必须穿过调度投影：
// 候选过滤的 Account.IsModelSupported 以它为白名单（无清单即 deny-all）。裁掉它，
// 白名单账号会在选号阶段被整体误判为 model_not_supported（#4936 同款投影缺失）。
func TestFilterSchedulerExtra_KeepsOllamaCloudAllowedModels(t *testing.T) {
	extra := map[string]any{
		service.OllamaCloudAllowedModelsExtraKey: []any{"gpt-oss:120b", "qwen3:32b"},
		"unknown_key":                            "must-be-dropped",
	}

	filtered := filterSchedulerExtra(extra)
	require.Len(t, filtered, 1)

	kept, ok := filtered[service.OllamaCloudAllowedModelsExtraKey]
	require.True(t, ok, "allowed_models 必须保留在调度投影中")
	require.Contains(t, kept, "gpt-oss:120b")

	// 走真实的序列化/反序列化路径：sched:meta 里的 []string 会以 []any 读回，
	// ollamaCloudOutboundModelNames 两种形态都必须能解析。
	payload, err := json.Marshal(filtered)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(payload, &decoded))

	account := service.Account{ID: 1, Platform: service.PlatformOllamaCloud, Type: service.AccountTypeAPIKey, Extra: decoded}
	require.True(t, account.IsModelSupported("gpt-oss:120b"))
	require.False(t, account.IsModelSupported("totally-unpriced-model"))
}

// ollama_cloud 调度阈值停调（EvaluateAccountSchedulingThreshold）与多协议池资格
// 均在快照投影账号上执行：必须保留 ollama_cloud_usage_snapshot、account_mode、
// api_protocol 与 api_base_urls。
func TestSchedulerMetadataAccount_KeepsOllamaCloudThresholdAndProtocolProjection(t *testing.T) {
	now := time.Date(2026, time.October, 10, 12, 0, 0, 0, time.UTC)
	fiveHourReset := now.Add(2 * time.Hour)
	snapshot := map[string]any{
		"status": service.OllamaCloudUsageStatusOK,
		"data": map[string]any{
			"five_hour": map[string]any{
				"used_percent": 95.0,
				"reset_at":     fiveHourReset.Format(time.RFC3339),
			},
		},
	}

	legacyAccount := service.Account{
		ID:          11,
		Platform:    service.PlatformOllamaCloud,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"api_key":      "sk-ollama",
			"base_url":     "https://ollama.com/v1",
			"account_mode": service.AccountModeOllamaLegacy,
			"api_protocol": service.APIProtocolAdaptive,
			"api_base_urls": map[string]any{
				"chat_completions": "https://ollama.com/v1",
				"anthropic":        "https://ollama.com",
				"responses":        "https://ollama.com/v1",
			},
			"account_scheduling_threshold": 80,
		},
		Extra: map[string]any{
			service.OllamaCloudAllowedModelsExtraKey: []string{"qwen3.5:397b"},
			service.OllamaCloudUsageSnapshotExtraKey: snapshot,
		},
	}

	_, metaPayload, err := marshalSchedulerCacheAccount(legacyAccount)
	require.NoError(t, err)
	var projected service.Account
	require.NoError(t, json.Unmarshal(metaPayload, &projected))

	require.Equal(t, service.AccountModeOllamaLegacy, projected.GetOllamaCloudAccountMode())
	require.Equal(t, service.APIProtocolAdaptive, projected.GetAPIProtocol())
	require.Equal(t, "https://ollama.com", projected.GetAnthropicProtocolBaseURL())
	decision := service.EvaluateAccountSchedulingThreshold(&projected, nil, now)
	require.True(t, decision.ShouldPause, "快照投影账号达到 5h 阈值时必须停调")

	// credits 账号在投影后必须保持 ollama_credits 模式，不得退回 legacy 被窗口停调。
	creditsAccount := legacyAccount
	creditsAccount.ID = 12
	creditsAccount.Credentials = map[string]any{
		"api_key":                      "sk-ollama",
		"base_url":                     "https://ollama.com/v1",
		"account_mode":                 service.AccountModeOllamaCredits,
		"account_scheduling_threshold": 80,
	}
	_, creditsMeta, err := marshalSchedulerCacheAccount(creditsAccount)
	require.NoError(t, err)
	var projectedCredits service.Account
	require.NoError(t, json.Unmarshal(creditsMeta, &projectedCredits))
	require.Equal(t, service.AccountModeOllamaCredits, projectedCredits.GetOllamaCloudAccountMode())
	require.False(t, service.EvaluateAccountSchedulingThreshold(&projectedCredits, nil, now).ShouldPause)

	// H7: Grok OAuth 配额快照（grok_usage_snapshot）必须进入投影，保证跨族池自动暂停生效。
	grokExtra := filterSchedulerExtra(map[string]any{
		"grok_usage_snapshot": map[string]any{"remaining_queries": 0},
	})
	require.Contains(t, grokExtra, "grok_usage_snapshot")
}
