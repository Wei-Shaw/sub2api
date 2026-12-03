//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAnthropicCompatAccountErrorPolicy(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		credentials  map[string]any
		wantError    int
		wantTemp     int
		wantFailover bool
		// Non-failover client-facing expectations. Zero values default to
		// tc.status and the sanitized upstream message ("Service moved").
		wantClientStatus int
		wantClientBody   string
		rejectClientBody string
	}{
		{
			name: "custom gone", status: http.StatusGone,
			credentials: map[string]any{
				"custom_error_codes_enabled": true,
				"custom_error_codes":         []any{float64(http.StatusGone)},
			},
			wantError: 1, wantFailover: true,
		},
		{
			name: "pool custom gone", status: http.StatusGone,
			credentials: map[string]any{
				"pool_mode":                    true,
				"pool_mode_retry_status_codes": []any{float64(http.StatusGone)},
				"custom_error_codes_enabled":   true,
				"custom_error_codes":           []any{float64(http.StatusGone)},
			},
			wantError: 1, wantFailover: true,
		},
		{
			name: "pool temporary gone", status: http.StatusGone,
			credentials: map[string]any{
				"pool_mode":                    true,
				"pool_mode_retry_status_codes": []any{float64(http.StatusGone)},
				"temp_unschedulable_enabled":   true,
				"temp_unschedulable_rules": []any{map[string]any{
					"scope":            "account",
					"error_code":       float64(http.StatusGone),
					"keywords":         []any{"Service moved"},
					"duration_minutes": float64(10),
				}},
			},
			wantTemp: 1, wantFailover: true,
		},
		{
			name: "unconfigured gone", status: http.StatusGone,
			wantClientStatus: http.StatusBadGateway,
			wantClientBody:   "Upstream request failed",
			rejectClientBody: "Service moved",
		},
		{
			name: "excluded custom code", status: http.StatusGone,
			credentials: map[string]any{
				"custom_error_codes_enabled": true,
				"custom_error_codes":         []any{float64(http.StatusNotFound)},
			},
			wantClientStatus: http.StatusBadGateway,
			wantClientBody:   "Upstream request failed",
			rejectClientBody: "Service moved",
		},
		{name: "request error", status: http.StatusBadRequest},
		{name: "not found keeps request-level status", status: http.StatusNotFound},
		{name: "payload too large keeps request-level status", status: http.StatusRequestEntityTooLarge},
		{name: "unprocessable keeps request-level status", status: http.StatusUnprocessableEntity},
		{name: "default server failover", status: http.StatusInternalServerError, wantFailover: true},
	} {
		for _, chat := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				name := tc.name + "/chat=" + strconv.FormatBool(chat) + "/stream=" + strconv.FormatBool(stream)
				t.Run(name, func(t *testing.T) {
					account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
						Credentials: map[string]any{"api_key": "fixture-key"}}
					for key, value := range tc.credentials {
						account.Credentials[key] = value
					}
					repo := &rateLimitAccountRepoStub{}
					upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
						StatusCode: tc.status, Header: http.Header{},
						Body: io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"invalid_request_error","message":"Service moved"}}`)),
					}}
					svc := &GatewayService{
						cfg: &config.Config{}, httpUpstream: upstream,
						rateLimitService: NewRateLimitService(repo, nil, &config.Config{}, nil, nil),
					}
					body := `{"model":"claude-sonnet-4-5","input":"hello","stream":` + strconv.FormatBool(stream) + `}`
					path := "/v1/responses"
					if chat {
						body = `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}],"stream":` + strconv.FormatBool(stream) + `}`
						path = "/v1/chat/completions"
					}
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
					var err error
					if chat {
						_, err = svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(body), nil)
					} else {
						_, err = svc.ForwardAsResponses(context.Background(), c, account, []byte(body), nil)
					}
					require.Error(t, err)
					require.Equal(t, tc.wantError, repo.setErrorCalls)
					require.Equal(t, tc.wantTemp, repo.tempCalls)
					var failoverErr *UpstreamFailoverError
					if tc.wantFailover {
						require.ErrorAs(t, err, &failoverErr)
						require.Equal(t, tc.status, failoverErr.StatusCode)
						require.False(t, failoverErr.RetryableOnSameAccount)
						require.False(t, c.Writer.Written(), "leave the response available for the handler to try another account")
						require.Empty(t, rec.Body.String())
					} else {
						require.NotErrorAs(t, err, &failoverErr)
						wantStatus := tc.wantClientStatus
						if wantStatus == 0 {
							wantStatus = tc.status
						}
						wantBody := tc.wantClientBody
						if wantBody == "" {
							wantBody = "Service moved"
						}
						require.Equal(t, wantStatus, rec.Code)
						require.Contains(t, rec.Body.String(), wantBody)
						if tc.rejectClientBody != "" {
							require.NotContains(t, rec.Body.String(), tc.rejectClientBody)
						}
						require.Equal(t, tc.status, c.GetInt(OpsUpstreamStatusCodeKey),
							"ops must keep the original upstream status")
						events, ok := c.Get(OpsUpstreamErrorsKey)
						require.True(t, ok)
						opsEvents, ok := events.([]*OpsUpstreamErrorEvent)
						require.True(t, ok)
						require.NotEmpty(t, opsEvents)
						require.Equal(t, "http_error", opsEvents[len(opsEvents)-1].Kind)
						require.Equal(t, tc.status, opsEvents[len(opsEvents)-1].UpstreamStatusCode)
					}
				})
			}
		}
	}
}

func TestAnthropicCompatNonFailoverErrorAppliesPassthroughRule(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, chat := range []bool{false, true} {
		name := "responses"
		path := "/v1/responses"
		body := `{"model":"claude-sonnet-4-5","input":"hello"}`
		if chat {
			name = "chat_completions"
			path = "/v1/chat/completions"
			body = `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}]}`
		}
		t.Run(name, func(t *testing.T) {
			account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "fixture-key"}}
			upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusGone, Header: http.Header{},
				Body: io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"invalid_request_error","message":"Service moved to https://migrated.example"}}`)),
			}}
			svc := &GatewayService{
				cfg: &config.Config{}, httpUpstream: upstream,
				rateLimitService: NewRateLimitService(&rateLimitAccountRepoStub{}, nil, &config.Config{}, nil, nil),
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			rules := &ErrorPassthroughService{}
			rules.setLocalCache([]*model.ErrorPassthroughRule{
				newNonFailoverPassthroughRule(http.StatusGone, "Service moved", http.StatusServiceUnavailable, "Upstream account retired"),
			})
			BindErrorPassthroughService(c, rules)

			var err error
			if chat {
				_, err = svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(body), nil)
			} else {
				_, err = svc.ForwardAsResponses(context.Background(), c, account, []byte(body), nil)
			}
			require.Error(t, err)
			require.Equal(t, http.StatusServiceUnavailable, rec.Code)
			require.Contains(t, rec.Body.String(), "Upstream account retired")
			require.NotContains(t, rec.Body.String(), "migrated.example")
		})
	}
}
