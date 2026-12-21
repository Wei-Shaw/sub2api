//go:build unit

package service

import (
	"context"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type autoExtendRepoStub struct {
	AccountRepository
	accounts []Account
	extra    map[int64]map[string]any
}

func (r *autoExtendRepoStub) ListSchedulable(context.Context) ([]Account, error) {
	return r.accounts, nil
}

func (r *autoExtendRepoStub) UpdateExtra(_ context.Context, id int64, updates map[string]any) error {
	if r.extra == nil {
		r.extra = make(map[int64]map[string]any)
	}
	r.extra[id] = updates
	return nil
}

func (r *autoExtendRepoStub) state(t *testing.T, id int64) ModelMappingAutoExtendState {
	t.Helper()
	updates, ok := r.extra[id]
	require.True(t, ok, "state not saved for account %d", id)
	return modelMappingAutoExtendStateOf(&Account{Extra: updates})
}

type autoExtendWriterStub struct {
	added    map[int64]map[string]string
	rejectID int64
}

func (w *autoExtendWriterStub) AddModelMappingEntries(_ context.Context, id int64, entries map[string]string) (bool, error) {
	if id == w.rejectID {
		return false, nil
	}
	if w.added == nil {
		w.added = make(map[int64]map[string]string)
	}
	w.added[id] = entries
	return true, nil
}

type autoExtendProberStub struct {
	catalog map[int64][]string
	results map[string]string // "id/model" -> "" for success, error message otherwise
	probed  []string
}

func (p *autoExtendProberStub) SyncUpstreamModelCatalog(_ context.Context, account *Account) (*UpstreamModelCatalog, error) {
	return &UpstreamModelCatalog{Models: p.catalog[account.ID]}, nil
}

func (p *autoExtendProberStub) RunTestBackground(_ context.Context, accountID int64, modelID string) (*ScheduledTestResult, error) {
	key := strconv.FormatInt(accountID, 10) + "/" + modelID
	p.probed = append(p.probed, key)
	if msg, ok := p.results[key]; ok && msg != "" {
		return &ScheduledTestResult{Status: "failed", ErrorMessage: msg}, nil
	}
	return &ScheduledTestResult{Status: "success"}, nil
}

var autoExtendNow = time.Date(2026, 12, 14, 5, 20, 0, 0, time.UTC)

func autoExtendAccount(id int64, mapping map[string]any, extra map[string]any) Account {
	if extra == nil {
		extra = map[string]any{ModelMappingAutoExtendExtraKey: true}
	}
	creds := map[string]any{"access_token": "at"}
	if mapping != nil {
		creds["model_mapping"] = mapping
	}
	return Account{
		ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
		Credentials: creds, Extra: extra,
	}
}

func newAutoExtendService(repo *autoExtendRepoStub, writer *autoExtendWriterStub, prober *autoExtendProberStub, cfg config.ModelMappingAutoExtendConfig) *ModelMappingAutoExtendService {
	cfg.Enabled = true
	if cfg.IntervalMinutes == 0 {
		cfg.IntervalMinutes = 1440
	}
	if cfg.RejectedBackoffHours == 0 {
		cfg.RejectedBackoffHours = 336
	}
	if cfg.FailedBackoffHours == 0 {
		cfg.FailedBackoffHours = 12
	}
	svc := NewModelMappingAutoExtendService(repo, writer, prober, cfg)
	svc.now = func() time.Time { return autoExtendNow }
	return svc
}

func TestModelMappingAutoExtendAddsOnlyProbeVerifiedModels(t *testing.T) {
	repo := &autoExtendRepoStub{accounts: []Account{
		autoExtendAccount(1, map[string]any{"gpt-5.5": "gpt-5.5", "gpt-6-*": "gpt-6"}, nil),
		// Not opted in: never probed, but its identity mappings are peer candidates.
		autoExtendAccount(2, map[string]any{"gpt-6.1-sol": "gpt-6.1-sol", "alias": "gpt-5.5"}, map[string]any{}),
	}}
	writer := &autoExtendWriterStub{}
	prober := &autoExtendProberStub{
		catalog: map[int64][]string{1: {"gpt-5.5", "gpt-6-luna", "gpt-6.3-astra", "gpt-6.4-sol", "gpt-6.5-x", "gpt-x-audio"}},
		results: map[string]string{
			"1/gpt-6.4-sol": "API returned 400: The 'gpt-6.4-sol' model is not supported when using Codex with a ChatGPT account",
			"1/gpt-6.5-x":   "API returned 429: usage limit reached",
		},
	}
	svc := newAutoExtendService(repo, writer, prober, config.ModelMappingAutoExtendConfig{ExcludeModels: []string{"gpt-x-*"}})

	summary := svc.RunOnce(context.Background())

	sort.Strings(prober.probed)
	// gpt-5.5 is mapped, gpt-6-luna is covered by the wildcard, gpt-x-audio is excluded,
	// "alias" is not an identity mapping; account 2 is not opted in.
	require.Equal(t, []string{"1/gpt-6.1-sol", "1/gpt-6.3-astra", "1/gpt-6.4-sol", "1/gpt-6.5-x"}, prober.probed)
	require.Equal(t, map[int64]map[string]string{1: {"gpt-6.1-sol": "gpt-6.1-sol", "gpt-6.3-astra": "gpt-6.3-astra"}}, writer.added)
	require.Equal(t, ModelMappingAutoExtendSummary{Accounts: 1, Probes: 4, Added: 2}, summary)

	state := repo.state(t, 1)
	require.Equal(t, []string{"gpt-6.1-sol", "gpt-6.3-astra"}, state.LastAdded)
	require.NotNil(t, state.CheckedAt)
	require.True(t, state.CheckedAt.Equal(autoExtendNow))
	require.Equal(t, autoExtendNow.Add(336*time.Hour), state.Models["gpt-6.4-sol"].RetryAfter, "400 is a long backoff")
	require.Equal(t, autoExtendNow.Add(12*time.Hour), state.Models["gpt-6.5-x"].RetryAfter, "429 is a short backoff")
	require.Contains(t, state.Models["gpt-6.4-sol"].Error, "not supported")
	_, touched := repo.extra[2]
	require.False(t, touched)
}

func TestModelMappingAutoExtendSkipsIneligibleAccounts(t *testing.T) {
	future := autoExtendNow.Add(time.Hour)
	recent := autoExtendNow.Add(-time.Hour)
	passthrough := autoExtendAccount(2, map[string]any{"a": "a"}, map[string]any{
		ModelMappingAutoExtendExtraKey: true, "openai_passthrough": true,
	})
	rateLimited := autoExtendAccount(3, map[string]any{"a": "a"}, nil)
	rateLimited.RateLimitResetAt = &future
	notDue := autoExtendAccount(4, map[string]any{"a": "a"}, map[string]any{
		ModelMappingAutoExtendExtraKey:      true,
		ModelMappingAutoExtendStateExtraKey: map[string]any{"checked_at": recent.Format(time.RFC3339)},
	})
	disabled := autoExtendAccount(5, map[string]any{"a": "a"}, nil)
	disabled.Schedulable = false
	repo := &autoExtendRepoStub{accounts: []Account{
		autoExtendAccount(1, nil, nil),              // allow-all (no mapping)
		autoExtendAccount(6, map[string]any{}, nil), // allow-all (empty mapping)
		autoExtendAccount(7, map[string]any{"a": "a"}, map[string]any{ModelMappingAutoExtendExtraKey: false}),
		passthrough, rateLimited, notDue, disabled,
	}}
	prober := &autoExtendProberStub{catalog: map[int64][]string{1: {"b"}, 2: {"b"}, 3: {"b"}, 4: {"b"}, 5: {"b"}, 6: {"b"}, 7: {"b"}}}
	svc := newAutoExtendService(repo, &autoExtendWriterStub{}, prober, config.ModelMappingAutoExtendConfig{})

	summary := svc.RunOnce(context.Background())

	require.Empty(t, prober.probed)
	require.Zero(t, summary.Accounts)
	require.Empty(t, repo.extra)
}

func TestModelMappingAutoExtendHonoursBackoff(t *testing.T) {
	repo := &autoExtendRepoStub{accounts: []Account{autoExtendAccount(1, map[string]any{"a": "a"}, map[string]any{
		ModelMappingAutoExtendExtraKey: true,
		ModelMappingAutoExtendStateExtraKey: map[string]any{"models": map[string]any{
			"waiting": map[string]any{"retry_after": autoExtendNow.Add(time.Hour).Format(time.RFC3339), "error": "API returned 400"},
			"expired": map[string]any{"retry_after": autoExtendNow.Add(-time.Hour).Format(time.RFC3339), "error": "API returned 429"},
		}},
	})}}
	writer := &autoExtendWriterStub{}
	prober := &autoExtendProberStub{catalog: map[int64][]string{1: {"waiting", "expired"}}}
	svc := newAutoExtendService(repo, writer, prober, config.ModelMappingAutoExtendConfig{})

	svc.RunOnce(context.Background())

	require.Equal(t, []string{"1/expired"}, prober.probed)
	require.Equal(t, map[string]string{"expired": "expired"}, writer.added[1])
	state := repo.state(t, 1)
	require.Contains(t, state.Models, "waiting")
	require.NotContains(t, state.Models, "expired")
}

func TestModelMappingAutoExtendStopsAtProbeBudgetWithoutMarkingChecked(t *testing.T) {
	repo := &autoExtendRepoStub{accounts: []Account{
		autoExtendAccount(1, map[string]any{"a": "a"}, nil),
		autoExtendAccount(2, map[string]any{"a": "a"}, nil),
	}}
	writer := &autoExtendWriterStub{}
	prober := &autoExtendProberStub{catalog: map[int64][]string{1: {"m1", "m2", "m3"}, 2: {"m1"}}}
	svc := newAutoExtendService(repo, writer, prober, config.ModelMappingAutoExtendConfig{MaxProbesPerRun: 2})

	summary := svc.RunOnce(context.Background())

	require.Equal(t, 2, summary.Probes)
	require.Equal(t, map[string]string{"m1": "m1", "m2": "m2"}, writer.added[1])
	require.Nil(t, repo.state(t, 1).CheckedAt, "an account cut short must stay due")
	_, touched := repo.extra[2]
	require.False(t, touched)
}

func TestModelMappingAutoExtendRecordsNothingWhenWriteGuardRejects(t *testing.T) {
	repo := &autoExtendRepoStub{accounts: []Account{autoExtendAccount(1, map[string]any{"a": "a"}, nil)}}
	prober := &autoExtendProberStub{catalog: map[int64][]string{1: {"b"}}}
	svc := newAutoExtendService(repo, &autoExtendWriterStub{rejectID: 1}, prober, config.ModelMappingAutoExtendConfig{})

	summary := svc.RunOnce(context.Background())

	require.Zero(t, summary.Added)
	require.Empty(t, repo.state(t, 1).LastAdded)
}

func TestModelMappingAutoExtendSkipsForeignVendorModelsOnOpenAIOAuth(t *testing.T) {
	repo := &autoExtendRepoStub{accounts: []Account{autoExtendAccount(1, map[string]any{"a": "a"}, nil)}}
	prober := &autoExtendProberStub{catalog: map[int64][]string{1: {"claude-opus-5-5", "gpt-6.3-astra"}}}
	svc := newAutoExtendService(repo, &autoExtendWriterStub{}, prober, config.ModelMappingAutoExtendConfig{})

	svc.RunOnce(context.Background())

	require.Equal(t, []string{"1/gpt-6.3-astra"}, prober.probed)
}

func TestModelMappingAutoExtendBackoffClassification(t *testing.T) {
	svc := newAutoExtendService(&autoExtendRepoStub{}, &autoExtendWriterStub{}, &autoExtendProberStub{}, config.ModelMappingAutoExtendConfig{
		RejectedBackoffHours: 100, FailedBackoffHours: 2,
	})
	require.Equal(t, 100*time.Hour, svc.backoffFor("API returned 400: not supported"))
	require.Equal(t, 100*time.Hour, svc.backoffFor("API returned 404: model not found"))
	require.Equal(t, 2*time.Hour, svc.backoffFor("API returned 429: limit"))
	require.Equal(t, 2*time.Hour, svc.backoffFor("API returned 502: bad gateway"))
	require.Equal(t, 2*time.Hour, svc.backoffFor("Request failed: context deadline exceeded"))
}

func TestUpdateAccountKeepsModelMappingAutoExtendStateFromDatabase(t *testing.T) {
	accountID := int64(310)
	stored := map[string]any{"checked_at": "2026-12-14T05:20:00Z", "last_added": []any{"gpt-6.3-astra"}}
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{
		accountID: {
			ID: accountID, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
			Extra: map[string]any{ModelMappingAutoExtendExtraKey: true, ModelMappingAutoExtendStateExtraKey: stored},
		},
	}}
	svc := &adminServiceImpl{accountRepo: repo}

	updated, err := svc.UpdateAccount(context.Background(), accountID, &UpdateAccountInput{
		Extra: map[string]any{
			ModelMappingAutoExtendExtraKey:      false,
			ModelMappingAutoExtendStateExtraKey: map[string]any{"checked_at": "2020-01-01T00:00:00Z"}, // stale form snapshot
		},
	})

	require.NoError(t, err)
	require.Equal(t, false, updated.Extra[ModelMappingAutoExtendExtraKey], "the opt-in flag is admin-editable")
	require.Equal(t, stored, updated.Extra[ModelMappingAutoExtendStateExtraKey], "the job state is never taken from the form")
}

func TestDuplicateAccountExtraDropsModelMappingAutoExtendState(t *testing.T) {
	cloned, err := duplicateAccountExtra(map[string]any{
		ModelMappingAutoExtendExtraKey:      true,
		ModelMappingAutoExtendStateExtraKey: map[string]any{"checked_at": "2026-12-14T05:20:00Z"},
	})

	require.NoError(t, err)
	require.Equal(t, true, cloned[ModelMappingAutoExtendExtraKey])
	require.NotContains(t, cloned, ModelMappingAutoExtendStateExtraKey)
}
