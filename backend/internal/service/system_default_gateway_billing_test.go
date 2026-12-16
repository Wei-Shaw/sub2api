//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

// 「全部分组」的计费口径（主人 2026-11-14 原话："全部分组的倍率先调为 1，再乘一层"）：
//
//	最终倍率 = 成员分组该模型的倍率 × 全部分组自己的倍率
//
// 这条用例走真实的 RecordUsage 路径，断言使用记录里落下来的倍率。
func TestOpenAIRecordUsage_SystemDefaultUmbrellaMultipliesMemberRate(t *testing.T) {
	groupID := int64(44)
	memberGroupID := int64(19)
	usage := OpenAIUsage{InputTokens: 100, OutputTokens: 50}

	newSvc := func() (*OpenAIGatewayService, *openAIRecordUsageLogRepoStub) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newOpenAIRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
		return svc, usageRepo
	}

	// 计费口径（2026-11-16 修正）：调度阶段的 ctx 传不到记用量这里，
	// 所以计费会**按同一个模型重新解析一次成员分组**（用中间件预加载的成员列表）。
	preloadedCtx := func(member *Group, umbrella *Group) context.Context {
		base := context.Background()
		base = context.WithValue(base, ctxkey.SystemDefaultRouting, SystemDefaultRoutingOptions{
			SmartSwitch: true,
			Strategy:    GroupStrategyLowestRate,
			Members:     []Group{*member},
		})
		return context.WithValue(base, ctxkey.Group, umbrella)
	}

	t.Run("全部分组倍率为 1 时：就是成员分组的倍率", func(t *testing.T) {
		svc, usageRepo := newSvc()
		member := &Group{
			ID:                   memberGroupID,
			RateMultiplier:       1.5,
			ModelRateMultipliers: map[string]float64{"claude-fable-5-2": 0.15},
			Status:               StatusActive,
			Hydrated:             true,
			Platform:             PlatformAnthropic,
		}
		umbrella := &Group{ID: groupID, IsSystemDefault: true, RateMultiplier: 1}
		reqCtx := preloadedCtx(member, umbrella)

		err := svc.RecordUsage(reqCtx, &OpenAIRecordUsageInput{
			Result:             &OpenAIForwardResult{RequestID: "resp_umbrella_1", Usage: usage, Model: "claude-fable-5-2", Duration: time.Second},
			APIKey:             &APIKey{ID: 9101, GroupID: &groupID, Group: umbrella},
			User:               &User{ID: 9201},
			Account:            &Account{ID: 9301},
			ChannelUsageFields: ChannelUsageFields{OriginalModel: "claude-fable-5-2"},
		})
		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		// 0.15（成员分组逐模型倍率）× 1（全部分组）= 0.15
		require.InDelta(t, 0.15, usageRepo.lastLog.RateMultiplier, 1e-12)
	})

	t.Run("全部分组倍率 0.8 时：再乘一层", func(t *testing.T) {
		svc, usageRepo := newSvc()
		member := &Group{ID: memberGroupID, RateMultiplier: 0.2, Status: StatusActive, Hydrated: true, Platform: PlatformAnthropic}
		umbrella := &Group{ID: groupID, IsSystemDefault: true, RateMultiplier: 0.8}
		reqCtx := preloadedCtx(member, umbrella)

		err := svc.RecordUsage(reqCtx, &OpenAIRecordUsageInput{
			Result:             &OpenAIForwardResult{RequestID: "resp_umbrella_2", Usage: usage, Model: "claude-opus-5", Duration: time.Second},
			APIKey:             &APIKey{ID: 9102, GroupID: &groupID, Group: umbrella},
			User:               &User{ID: 9202},
			Account:            &Account{ID: 9302},
			ChannelUsageFields: ChannelUsageFields{OriginalModel: "claude-opus-5"},
		})
		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		// 0.2（成员统一倍率）× 0.8（全部分组）= 0.16
		require.InDelta(t, 0.16, usageRepo.lastLog.RateMultiplier, 1e-12)
	})

	t.Run("普通分组不受影响：上下文里有别的分组也不改口径", func(t *testing.T) {
		svc, usageRepo := newSvc()
		ordinary := &Group{ID: 7, RateMultiplier: 0.05, Status: StatusActive}
		other := &Group{ID: 99, RateMultiplier: 9.9, Status: StatusActive}
		reqCtx := context.WithValue(context.Background(), ctxkey.Group, other)

		err := svc.RecordUsage(reqCtx, &OpenAIRecordUsageInput{
			Result:             &OpenAIForwardResult{RequestID: "resp_ordinary", Usage: usage, Model: "gpt-6.1-sol", Duration: time.Second},
			APIKey:             &APIKey{ID: 9103, GroupID: ptrInt64(7), Group: ordinary},
			User:               &User{ID: 9203},
			Account:            &Account{ID: 9303},
			ChannelUsageFields: ChannelUsageFields{OriginalModel: "gpt-6.1-sol"},
		})
		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		require.InDelta(t, 0.05, usageRepo.lastLog.RateMultiplier, 1e-12)
	})
}
