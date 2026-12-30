//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAITokenCountUpstreamErrorResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const invalidName = `{"error":{"message":"Invalid 'tools[0].name': string does not match pattern.","type":"invalid_request_error","param":"tools[0].name","code":"invalid_value"}}`
	const orgDisabled = `{"error":{"message":"Your organization has been disabled.","type":"invalid_request_error","param":null,"code":null}}`
	const modelNotFound = `{"error":{"message":"No such model","type":"invalid_request_error","code":"model_not_found"}}`
	passthrough := newNonFailoverPassthroughRule(http.StatusBadRequest, "error", http.StatusTeapot, "unused")
	passthrough.PassthroughCode, passthrough.PassthroughBody = true, true
	pauseRule := func(scope string) map[string]any {
		return map[string]any{
			"temp_unschedulable_enabled": true,
			"temp_unschedulable_rules": []any{map[string]any{
				"error_code": float64(http.StatusBadRequest), "keywords": []any{"does not match pattern"}, "duration_minutes": float64(5), "scope": scope,
			}},
		}
	}
	generic := func(message string) [2]string {
		return [2]string{
			`{"type":"error","error":{"type":"upstream_error","message":"` + message + `"}}`,
			`{"error":{"type":"upstream_error","message":"` + message + `"}}`,
		}
	}
	reason := func(message string) [2]string {
		return [2]string{
			`{"type":"error","error":{"type":"invalid_request_error","message":"` + message + `"}}`,
			`{"error":{"type":"invalid_request_error","message":"` + message + `"}}`,
		}
	}
	tests := []struct {
		name        string
		status      int
		upstream    string
		rule        *model.ErrorPassthroughRule
		credentials map[string]any
		// wantState counts account errors, account pauses and model cooldowns.
		wantState  [3]int
		wantStatus int
		// want is the reply on /v1/messages/count_tokens, then on /v1/responses/input_tokens.
		want [2]string
	}{
		{
			name: "400 about the request", status: http.StatusBadRequest, upstream: invalidName,
			wantStatus: http.StatusBadRequest,
			want: [2]string{
				`{"type":"error","error":{"type":"invalid_request_error","message":"Invalid 'tools[0].name': string does not match pattern.","code":"invalid_value"}}`,
				invalidName,
			},
		},
		{
			name: "400 without a type or code", status: http.StatusBadRequest,
			upstream:   `{"error":{"message":"Bad input","type":null,"param":null,"code":null}}`,
			wantStatus: http.StatusBadRequest, want: reason("Bad input"),
		},
		{
			name: "400 with a detail", status: http.StatusBadRequest, upstream: `{"detail":"Unsupported parameter"}`,
			wantStatus: http.StatusBadRequest, want: reason("Unsupported parameter"),
		},
		{
			name: "400 matching an error passthrough rule", status: http.StatusBadRequest, upstream: invalidName,
			rule:       newNonFailoverPassthroughRule(http.StatusBadRequest, "does not match pattern", http.StatusTeapot, "Check your tools"),
			wantStatus: http.StatusTeapot, want: generic("Check your tools"),
		},
		{
			name: "400 passed through by a rule", status: http.StatusBadRequest,
			upstream:   `{"error":{"message":"Cannot fetch https://files.example/a?key=secret"}}`,
			rule:       passthrough,
			wantStatus: http.StatusBadRequest, want: generic("Cannot fetch https://files.example/a?key=***"),
		},
		{
			name: "400 without a reason passed through by a rule", status: http.StatusBadRequest, upstream: `{"error":{"message":null}}`,
			rule:       passthrough,
			wantStatus: http.StatusBadRequest, want: generic("Upstream request failed"),
		},
		{
			name: "400 for an unknown model", status: http.StatusBadRequest,
			upstream:   `{"error":{"message":"Unknown model gpt-x","type":"invalid_request_error"}}`,
			wantStatus: http.StatusBadRequest, want: reason("Unknown model gpt-x"),
		},
		{
			name: "400 with model_not_found", status: http.StatusBadRequest, upstream: modelNotFound,
			wantStatus: http.StatusBadRequest,
			want: [2]string{
				reason("No such model")[0],
				modelNotFound,
			},
		},
		{
			name: "400 for an overloaded upstream", status: http.StatusBadRequest,
			upstream:   `{"error":{"message":"Try again","code":"server_is_overloaded"}}`,
			wantStatus: http.StatusBadRequest, want: generic("Upstream request failed"),
		},
		{
			name: "400 for a failed attempt", status: http.StatusBadRequest,
			upstream:   `{"error":{"message":"An error occurred while processing your request."}}`,
			wantStatus: http.StatusBadRequest, want: generic("Upstream request failed"),
		},
		{
			name: "400 for a deactivated organization", status: http.StatusBadRequest,
			upstream:   `{"error":{"message":"request rejected","code":"organization_deactivated"}}`,
			wantStatus: http.StatusBadRequest, want: generic("Upstream request failed"),
		},
		{
			name: "400 that disables the account", status: http.StatusBadRequest, upstream: orgDisabled,
			wantState: [3]int{1, 0, 0}, wantStatus: http.StatusBadRequest, want: generic("Upstream request failed"),
		},
		{
			name: "400 that pauses the account", status: http.StatusBadRequest, upstream: invalidName,
			credentials: pauseRule(TempUnschedScopeAccount),
			wantState:   [3]int{0, 1, 0}, wantStatus: http.StatusBadRequest, want: generic("Upstream request failed"),
		},
		{
			name: "400 that pauses the model", status: http.StatusBadRequest, upstream: invalidName,
			credentials: pauseRule(TempUnschedScopeModel),
			wantState:   [3]int{0, 0, 1}, wantStatus: http.StatusBadRequest, want: generic("Upstream request failed"),
		},
		{
			name: "400 outside the account's custom error codes", status: http.StatusBadRequest, upstream: invalidName,
			credentials: map[string]any{"custom_error_codes_enabled": true, "custom_error_codes": []any{float64(http.StatusUnauthorized)}},
			wantStatus:  http.StatusBadRequest, want: generic("Upstream request failed"),
		},
		{
			name: "400 without a reason", status: http.StatusBadRequest, upstream: `{"error":{"message":null}}`,
			wantStatus: http.StatusBadRequest, want: generic("Upstream request failed"),
		},
		{
			name: "422", status: http.StatusUnprocessableEntity, upstream: invalidName,
			wantStatus: http.StatusUnprocessableEntity, want: generic("Upstream request failed"),
		},
	}
	for route, path := range []string{"/v1/messages/count_tokens", "/v1/responses/input_tokens"} {
		for _, tt := range tests {
			t.Run(path+"/"+tt.name, func(t *testing.T) {
				account := &Account{
					ID: 301, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
					Credentials: map[string]any{"api_key": "sk-test"},
				}
				for key, value := range tt.credentials {
					account.Credentials[key] = value
				}
				repo := &tempUnschedScopeRepoStub{}
				svc := &OpenAIGatewayService{
					cfg:         &config.Config{},
					accountRepo: repo,
					httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: tt.status,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(tt.upstream)),
					}},
					rateLimitService: &RateLimitService{accountRepo: repo, cfg: &config.Config{}},
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, path, nil)
				if tt.rule != nil {
					rules := &ErrorPassthroughService{}
					rules.setLocalCache([]*model.ErrorPassthroughRule{tt.rule})
					BindErrorPassthroughService(c, rules)
				}

				var err error
				if route == 0 {
					err = svc.ForwardCountTokensAsAnthropic(context.Background(), c, account, []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`), "gpt-5.4")
				} else {
					err = svc.ForwardResponsesInputTokens(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":"hi"}`))
				}

				require.Error(t, err)
				require.Equal(t, tt.wantStatus, rec.Code)
				require.JSONEq(t, tt.want[route], rec.Body.String())
				require.Equal(t, tt.wantState, [3]int{repo.errorCalls, repo.tempCalls, len(repo.modelRateLimitCalls)})
			})
		}
	}
}

func TestOpenAITokenCountErrorReasonHidesAgentIdentity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	key, privateKey := newTestAgentIdentityKey(t)
	account := &Account{
		ID: 302, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{
			"auth_mode": OpenAIAuthModeAgentIdentity, "agent_runtime_id": key.runtimeID, "agent_private_key": privateKey, "task_id": key.taskID,
		},
	}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Bad input for ` + key.taskID + `"}}`)),
	}}}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil)

	require.Error(t, svc.ForwardCountTokensAsAnthropic(context.Background(), c, account, []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`), "gpt-5.4"))
	require.JSONEq(t, `{"type":"error","error":{"type":"invalid_request_error","message":"Bad input for [redacted]"}}`, rec.Body.String())
}
