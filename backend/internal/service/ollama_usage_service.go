package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// OllamaUsageService queries the official ollama.com API endpoints directly
// using an account's API key (Bearer auth), enabling usage visibility and
// threshold-based pausing without requiring a browser session cookie:
//
//	GET /api/balance        - session (5h) / weekly percentages for legacy plans,
//	                          monthly allowance/balance + period.until for credits plans,
//	                          and purchased credit balance.
//	GET /api/usage?range=7d - request count (best-effort; never blocks primary sync).
//
// Snapshots reuse OllamaCloudUsageSnapshot (including OllamaCloudUsageStatusNoPlan),
// keeping threshold evaluation, admin UI rendering, and reactive 429 probes unified.
type OllamaUsageService struct {
	accountRepo    AccountRepository
	httpUpstream   HTTPUpstream
	settingService *SettingService
	now            func() time.Time
	// settingsLoader overrides settingService lookups in unit tests.
	settingsLoader func(context.Context) (*OllamaCloudUsageSettings, error)
}

const (
	ollamaUsageBalanceURL     = "https://ollama.com/api/balance"
	ollamaUsageUsageURL       = "https://ollama.com/api/usage?range=7d"
	ollamaUsageRequestTimeout = 15 * time.Second
	ollamaUsageMaxBodyBytes   = 512 * 1024
)

var errOllamaUsageUnauthorized = errors.New("ollama usage api key rejected")

// errOllamaUsageNoPlan indicates a free-tier account with no active quota window;
// persisted as status=no_plan for UI display without failure backoff.
var errOllamaUsageNoPlan = errors.New("no active ollama plan window")

// OllamaUsageProber abstracts periodic and manual/429-triggered probing.
type OllamaUsageProber interface {
	// ProbeRefresh skips probing within the configured freshness/backoff window.
	ProbeRefresh(ctx context.Context, account *Account) error
	// ProbeRefreshForce bypasses freshness checks and probes immediately.
	ProbeRefreshForce(ctx context.Context, account *Account) (*OllamaCloudUsageSnapshot, error)
}

func NewOllamaUsageService(
	accountRepo AccountRepository,
	httpUpstream HTTPUpstream,
	settingService *SettingService,
) *OllamaUsageService {
	return &OllamaUsageService{
		accountRepo:    accountRepo,
		httpUpstream:   httpUpstream,
		settingService: settingService,
		now:            time.Now,
	}
}

// ProvideOllamaUsageService constructs OllamaUsageService for dependency injection.
func ProvideOllamaUsageService(
	accountRepo AccountRepository,
	httpUpstream HTTPUpstream,
	settingService *SettingService,
) *OllamaUsageService {
	return NewOllamaUsageService(accountRepo, httpUpstream, settingService)
}

func (s *OllamaUsageService) currentTime() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now()
}

var ollamaUsageAutoRefreshDisabledLogged atomic.Bool

func (s *OllamaUsageService) loadSettings(ctx context.Context) (*OllamaCloudUsageSettings, error) {
	if s == nil {
		return nil, nil
	}
	if s.settingsLoader != nil {
		return s.settingsLoader(ctx)
	}
	if s.settingService == nil {
		return nil, nil
	}
	return s.settingService.GetOllamaCloudUsageSettings(ctx)
}

func (s *OllamaUsageService) autoRefreshEnabled() bool {
	settings, err := s.loadSettings(context.Background())
	if err != nil || settings == nil {
		return true
	}
	return settings.Enabled
}

func (s *OllamaUsageService) intervalMinutes() int {
	settings, err := s.loadSettings(context.Background())
	if err != nil || settings == nil {
		return ollamaCloudUsageDefaultIntervalMinutes
	}
	return settings.IntervalMinutes
}

// ProbeRefresh implements OllamaUsageProber, skipping accounts within their
// freshness interval (for OK snapshots) or backoff window (for failed ones).
func (s *OllamaUsageService) ProbeRefresh(ctx context.Context, account *Account) error {
	if s == nil || account == nil || !IsOllamaCloudUsageAccount(account) {
		return nil
	}
	if !s.autoRefreshEnabled() {
		if !ollamaUsageAutoRefreshDisabledLogged.Swap(true) {
			log.Printf("[OllamaUsage] auto refresh disabled by settings; periodic probing skipped (reactive 429 probing still active)")
		}
		return nil
	}
	now := s.currentTime()
	snapshot := decodeOllamaCloudUsageSnapshot(account.Extra)
	if snapshot != nil {
		interval := time.Duration(s.intervalMinutes()) * time.Minute
		switch snapshot.Status {
		case OllamaCloudUsageStatusOK:
			if snapshot.FetchedAt != nil && !snapshot.FetchedAt.IsZero() && now.Sub(snapshot.FetchedAt.UTC()) < interval {
				return nil
			}
		case OllamaCloudUsageStatusFailed, OllamaCloudUsageStatusUnauthorized:
			if !snapshot.NextRefreshAt.IsZero() && now.Before(snapshot.NextRefreshAt.UTC()) {
				return nil
			}
		}
	}
	_, err := s.probe(ctx, account, now)
	return err
}

// ProbeRefreshForce implements OllamaUsageProber for manual refreshes and reactive 429 probes.
func (s *OllamaUsageService) ProbeRefreshForce(ctx context.Context, account *Account) (*OllamaCloudUsageSnapshot, error) {
	if s == nil || account == nil {
		return nil, ErrOllamaCloudUsageUnavailable
	}
	if !IsOllamaCloudUsageAccount(account) {
		return nil, ErrOllamaCloudUsageAccountInvalid
	}
	return s.probe(ctx, account, s.currentTime())
}

type ollamaUsageBalanceWindow struct {
	RemainingPercent *float64   `json:"remaining_percent"`
	ResetsAt         *time.Time `json:"resets_at"`
}

type ollamaUsageBalancePeriod struct {
	From  *time.Time `json:"from"`
	Until *time.Time `json:"until"`
}

type ollamaUsageBalanceIncluded struct {
	Session      *ollamaUsageBalanceWindow `json:"session"`
	Weekly       *ollamaUsageBalanceWindow `json:"weekly"`
	AllowanceUSD *float64                  `json:"allowance_usd"`
	BalanceUSD   *float64                  `json:"balance_usd"`
	Period       *ollamaUsageBalancePeriod `json:"period"`
}

type ollamaUsageBalancePurchased struct {
	BalanceUSD *float64 `json:"balance_usd"`
}

type ollamaUsageBalanceResponse struct {
	Included  *ollamaUsageBalanceIncluded  `json:"included"`
	Purchased *ollamaUsageBalancePurchased `json:"purchased"`
}

type ollamaUsageTotals struct {
	RequestCount *int64 `json:"request_count"`
}

type ollamaUsageUsageResponse struct {
	Totals *ollamaUsageTotals `json:"totals"`
}

func (s *OllamaUsageService) probe(ctx context.Context, account *Account, now time.Time) (*OllamaCloudUsageSnapshot, error) {
	if s.accountRepo == nil || s.httpUpstream == nil {
		return nil, ErrOllamaCloudUsageUnavailable
	}
	apiKey := ""
	if account.Credentials != nil {
		apiKey, _ = account.Credentials["api_key"].(string)
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, ErrOllamaCloudUsageAccountInvalid
	}
	intervalMinutes := s.intervalMinutes()
	previous := decodeOllamaCloudUsageSnapshot(account.Extra)

	data, httpStatus, retryAfterDuration, probeErr := s.fetchBalance(ctx, account, apiKey)
	if probeErr != nil {
		snap := s.persistFailure(ctx, account, previous, intervalMinutes, now, httpStatus, probeErr, retryAfterDuration)
		return snap, probeErr
	}

	if requestCount, usageErr := s.fetchRequestCount(ctx, account, apiKey); usageErr == nil && requestCount != nil {
		data.RequestCount = *requestCount
	}

	snapshot := &OllamaCloudUsageSnapshot{
		Status:        OllamaCloudUsageStatusOK,
		Data:          data,
		FetchedAt:     &now,
		LastAttemptAt: now,
		NextRefreshAt: now.Add(nextOllamaCloudUsageDelay(intervalMinutes, 0, 0)),
		HTTPStatus:    httpStatus,
	}
	if err := s.persistSnapshot(ctx, account, snapshot); err != nil {
		return nil, err
	}
	return snapshot, nil
}

func buildOllamaUsageData(resp *ollamaUsageBalanceResponse) (*OllamaCloudUsageData, string) {
	data := &OllamaCloudUsageData{}
	status := OllamaCloudUsageStatusNoPlan
	if resp == nil || resp.Included == nil {
		return data, status
	}
	included := resp.Included
	if included.Session != nil && included.Session.RemainingPercent != nil {
		data.FiveHour = ollamaUsageWindowFromRemaining(*included.Session.RemainingPercent, included.Session.ResetsAt)
	}
	if included.Weekly != nil && included.Weekly.RemainingPercent != nil {
		data.SevenDay = ollamaUsageWindowFromRemaining(*included.Weekly.RemainingPercent, included.Weekly.ResetsAt)
	}
	if data.FiveHour != nil || data.SevenDay != nil {
		status = OllamaCloudUsageStatusOK
	}
	if data.FiveHour == nil && data.SevenDay == nil &&
		included.AllowanceUSD != nil && *included.AllowanceUSD > 0 && included.BalanceUSD != nil {
		data.Monthly = ollamaUsageMonthlyWindow(*included.AllowanceUSD, *included.BalanceUSD, included.Period)
		status = OllamaCloudUsageStatusOK
	}
	if resp.Purchased != nil && resp.Purchased.BalanceUSD != nil {
		data.Balance = strconv.FormatFloat(*resp.Purchased.BalanceUSD, 'f', 2, 64)
	}
	return data, status
}

func ollamaUsageWindowFromRemaining(remainingPercent float64, resetsAt *time.Time) *OllamaCloudUsageWindow {
	used := 100 - remainingPercent
	if used < 0 {
		used = 0
	}
	if used > 100 {
		used = 100
	}
	window := &OllamaCloudUsageWindow{UsedPercent: used}
	if resetsAt != nil && !resetsAt.IsZero() {
		reset := resetsAt.UTC()
		window.ResetAt = &reset
	}
	return window
}

func ollamaUsageMonthlyWindow(allowanceUSD, balanceUSD float64, period *ollamaUsageBalancePeriod) *OllamaCloudUsageWindow {
	if allowanceUSD <= 0 {
		return nil
	}
	remaining := balanceUSD / allowanceUSD * 100
	used := 100 - remaining
	if used < 0 {
		used = 0
	}
	if used > 100 {
		used = 100
	}
	window := &OllamaCloudUsageWindow{UsedPercent: used}
	if period != nil && period.Until != nil && !period.Until.IsZero() {
		until := period.Until.UTC()
		window.ResetAt = &until
	}
	return window
}

func isExactOllamaUsageURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Opaque != "" ||
		parsed.Fragment != "" || parsed.RawFragment != "" || parsed.ForceQuery {
		return false
	}
	if !strings.EqualFold(parsed.Host, "ollama.com") && !strings.EqualFold(parsed.Host, "ollama.com:443") {
		return false
	}
	switch parsed.Path {
	case "/api/balance":
		return parsed.RawQuery == ""
	case "/api/usage":
		return parsed.RawQuery == "range=7d"
	default:
		return false
	}
}

func (s *OllamaUsageService) fetch(ctx context.Context, account *Account, apiKey, rawURL string) (*http.Response, []byte, error) {
	if !isExactOllamaUsageURL(rawURL) {
		return nil, nil, ErrOllamaCloudUsageUnavailable
	}
	proxyURL := ""
	if account.ProxyID != nil {
		if account.Proxy == nil || account.Proxy.ID != *account.ProxyID {
			return nil, nil, ErrOllamaCloudUsageIdentityChanged
		}
		proxyURL = account.Proxy.URL()
	}
	requestCtx, cancel := context.WithTimeout(WithHTTPUpstreamRedirectsDisabled(ctx), ollamaUsageRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, ErrOllamaCloudUsageUnavailable
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("User-Agent", "sub2api-ollama-usage/1")
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, nil, fmt.Errorf("request failed: %w", err)
	}
	if resp == nil || resp.Body == nil {
		return nil, nil, errors.New("empty_response")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.Request != nil && !isExactOllamaUsageURL(resp.Request.URL.String()) {
		return resp, nil, errors.New("response_host_mismatch")
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, ollamaUsageMaxBodyBytes+1))
	if readErr != nil {
		return resp, nil, errors.New("response_read_failed")
	}
	if len(body) > ollamaUsageMaxBodyBytes {
		return resp, nil, errors.New("response_too_large")
	}
	return resp, body, nil
}

func (s *OllamaUsageService) fetchBalance(ctx context.Context, account *Account, apiKey string) (*OllamaCloudUsageData, int, time.Duration, error) {
	resp, body, err := s.fetch(ctx, account, apiKey, ollamaUsageBalanceURL)
	if err != nil {
		if resp != nil {
			return nil, resp.StatusCode, retryAfter(resp.Header, s.currentTime()), err
		}
		return nil, 0, 0, err
	}
	statusCode := resp.StatusCode
	switch {
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		return nil, statusCode, retryAfter(resp.Header, s.currentTime()), errOllamaUsageUnauthorized
	case statusCode == http.StatusTooManyRequests:
		return nil, statusCode, retryAfter(resp.Header, s.currentTime()), fmt.Errorf("http_status_%d", statusCode)
	case statusCode < 200 || statusCode >= 300:
		return nil, statusCode, retryAfter(resp.Header, s.currentTime()), fmt.Errorf("http_status_%d", statusCode)
	}
	var parsed ollamaUsageBalanceResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, statusCode, 0, errors.New("invalid_balance_json")
	}
	data, status := buildOllamaUsageData(&parsed)
	if status != OllamaCloudUsageStatusOK {
		return nil, statusCode, 0, errOllamaUsageNoPlan
	}
	return data, statusCode, 0, nil
}

func (s *OllamaUsageService) fetchRequestCount(ctx context.Context, account *Account, apiKey string) (*int64, error) {
	_, body, err := s.fetch(ctx, account, apiKey, ollamaUsageUsageURL)
	if err != nil {
		return nil, err
	}
	var parsed ollamaUsageUsageResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, errors.New("invalid_usage_json")
	}
	if parsed.Totals == nil || parsed.Totals.RequestCount == nil {
		return nil, nil
	}
	return parsed.Totals.RequestCount, nil
}

type ollamaUsageSnapshotWriter interface {
	UpdateOllamaCloudUsageProbeSnapshot(ctx context.Context, account *Account, snapshot *OllamaCloudUsageSnapshot) error
}

func (s *OllamaUsageService) writer() (ollamaUsageSnapshotWriter, error) {
	if s == nil || s.accountRepo == nil {
		return nil, ErrOllamaCloudUsageUnavailable
	}
	writer, ok := s.accountRepo.(ollamaUsageSnapshotWriter)
	if !ok {
		return nil, ErrOllamaCloudUsageUnavailable
	}
	return writer, nil
}

func (s *OllamaUsageService) persistSnapshot(ctx context.Context, account *Account, snapshot *OllamaCloudUsageSnapshot) error {
	writer, err := s.writer()
	if err != nil {
		return err
	}
	return writer.UpdateOllamaCloudUsageProbeSnapshot(ctx, account, snapshot)
}

func (s *OllamaUsageService) persistFailure(
	ctx context.Context,
	account *Account,
	previous *OllamaCloudUsageSnapshot,
	intervalMinutes int,
	now time.Time,
	httpStatus int,
	probeErr error,
	retryAfterDuration time.Duration,
) *OllamaCloudUsageSnapshot {
	if errors.Is(probeErr, errOllamaUsageNoPlan) {
		snapshot := &OllamaCloudUsageSnapshot{
			Status:        OllamaCloudUsageStatusNoPlan,
			FetchedAt:     &now,
			LastAttemptAt: now,
			NextRefreshAt: now.Add(time.Duration(intervalMinutes) * time.Minute),
			HTTPStatus:    httpStatus,
		}
		if err := s.persistSnapshot(ctx, account, snapshot); err != nil {
			log.Printf("[OllamaUsage] account %d persist no_plan failed: %v", account.ID, err)
			return nil
		}
		return snapshot
	}
	unauthorized := errors.Is(probeErr, errOllamaUsageUnauthorized)
	failureCount := 1
	if previous != nil {
		failureCount = previous.FailureCount + 1
	}
	status := OllamaCloudUsageStatusFailed
	if unauthorized {
		status = OllamaCloudUsageStatusUnauthorized
	}
	snapshot := &OllamaCloudUsageSnapshot{
		Status:        status,
		LastAttemptAt: now,
		NextRefreshAt: now.Add(nextOllamaCloudUsageDelay(intervalMinutes, failureCount, retryAfterDuration)),
		FailureCount:  failureCount,
		HTTPStatus:    httpStatus,
		LastError:     probeErr.Error(),
	}
	if previous != nil {
		snapshot.Data = previous.Data
		snapshot.FetchedAt = previous.FetchedAt
	}
	if err := s.persistSnapshot(ctx, account, snapshot); err != nil {
		log.Printf("[OllamaUsage] account %d persist failure failed: %v", account.ID, err)
		return nil
	}
	return snapshot
}
