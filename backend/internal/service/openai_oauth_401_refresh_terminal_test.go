//go:build unit

package service

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A terminal failure disables the credential owner, even when a shadow sent the request.
func TestOpenAIOAuth401TerminalFailureDisablesCredentialOwner(t *testing.T) {
	parent := oauth401Account(10)
	parent.Schedulable = true
	shadow := oauth401ShadowAccount(20, parent.ID)
	events := &oauth401EventLog{}
	cache := &oauth401RecordingCache{refreshAPICacheStub: refreshAPICacheStub{lockResult: true}, log: events}
	fixture := newOAuth401Fixture(t, &oauth401AlwaysUpstream{}, cache, parent)
	fixture.provider.tokenCache = cache
	fixture.provider.SetAccountRuntimeBlocker(&oauth401RecordingBlocker{log: events})
	fixture.repo.onSetError = func() { events.add("set_error") }
	fixture.executor.err = errors.New("invalid_grant: the refresh token is no longer valid")

	resp, err := fixture.send(t, shadow, "A")
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	readOAuth401Body(t, resp)

	require.Equal(t, []string{
		"delete:" + OpenAITokenCacheKey(parent),
		"set_error",
		"block:10:token_refresh_non_retryable",
	}, events.snapshot())
	messages, ids := fixture.repo.accountErrors()
	require.Equal(t, []int64{10}, ids)
	require.Len(t, messages, 1)
	require.True(t, strings.HasPrefix(messages[0], "Token refresh failed (non-retryable): "), messages[0])
	require.Equal(t, OpenAITokenCacheKey(parent), cache.deleteKey)
	stored := fixture.repo.snapshot()
	require.Equal(t, StatusError, stored.Status)
	require.Equal(t, messages[0], stored.ErrorMessage)
	require.False(t, stored.Schedulable)
}

// A retryable failure leaves scheduling, the account state and the token cache alone.
func TestOpenAIOAuth401RetryableFailureLeavesBlockerAndCacheAlone(t *testing.T) {
	account := oauth401Account(1)
	events := &oauth401EventLog{}
	cache := &oauth401RecordingCache{refreshAPICacheStub: refreshAPICacheStub{lockResult: true}, log: events}
	fixture := newOAuth401Fixture(t, &oauth401AlwaysUpstream{}, cache, account)
	fixture.provider.tokenCache = cache
	fixture.provider.SetAccountRuntimeBlocker(&oauth401RecordingBlocker{log: events})
	fixture.repo.onSetError = func() { events.add("set_error") }
	fixture.executor.err = errors.New("dial tcp 1.2.3.4:443: connection reset by peer")

	resp, err := fixture.send(t, account, "A")
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	readOAuth401Body(t, resp)

	require.Empty(t, events.snapshot())
	require.Empty(t, fixture.repo.setErrors)
	require.Equal(t, 1, fixture.executor.refreshCalls)
	require.Equal(t, 0, cache.deleteCalls)
	require.Equal(t, "A", fixture.repo.token())
}

// A terminal failure returns the token another worker persisted instead of blocking or
// failing the account, drops the cached token that still holds the rejected one, and resends
// with the stored token.
func TestOpenAIOAuth401TerminalFailureUsesStoredReplacement(t *testing.T) {
	account := oauth401Account(1)
	events := &oauth401EventLog{}
	cache := &oauth401RecordingCache{refreshAPICacheStub: refreshAPICacheStub{lockResult: true}, log: events}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		oauth401UnauthorizedResponse("A"),
		oauth401Response(http.StatusOK, oauth401OKBody),
	}}
	fixture := newOAuth401Fixture(t, upstream, cache, account)
	fixture.provider.tokenCache = cache
	fixture.provider.SetAccountRuntimeBlocker(&oauth401RecordingBlocker{log: events})
	fixture.repo.onSetError = func() { events.add("set_error") }
	fixture.executor.err = errors.New("invalid_grant: the refresh token is no longer valid")
	fixture.executor.onRefresh = func() { fixture.repo.setToken("B") }

	resp, err := fixture.send(t, account, "A")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	readOAuth401Body(t, resp)

	require.Len(t, upstream.requests, 2)
	require.Equal(t, "Bearer B", upstream.requests[1].Header.Get("Authorization"))
	require.Equal(t, []string{"delete:" + OpenAITokenCacheKey(account), "delete:" + OpenAITokenCacheKey(account)}, events.snapshot())
	require.Empty(t, fixture.repo.setErrors)
	require.Equal(t, 2, cache.deleteCalls)
	require.Equal(t, "B", fixture.repo.token())
}

// Failing to write the account error or to drop the cached token does not change what the
// client gets. Only a successful error write blocks scheduling.
func TestOpenAIOAuth401TerminalFailureWriteErrors(t *testing.T) {
	cases := []struct {
		name       string
		setErr     error
		deleteErr  error
		wantEvents func(key string) []string
	}{
		{name: "error write fails", setErr: errors.New("db down"), wantEvents: func(key string) []string {
			return []string{"delete:" + key, "set_error"}
		}},
		{name: "cache delete fails", deleteErr: errors.New("redis down"), wantEvents: func(key string) []string {
			return []string{"delete:" + key, "set_error", "block:1:token_refresh_non_retryable"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := oauth401Account(1)
			account.Schedulable = true
			events := &oauth401EventLog{}
			cache := &oauth401RecordingCache{refreshAPICacheStub: refreshAPICacheStub{lockResult: true}, log: events, deleteErr: tc.deleteErr}
			fixture := newOAuth401Fixture(t, &oauth401AlwaysUpstream{}, cache, account)
			fixture.provider.tokenCache = cache
			fixture.provider.SetAccountRuntimeBlocker(&oauth401RecordingBlocker{log: events})
			fixture.repo.onSetError = func() { events.add("set_error") }
			fixture.repo.setErr = tc.setErr
			fixture.executor.err = errors.New("invalid_grant: the refresh token is no longer valid")

			resp, err := fixture.send(t, account, "A")
			require.NoError(t, err)
			require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
			require.Contains(t, readOAuth401Body(t, resp), `"rejected":"A"`)

			require.Equal(t, tc.wantEvents(OpenAITokenCacheKey(account)), events.snapshot())
			require.Equal(t, 1, fixture.repo.accountErrorCount())
			stored := fixture.repo.snapshot()
			require.Equal(t, tc.setErr != nil, stored.IsSchedulable())
			if tc.setErr != nil {
				require.Empty(t, stored.ErrorMessage)
			} else {
				require.Equal(t, StatusError, stored.Status)
				require.False(t, stored.Schedulable)
				require.Equal(t, nonRetryableRefreshErrorPrefix+fixture.executor.err.Error(), stored.ErrorMessage)
			}
		})
	}
}

func TestOpenAIOAuth401TerminalFailureReplacementDuringEviction(t *testing.T) {
	account := oauth401Account(1)
	account.Schedulable = true
	events := &oauth401EventLog{}
	cache := &oauth401RecordingCache{refreshAPICacheStub: refreshAPICacheStub{lockResult: true}, log: events}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		oauth401UnauthorizedResponse("A"),
		oauth401Response(http.StatusOK, oauth401OKBody),
	}}
	fixture := newOAuth401Fixture(t, upstream, cache, account)
	fixture.provider.tokenCache = cache
	fixture.provider.SetAccountRuntimeBlocker(&oauth401RecordingBlocker{log: events})
	cache.onDelete = func() { fixture.repo.setToken("B") }
	fixture.executor.err = errors.New("invalid_grant: the refresh token is no longer valid")

	resp, err := fixture.send(t, account, "A")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	readOAuth401Body(t, resp)

	require.Len(t, upstream.requests, 2)
	require.Equal(t, "Bearer B", upstream.requests[1].Header.Get("Authorization"))
	stored := fixture.repo.snapshot()
	require.True(t, stored.IsSchedulable())
	require.Empty(t, stored.ErrorMessage)
	require.Empty(t, fixture.repo.setErrors)
	require.Equal(t, []string{"delete:" + OpenAITokenCacheKey(account), "delete:" + OpenAITokenCacheKey(account)}, events.snapshot())
}

func TestOpenAIOAuth401TerminalFailureAdminReauthorizationDuringEviction(t *testing.T) {
	account := oauth401Account(1)
	account.Schedulable = true
	account.Credentials["refresh_token"] = "R"
	cache := &oauth401RecordingCache{refreshAPICacheStub: refreshAPICacheStub{lockResult: true}, log: &oauth401EventLog{}}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		oauth401UnauthorizedResponse("A"),
		oauth401Response(http.StatusOK, oauth401OKBody),
	}}
	fixture := newOAuth401Fixture(t, upstream, cache, account)
	fixture.provider.tokenCache = cache
	fixture.provider.SetAccountRuntimeBlocker(fixture.svc)
	fixture.executor.err = errors.New("token_expired")
	cache.onDelete = func() {
		fixture.repo.update(func(current *Account) {
			current.Credentials["access_token"] = "B"
			current.Credentials["refresh_token"] = "T"
			if current.Status == StatusError {
				current.Schedulable = false
			}
		})
	}

	resp, err := fixture.send(t, fixture.repo.snapshot(), "A")
	require.NoError(t, err)
	readOAuth401Body(t, resp)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Len(t, upstream.requests, 2)
	require.Equal(t, "Bearer B", upstream.requests[1].Header.Get("Authorization"))
	stored := fixture.repo.snapshot()
	require.True(t, stored.IsSchedulable())
	require.Empty(t, stored.ErrorMessage)
	require.Equal(t, "T", stored.GetOpenAIRefreshToken())
	require.True(t, fixture.svc.ShouldRetryOpenAIOAuth429(account, nil, nil))
	require.Empty(t, fixture.repo.setErrors)
	require.Equal(t, 2, cache.deleteCalls)
}

func TestOpenAIOAuth401TerminalFailureReplacementAtWrite(t *testing.T) {
	for _, tc := range []struct {
		name        string
		writeFails  bool
		pause       bool
		changeProxy bool
	}{
		{"stale refill", false, false, false},
		{"stale refill during pause", false, true, false},
		{"write fails", true, false, false},
		{"write fails during pause", true, true, false},
		{"write fails after proxy change", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := oauth401Account(1)
			account.Schedulable = true
			cache := &oauth401RefillCache{openAITokenCacheStub: newOpenAITokenCacheStub()}
			key := OpenAITokenCacheKey(account)
			cache.tokens[key] = "A"
			upstream := &httpUpstreamRecorder{responses: []*http.Response{
				oauth401UnauthorizedResponse("A"),
				oauth401Response(http.StatusOK, oauth401OKBody),
			}}
			fixture := newOAuth401Fixture(t, upstream, cache, account)
			fixture.provider.tokenCache = cache
			fixture.provider.SetAccountRuntimeBlocker(fixture.svc)
			fixture.executor.err = errors.New("token_expired")
			replace := func() {
				fixture.repo.update(func(current *Account) {
					current.Credentials["access_token"] = "B"
					current.Schedulable = !tc.pause
					if tc.changeProxy {
						current.ProxyID = new(int64(2))
					}
				})
			}
			var refill string
			var refillErr, invalidateErr error
			if tc.writeFails {
				fixture.executor.onRefresh = replace
				fixture.repo.setErr = errors.New("write unavailable")
			} else {
				cache.beforeSet = func() {
					replace()
					fixture.repo.update(func(current *Account) { current.Credentials["refresh_token"] = "T" })
					invalidateErr = cache.DeleteAccessToken(t.Context(), key)
				}
				fixture.repo.beforeSetError = func() {
					refill, refillErr = fixture.provider.GetAccessToken(t.Context(), fixture.repo.snapshot())
				}
			}

			request := fixture.repo.snapshot()
			resp, err := fixture.send(t, request, "A")
			require.NoError(t, err)
			readOAuth401Body(t, resp)
			if tc.writeFails {
				require.Equal(t, 1, fixture.repo.accountErrorCount())
			} else {
				require.NoError(t, refillErr)
				require.NoError(t, invalidateErr)
				require.Equal(t, "A", refill)
			}
			if tc.pause || tc.changeProxy {
				require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
				require.Len(t, upstream.requests, 1)
			} else {
				require.Equal(t, http.StatusOK, resp.StatusCode)
				require.Len(t, upstream.requests, 2)
				require.Equal(t, "Bearer B", upstream.requests[1].Header.Get("Authorization"))
			}
			stored := fixture.repo.snapshot()
			require.True(t, stored.IsActive())
			require.Equal(t, !tc.pause, stored.Schedulable)
			require.True(t, fixture.svc.ShouldRetryOpenAIOAuth429(request, nil, nil))
			token, err := fixture.provider.GetAccessToken(t.Context(), stored)
			require.NoError(t, err)
			require.Equal(t, "B", token)
		})
	}
}

func TestOpenAIOAuth401TerminalFailureAfterDisable(t *testing.T) {
	for _, tc := range []struct {
		name       string
		clearError bool
		reschedule bool
	}{
		{"credentials only", false, false},
		{"cleared but still paused", true, false},
		{"explicitly restored", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := oauth401Account(1)
			account.Schedulable = true
			upstream := &httpUpstreamRecorder{responses: []*http.Response{
				oauth401UnauthorizedResponse("A"),
				oauth401Response(http.StatusOK, oauth401OKBody),
			}}
			fixture := newOAuth401Fixture(t, upstream, nil, account)
			fixture.provider.SetAccountRuntimeBlocker(fixture.svc)
			fixture.executor.err = errors.New("token_expired")
			fixture.repo.onSetError = func() {
				fixture.repo.update(func(current *Account) {
					current.Credentials["access_token"] = "B"
					current.Credentials["refresh_token"] = "T"
					if tc.clearError {
						current.Status, current.ErrorMessage = StatusActive, ""
					}
					if tc.reschedule {
						current.Schedulable = true
					}
				})
			}

			request := fixture.repo.snapshot()
			resp, err := fixture.send(t, request, "A")
			require.NoError(t, err)
			readOAuth401Body(t, resp)
			stored := fixture.repo.snapshot()
			require.Equal(t, "B", stored.GetOpenAIAccessToken())
			require.Equal(t, "T", stored.GetOpenAIRefreshToken())
			require.Equal(t, tc.reschedule, stored.Schedulable)
			if tc.clearError {
				require.True(t, stored.IsActive())
				require.Empty(t, stored.ErrorMessage)
			} else {
				require.Equal(t, StatusError, stored.Status)
				require.Equal(t, nonRetryableRefreshErrorPrefix+"token_expired", stored.ErrorMessage)
			}
			if tc.reschedule {
				require.Equal(t, http.StatusOK, resp.StatusCode)
				require.Len(t, upstream.requests, 2)
				require.Equal(t, "Bearer B", upstream.requests[1].Header.Get("Authorization"))
			} else {
				require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
				require.Len(t, upstream.requests, 1)
			}
			require.Equal(t, tc.clearError, fixture.svc.ShouldRetryOpenAIOAuth429(request, nil, nil))
		})
	}
}

func TestOpenAIOAuth401TerminalFailureSkipsStaleAttempt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure string
		change  func(*Account)
	}{
		{"pause with replacement", "refresh_token_reused", func(a *Account) {
			a.Credentials["access_token"] = "B"
			a.Schedulable = false
		}},
		{"pause with recovered grant", "invalid_grant", func(a *Account) {
			a.Credentials["access_token"] = "B"
			a.Credentials["refresh_token"] = "rotated"
			a.Schedulable = false
		}},
		{"disabled with recovered grant", "invalid_grant", func(a *Account) {
			a.Credentials["access_token"] = "B"
			a.Credentials["refresh_token"] = "rotated"
			a.Status = StatusDisabled
		}},
		{"admin pause", "refresh_token_reused", func(a *Account) { a.Schedulable = false }},
		{"new grant", "refresh_token_reused", func(a *Account) { a.Credentials["refresh_token"] = "rotated" }},
		{"proxy change", "refresh_token_reused", func(a *Account) { a.ProxyID = new(int64(2)) }},
		{"proxy change with replacement", "token_expired", func(a *Account) {
			a.Credentials["access_token"] = "B"
			a.ProxyID = new(int64(2))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := oauth401Account(1)
			account.Schedulable = true
			upstream := &oauth401AlwaysUpstream{}
			cache := newOpenAITokenCacheStub()
			cache.tokens[OpenAITokenCacheKey(account)] = "A"
			fixture := newOAuth401Fixture(t, upstream, cache, account)
			fixture.provider.tokenCache = cache
			fixture.provider.SetAccountRuntimeBlocker(fixture.svc)
			fixture.executor.err = errors.New(tc.failure)
			expected := fixture.repo.snapshot()
			tc.change(expected)
			fixture.executor.onRefresh = func() { fixture.repo.update(tc.change) }

			resp, err := fixture.send(t, fixture.repo.snapshot(), "A")
			require.NoError(t, err)
			readOAuth401Body(t, resp)
			require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
			require.Equal(t, int32(1), upstream.calls.Load())
			stored := fixture.repo.snapshot()
			require.Equal(t, expected.Status, stored.Status)
			require.True(t, fixture.svc.ShouldRetryOpenAIOAuth429(account, nil, nil))
			require.Empty(t, fixture.repo.setErrors)
			require.Equal(t, expected.Schedulable, stored.Schedulable)

			stored.Schedulable = true
			token, err := fixture.provider.GetAccessToken(t.Context(), stored)
			require.NoError(t, err)
			require.Equal(t, expected.GetOpenAIAccessToken(), token)
		})
	}
}

func TestOpenAIOAuth401TerminalFailureAfterGrantRotation(t *testing.T) {
	account := oauth401Account(1)
	account.Schedulable = true
	upstream := &oauth401AlwaysUpstream{}
	fixture := newOAuth401Fixture(t, upstream, nil, account)
	fixture.executor.err = errors.New("invalid_grant")
	cache := &oauth401RecordingCache{log: &oauth401EventLog{}}
	fixture.provider.tokenCache = cache
	cache.onDelete = func() {
		fixture.repo.update(func(current *Account) { current.Credentials["refresh_token"] = "rotated" })
	}

	resp, err := fixture.send(t, fixture.repo.snapshot(), "A")
	require.NoError(t, err)
	readOAuth401Body(t, resp)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	require.Equal(t, int32(1), upstream.calls.Load())
	require.Empty(t, fixture.repo.setErrors)
	require.Equal(t, 1, cache.deleteCalls)
	stored := fixture.repo.snapshot()
	require.Equal(t, "rotated", stored.GetOpenAIRefreshToken())
	require.True(t, stored.IsSchedulable())
	require.Empty(t, stored.ErrorMessage)
}

func TestOpenAIOAuth401TerminalFailurePreservesAdminPause(t *testing.T) {
	account := oauth401Account(1)
	account.Schedulable = true
	upstream := &oauth401AlwaysUpstream{}
	fixture := newOAuth401Fixture(t, upstream, nil, account)
	fixture.executor.err = errors.New("invalid_grant")
	cache := &oauth401RecordingCache{log: &oauth401EventLog{}}
	fixture.provider.tokenCache = cache
	cache.onDelete = func() {
		fixture.repo.update(func(current *Account) {
			current.Credentials["access_token"] = "B"
			current.Schedulable = false
		})
	}

	request := fixture.repo.snapshot()
	request.Credentials["refresh_token"] = "stale"
	resp, err := fixture.send(t, request, "A")
	require.NoError(t, err)
	readOAuth401Body(t, resp)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	require.Equal(t, int32(1), upstream.calls.Load())
	require.Empty(t, fixture.repo.setErrors)
	require.Equal(t, 2, cache.deleteCalls)
	stored := fixture.repo.snapshot()
	require.Equal(t, "B", stored.GetOpenAIAccessToken())
	require.True(t, stored.IsActive())
	require.Empty(t, stored.ErrorMessage)
	require.False(t, stored.Schedulable)
}

func TestOpenAIOAuth401TerminalFailurePreservesConcurrentError(t *testing.T) {
	account := oauth401Account(1)
	account.Schedulable = true
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		oauth401UnauthorizedResponse("A"),
		oauth401Response(http.StatusOK, oauth401OKBody),
	}}
	fixture := newOAuth401Fixture(t, upstream, nil, account)
	fixture.provider.SetAccountRuntimeBlocker(fixture.svc)
	fixture.executor.err = errors.New("invalid_grant")
	cache := &oauth401RecordingCache{log: &oauth401EventLog{}}
	fixture.provider.tokenCache = cache
	cache.onDelete = func() {
		fixture.repo.update(func(current *Account) {
			current.Credentials["access_token"] = "B"
			current.Status = StatusError
			current.ErrorMessage = "access denied"
			current.Schedulable = false
		})
		fixture.svc.BlockAccountScheduling(account, time.Time{}, "access_denied")
	}

	resp, err := fixture.send(t, fixture.repo.snapshot(), "A")
	require.NoError(t, err)
	readOAuth401Body(t, resp)
	require.False(t, fixture.svc.ShouldRetryOpenAIOAuth429(account, nil, nil))
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	require.Len(t, upstream.requests, 1)
	require.Empty(t, fixture.repo.setErrors)
	require.Equal(t, 2, cache.deleteCalls)
	stored := fixture.repo.snapshot()
	require.Equal(t, StatusError, stored.Status)
	require.Equal(t, "access denied", stored.ErrorMessage)
	require.False(t, stored.Schedulable)
}
