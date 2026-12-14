//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestCalculateOpenAIRecordUsageCost_SearchNotScaledByGroupRate
//
// 2026-11-19 主人定：搜索费**不乘分组倍率**（两条搜索链同一规则）——
// 客户每次搜索扣的就是分组配置的单次价，与 A6 收我们的价一致。
// 本用例把 token 倍率设成 1.5，验证「token 部分被放大、搜索部分不被放大」。
func TestCalculateOpenAIRecordUsageCost_SearchNotScaledByGroupRate(t *testing.T) {
	t.Parallel()

	price := 10.0 // $10 / 1k searches → 100 searches = $1.0（不乘倍率）
	svc := &OpenAIGatewayService{
		billingService: newTestBillingService(),
	}
	apiKey := &APIKey{
		Group: &Group{
			SearchPricePer1k: &price,
		},
	}

	// claude-sonnet-4 fallback：输入 $3/MTok、输出 $15/MTok
	// 1000 in + 500 out → 0.003 + 0.0075 = 0.0105（成本口径）
	// 实际扣费：token 部分 × 1.5 = 0.01575；搜索部分 100 次 × 0.01 = 1.0 不乘倍率
	cost, err := svc.calculateOpenAIRecordUsageCost(
		context.Background(),
		&OpenAIForwardResult{SearchCount: 100},
		apiKey,
		[]string{"claude-sonnet-4"},
		1.5,
		1.5,
		1.5,
		1.5,
		UsageTokens{InputTokens: 1000, OutputTokens: 500},
		"",
		boolPtr(false),
		false, // modelLongContextExempt：本用例不涉及长上下文计费
		time.Time{},
	)
	require.NoError(t, err)
	require.NotNil(t, cost)
	require.InDelta(t, 1.0105, cost.TotalCost, 1e-9, "成本口径：token 0.0105 + 搜索 1.0")
	require.InDelta(t, 1.01575, cost.ActualCost, 1e-9, "搜索费不乘 1.5；只有 token 部分乘了")
}
