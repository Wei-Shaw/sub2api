//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

func TestAntigravityUsage_AuthenticationStatus(t *testing.T) {
	t.Setenv(antigravityForwardBaseURLEnv, "")
	now := time.Now()
	expired := now.Add(-antigravityOAuthExpirySkew - time.Minute).Unix()
	withinRefreshMargin := now.Add(-time.Minute).Unix()
	fresh := now.Add(time.Hour).Format(time.RFC3339)

	tests := []struct {
		name          string
		expiresAt     any
		refreshToken  string
		accountError  string
		upstreamCode  int
		upstreamBody  string
		wantCode      string
		wantReauth    bool
		wantForbidden string
		wantCalls     int32
		force         bool
		renew         bool
	}{
		{name: "expired with refresh token", expiresAt: expired, refreshToken: "fake-refresh", wantCode: "access_token_expired", upstreamCode: 200, renew: true},
		{name: "forced query skips known expired access token", expiresAt: expired, refreshToken: "fake-refresh", wantCode: "access_token_expired", force: true},
		{name: "expired without refresh token", expiresAt: expired, wantCode: "access_token_expired", wantReauth: true},
		{name: "past refresh margin but still accepted", expiresAt: withinRefreshMargin, refreshToken: "fake-refresh", upstreamCode: 200, wantCalls: 3, force: true},
		{name: "known refresh rejection and expired access", expiresAt: expired, refreshToken: "fake-refresh", accountError: "Token refresh failed (non-retryable): invalid_grant", wantCode: "access_token_expired", wantReauth: true},
		{name: "known refresh and access rejection", expiresAt: fresh, refreshToken: "fake-refresh", accountError: "Token refresh failed (non-retryable): invalid_grant", upstreamCode: 401, wantCode: "unauthenticated", wantReauth: true, wantCalls: 1},
		{name: "saved refresh error does not hide successful quota", expiresAt: fresh, refreshToken: "fake-refresh", accountError: "Token refresh failed (non-retryable): invalid_grant", upstreamCode: 200, wantCalls: 3},
		{name: "access rejected without refresh", expiresAt: fresh, upstreamCode: 401, wantCode: "unauthenticated", wantReauth: true, wantCalls: 1},
		{name: "known verification restriction", expiresAt: expired, refreshToken: "fake-refresh", accountError: "403 VALIDATION_REQUIRED", wantCode: "forbidden", wantForbidden: "validation"},
		{name: "401 cannot establish refresh rejection", expiresAt: fresh, refreshToken: "fake-refresh", accountError: "Token refresh failed (non-retryable): invalid_client", upstreamCode: 401, upstreamBody: "UNAUTHENTICATED", wantCode: "unauthenticated", wantCalls: 1},
		{name: "401 with unknown expiration", expiresAt: "legacy", refreshToken: "fake-refresh", upstreamCode: 401, upstreamBody: "invalid_grant", wantCode: "unauthenticated", wantCalls: 1, renew: true},
		{name: "verified ban", expiresAt: fresh, refreshToken: "fake-refresh", upstreamCode: 403, upstreamBody: "TOS_VIOLATION", wantCode: "forbidden", wantForbidden: "violation", wantCalls: 1},
		{name: "rate limit", expiresAt: fresh, refreshToken: "fake-refresh", upstreamCode: 429, upstreamBody: "RESOURCE_EXHAUSTED", wantCode: "rate_limited", wantCalls: 1},
		{name: "valid access token", expiresAt: fresh, refreshToken: "fake-refresh", upstreamCode: 200, wantCalls: 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				if tc.upstreamCode == 200 || req.Header.Get("Authorization") == "Bearer renewed-fake-access" {
					body := `{}`
					if req.URL.Path == "/v1internal:fetchAvailableModels" {
						body = `{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.75}}}}`
					}
					_, _ = w.Write([]byte(body))
					return
				}
				if tc.upstreamCode == 0 {
					http.Error(w, "unexpected quota request", http.StatusUnauthorized)
					return
				}
				http.Error(w, tc.upstreamBody, tc.upstreamCode)
			}))
			t.Cleanup(server.Close)
			oldURLs, oldAvailability := antigravity.BaseURLs, antigravity.DefaultURLAvailability
			t.Cleanup(func() {
				antigravity.BaseURLs, antigravity.DefaultURLAvailability = oldURLs, oldAvailability
			})
			antigravity.BaseURLs = []string{server.URL, server.URL}
			antigravity.DefaultURLAvailability = antigravity.NewURLAvailability(time.Minute)

			account := Account{
				ID:           7,
				Platform:     PlatformAntigravity,
				Type:         AccountTypeOAuth,
				Status:       StatusActive,
				ErrorMessage: tc.accountError,
				Credentials: map[string]any{
					"access_token":  "fake-access",
					"refresh_token": tc.refreshToken,
					"expires_at":    tc.expiresAt,
				},
			}
			if tc.accountError != "" {
				account.Status = StatusError
			}

			repo := &usageErrorAccountRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}}}
			svc := &AccountUsageService{
				accountRepo:             repo,
				cache:                   NewUsageCache(),
				antigravityQuotaFetcher: NewAntigravityQuotaFetcher(nil, &config.Config{}),
			}
			usage, err := svc.GetUsage(context.Background(), account.ID, tc.force)
			require.NoError(t, err)
			require.Equal(t, tc.wantCode, usage.ErrorCode)
			require.Equal(t, tc.wantReauth, usage.NeedsReauth)
			require.Equal(t, tc.wantForbidden, usage.ForbiddenType)
			require.Equal(t, tc.wantCalls, calls.Load())
			require.Zero(t, repo.clearCalls)

			if tc.renew {
				cached, err := svc.GetUsage(context.Background(), account.ID)
				require.NoError(t, err)
				require.Equal(t, tc.wantCode, cached.ErrorCode)
				require.Equal(t, tc.wantCalls, calls.Load())

				// Another authorized path saved renewed credentials. The next quota
				// read should recover without a manual cache bypass or reauthorization.
				repo.accounts[0].Credentials["expires_at"] = fresh
				repo.accounts[0].Credentials["access_token"] = "renewed-fake-access"
				usage, err := svc.GetUsage(context.Background(), account.ID)
				require.NoError(t, err)
				require.Empty(t, usage.ErrorCode)
				require.False(t, usage.NeedsReauth)
				require.Contains(t, usage.AntigravityQuota, "gemini-3-flash")
				require.Equal(t, tc.wantCalls+3, calls.Load())
			}
		})
	}
}
