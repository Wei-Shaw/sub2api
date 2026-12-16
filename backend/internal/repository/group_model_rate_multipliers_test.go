package repository

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// modelRateMultipliersForWrite 是「逐模型倍率」落库前的唯一出口，
// 两条契约靠它保证（2026-11-13 主人要求的分组逐模型倍率）：
//  1. nil 必须变成空对象 —— groups.model_rate_multipliers 是 NOT NULL，
//     而且管理员把最后一条删掉时，只有真的写回 {} 才算清干净；
//  2. 空白模型名要被丢掉 —— 否则会留下一条永远匹配不上的幽灵配置。
func TestModelRateMultipliersForWrite(t *testing.T) {
	t.Run("nil 写成空对象而不是 nil", func(t *testing.T) {
		got := modelRateMultipliersForWrite(nil)
		require.NotNil(t, got)
		require.Empty(t, got)
	})

	t.Run("去掉空白模型名并保留合法项", func(t *testing.T) {
		got := modelRateMultipliersForWrite(map[string]float64{
			" claude-fable-5-2 ": 0.15,
			"":                   9,
			"   ":                8,
			"claude-opus-5":      1.2,
		})
		require.Equal(t, map[string]float64{
			"claude-fable-5-2": 0.15,
			"claude-opus-5":    1.2,
		}, got)
	})

	t.Run("0 倍率是合法值，不能被当成空值丢掉", func(t *testing.T) {
		got := modelRateMultipliersForWrite(map[string]float64{"free-model": 0})
		require.Equal(t, map[string]float64{"free-model": 0}, got)
	})
}
