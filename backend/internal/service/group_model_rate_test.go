package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 2026-11-13 主人要求：分组不再只能设一个统一倍率，要能针对每个模型单独设倍率。
// 这一批用例锁住三件事：
//  1. 匹配规则（精确 / 忽略大小写 / 带 [1m] 后缀 / 没配就退回统一倍率）；
//  2. 认证缓存快照必须带着这张表（漏了会静默退回统一倍率，和高峰字段同一个坑）；
//  3. 真实扣费路径 RecordUsage 用的是「请求模型」的倍率，而不是被映射后的上游模型名。

func TestGroupModelRateMultiplierFor(t *testing.T) {
	group := &Group{
		RateMultiplier: 1.0,
		ModelRateMultipliers: map[string]float64{
			"claude-fable-5-2": 0.15,
			"gpt-6.1-sol":      0.3,
		},
	}

	cases := []struct {
		name      string
		model     string
		wantRate  float64
		wantMatch bool
	}{
		{"精确命中", "claude-fable-5-2", 0.15, true},
		{"忽略大小写", "Claude-Fable-5-2", 0.15, true},
		{"带 1m 变体后缀", "claude-fable-5-2[1m]", 0.15, true},
		{"前后空格", "  gpt-6.1-sol  ", 0.3, true},
		{"没配的模型", "claude-opus-5", 0, false},
		{"空模型名", "", 0, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rate, ok := group.ModelRateMultiplierFor(tc.model)
			require.Equal(t, tc.wantMatch, ok)
			if tc.wantMatch {
				require.InDelta(t, tc.wantRate, rate, 1e-12)
			}
		})
	}

	// 空表 / nil 分组都不能炸，也不能改变旧行为。
	require.False(t, func() bool {
		_, ok := (&Group{RateMultiplier: 1}).ModelRateMultiplierFor("claude-fable-5-2")
		return ok
	}())
	var nilGroup *Group
	_, ok := nilGroup.ModelRateMultiplierFor("claude-fable-5-2")
	require.False(t, ok)
	require.InDelta(t, 1.0, nilGroup.EffectiveRateMultiplier("claude-fable-5-2"), 1e-12)
}

func TestGroupEffectiveRateMultiplier(t *testing.T) {
	group := &Group{
		RateMultiplier:       1.0,
		ModelRateMultipliers: map[string]float64{"claude-fable-5-2": 0.15},
	}

	require.InDelta(t, 0.15, group.EffectiveRateMultiplier("claude-fable-5-2"), 1e-12)
	// 没配的模型必须继续用统一倍率，否则改造会悄悄改变所有老分组的收费。
	require.InDelta(t, 1.0, group.EffectiveRateMultiplier("claude-fable-5-1"), 1e-12)
	// 0 是合法倍率（免费/引流模型），不能被当成"未配置"。
	zero := &Group{RateMultiplier: 1.0, ModelRateMultipliers: map[string]float64{"free-model": 0}}
	require.InDelta(t, 0, zero.EffectiveRateMultiplier("free-model"), 1e-12)
}

func TestRateMultiplierModelFor(t *testing.T) {
	require.Equal(t, "claude-fable-5-2", rateMultiplierModelFor("", " claude-fable-5-2 ", "claude-fable-5-1"))
	require.Equal(t, "gpt-5.1", rateMultiplierModelFor("", "", "gpt-5.1"))
	require.Equal(t, "", rateMultiplierModelFor("", " "))
}

// TestModelRateMultiplier_SnapshotRoundTrip 防回归：认证缓存快照必须携带逐模型倍率，
// 否则扣费路径拿到的 apiKey.Group 里这张表是空的，配好的模型折扣会静默失效。
func TestModelRateMultiplier_SnapshotRoundTrip(t *testing.T) {
	apiKey := &APIKey{
		User: &User{ID: 1, Status: StatusActive, Role: RoleUser},
		Group: &Group{
			ID:                   9,
			RateMultiplier:       1.0,
			ModelRateMultipliers: map[string]float64{"claude-fable-5-2": 0.15},
		},
	}
	svc := &APIKeyService{}

	snapshot := svc.snapshotFromAPIKey(context.Background(), apiKey)
	require.NotNil(t, snapshot)
	require.NotNil(t, snapshot.Group)

	restored := svc.snapshotToAPIKey("k", snapshot)
	require.NotNil(t, restored.Group)
	require.InDelta(t, 0.15, restored.Group.EffectiveRateMultiplier("claude-fable-5-2"), 1e-12)
}

func TestOpenAIRecordUsageUsesPerModelRateMultiplier(t *testing.T) {
	groupID := int64(77)
	usage := OpenAIUsage{InputTokens: 100, OutputTokens: 50}

	newSvc := func() (*OpenAIGatewayService, *openAIRecordUsageLogRepoStub) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newOpenAIRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
		return svc, usageRepo
	}

	t.Run("请求模型配上倍率就用它，即使实际转发的是别的模型", func(t *testing.T) {
		svc, usageRepo := newSvc()
		err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID: "resp_model_rate_hit",
				Usage:     usage,
				Model:     "claude-fable-5-1", // 渠道映射后的上游模型
				Duration:  time.Second,
			},
			APIKey: &APIKey{
				ID:      3001,
				GroupID: i64p(groupID),
				Group: &Group{
					ID:                   groupID,
					RateMultiplier:       1.0,
					ModelRateMultipliers: map[string]float64{"claude-fable-5-2": 0.15},
				},
			},
			ChannelUsageFields: ChannelUsageFields{OriginalModel: "claude-fable-5-2"},
			User:               &User{ID: 4001},
			Account:            &Account{ID: 5001},
		})

		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		require.InDelta(t, 0.15, usageRepo.lastLog.RateMultiplier, 1e-12)
	})

	t.Run("没配倍率的模型继续走统一倍率", func(t *testing.T) {
		svc, usageRepo := newSvc()
		err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID: "resp_model_rate_miss",
				Usage:     usage,
				Model:     "claude-opus-5",
				Duration:  time.Second,
			},
			APIKey: &APIKey{
				ID:      3002,
				GroupID: i64p(groupID),
				Group: &Group{
					ID:                   groupID,
					RateMultiplier:       0.8,
					ModelRateMultipliers: map[string]float64{"claude-fable-5-2": 0.15},
				},
			},
			ChannelUsageFields: ChannelUsageFields{OriginalModel: "claude-opus-5"},
			User:               &User{ID: 4002},
			Account:            &Account{ID: 5002},
		})

		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		require.InDelta(t, 0.8, usageRepo.lastLog.RateMultiplier, 1e-12)
	})

	t.Run("没有请求名时退到计费模型", func(t *testing.T) {
		svc, usageRepo := newSvc()
		err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:    "resp_model_rate_billing_model",
				Usage:        usage,
				Model:        "claude-fable-5-1",
				BillingModel: "claude-fable-5-2",
				Duration:     time.Second,
			},
			APIKey: &APIKey{
				ID:      3003,
				GroupID: i64p(groupID),
				Group: &Group{
					ID:                   groupID,
					RateMultiplier:       1.0,
					ModelRateMultipliers: map[string]float64{"claude-fable-5-2": 0.15},
				},
			},
			User:    &User{ID: 4003},
			Account: &Account{ID: 5003},
		})

		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		require.InDelta(t, 0.15, usageRepo.lastLog.RateMultiplier, 1e-12)
	})
}
