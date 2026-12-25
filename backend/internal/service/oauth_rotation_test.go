//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// inFlightRotation behaves like a provider that has already invalidated the old
// refresh token: giving up on the call before its answer arrives loses the new
// one. It answers once clientLeft returns.
type inFlightRotation struct {
	refreshAPIExecutorStub
	clientLeft func(context.Context)
}

func (e *inFlightRotation) Refresh(ctx context.Context, account *Account) (map[string]any, error) {
	e.clientLeft(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return e.refreshAPIExecutorStub.Refresh(ctx, account)
}

func newInFlightRotation(clientLeft func(context.Context)) *inFlightRotation {
	return &inFlightRotation{clientLeft: clientLeft, refreshAPIExecutorStub: refreshAPIExecutorStub{
		needsRefresh: true,
		credentials: map[string]any{"access_token": "fresh-at", "refresh_token": "rotated-rt",
			"expires_at": time.Now().Add(2 * time.Hour).Format(time.RFC3339)},
	}}
}

// contextBoundCredentialRepo fails a save whose context is already canceled, as
// the database does.
type contextBoundCredentialRepo struct{ *refreshAPIAccountRepo }

func (r contextBoundCredentialRepo) UpdateGrokOAuthCredentialsIfUnchanged(ctx context.Context, id int64, expected map[string]any, proxyID *int64, credentials map[string]any) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return r.refreshAPIAccountRepo.UpdateGrokOAuthCredentialsIfUnchanged(ctx, id, expected, proxyID, credentials)
}

func TestOAuthRotationInFlightOutlivesItsClient(t *testing.T) {
	expiring := time.Now().Add(time.Second).Format(time.RFC3339)
	for _, tc := range []struct {
		name, platform, expiresAt string
		rejected                  bool
	}{
		{name: "rejected token", platform: PlatformOpenAI, rejected: true},
		{name: "expiring token", platform: PlatformOpenAI, expiresAt: expiring},
		{name: "expiring Grok token", platform: PlatformGrok, expiresAt: expiring},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newOpenAIOAuthRecoveryAccount()
			account.Platform, account.Schedulable = tc.platform, true
			if tc.expiresAt != "" {
				account.Credentials["expires_at"] = tc.expiresAt
			}
			stored := snapshotOAuthRefreshAccount(account)
			repo := contextBoundCredentialRepo{&refreshAPIAccountRepo{account: stored, respectReadContext: true}}
			cache := newOpenAITokenCacheStub()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			executor := newInFlightRotation(func(context.Context) { cancel() })
			svc := &OpenAIGatewayService{accountRepo: repo}
			api := NewOAuthRefreshAPI(repo, cache)
			if tc.platform == PlatformGrok {
				svc.grokTokenProvider = NewGrokTokenProvider(repo, cache)
				svc.grokTokenProvider.SetRefreshAPI(api, executor)
			} else {
				svc.openAITokenProvider = NewOpenAITokenProvider(repo, cache, nil)
				svc.openAITokenProvider.SetRefreshAPI(api, executor)
			}
			if tc.rejected {
				token, refreshed := svc.tryRefreshOpenAIOAuth401(ctx, account, http.StatusUnauthorized,
					[]byte(`{"error":{"code":"token_expired"}}`), "rejected-at")
				require.True(t, refreshed)
				require.Equal(t, "fresh-at", token)
			} else {
				_, _, err := svc.GetRequestCredential(ctx, nil, account)
				require.ErrorIs(t, err, context.Canceled, "a request without a client must not get a credential")
				var failoverErr *UpstreamFailoverError
				require.NotErrorAs(t, err, &failoverErr, "the account is healthy")
			}
			require.Equal(t, 1, executor.refreshCalls)
			require.Equal(t, "fresh-at", repo.account.GetCredential("access_token"))
			require.Equal(t, "rotated-rt", repo.account.GetCredential("refresh_token"))
		})
	}
}

// Without a deadline of its own the rotation would hang with the provider.
func TestOAuthRotationInFlightKeepsADeadline(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), time.Minute)
	want, _ := parent.Deadline()
	cancel()
	ctx, stop := detachOAuthRotationContext(parent)
	defer stop()
	require.NoError(t, ctx.Err())
	got, ok := ctx.Deadline()
	require.True(t, ok)
	require.Equal(t, want, got)

	ctx, stop = detachOAuthRotationContext(context.Background())
	defer stop()
	got, ok = ctx.Deadline()
	require.True(t, ok)
	require.WithinDuration(t, time.Now().Add(defaultRefreshAttemptTimeout), got, time.Second)
}

func TestOpenAIForwardStopsWhenClientLeavesDuringRefresh(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(map[bool]string{false: "forward", true: "passthrough"}[passthrough], func(t *testing.T) {
			account := newOpenAIOAuthRecoveryAccount()
			repo := &refreshAPIAccountRepo{account: snapshotOAuthRefreshAccount(account), respectReadContext: true}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			upstream := &httpUpstreamRecorder{responses: []*http.Response{
				newOpenAIRejectedFieldTestResponse(401, `{"error":{"code":"token_expired","message":"token expired"}}`),
				newOpenAIRejectedFieldTestResponse(200, `{"id":"resp_ok","usage":{"input_tokens":1,"output_tokens":2}}`),
			}}
			svc := newOpenAIRejectedFieldTestService(upstream)
			svc.openAITokenProvider = NewOpenAITokenProvider(repo, newOpenAITokenCacheStub(), nil)
			svc.openAITokenProvider.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil), newInFlightRotation(func(context.Context) { cancel() }))
			body := []byte(`{"model":"gpt-5.4","instructions":"synthetic","stream":false,"input":[{"role":"user","content":"synthetic"}]}`)
			c := newOpenAIRejectedFieldTestContext(body)
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
			var result *OpenAIForwardResult
			var err error
			if passthrough {
				result, err = svc.forwardOpenAIPassthrough(ctx, c, account, body, body, "gpt-5.4", false, nil, false, time.Now())
			} else {
				result, err = svc.Forward(ctx, c, account, body)
			}
			require.ErrorIs(t, err, context.Canceled)
			require.Nil(t, result)
			require.Len(t, upstream.requests, 1, "nobody is left to receive another response")
			require.Equal(t, "rotated-rt", repo.account.GetOpenAIRefreshToken())
		})
	}
}
