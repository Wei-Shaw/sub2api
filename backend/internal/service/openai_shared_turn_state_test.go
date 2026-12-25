package service

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type sharedTurnCache struct {
	stubGatewayCache
	t       *testing.T
	mu      sync.Mutex
	err     error
	compat  map[string]OpenAICompatSessionState
	origins map[string]int64
	ws      map[string]OpenAIWSTurnState
}

func newSharedTurnCache(t *testing.T) *sharedTurnCache {
	return &sharedTurnCache{t: t, compat: make(map[string]OpenAICompatSessionState), origins: make(map[string]int64), ws: make(map[string]OpenAIWSTurnState)}
}

func (m *sharedTurnCache) check(ctx context.Context) error {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > time.Second {
		m.t.Error("missing short Redis deadline")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return m.err
}

func (m *sharedTurnCache) GetOpenAICompatSession(ctx context.Context, key string) (OpenAICompatSessionState, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.compat[key], time.Minute, m.check(ctx)
}

func (m *sharedTurnCache) UpdateOpenAICompatSession(ctx context.Context, key string, update OpenAICompatSessionUpdate, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(ctx); err != nil {
		return err
	}
	state := m.compat[key]
	state.apply(update)
	m.compat[key] = state
	return nil
}

func (m *sharedTurnCache) SetOpenAICodexTurnStateOrigin(ctx context.Context, seed string, accountID int64, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(ctx); err != nil {
		return err
	}
	m.origins[seed] = accountID
	return nil
}

func (m *sharedTurnCache) GetOpenAICodexTurnStateOrigin(ctx context.Context, seed string) (int64, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.origins[seed], time.Minute, m.check(ctx)
}

func (m *sharedTurnCache) SetOpenAIWSTurnState(ctx context.Context, key string, state OpenAIWSTurnState, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(ctx); err != nil {
		return err
	}
	m.ws[key] = state
	return nil
}

func (m *sharedTurnCache) GetOpenAIWSTurnState(ctx context.Context, key string) (OpenAIWSTurnState, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ws[key], time.Minute, m.check(ctx)
}

func (m *sharedTurnCache) DeleteOpenAIWSTurnState(ctx context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(ctx); err != nil {
		return err
	}
	delete(m.ws, key)
	return nil
}

func TestSharedTurnStateCompat(t *testing.T) {
	cache := newSharedTurnCache(t)
	a, b := &OpenAIGatewayService{cache: cache}, &OpenAIGatewayService{cache: cache}
	t.Cleanup(a.CloseOpenAIWSPool)
	t.Cleanup(b.CloseOpenAIWSPool)
	c, _ := newTurnStateTestContext(t, 7, "session")
	account := &Account{ID: 1}
	ctx := t.Context()
	b.bindOpenAICompatSessionResponseID(ctx, c, account, "key", "stale")
	a.bindOpenAICompatSessionResponseID(nil, c, account, "key", "resp")
	a.bindOpenAICompatSessionTurnState(ctx, c, account, "key", "blob")
	require.Equal(t, "resp", b.getOpenAICompatSessionResponseID(ctx, c, account, "key"))
	require.Equal(t, "blob", b.getOpenAICompatSessionTurnState(ctx, c, account, "key"))
	require.Empty(t, b.getOpenAICompatSessionTurnState(ctx, c, &Account{ID: 2}, "key"))
	require.Empty(t, b.getOpenAICompatSessionResponseID(ctx, nil, account, "key"))
	a.deleteOpenAICompatSessionResponseID(ctx, c, account, "key")
	require.Empty(t, b.getOpenAICompatSessionResponseID(ctx, c, account, "key"))
	require.Equal(t, "blob", b.getOpenAICompatSessionTurnState(ctx, c, account, "key"))
	var wg sync.WaitGroup
	wg.Go(func() { a.bindOpenAICompatSessionResponseID(ctx, c, account, "key", "next") })
	wg.Go(func() { b.bindOpenAICompatSessionTurnState(ctx, c, account, "key", "fresh") })
	wg.Wait()
	require.Equal(t, OpenAICompatSessionState{ResponseID: "next", TurnState: "fresh"}, a.openAICompatSession(ctx, c, account, "key"))
	a.disableOpenAICompatSessionContinuation(ctx, c, account, "key")
	b.bindOpenAICompatSessionResponseID(ctx, c, account, "key", "late")
	require.True(t, b.isOpenAICompatSessionContinuationDisabled(ctx, c, account, "key"))
	require.Empty(t, b.getOpenAICompatSessionResponseID(ctx, c, account, "key"))
	require.Equal(t, "fresh", b.getOpenAICompatSessionTurnState(ctx, c, account, "key"))
	clear(cache.compat)
	require.Zero(t, b.openAICompatSession(ctx, c, account, "key"), "an expired key must not resurrect a local binding")
}

type delayedCompatReadCache struct {
	*sharedTurnCache
	read, release chan struct{}
}

func (m *delayedCompatReadCache) GetOpenAICompatSession(ctx context.Context, key string) (OpenAICompatSessionState, time.Duration, error) {
	state, ttl, err := m.sharedTurnCache.GetOpenAICompatSession(ctx, key)
	close(m.read)
	select {
	case <-m.release:
		return state, ttl, err
	case <-ctx.Done():
		return OpenAICompatSessionState{}, 0, ctx.Err()
	}
}

func TestOpenAISharedTurnStateLateReadPreservesLocalWrite(t *testing.T) {
	cache := &delayedCompatReadCache{newSharedTurnCache(t), make(chan struct{}), make(chan struct{})}
	s := &OpenAIGatewayService{cache: cache}
	t.Cleanup(s.CloseOpenAIWSPool)
	account := &Account{ID: 1}
	ctx := t.Context()
	s.bindOpenAICompatSessionTurnState(ctx, nil, account, "key", "old")
	result := make(chan string, 1)
	go func() {
		result <- s.getOpenAICompatSessionTurnState(ctx, nil, account, "key")
	}()
	<-cache.read
	s.bindOpenAICompatSessionTurnState(ctx, nil, account, "key", "new")
	close(cache.release)
	require.Equal(t, "old", <-result, "the Redis snapshot remains authoritative for this read")
	cache.err = context.DeadlineExceeded
	s.cache = cache.sharedTurnCache
	require.Equal(t, "new", s.getOpenAICompatSessionTurnState(ctx, nil, account, "key"), "late reads must not roll back the fallback")
}

func TestSharedTurnStateEcho(t *testing.T) {
	cache := newSharedTurnCache(t)
	a, b := &OpenAIGatewayService{cache: cache}, &OpenAIGatewayService{cache: cache}
	ca, _ := newTurnStateTestContext(t, 7, "session")
	cb, _ := newTurnStateTestContext(t, 7, "session")
	one, two := &Account{ID: 1}, &Account{ID: 2}
	b.noteOpenAICodexTurnStateProvenance(cb, two)
	a.noteOpenAICodexTurnStateProvenance(ca, one)
	echo := func(account *Account) string {
		h, _, err := b.buildOpenAIWSHeaders(t.Context(), cb, account, "token", OpenAIWSProtocolDecision{}, false, "blob", "", "", "", "")
		require.NoError(t, err)
		return h.Get(openAIWSTurnStateHeader)
	}
	require.Empty(t, echo(two))
	require.Equal(t, "blob", echo(one))
	a.noteOpenAICodexTurnStateProvenance(ca, two)
	require.Equal(t, "blob", echo(two))
	require.Empty(t, echo(one))
	cache.err = context.DeadlineExceeded
	require.Empty(t, echo(one), "a successful read must also refresh the fallback")
	require.Equal(t, "blob", echo(two))
}

func TestSharedTurnStateWS(t *testing.T) {
	cache := newSharedTurnCache(t)
	a, b := NewOpenAIWSStateStore(cache), NewOpenAIWSStateStore(cache)
	b.BindSessionTurnState(7, "session", "stale", time.Minute)
	a.BindSessionTurnState(7, "session", "blob", time.Minute)
	got, ok := b.GetSessionTurnState(7, "session")
	require.True(t, ok)
	require.Equal(t, "blob", got)
	_, ok = b.GetSessionTurnState(9, "session")
	require.False(t, ok)
	bindOpenAIWSAccountTurnState(a, 7, "session", 1, "one", time.Minute)
	_, ok = getOpenAIWSAccountTurnState(b, 7, "session", 2)
	require.False(t, ok, "even a session without a client session-id must isolate accounts")
	got, ok = getOpenAIWSAccountTurnState(b, 7, "session", 1)
	require.True(t, ok)
	require.Equal(t, "one", got)
	bindOpenAIWSAccountTurnState(a, 7, "session", 2, "two", time.Minute)
	_, ok = getOpenAIWSAccountTurnState(b, 7, "session", 1)
	require.False(t, ok)
	a.DeleteSessionTurnState(7, "session")
	_, ok = b.GetSessionTurnState(7, "session")
	require.False(t, ok)
	cache.err = context.DeadlineExceeded
	_, ok = b.GetSessionTurnState(7, "session")
	require.False(t, ok, "deleted shared state must not be retained locally")
}

func TestSharedTurnStateFallback(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"unsupported", nil},
		{"unavailable", errors.New("redis down")},
		{"timeout", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cache GatewayCache = &stubGatewayCache{}
			if tc.err != nil {
				shared := newSharedTurnCache(t)
				shared.err = tc.err
				cache = shared
			}
			s := &OpenAIGatewayService{cache: cache}
			t.Cleanup(s.CloseOpenAIWSPool)
			c, _ := newTurnStateTestContext(t, 7, "session")
			account := &Account{ID: 1}
			var wg sync.WaitGroup
			wg.Go(func() { s.bindOpenAICompatSessionResponseID(nil, c, account, "key", "resp") })
			wg.Go(func() { s.bindOpenAICompatSessionTurnState(nil, c, account, "key", "blob") })
			wg.Wait()
			require.Equal(t, "resp", s.getOpenAICompatSessionResponseID(nil, c, account, "key"))
			require.Equal(t, "blob", s.getOpenAICompatSessionTurnState(nil, c, account, "key"))
			s.noteOpenAICodexTurnStateProvenance(c, account)
			h := http.Header{}
			h.Set(openAIWSTurnStateHeader, "blob")
			s.guardOpenAICodexTurnStateEcho(c, &Account{ID: 2}, h)
			require.Empty(t, h.Get(openAIWSTurnStateHeader))
			store := s.getOpenAIWSStateStore()
			store.BindSessionTurnState(7, "session", "blob", time.Minute)
			got, ok := store.GetSessionTurnState(7, "session")
			require.True(t, ok)
			require.Equal(t, "blob", got)
			store.DeleteSessionTurnState(7, "session")
			_, ok = store.GetSessionTurnState(7, "session")
			require.False(t, ok)
		})
	}
}
