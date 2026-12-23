//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type quotaAuthRepo struct {
	*stubQuotaAccountRepo
	attempted   []int64
	beforeWrite func()
	writeErr    error
}

func (r *quotaAuthRepo) SetOpenAIOAuthErrorIfCredentialsUnchanged(_ context.Context, id int64, credentials map[string]any, proxyID *int64, message string) (bool, error) {
	r.attempted = append(r.attempted, id)
	if r.writeErr != nil {
		return false, r.writeErr
	}
	if r.beforeWrite != nil {
		r.beforeWrite()
	}
	a := r.accounts[id]
	if !reflect.DeepEqual(a.Credentials, credentials) || !reflect.DeepEqual(a.ProxyID, proxyID) {
		return false, nil
	}
	a.Status, a.Schedulable, a.ErrorMessage = StatusError, false, message
	return true, nil
}

func TestOpenAIQuotaRefreshRevokedToken(t *testing.T) {
	const revoked = `{"error":{"message":"Encountered invalidated oauth token for user private-id","code":"token_revoked"}}`
	for _, tc := range []struct {
		name         string
		body         string
		status       int
		shadow       bool
		readOnly     bool
		stale        bool
		reauthorized bool
		failWrite    bool
		wantError    bool
	}{
		{name: "revoked", body: revoked, status: 401, wantError: true},
		{name: "shadow uses parent", body: revoked, status: 401, shadow: true, wantError: true},
		{name: "code beyond display truncation", body: `{"error":{"message":"` + strings.Repeat("x", 300) + `","code":"token_invalidated"}}`, status: 401, wantError: true},
		{name: "explicit message without code", body: `{"error":{"message":"Encountered invalidated OAuth token for user private-id"}}`, status: 401, wantError: true},
		{name: "refreshable expiry", body: `{"error":{"code":"token_expired"}}`, status: 401},
		{name: "generic 401", body: `{"error":{"message":"Unauthorized"}}`, status: 401},
		{name: "rate limit", body: revoked, status: 429},
		{name: "read only", body: revoked, status: 401, readOnly: true},
		{name: "old cached token", body: revoked, status: 401, stale: true},
		{name: "reauthorized during request", body: revoked, status: 401, reauthorized: true},
		{name: "failed write", body: revoked, status: 401, failWrite: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"access_token": "test-token", "chatgpt_account_id": "test-workspace", "refresh_token": "test-refresh",
					"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}}
			shadow := &Account{ID: 43, ParentAccountID: &owner.ID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
			repo := &quotaAuthRepo{stubQuotaAccountRepo: &stubQuotaAccountRepo{accounts: map[int64]*Account{42: owner, 43: shadow}}}
			if tc.failWrite {
				repo.writeErr = errors.New("write failed")
			}
			if tc.reauthorized {
				repo.beforeWrite = func() {
					replacement := snapshotOAuthRefreshAccount(owner)
					replacement.Credentials["access_token"] = "reauthorized"
					repo.accounts[owner.ID] = replacement
				}
			}
			cache := newOpenAITokenCacheStub()
			key := OpenAITokenCacheKey(owner)
			cache.tokens[key] = "test-token"
			if tc.stale {
				owner.Credentials["access_token"] = "replacement"
			}
			provider := NewOpenAITokenProvider(repo, cache, nil)
			blocker := &runtimeBlockRecorder{}
			provider.SetAccountRuntimeBlocker(blocker)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			svc := NewOpenAIQuotaService(repo, nil, provider, newQuotaRedirectingFactory(srv), nil)
			query := svc.RefreshUsage
			if tc.readOnly {
				query = svc.QueryUsage
			}
			id := owner.ID
			if tc.shadow {
				id = shadow.ID
			}
			usage, err := query(context.Background(), id)
			require.Nil(t, usage)
			require.Equal(t, tc.status, infraerrors.Code(err))
			require.Equal(t, "OPENAI_QUOTA_UPSTREAM_ERROR", infraerrors.Reason(err))
			require.Equal(t, StatusActive, shadow.Status)
			require.True(t, shadow.Schedulable)
			require.Zero(t, repo.extraUpdateCalls)
			if tc.wantError || tc.failWrite || tc.reauthorized {
				require.Equal(t, []int64{42}, repo.attempted)
			} else {
				require.Empty(t, repo.attempted)
			}
			owner = repo.accounts[owner.ID]
			if tc.wantError {
				require.Equal(t, "42", infraerrors.FromError(err).Metadata["account_error_id"])
				require.Equal(t, StatusError, owner.Status)
				require.False(t, owner.Schedulable)
				require.Contains(t, owner.ErrorMessage, "401")
				require.NotContains(t, owner.ErrorMessage, "private-id")
				require.Equal(t, []*Account{owner}, blocker.accounts)
				require.NotContains(t, cache.tokens, key)
			} else {
				require.Empty(t, infraerrors.FromError(err).Metadata)
				require.Equal(t, StatusActive, owner.Status)
				require.True(t, owner.Schedulable)
				require.Empty(t, blocker.accounts)
				require.Contains(t, cache.tokens, key)
			}
		})
	}
}
