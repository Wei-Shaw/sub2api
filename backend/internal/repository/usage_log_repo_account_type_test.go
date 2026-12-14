package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

// 「真实用户」档 = 「不计入账单」的排除口径，两者必须是同一套 SQL：
// 这样管理员在列表里筛「真实用户」看到的集合，与账单实际计算的集合永远一致。
func TestAppendUsageLogAccountTypeCondition_RealMatchesBillingExclusion(t *testing.T) {
	realConditions, realArgs := appendUsageLogAccountTypeCondition(nil, nil, usagestats.AccountTypeReal)

	exclusionConditions := make([]string, 0, 2)
	conditions, args := appendUsageLogNonBillingExclusionConditions(exclusionConditions, nil)

	require.Equal(t, conditions, realConditions)
	require.Equal(t, args, realArgs)
	require.Len(t, realConditions, 2, "既排除管理员账户，也排除内部检测探针")
	require.Contains(t, realConditions[0], "NOT EXISTS (SELECT 1 FROM users u")
	require.Contains(t, realConditions[0], "u.role = 'admin'")
	require.Equal(t, "COALESCE(inbound_endpoint, '') NOT LIKE $1", realConditions[1])
	require.Equal(t, []any{"internal://%"}, realArgs)
}

func TestAppendUsageLogAccountTypeCondition_Detection(t *testing.T) {
	conditions, args := appendUsageLogAccountTypeCondition(nil, nil, usagestats.AccountTypeDetection)

	require.Equal(t, []string{"COALESCE(inbound_endpoint, '') LIKE $1"}, conditions)
	require.Equal(t, []any{"internal://%"}, args)
}

// 检测行挂在管理员名下，所以「管理员账户」那一档必须把检测行排掉，
// 否则三档筛选会重叠，「管理员账户」里会混进智力检测/渠道监控的探针行。
func TestAppendUsageLogAccountTypeCondition_AdminExcludesDetectionRows(t *testing.T) {
	conditions, args := appendUsageLogAccountTypeCondition(nil, nil, usagestats.AccountTypeAdmin)

	require.Len(t, conditions, 2)
	require.Contains(t, conditions[0], "EXISTS (SELECT 1 FROM users u")
	require.Equal(t, "COALESCE(inbound_endpoint, '') NOT LIKE $1", conditions[1])
	require.Equal(t, []any{"internal://%"}, args)
}

func TestAppendUsageLogAccountTypeCondition_NoFilterAddsNothing(t *testing.T) {
	conditions, args := appendUsageLogAccountTypeCondition(nil, nil, usagestats.AccountTypeAll)
	require.Empty(t, conditions)
	require.Empty(t, args)
}

// 占位符编号必须接着已有参数往后排，否则会把别的筛选条件喂错参数。
func TestAppendUsageLogAccountTypeCondition_PlaceholderNumbering(t *testing.T) {
	existing := []string{"user_id = $1", "model = $2"}
	existingArgs := []any{int64(7), "gpt-5"}

	conditions, args := appendUsageLogAccountTypeCondition(existing, existingArgs, usagestats.AccountTypeReal)

	require.Len(t, conditions, 4)
	require.Contains(t, conditions[2], "NOT EXISTS (SELECT 1 FROM users u")
	require.Equal(t, "COALESCE(inbound_endpoint, '') NOT LIKE $3", conditions[3])
	require.Equal(t, []any{int64(7), "gpt-5", "internal://%"}, args)
}

func TestNormalizeAccountType(t *testing.T) {
	valid := map[string]string{
		"":            usagestats.AccountTypeAll,
		"real":        usagestats.AccountTypeReal,
		" detection ": usagestats.AccountTypeDetection,
		"admin":       usagestats.AccountTypeAdmin,
	}
	for raw, want := range valid {
		got, ok := usagestats.NormalizeAccountType(raw)
		require.True(t, ok, "raw=%q", raw)
		require.Equal(t, want, got, "raw=%q", raw)
	}

	for _, raw := range []string{"bogus", "ADMIN", "real,admin", "1"} {
		_, ok := usagestats.NormalizeAccountType(raw)
		require.False(t, ok, "raw=%q 必须被拒绝，而不是当成不筛", raw)
	}
}
