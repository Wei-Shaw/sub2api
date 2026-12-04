//go:build unit

package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 池模式 API-key 号（与线上分组 62 的 Zero / codebot 号一致）：pool_mode=true，
// 未开 custom_error_codes_enabled，也没有任何 temp_unschedulable_* 配置。
func openAICapacityShedPoolModeAccount() *Account {
	return &Account{
		ID: 202, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{
			"pool_mode":     true,
			"model_mapping": map[string]any{"alias": "gpt-6.1-sol", "gpt-6.1-sol": "must-not-remap"},
		},
	}
}

func withPoolModeOverloadModelRule(account *Account) map[string]any {
	rule := map[string]any{
		"error_code": float64(http.StatusServiceUnavailable), "keywords": []any{"server_is_overloaded"},
		"duration_minutes": float64(2), "scope": TempUnschedScopeModel,
	}
	account.Credentials["temp_unschedulable_enabled"] = true
	account.Credentials["temp_unschedulable_rules"] = []any{rule}
	return rule
}

const poolModeOverloadStreamPayload = `{"type":"error","error":{"code":"server_is_overloaded","type":"service_unavailable_error","message":"Our servers are currently overloaded. Please try again later."}}`

// 不配规则（或规则不是显式 scope=model）时，池模式号遇到过载的行为必须与移植前完全一致：
// 仍同号重试、不写任何冷却状态、不触发运行时封禁。
func TestOpenAICapacityShedPoolMode_WithoutExplicitModelRuleUnchanged(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*Account)
	}{
		{"production_config_no_rules", func(*Account) {}},
		{"enabled_without_rules", func(a *Account) { a.Credentials["temp_unschedulable_enabled"] = true }},
		{"rules_but_disabled", func(a *Account) {
			withPoolModeOverloadModelRule(a)
			a.Credentials["temp_unschedulable_enabled"] = false
		}},
		{"legacy_rule_without_scope", func(a *Account) { delete(withPoolModeOverloadModelRule(a), "scope") }},
		{"account_scope_rule", func(a *Account) { withPoolModeOverloadModelRule(a)["scope"] = TempUnschedScopeAccount }},
		{"keyword_mismatch", func(a *Account) { withPoolModeOverloadModelRule(a)["keywords"] = []any{"other error"} }},
		{"custom_error_codes_exclude_status", func(a *Account) {
			withPoolModeOverloadModelRule(a)
			a.Credentials["custom_error_codes_enabled"] = true
			a.Credentials["custom_error_codes"] = []any{float64(http.StatusTooManyRequests)}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account := openAICapacityShedPoolModeAccount()
			tt.change(account)
			repo := &modelNotFoundAccountRepoStub{}
			svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}

			failover := svc.newOpenAIStreamFailoverErrorWithModel(nil, account, false, "", []byte(poolModeOverloadStreamPayload),
				"Our servers are currently overloaded. Please try again later.", "gpt-6.1-sol")

			require.True(t, failover.RetryableOnSameAccount, "without an explicit model rule overloads keep same-account replay")
			require.True(t, failover.RequestScopedTransient)
			require.Equal(t, http.StatusServiceUnavailable, failover.StatusCode)
			require.Empty(t, repo.modelRateLimitCalls)
			require.Zero(t, repo.tempCalls)
			require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
		})
	}
}

func TestOpenAICapacityShedPoolMode_HTTPWithoutRulesUnchanged(t *testing.T) {
	account := openAICapacityShedPoolModeAccount()
	repo := &modelNotFoundAccountRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	err := svc.handleFailoverErrorResponsePassthrough(context.Background(),
		&http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}}, c, account,
		[]byte(`{"model":"alias"}`), []byte(`{"error":{"code":"server_is_overloaded","message":"overloaded"}}`))

	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.True(t, failover.RetryableOnSameAccount)
	require.True(t, failover.RequestScopedTransient)
	require.Empty(t, repo.modelRateLimitCalls)
	require.Zero(t, repo.tempCalls)
}

// 显式配置了 scope=model 的过载规则时，池模式号也要冷却该模型并直接换号，
// 与 HandleUpstreamError 对池模式「显式规则优先」的语义一致。
func TestOpenAICapacityShedPoolMode_ExplicitModelRuleCoolsModel(t *testing.T) {
	t.Run("stream", func(t *testing.T) {
		account := openAICapacityShedPoolModeAccount()
		withPoolModeOverloadModelRule(account)
		repo := &modelNotFoundAccountRepoStub{}
		svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}

		failover := svc.newOpenAIStreamFailoverErrorWithModel(nil, account, false, "", []byte(poolModeOverloadStreamPayload),
			"Our servers are currently overloaded. Please try again later.", "gpt-6.1-sol")

		require.False(t, failover.RetryableOnSameAccount, "an explicit model cooldown switches accounts instead of replaying")
		require.True(t, failover.RequestScopedTransient, "never widen an overload into an account-wide health failure")
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Zero(t, repo.tempCalls)
		require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
		call := repo.modelRateLimitCalls[0]
		require.Equal(t, "gpt-6.1-sol", call.scope)
		require.WithinDuration(t, time.Now().Add(2*time.Minute), call.resetAt, time.Second)
		var state TempUnschedState
		require.NoError(t, json.Unmarshal([]byte(call.reason), &state))
		require.Equal(t, TempUnschedScopeModel, state.Scope)
		require.Equal(t, "gpt-6.1-sol", state.Model)
		require.Equal(t, http.StatusServiceUnavailable, state.StatusCode)
	})

	t.Run("http", func(t *testing.T) {
		account := openAICapacityShedPoolModeAccount()
		withPoolModeOverloadModelRule(account)
		repo := &modelNotFoundAccountRepoStub{}
		svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

		err := svc.handleFailoverErrorResponsePassthrough(context.Background(),
			&http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}}, c, account,
			[]byte(`{"model":"alias"}`), []byte(`{"error":{"code":"server_is_overloaded","message":"overloaded"}}`))

		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.False(t, failover.RetryableOnSameAccount)
		require.True(t, failover.RequestScopedTransient)
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "gpt-6.1-sol", repo.modelRateLimitCalls[0].scope)
		require.Zero(t, repo.tempCalls)
		require.False(t, c.Writer.Written())
	})

	t.Run("custom_error_codes_include_status", func(t *testing.T) {
		account := openAICapacityShedPoolModeAccount()
		withPoolModeOverloadModelRule(account)
		account.Credentials["custom_error_codes_enabled"] = true
		account.Credentials["custom_error_codes"] = []any{float64(http.StatusServiceUnavailable)}
		repo := &modelNotFoundAccountRepoStub{}
		svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}

		failover := svc.newOpenAIStreamFailoverErrorWithModel(nil, account, false, "", []byte(poolModeOverloadStreamPayload),
			"Our servers are currently overloaded. Please try again later.", "gpt-6.1-sol")

		require.False(t, failover.RetryableOnSameAccount)
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Zero(t, repo.tempCalls)
	})
}

func TestRateLimitService_HandleExplicitTempUnschedulable_PoolModeKeepsAuthSemantics(t *testing.T) {
	repo := &modelNotFoundAccountRepoStub{}
	svc := &RateLimitService{accountRepo: repo}
	account := openAICapacityShedPoolModeAccount()
	account.Credentials["temp_unschedulable_enabled"] = true
	account.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
		"error_code": float64(http.StatusUnauthorized), "keywords": []any{"unauthorized"},
		"duration_minutes": float64(10), "scope": TempUnschedScopeModel,
	}}

	handled := svc.HandleExplicitTempUnschedulable(context.Background(), account, http.StatusUnauthorized,
		[]byte(`{"error":{"message":"unauthorized"}}`), "gpt-6.1-sol")

	require.False(t, handled, "pool-mode 401 keeps the existing authentication handling")
	require.Zero(t, repo.tempCalls)
	require.Empty(t, repo.modelRateLimitCalls)
}

// HandleTempUnschedulable 的池模式委托语义保持不变：通用路径仍交给 HandleUpstreamError 处理。
func TestRateLimitService_HandleTempUnschedulable_PoolModeDelegationUnchanged(t *testing.T) {
	repo := &modelNotFoundAccountRepoStub{}
	svc := &RateLimitService{accountRepo: repo}
	account := openAICapacityShedPoolModeAccount()
	withPoolModeOverloadModelRule(account)

	require.False(t, svc.HandleTempUnschedulable(context.Background(), account, http.StatusServiceUnavailable,
		[]byte(`{"error":{"code":"server_is_overloaded"}}`), "gpt-6.1-sol"))
	require.Zero(t, repo.tempCalls)
	require.Empty(t, repo.modelRateLimitCalls)
}
