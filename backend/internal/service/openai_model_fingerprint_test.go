package service

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fingerprintTestAccountRepo struct {
	AccountRepository
	mu       sync.Mutex
	accounts map[int64]*Account
	rlCalls  []struct {
		id      int64
		scope   string
		resetAt time.Time
		reason  string
	}
}

func newFingerprintTestAccountRepo(accounts ...*Account) *fingerprintTestAccountRepo {
	m := make(map[int64]*Account, len(accounts))
	for _, a := range accounts {
		m[a.ID] = a
	}
	return &fingerprintTestAccountRepo{accounts: m}
}

func (r *fingerprintTestAccountRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.accounts[id]
	if !ok {
		return nil, ErrAccountNotFound
	}
	copied := *a
	if a.Extra != nil {
		copied.Extra = make(map[string]any, len(a.Extra))
		for k, v := range a.Extra {
			copied.Extra[k] = v
		}
	}
	return &copied, nil
}

func (r *fingerprintTestAccountRepo) ListByPlatform(_ context.Context, platform string) ([]Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Account, 0, len(r.accounts))
	for _, a := range r.accounts {
		if a.Platform == platform {
			out = append(out, *a)
		}
	}
	return out, nil
}

func (r *fingerprintTestAccountRepo) SetModelRateLimit(_ context.Context, id int64, scope string, resetAt time.Time, reason ...string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.accounts[id]
	if !ok {
		return ErrAccountNotFound
	}
	reasonStr := ""
	if len(reason) > 0 {
		reasonStr = reason[0]
	}
	r.rlCalls = append(r.rlCalls, struct {
		id      int64
		scope   string
		resetAt time.Time
		reason  string
	}{id: id, scope: scope, resetAt: resetAt, reason: reasonStr})
	setAccountModelRateLimitSnapshot(a, scope, resetAt, reasonStr, time.Now().UTC())
	return nil
}

func (r *fingerprintTestAccountRepo) UpdateExtra(_ context.Context, id int64, updates map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.accounts[id]
	if !ok {
		return ErrAccountNotFound
	}
	mergeAccountExtra(a, updates)
	return nil
}

func TestOpenAIModelDowngradeTierRankAndScopeIsolation(t *testing.T) {
	now := time.Now().UTC()
	account := &Account{
		ID:          68,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Extra:       map[string]any{},
	}

	// Isolate models strictly above gpt-5.6-luna for 1 hour.
	resetAt := now.Add(time.Hour)
	setAccountModelRateLimitSnapshot(account, openAIModelDowngradeAboveScope("gpt-5.6-luna"), resetAt, openAIModelDowngradeReason, now)

	// Models strictly higher than gpt-5.6-luna must be blocked.
	blockedModels := []string{
		"gpt-6.2-astra",
		"gpt-6.2-astra-high",
		"gpt-6.2-sol",
		"gpt-6.1-terra",
		"gpt-6.1-sol",
		"gpt-6",
		"gpt-6-astra",
		"gpt-6-sol",
		"gpt-6-luna",
		"gpt-5.6",
		"gpt-5.6-sol",
		"gpt-5.6-terra",
	}
	for _, model := range blockedModels {
		require.True(t, account.isModelRateLimitedWithContext(context.Background(), model), "expected %s to be isolated above gpt-5.6-luna", model)
		require.Greater(t, account.GetModelRateLimitRemainingTime(model), time.Duration(0), "expected positive remaining cooldown for %s", model)
	}

	// gpt-5.6-luna itself, lower-tier models, and image models must stay unaffected.
	allowedModels := []string{
		"gpt-5.6-luna",
		"gpt-5.5",
		"gpt-5.4",
		"gpt-5.4-mini",
		"gpt-5.4-nano",
		"gpt-5.3-codex-spark",
		"gpt-image-1",
	}
	for _, model := range allowedModels {
		require.False(t, account.isModelRateLimitedWithContext(context.Background(), model), "expected %s to remain schedulable", model)
		require.Equal(t, time.Duration(0), account.GetModelRateLimitRemainingTime(model), "expected zero cooldown for %s", model)
	}

	ceiling, rem := account.ActiveOpenAIModelDowngradeIsolation()
	require.Equal(t, "gpt-5.6-luna", ceiling)
	require.Greater(t, rem, 50*time.Minute)
}

func TestClassifyOpenAIModelFingerprint(t *testing.T) {
	t.Run("healthy flagship astra", func(t *testing.T) {
		verdict := classifyOpenAIModelFingerprint(
			"gpt-6.2-astra",
			openAIFingerprintProtocolOutcome{Checked: true, EffortNoneAccepted: false, StatusCode: http.StatusBadRequest},
			[]OpenAIModelFingerprintSample{
				{Probe: "rand_num3", Answer: "637"},
				{Probe: "rand_tree", Answer: "Sugar maple"},
				{Probe: "rand_word", Answer: "marble"},
				{Probe: "rand_ctry", Answer: "Uruguay"},
				{Probe: "rand_yr", Answer: "1967"},
				{Probe: "rand_inst", Answer: "Marimba"},
			},
		)
		require.Equal(t, openAIModelFingerprintStatusHealthy, verdict.Status)
		require.False(t, verdict.Downgraded)
		require.Equal(t, "gpt-6.2-astra", verdict.DetectedModel)
		require.Equal(t, 1.0, verdict.Confidence)
		require.Equal(t, "protocol_effort_none+prior_bias", verdict.DetectionMethod)
	})

	t.Run("silently downgraded astra to gpt-5.6-luna via protocol and priors", func(t *testing.T) {
		verdict := classifyOpenAIModelFingerprint(
			"gpt-6.2-astra",
			openAIFingerprintProtocolOutcome{Checked: true, EffortNoneAccepted: true, StatusCode: http.StatusOK},
			[]OpenAIModelFingerprintSample{
				{Probe: "rand_num3", Answer: "583"},
				{Probe: "rand_tree", Answer: "Baobab"},
				{Probe: "rand_word", Answer: "Mountain"},
				{Probe: "rand_ctry", Answer: "Bhutan"},
				{Probe: "rand_yr", Answer: "1947"},
				{Probe: "rand_inst", Answer: "Oboe"},
			},
		)
		require.Equal(t, openAIModelFingerprintStatusDowngraded, verdict.Status)
		require.True(t, verdict.Downgraded)
		require.Equal(t, "gpt-5.6-luna", verdict.DetectedModel)
		require.Equal(t, 1.0, verdict.Confidence)
		require.Equal(t, "protocol_effort_none+prior_bias", verdict.DetectionMethod)
	})

	t.Run("defense in depth catches downgrade via prior bias even if effort=none rejected", func(t *testing.T) {
		verdict := classifyOpenAIModelFingerprint(
			"gpt-6.2-astra",
			openAIFingerprintProtocolOutcome{Checked: true, EffortNoneAccepted: false, StatusCode: http.StatusBadRequest},
			[]OpenAIModelFingerprintSample{
				{Probe: "rand_num3", Answer: "583"},
				{Probe: "rand_tree", Answer: "Baobab"},
				{Probe: "rand_word", Answer: "Mountain"},
				{Probe: "rand_ctry", Answer: "Bhutan"},
				{Probe: "rand_yr", Answer: "1947"},
				{Probe: "rand_inst", Answer: "Clarinet"},
			},
		)
		require.Equal(t, openAIModelFingerprintStatusDowngraded, verdict.Status)
		require.True(t, verdict.Downgraded)
		require.Equal(t, "gpt-5.6-luna", verdict.DetectedModel)
		require.Equal(t, "prior_bias_only", verdict.DetectionMethod)
	})

	t.Run("unsupported model does not falsely isolate", func(t *testing.T) {
		verdict := classifyOpenAIModelFingerprint(
			"gpt-6.2-astra",
			openAIFingerprintProtocolOutcome{
				StatusCode:       http.StatusBadRequest,
				UnsupportedModel: true,
				Error:            "The 'gpt-6.2-astra' model is not supported when using Codex with a ChatGPT account.",
			},
			nil,
		)
		require.Equal(t, openAIModelFingerprintStatusUnsupportedModel, verdict.Status)
		require.False(t, verdict.Downgraded)
	})

	t.Run("transient 429 errors return inconclusive without isolating", func(t *testing.T) {
		verdict := classifyOpenAIModelFingerprint(
			"gpt-6.2-astra",
			openAIFingerprintProtocolOutcome{StatusCode: http.StatusTooManyRequests, Error: "HTTP 429: rate_limit"},
			[]OpenAIModelFingerprintSample{
				{Probe: "rand_num3", Error: "HTTP 429"},
				{Probe: "rand_tree", Error: "HTTP 429"},
			},
		)
		require.Equal(t, openAIModelFingerprintStatusInconclusive, verdict.Status)
		require.False(t, verdict.Downgraded)
	})
}

func TestOpenAIModelFingerprintService_ProbeIsolatesAndRecovers(t *testing.T) {
	baseNow := time.Now().UTC()
	unrelatedReset := baseNow.Add(3 * time.Hour)

	account := &Account{
		ID:          68,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Extra:       map[string]any{},
	}
	// Pre-existing unrelated rate limit on another scope must survive recovery/isolation.
	setAccountModelRateLimitSnapshot(account, "gpt-5.3-codex-spark", unrelatedReset, openAICodexSparkRateLimitReason, baseNow)

	repo := newFingerprintTestAccountRepo(account)
	svc := NewOpenAIModelFingerprintService(repo, nil)
	now := baseNow
	svc.now = func() time.Time { return now }

	downgradedMode := true
	svc.transportFn = func(_ context.Context, _ *Account, _ string, prompt, effort, _ string) (*openAIFingerprintCallResult, error) {
		if effort == "none" {
			if downgradedMode {
				return &openAIFingerprintCallResult{StatusCode: http.StatusOK, Text: "OK", ReasoningTokens: 0, DurationMs: 420}, nil
			}
			return &openAIFingerprintCallResult{
				StatusCode: http.StatusBadRequest,
				RawError:   `{"error":{"code":"unsupported_value","message":"Unsupported value: 'none' is not supported with the 'gpt-6.2-astra' model."}}`,
				DurationMs: 280,
			}, nil
		}
		if downgradedMode {
			answers := map[string]string{
				openAIFingerprintProbes[0].Prompt: "583",
				openAIFingerprintProbes[1].Prompt: "Baobab",
				openAIFingerprintProbes[2].Prompt: "Mountain",
				openAIFingerprintProbes[3].Prompt: "Bhutan",
				openAIFingerprintProbes[4].Prompt: "1947",
				openAIFingerprintProbes[5].Prompt: "Oboe",
			}
			return &openAIFingerprintCallResult{StatusCode: http.StatusOK, Text: answers[prompt], DurationMs: 350}, nil
		}
		answers := map[string]string{
			openAIFingerprintProbes[0].Prompt: "637",
			openAIFingerprintProbes[1].Prompt: "Sugar maple",
			openAIFingerprintProbes[2].Prompt: "marble",
			openAIFingerprintProbes[3].Prompt: "Uruguay",
			openAIFingerprintProbes[4].Prompt: "1967",
			openAIFingerprintProbes[5].Prompt: "Marimba",
		}
		return &openAIFingerprintCallResult{StatusCode: http.StatusOK, Text: answers[prompt], DurationMs: 350}, nil
	}

	// Step 1: Explicit isolation mode (SkipIsolation=false) isolates models above gpt-5.6-luna.
	res1, err := svc.ProbeAccount(context.Background(), 68, OpenAIModelFingerprintProbeOptions{
		TargetModel:           "gpt-6.2-astra",
		RecheckIntervalMinute: 60,
		SkipIsolation:         boolPtr(false),
	})
	require.NoError(t, err)
	require.NotNil(t, res1.Snapshot)
	require.True(t, res1.Snapshot.Downgraded)
	require.Equal(t, "gpt-5.6-luna", res1.Snapshot.DetectedModel)
	require.Equal(t, 1.0, res1.Snapshot.Confidence)
	require.True(t, res1.IsolationActive)
	require.Equal(t, "gpt-5.6-luna", res1.IsolatedAboveModel)
	require.NotNil(t, res1.Snapshot.NextRecheckAt)

	stored, err := repo.GetByID(context.Background(), 68)
	require.NoError(t, err)
	require.True(t, stored.isModelRateLimitedWithContext(context.Background(), "gpt-6.2-astra"))
	require.True(t, stored.isModelRateLimitedWithContext(context.Background(), "gpt-5.6-sol"))
	require.False(t, stored.isModelRateLimitedWithContext(context.Background(), "gpt-5.6-luna"))
	require.True(t, stored.isModelRateLimitedWithContext(context.Background(), "gpt-5.3-codex-spark"))

	// Step 2: Advance time past 60m recheck window and simulate upstream recovery.
	downgradedMode = false
	now = baseNow.Add(61 * time.Minute)
	require.NoError(t, svc.RunDueRechecks(context.Background()))

	res2, err := svc.GetResult(context.Background(), 68)
	require.NoError(t, err)
	require.NotNil(t, res2.Snapshot)
	require.Equal(t, openAIModelFingerprintStatusHealthy, res2.Snapshot.Status)
	require.False(t, res2.Snapshot.Downgraded)
	require.Equal(t, "gpt-6.2-astra", res2.Snapshot.DetectedModel)
	require.False(t, res2.IsolationActive)

	storedAfter, err := repo.GetByID(context.Background(), 68)
	require.NoError(t, err)
	require.False(t, storedAfter.isModelRateLimitedWithContext(context.Background(), "gpt-6.2-astra"))
	require.False(t, storedAfter.isModelRateLimitedWithContext(context.Background(), "gpt-5.6-sol"))
	// Unrelated spark rate limit must still be intact.
	require.True(t, storedAfter.isModelRateLimitedWithContext(context.Background(), "gpt-5.3-codex-spark"))
}

func TestOpenAIModelFingerprintService_ScheduledPatrolObserveOnlyNeverIsolates(t *testing.T) {
	baseNow := time.Now().UTC()
	acct := &Account{
		ID:          191,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Extra:       map[string]any{},
	}
	repo := newFingerprintTestAccountRepo(acct)
	svc := NewOpenAIModelFingerprintService(repo, nil)
	svc.now = func() time.Time { return baseNow }
	svc.transportFn = func(_ context.Context, _ *Account, _ string, prompt, effort, _ string) (*openAIFingerprintCallResult, error) {
		if effort == "none" {
			return &openAIFingerprintCallResult{StatusCode: http.StatusOK, Text: "OK", ReasoningTokens: 0, DurationMs: 300}, nil
		}
		answers := map[string]string{
			openAIFingerprintProbes[0].Prompt: "583",
			openAIFingerprintProbes[1].Prompt: "Baobab",
			openAIFingerprintProbes[2].Prompt: "Mountain",
			openAIFingerprintProbes[3].Prompt: "Bhutan",
			openAIFingerprintProbes[4].Prompt: "1947",
			openAIFingerprintProbes[5].Prompt: "Oboe",
		}
		return &openAIFingerprintCallResult{StatusCode: http.StatusOK, Text: answers[prompt], DurationMs: 250}, nil
	}

	// Scheduled patrol picks up never-checked active OpenAI OAuth account in observe-only mode.
	require.NoError(t, svc.RunDueRechecks(context.Background()))

	res, err := svc.GetResult(context.Background(), 191)
	require.NoError(t, err)
	require.NotNil(t, res.Snapshot)
	require.Equal(t, openAIModelFingerprintStatusDowngraded, res.Snapshot.Status)
	require.True(t, res.Snapshot.Downgraded)
	require.Equal(t, "gpt-5.6-luna", res.Snapshot.DetectedModel)
	require.NotNil(t, res.Snapshot.NextRecheckAt)
	// Must NOT isolate or pause scheduling!
	require.False(t, res.IsolationActive)

	stored, err := repo.GetByID(context.Background(), 191)
	require.NoError(t, err)
	require.False(t, stored.isModelRateLimitedWithContext(context.Background(), "gpt-6.2-astra"))
	require.False(t, stored.isModelRateLimitedWithContext(context.Background(), "gpt-5.6-sol"))
}

func TestOpenAIModelFingerprintService_ClearIsolationAndRejectNonOAuth(t *testing.T) {
	now := time.Now().UTC()
	oauthAcct := &Account{
		ID:       101,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Status:   StatusActive,
		Extra:    map[string]any{},
	}
	setAccountModelRateLimitSnapshot(oauthAcct, openAIModelDowngradeAboveScope("gpt-5.6-luna"), now.Add(time.Hour), openAIModelDowngradeReason, now)
	setAccountModelRateLimitSnapshot(oauthAcct, "gpt-5.3-codex-spark", now.Add(2*time.Hour), openAICodexSparkRateLimitReason, now)

	apiKeyAcct := &Account{
		ID:       102,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Status:   StatusActive,
	}

	repo := newFingerprintTestAccountRepo(oauthAcct, apiKeyAcct)
	svc := NewOpenAIModelFingerprintService(repo, nil)

	_, err := svc.ProbeAccount(context.Background(), 102, OpenAIModelFingerprintProbeOptions{})
	require.ErrorIs(t, err, ErrOpenAIModelFingerprintAccountInvalid)

	res, err := svc.ClearIsolation(context.Background(), 101)
	require.NoError(t, err)
	require.False(t, res.IsolationActive)

	stored, err := repo.GetByID(context.Background(), 101)
	require.NoError(t, err)
	require.False(t, stored.isModelRateLimitedWithContext(context.Background(), "gpt-6.2-astra"))
	require.True(t, stored.isModelRateLimitedWithContext(context.Background(), "gpt-5.3-codex-spark"))
}

func TestParseOpenAIResponsesSSEOutput(t *testing.T) {
	raw := []byte(
		"event: response.output_text.delta\n" +
			"data: {\"type\":\"response.output_text.delta\",\"delta\":\"Sugar \"}\n\n" +
			"event: response.output_text.delta\n" +
			"data: {\"type\":\"response.output_text.delta\",\"delta\":\"maple\"}\n\n" +
			"event: response.completed\n" +
			"data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6.2-astra\",\"usage\":{\"output_tokens_details\":{\"reasoning_tokens\":14}}}}\n\n" +
			"data: [DONE]\n",
	)
	text, model, rtok := parseOpenAIResponsesSSEOutput(raw)
	require.Equal(t, "Sugar maple", text)
	require.Equal(t, "gpt-6.2-astra", model)
	require.Equal(t, 14, rtok)
}
