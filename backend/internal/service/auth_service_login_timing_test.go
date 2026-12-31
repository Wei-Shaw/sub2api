//go:build unit

package service_test

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// TestAuthServiceLoginMissingUserRunsDummyBcrypt 验证不存在的账号也执行与
// 存在账号等价的 bcrypt 计算，避免通过响应耗时差异枚举有效邮箱。
func TestAuthServiceLoginMissingUserRunsDummyBcrypt(t *testing.T) {
	svc, _, client := newAuthServiceWithEnt(t, map[string]string{}, nil)
	ctx := context.Background()

	passwordHash, err := svc.HashPassword("correct-horse-battery-staple")
	require.NoError(t, err)
	_, err = client.User.Create().
		SetEmail("exists@example.com").
		SetPasswordHash(passwordHash).
		SetRole(service.RoleUser).
		SetStatus(service.StatusActive).
		SetBalance(1).
		SetConcurrency(1).
		Save(ctx)
	require.NoError(t, err)

	measure := func(email string) time.Duration {
		start := time.Now()
		_, _, err := svc.Login(ctx, email, "wrong-password")
		require.ErrorIs(t, err, service.ErrInvalidCredentials)
		return time.Since(start)
	}

	// 预热（首次 bcrypt / sqlite 访问）。
	_ = measure("exists@example.com")
	_ = measure("missing@example.com")

	const samples = 5
	existing := make([]time.Duration, samples)
	missing := make([]time.Duration, samples)
	for i := 0; i < samples; i++ {
		existing[i] = measure("exists@example.com")
		missing[i] = measure("missing@example.com")
	}
	sort.Slice(existing, func(i, j int) bool { return existing[i] < existing[j] })
	sort.Slice(missing, func(i, j int) bool { return missing[i] < missing[j] })

	existingMedian := existing[samples/2]
	missingMedian := missing[samples/2]
	t.Logf("login median: existing=%v missing=%v", existingMedian, missingMedian)

	// 不存在账号路径必须至少完成与存在账号同量级的 bcrypt 工作，
	// 而不是像修复前那样在 GetByEmail 后立即返回。
	require.GreaterOrEqual(t, missingMedian, existingMedian/2,
		"missing-account login returned too fast; dummy bcrypt comparison is not running")
}
