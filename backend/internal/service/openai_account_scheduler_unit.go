//go:build unit

package service

import (
	"math"
	"testing"
)

// EnableOpenAIAdvancedSchedulerStickyWeightedForTest gives a serial handler test
// the advanced scheduler with sticky-weighted mode enabled, restoring exact prior state.
func EnableOpenAIAdvancedSchedulerStickyWeightedForTest(t testing.TB) {
	t.Helper()
	previous, _ := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
	t.Cleanup(func() { openAIAdvancedSchedulerSettingCache.Store(previous) })
	openAIAdvancedSchedulerSettingCache.Store(&cachedOpenAIAdvancedSchedulerSetting{
		enabled:               true,
		stickyWeightedEnabled: true,
		expiresAt:             math.MaxInt64,
	})
}
