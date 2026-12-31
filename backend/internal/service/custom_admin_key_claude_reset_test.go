//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/stretchr/testify/require"
)

func TestScopedAdminClaudeResetRechecksScopeBeforeUpstream(t *testing.T) {
	for _, tc := range []struct {
		name, permission string
		group            int64
		allowed          bool
	}{
		{"已授权", "claude.resets.read", 1, true},
		{"分组不匹配", "claude.resets.read", 2, false},
		{"权限不匹配", "accounts.usage.read", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := &ClaudeResetCreditService{
				accounts: resetAccountStub{&Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeOAuth, GroupIDs: []int64{tc.group}, Credentials: map[string]any{"scope": "user:profile"}}},
				tokens:   resetTokenStub{}, now: time.Now,
				do: func(*http.Request, string) (*http.Response, error) {
					calls++
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"cedar_ember":null}`))}, nil
				},
			}
			ctx := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{Rules: []adminaccess.Rule{{Permissions: []string{tc.permission}, GroupIDs: []int64{1}, AccountTypes: []string{"oauth"}, Platforms: []string{"anthropic"}}}}})
			r, err := s.Query(ctx, 1)
			if tc.allowed {
				require.NoError(t, err)
				require.NotNil(t, r)
				require.Equal(t, 1, calls)
			} else {
				require.ErrorContains(t, err, "SCOPED_ACCOUNT_NOT_FOUND")
				require.Nil(t, r)
				require.Zero(t, calls)
			}
		})
	}
}
