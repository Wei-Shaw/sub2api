package oauth

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newTestSessionStore(t *testing.T) *SessionStore {
	t.Helper()
	store := NewSessionStore()
	t.Cleanup(store.Stop)
	return store
}

func TestSessionStoreSetGetDelete(t *testing.T) {
	store := newTestSessionStore(t)

	got, ok := store.Get("missing")
	require.False(t, ok)
	require.Nil(t, got)

	session := &OAuthSession{
		State:        "state-1",
		CodeVerifier: "verifier-1",
		Scope:        ScopeOAuth,
		ProxyURL:     "http://proxy.invalid",
		CreatedAt:    time.Now(),
	}
	store.Set("session-1", session)
	got, ok = store.Get("session-1")
	require.True(t, ok)
	require.Same(t, session, got)

	replacement := &OAuthSession{
		State:        "state-2",
		CodeVerifier: "verifier-2",
		Scope:        ScopeInference,
		CreatedAt:    time.Now(),
	}
	store.Set("session-1", replacement)
	got, ok = store.Get("session-1")
	require.True(t, ok)
	require.Same(t, replacement, got)
	require.NotSame(t, session, got)

	store.Delete("session-1")
	got, ok = store.Get("session-1")
	require.False(t, ok)
	require.Nil(t, got)
	require.NotPanics(t, func() { store.Delete("session-1") })
}

func TestSessionStoreRejectsExpiredSessions(t *testing.T) {
	store := newTestSessionStore(t)
	now := time.Now()

	// Pin the documented 30-minute lifetime independently of the production
	// SessionTTL constant so a mistaken constant change is caught here.
	require.Equal(t, 30*time.Minute, SessionTTL)
	store.Set("stale", &OAuthSession{CreatedAt: now.Add(-31 * time.Minute)})
	got, ok := store.Get("stale")
	require.False(t, ok)
	require.Nil(t, got)

	store.Set("zero_created_at", &OAuthSession{})
	got, ok = store.Get("zero_created_at")
	require.False(t, ok)
	require.Nil(t, got)

	justWithin := &OAuthSession{CreatedAt: now.Add(-29 * time.Minute)}
	store.Set("just_within_ttl", justWithin)
	got, ok = store.Get("just_within_ttl")
	require.True(t, ok)
	require.Same(t, justWithin, got)

	fresh := &OAuthSession{CreatedAt: now}
	store.Set("fresh", fresh)
	got, ok = store.Get("fresh")
	require.True(t, ok)
	require.Same(t, fresh, got)
}

func TestSessionStoreConcurrentAccess(t *testing.T) {
	store := newTestSessionStore(t)

	var wg sync.WaitGroup
	for worker := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 100 {
				key := fmt.Sprintf("session-%d-%d", worker, i)
				session := &OAuthSession{CreatedAt: time.Now()}
				store.Set(key, session)
				if got, ok := store.Get(key); !ok || got != session {
					t.Errorf("Get(%q) did not return the session written by the same worker", key)
					return
				}
				store.Delete(key)
				if got, ok := store.Get(key); ok || got != nil {
					t.Errorf("Get(%q) still returned a deleted session", key)
					return
				}
			}
		}()
	}
	wg.Wait()
}
