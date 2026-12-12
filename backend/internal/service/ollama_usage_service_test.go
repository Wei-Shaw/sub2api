package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type ollamaProbeWriterRepo struct {
	*upstreamBillingProbeAccountRepo
	mu        sync.Mutex
	snapshots map[int64][]*OllamaCloudUsageSnapshot
}

func (r *ollamaProbeWriterRepo) UpdateOllamaCloudUsageProbeSnapshot(_ context.Context, account *Account, snapshot *OllamaCloudUsageSnapshot) error {
	r.mu.Lock()
	r.snapshots[account.ID] = append(r.snapshots[account.ID], snapshot)
	if stored := r.upstreamBillingProbeAccountRepo.accounts[account.ID]; stored != nil {
		if stored.Extra == nil {
			stored.Extra = map[string]any{}
		}
		stored.Extra[OllamaCloudUsageSnapshotExtraKey] = snapshot
	}
	r.mu.Unlock()
	return nil
}

func newOllamaProbeFixture(t *testing.T, account *Account, upstream HTTPUpstream) (*OllamaUsageService, *ollamaProbeWriterRepo) {
	t.Helper()
	repo := &ollamaProbeWriterRepo{
		upstreamBillingProbeAccountRepo: &upstreamBillingProbeAccountRepo{
			accounts: map[int64]*Account{account.ID: account},
		},
		snapshots: map[int64][]*OllamaCloudUsageSnapshot{},
	}
	svc := NewOllamaUsageService(repo, upstream, nil)
	return svc, repo
}

func ollamaProbeAccount(id int64) *Account {
	return &Account{
		ID: id, Name: fmt.Sprintf("ollama-api-%d", id), Platform: PlatformOllamaCloud, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": fmt.Sprintf("key-%d", id)}, Extra: map[string]any{},
		Status: StatusActive, Schedulable: true, Concurrency: 1,
	}
}

func legacyBalanceBody(sessionRemaining, weeklyRemaining float64, sessionReset, weeklyReset string) string {
	return `{"included":{"session":{"remaining_percent":` + strconv.FormatFloat(sessionRemaining, 'f', -1, 64) + `,"resets_at":"` + sessionReset + `"},` +
		`"weekly":{"remaining_percent":` + strconv.FormatFloat(weeklyRemaining, 'f', -1, 64) + `,"resets_at":"` + weeklyReset + `"}},"purchased":{"balance_usd":0}}`
}

func monthlyBalanceBody(allowance, balance float64, until string) string {
	return `{"included":{"allowance_usd":` + strconv.FormatFloat(allowance, 'f', -1, 64) + `,"balance_usd":` + strconv.FormatFloat(balance, 'f', -1, 64) + `,"period":{"until":"` + until + `"}},"purchased":{"balance_usd":` + strconv.FormatFloat(balance, 'f', -1, 64) + `}}`
}

func TestOllamaUsageProbeLegacyBalance(t *testing.T) {
	sessionReset := "2026-10-26T17:00:00Z"
	weeklyReset := "2026-11-02T00:00:00Z"
	upstream := &multiResponseHTTPStub{
		bodies: map[string]string{
			"/api/balance": legacyBalanceBody(98.41, 78.98, sessionReset, weeklyReset),
			"/api/usage":   `{"totals":{"request_count":42}}`,
		},
	}
	account := ollamaProbeAccount(11)
	svc, repo := newOllamaProbeFixture(t, account, upstream)

	snapshot, err := svc.ProbeRefreshForce(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, OllamaCloudUsageStatusOK, snapshot.Status)
	require.NotNil(t, snapshot.Data.FiveHour)
	require.InDelta(t, 1.59, snapshot.Data.FiveHour.UsedPercent, 0.001)
	require.NotNil(t, snapshot.Data.FiveHour.ResetAt)
	require.Equal(t, sessionReset, snapshot.Data.FiveHour.ResetAt.Format(time.RFC3339))
	require.NotNil(t, snapshot.Data.SevenDay)
	require.InDelta(t, 21.02, snapshot.Data.SevenDay.UsedPercent, 0.001)
	require.Equal(t, weeklyReset, snapshot.Data.SevenDay.ResetAt.Format(time.RFC3339))
	require.Equal(t, int64(42), snapshot.Data.RequestCount)
	require.Equal(t, "0.00", snapshot.Data.Balance)

	persisted := repo.snapshots[account.ID]
	require.Len(t, persisted, 1)

	last := upstream.lastRequest()
	require.Equal(t, "Bearer key-11", last.Header.Get("Authorization"))
	require.Equal(t, "sub2api-ollama-usage/1", last.Header.Get("User-Agent"))
	require.True(t, isExactOllamaUsageURL(last.URL.String()))
}

func TestOllamaUsageProbeMonthlyPlan(t *testing.T) {
	until := time.Now().AddDate(0, 0, 7).UTC().Truncate(time.Second).Format(time.RFC3339)
	upstream := &multiResponseHTTPStub{
		bodies: map[string]string{
			"/api/balance": monthlyBalanceBody(10, 2.5, until),
			"/api/usage":   `{"totals":{"request_count":7}}`,
		},
	}
	account := ollamaProbeAccount(12)
	svc, _ := newOllamaProbeFixture(t, account, upstream)

	snapshot, err := svc.ProbeRefreshForce(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, OllamaCloudUsageStatusOK, snapshot.Status)
	require.Nil(t, snapshot.Data.FiveHour)
	require.Nil(t, snapshot.Data.SevenDay)
	require.NotNil(t, snapshot.Data.Monthly)
	require.InDelta(t, 75, snapshot.Data.Monthly.UsedPercent, 0.001)
	require.Equal(t, until, snapshot.Data.Monthly.ResetAt.Format(time.RFC3339))

	decision := EvaluateAccountSchedulingThreshold(account, map[string]int{PlatformOllamaCloud: 60}, time.Now())
	require.True(t, decision.ShouldPause)
	require.Equal(t, "monthly", decision.Window)
	require.NotNil(t, decision.Until)
	require.Equal(t, until, decision.Until.Format(time.RFC3339))
}

func TestOllamaUsageProbeNoPlanMarksFree(t *testing.T) {
	upstream := &multiResponseHTTPStub{
		bodies: map[string]string{
			"/api/balance": `{"included":{},"purchased":{"balance_usd":0}}`,
			"/api/usage":   `{"totals":{"request_count":0}}`,
		},
	}
	account := ollamaProbeAccount(13)
	svc, repo := newOllamaProbeFixture(t, account, upstream)

	_, err := svc.ProbeRefreshForce(context.Background(), account)
	require.ErrorIs(t, err, errOllamaUsageNoPlan)
	require.Len(t, repo.snapshots[account.ID], 1)
	require.Equal(t, OllamaCloudUsageStatusNoPlan, repo.snapshots[account.ID][0].Status)

	decision := EvaluateAccountSchedulingThreshold(account, map[string]int{PlatformOllamaCloud: 99}, time.Now())
	require.False(t, decision.ShouldPause)
}

func TestOllamaUsageProbeUnauthorizedKeepsPreviousData(t *testing.T) {
	upstream := &multiResponseHTTPStub{
		bodies: map[string]string{"/api/balance": legacyBalanceBody(50, 50, "2026-10-26T17:00:00Z", "2026-11-02T00:00:00Z")},
	}
	account := ollamaProbeAccount(14)
	svc, _ := newOllamaProbeFixture(t, account, upstream)
	_, err := svc.ProbeRefreshForce(context.Background(), account)
	require.NoError(t, err)
	previous := decodeOllamaCloudUsageSnapshot(account.Extra)
	require.NotNil(t, previous)

	upstream.status = http.StatusUnauthorized
	snapshot, err := svc.ProbeRefreshForce(context.Background(), account)
	require.ErrorIs(t, err, errOllamaUsageUnauthorized)
	require.Equal(t, OllamaCloudUsageStatusUnauthorized, snapshot.Status)
	require.Equal(t, previous.Data, snapshot.Data)

	decision := EvaluateAccountSchedulingThreshold(account, map[string]int{PlatformOllamaCloud: 99}, time.Now())
	require.False(t, decision.ShouldPause)
}

func TestOllamaUsageProbeFreshnessSkip(t *testing.T) {
	upstream := &multiResponseHTTPStub{
		bodies: map[string]string{"/api/balance": legacyBalanceBody(98, 90, "2026-10-26T17:00:00Z", "2026-11-02T00:00:00Z")},
	}
	account := ollamaProbeAccount(15)
	svc, _ := newOllamaProbeFixture(t, account, upstream)
	require.NoError(t, svc.ProbeRefresh(context.Background(), account))
	calls := upstream.calls.Load()
	require.Positive(t, calls)

	require.NoError(t, svc.ProbeRefresh(context.Background(), account))
	require.Equal(t, calls, upstream.calls.Load())
}

func TestOllamaUsageProbeFailureBackoffSkip(t *testing.T) {
	upstream := &multiResponseHTTPStub{status: http.StatusInternalServerError}
	account := ollamaProbeAccount(16)
	svc, _ := newOllamaProbeFixture(t, account, upstream)
	require.Error(t, svc.ProbeRefresh(context.Background(), account))
	calls := upstream.calls.Load()

	require.NoError(t, svc.ProbeRefresh(context.Background(), account))
	require.Equal(t, calls, upstream.calls.Load())
}

func TestIsExactOllamaUsageURL(t *testing.T) {
	require.True(t, isExactOllamaUsageURL("https://ollama.com/api/balance"))
	require.True(t, isExactOllamaUsageURL("https://ollama.com/api/usage?range=7d"))
	require.False(t, isExactOllamaUsageURL("http://ollama.com/api/balance"))
	require.False(t, isExactOllamaUsageURL("https://evil.com/api/balance"))
	require.False(t, isExactOllamaUsageURL("https://ollama.com/api/usage?range=30d"))
	require.False(t, isExactOllamaUsageURL("https://user:pass@ollama.com/api/balance"))
	require.False(t, isExactOllamaUsageURL("https://ollama.com/api/other"))
}

func TestOllamaUsageProbeSkippedWhenAutoRefreshDisabled(t *testing.T) {
	upstream := &multiResponseHTTPStub{
		bodies: map[string]string{"/api/balance": legacyBalanceBody(50, 50, "2026-11-02T00:00:00Z", "2026-11-02T00:00:00Z")},
	}
	account := ollamaProbeAccount(21)
	svc, repo := newOllamaProbeFixture(t, account, upstream)
	svc.settingsLoader = func(context.Context) (*OllamaCloudUsageSettings, error) {
		settings := defaultOllamaCloudUsageSettings()
		settings.Enabled = false
		return settings, nil
	}

	require.NoError(t, svc.ProbeRefresh(context.Background(), account))
	require.Empty(t, repo.snapshots[account.ID])
	require.Nil(t, upstream.lastRequest())
}

func TestOllamaUsageProbeRunsWhenAutoRefreshEnabled(t *testing.T) {
	upstream := &multiResponseHTTPStub{
		bodies: map[string]string{"/api/balance": legacyBalanceBody(50, 50, "2026-11-02T00:00:00Z", "2026-11-02T00:00:00Z")},
	}
	account := ollamaProbeAccount(22)
	svc, repo := newOllamaProbeFixture(t, account, upstream)
	svc.settingsLoader = func(context.Context) (*OllamaCloudUsageSettings, error) {
		settings := defaultOllamaCloudUsageSettings()
		settings.Enabled = true
		return settings, nil
	}

	require.NoError(t, svc.ProbeRefresh(context.Background(), account))
	require.Len(t, repo.snapshots[account.ID], 1)
}

type multiResponseHTTPStub struct {
	bodies map[string]string
	status int
	calls  atomic.Int64
	mu     sync.Mutex
	last   *http.Request
}

func (s *multiResponseHTTPStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	s.mu.Lock()
	s.calls.Add(1)
	s.last = req
	s.mu.Unlock()
	path := req.URL.Path
	status := s.status
	if status == 0 {
		status = http.StatusOK
	}
	body := s.bodies[path]
	if body == "" {
		body = "{}"
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func (s *multiResponseHTTPStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, concurrency)
}

func (s *multiResponseHTTPStub) lastRequest() *http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}
