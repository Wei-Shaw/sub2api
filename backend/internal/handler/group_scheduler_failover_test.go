package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestEffectiveSameAccountRetryLimitForContextUsesGroupOverride(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set("sub2api.scheduler_config", service.GroupSchedulerConfig{
		Strategy:                 "high_availability",
		SameAccountRetryAttempts: 1,
	})
	account := &service.Account{
		Type:        service.AccountTypeAPIKey,
		Credentials: map[string]any{"pool_mode": true, "pool_mode_retry_count": 4},
	}
	if got := effectiveSameAccountRetryLimitForContext(c, &service.UpstreamFailoverError{}, account); got != 1 {
		t.Fatalf("group retry override = %d, want 1", got)
	}
}

func TestEffectiveSameAccountRetryLimitForContextPreservesLegacyAccountSetting(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	account := &service.Account{
		Type:        service.AccountTypeAPIKey,
		Credentials: map[string]any{"pool_mode": true, "pool_mode_retry_count": 4},
	}
	if got := effectiveSameAccountRetryLimitForContext(c, &service.UpstreamFailoverError{}, account); got != 4 {
		t.Fatalf("legacy account retry limit = %d, want 4", got)
	}
}

func TestWSSameAccountRetryForContextCombinesHAAndUpstreamRules(t *testing.T) {
	for _, tc := range []struct {
		name         string
		strategy     string
		groupLimit   int
		accountLimit int
		retryCount   int
		errorLimit   int
		transient    bool
		deadline     bool
		expired      bool
		want         bool
	}{
		{name: "group_enables_transient_retry", strategy: "high_availability", groupLimit: 2, accountLimit: 0, transient: true, want: true},
		{name: "group_caps_transient_retry", strategy: "high_availability", groupLimit: 1, accountLimit: 4, retryCount: 1, transient: true},
		{name: "upstream_cap_is_retained", strategy: "high_availability", groupLimit: 3, accountLimit: 4, retryCount: 1, errorLimit: 1, transient: true},
		{name: "legacy_retains_account_budget", strategy: "legacy", groupLimit: 0, accountLimit: 2, transient: true, want: true},
		{name: "group_disables_count_budget", strategy: "high_availability", groupLimit: 0, accountLimit: 4, transient: true},
		{name: "oauth_deadline_contract", strategy: "high_availability", groupLimit: 0, accountLimit: 0, retryCount: 10, deadline: true, want: true},
		{name: "expired_deadline", strategy: "high_availability", groupLimit: 2, accountLimit: 4, deadline: true, expired: true},
		{name: "ordinary_failure_is_not_replayed", strategy: "high_availability", groupLimit: 2, accountLimit: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Set("sub2api.scheduler_config", service.GroupSchedulerConfig{Strategy: tc.strategy, SameAccountRetryAttempts: tc.groupLimit})
			account := &service.Account{Type: service.AccountTypeAPIKey, Credentials: map[string]any{"pool_mode": true, "pool_mode_retry_count": tc.accountLimit}}
			failure := &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway, RetryableOnSameAccount: true, RequestScopedTransient: tc.transient, SameAccountRetryMax: tc.errorLimit}
			if tc.deadline {
				failure.StatusCode = http.StatusTooManyRequests
				failure.SameAccountRetryDeadline = time.Now().Add(time.Minute)
				if tc.expired {
					failure.SameAccountRetryDeadline = time.Now().Add(-time.Minute)
				}
			}
			if got := wsSameAccountRetryAllowedForContext(c, account, failure, tc.retryCount); got != tc.want {
				t.Fatalf("WebSocket retry allowed = %v, want %v", got, tc.want)
			}
		})
	}
}
