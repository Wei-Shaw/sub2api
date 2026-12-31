//go:build unit

package service

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type countingModelAvailabilityRepo struct {
	*mockAccountRepoForPlatform
	calls atomic.Int64
	err   error
}

func (r *countingModelAvailabilityRepo) ListModelAvailabilityCandidates(
	ctx context.Context,
	groupID *int64,
	platforms []string,
	includeGrouped bool,
) ([]Account, error) {
	r.calls.Add(1)
	if r.err != nil {
		return nil, r.err
	}
	return r.mockAccountRepoForPlatform.ListModelAvailabilityCandidates(ctx, groupID, platforms, includeGrouped)
}

func newCountingModelAvailabilityRepo() (*countingModelAvailabilityRepo, int64) {
	groupID := int64(42)
	return &countingModelAvailabilityRepo{
		mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
			accounts: []Account{
				{
					ID:          1,
					Platform:    PlatformOpenAI,
					Status:      StatusActive,
					Schedulable: true,
					AccountGroups: []AccountGroup{
						{GroupID: groupID},
					},
					Credentials: map[string]any{
						"model_mapping": map[string]any{"gpt-5": "gpt-5"},
					},
				},
			},
			accountsByID: map[int64]*Account{},
		},
	}, groupID
}

func TestOpenAIDiagnoseModelAvailabilityCachesRepeatedQueries(t *testing.T) {
	repo, groupID := newCountingModelAvailabilityRepo()
	svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig()}
	ctx := context.Background()

	first := svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.True(t, first.HasAccountsInPool)
	require.False(t, first.HasModelSupport)

	for i := 0; i < 10; i++ {
		again := svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
		require.Equal(t, first, again)
	}
	require.Equal(t, int64(1), repo.calls.Load(), "repeated identical diagnoses must share one database query")
}

func TestOpenAIDiagnoseModelAvailabilityCacheSeparatesKeys(t *testing.T) {
	repo, groupID := newCountingModelAvailabilityRepo()
	svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig()}
	ctx := context.Background()

	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.Equal(t, int64(1), repo.calls.Load())

	// A different model must not reuse the cached result.
	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.6-sol", PlatformOpenAI)
	require.Equal(t, int64(2), repo.calls.Load())

	// A different group must not reuse it either.
	otherGroupID := int64(43)
	svc.DiagnoseModelAvailabilityForPlatform(ctx, &otherGroupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.Equal(t, int64(3), repo.calls.Load())

	// A different OpenAI-compatible platform is a different candidate pool.
	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformGrok)
	require.Equal(t, int64(4), repo.calls.Load())
}

func TestOpenAIDiagnoseModelAvailabilityCacheRefreshesAfterTTL(t *testing.T) {
	repo, groupID := newCountingModelAvailabilityRepo()
	svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig()}
	svc.modelAvailabilityDiagCache.ttl = 5 * time.Millisecond
	ctx := context.Background()

	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.Equal(t, int64(1), repo.calls.Load())

	time.Sleep(20 * time.Millisecond)

	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.Equal(t, int64(2), repo.calls.Load(), "an expired entry must be refreshed from the database")
}

func TestOpenAIDiagnoseModelAvailabilityCacheSingleflight(t *testing.T) {
	repo, groupID := newCountingModelAvailabilityRepo()
	svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig()}
	ctx := context.Background()

	const workers = 32
	start := make(chan struct{})
	results := make([]ModelAvailabilityDiagnosis, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(index int) {
			defer wg.Done()
			<-start
			results[index] = svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
		}(i)
	}
	close(start)
	wg.Wait()

	require.Equal(t, int64(1), repo.calls.Load(), "concurrent identical diagnoses must collapse into one query")
	for _, result := range results {
		require.True(t, result.HasAccountsInPool)
		require.False(t, result.HasModelSupport)
	}
}

func TestOpenAIDiagnoseModelAvailabilityLookupFailureIsNotCached(t *testing.T) {
	repo, groupID := newCountingModelAvailabilityRepo()
	svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig()}
	ctx := context.Background()

	repo.err = errors.New("accounts query failed")
	fallback := svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.True(t, fallback.HasAccountsInPool, "lookup failure must keep the caller on 503")
	require.True(t, fallback.HasModelSupport)
	require.Equal(t, int64(1), repo.calls.Load())

	repo.err = nil
	recovered := svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.True(t, recovered.HasAccountsInPool)
	require.False(t, recovered.HasModelSupport, "the next request must retry the database instead of reusing the failure")
	require.Equal(t, int64(2), repo.calls.Load())
}

func TestModelAvailabilityDiagnosisCacheBoundsEntries(t *testing.T) {
	cache := &modelAvailabilityDiagnosisCache{}
	now := time.Now()
	for i := 0; i < modelAvailabilityDiagnosisCacheMaxEntries+16; i++ {
		cache.setSnapshot(modelAvailabilityDiagnosisCacheKey{
			platform: PlatformOpenAI,
			model:    "model-" + strconv.Itoa(i),
		}, modelAvailabilityDiagnosisSnapshot{
			diagnosis: ModelAvailabilityDiagnosis{HasAccountsInPool: true},
		}, now)
	}

	cache.mu.Lock()
	defer cache.mu.Unlock()
	require.Len(t, cache.entries, modelAvailabilityDiagnosisCacheMaxEntries,
		"attacker-controlled model names must not grow the diagnosis cache without bound")
}

func TestGatewayDiagnoseModelAvailabilityCachesAndSeparatesContexts(t *testing.T) {
	repo, groupID := newCountingModelAvailabilityRepo()
	svc := &GatewayService{accountRepo: repo, cfg: testConfig()}
	ctx := context.Background()

	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.Equal(t, int64(1), repo.calls.Load(), "generic gateway diagnoses must be cached too")

	// The generic support check reads request-scoped inputs; a different
	// thinking setting must not reuse the entry.
	withThinking := WithThinkingEnabled(ctx, true, false)
	svc.DiagnoseModelAvailabilityForPlatform(withThinking, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.Equal(t, int64(2), repo.calls.Load())
}
