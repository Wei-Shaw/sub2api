//go:build unit

package handler

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func capacityShedSSEOverloadResponse(retryAfterSec string) *http.Response {
	stream := fmt.Sprintf(
		"event: response.created\n"+
			"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_shed\"}}\n\n"+
			"event: error\n"+
			"data: {\"type\":\"error\",\"error\":{\"type\":\"service_unavailable_error\",\"code\":\"server_is_overloaded\",\"message\":\"Our servers are currently overloaded. Please try again later.\",\"headers\":{\"retry-after\":%q}}}\n\n",
		retryAfterSec,
	)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(bytes.NewBufferString(stream)),
	}
}

func capacityShedHTTPOverloadResponse(retryAfterMs string) *http.Response {
	h := http.Header{"Content-Type": []string{"application/json"}}
	if retryAfterMs != "" {
		h.Set("Retry-After-Ms", retryAfterMs)
	}
	return &http.Response{
		StatusCode: http.StatusServiceUnavailable,
		Header:     h,
		Body: io.NopCloser(bytes.NewBufferString(
			`{"error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`,
		)),
	}
}

func TestOpenAIGatewayHandlerResponses_LongOverloadRetryAfterSwitchesImmediately(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstream := newAstraProCapturedUpstream(capacityShedSSEOverloadResponse("315"), astra200())
	handler := newOpenAIResponsesFailoverTestHandler(t, upstream)
	c, rec := newAstraProFailoverContext(t, astraProRequestBody)

	handler.Responses(c)

	_, accountIDs, _ := upstream.snapshot()
	require.Equal(t, []int64{1, 2}, accountIDs)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "completed", gjson.GetBytes(rec.Body.Bytes(), "status").String())
}

func TestOpenAIGatewayHandlerResponses_ShortOverloadRetryAfterRetriesSameAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, policy := range []string{config.OpenAICapacityShedLongRetryAfterPolicySwitch, config.OpenAICapacityShedLongRetryAfterPolicyRetry} {
		for _, hint := range []struct{ name, milliseconds string }{{"short", "10"}, {"missing", ""}} {
			t.Run(policy+"/"+hint.name, func(t *testing.T) {
				upstream := newAstraProCapturedUpstream(capacityShedHTTPOverloadResponse(hint.milliseconds), astra200())
				cfg := &config.Config{RunMode: config.RunModeSimple, Gateway: config.GatewayConfig{OpenAICapacityShedLongRetryAfterPolicy: policy}}
				handler := newOpenAIResponsesFailoverTestHandlerWithAccounts(t, upstream, cfg, openAIResponsesFailoverTestAccounts())
				synctest.Test(t, func(t *testing.T) {
					c, rec := newAstraProFailoverContext(t, astraProRequestBody)

					handler.Responses(c)

					_, accountIDs, _ := upstream.snapshot()
					require.Equal(t, []int64{1, 1}, accountIDs)
					require.Equal(t, http.StatusOK, rec.Code)
				})
			})
		}
	}
}

func TestOpenAIGatewayHandlerResponses_AllAccountsLongOverloadFailsFast503(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstream := newAstraProCapturedUpstream(
		capacityShedSSEOverloadResponse("315"),
		capacityShedSSEOverloadResponse("335"),
	)
	handler := newOpenAIResponsesFailoverTestHandler(t, upstream)
	c, rec := newAstraProFailoverContext(t, astraProRequestBody)

	handler.Responses(c)

	_, accountIDs, _ := upstream.snapshot()
	require.Equal(t, []int64{1, 2}, accountIDs)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, gjson.GetBytes(rec.Body.Bytes(), "error.message").String(), "servers are currently overloaded")
}

type capacityShedRecoveryUpstream struct {
	service.HTTPUpstream
	started  time.Time
	overload func() *http.Response
	success  func() *http.Response
	attempts []capacityShedAttempt
}

type capacityShedAttempt struct {
	accountID int64
	proxyURL  string
	elapsed   time.Duration
}

func (u *capacityShedRecoveryUpstream) Do(_ *http.Request, proxyURL string, accountID int64, _ int) (*http.Response, error) {
	elapsed := time.Since(u.started)
	u.attempts = append(u.attempts, capacityShedAttempt{accountID, proxyURL, elapsed})
	// Both accounts start overloaded. A recovers after the bounded wait; B stays overloaded.
	if accountID == 1 && elapsed >= 8*time.Second {
		return u.success(), nil
	}
	return u.overload(), nil
}

func TestOpenAIGatewayHandlerResponses_LongOverloadRetryAfterPolicy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name     string
		body     string
		overload func() *http.Response
		success  func() *http.Response
	}{
		{
			name:     "http_503",
			body:     astraProRequestBody,
			overload: func() *http.Response { return capacityShedHTTPOverloadResponse("315000") },
			success:  astra200,
		},
		{
			name:     "pre_output_sse_503",
			body:     strings.Replace(astraProRequestBody, `"stream":false`, `"stream":true`, 1),
			overload: func() *http.Response { return capacityShedSSEOverloadResponse("315") },
			success:  func() *http.Response { return openAIResponsesSSEOKResponse("gpt-6-astra") },
		},
	} {
		for _, policy := range []string{config.OpenAICapacityShedLongRetryAfterPolicySwitch, config.OpenAICapacityShedLongRetryAfterPolicyRetry} {
			t.Run(tc.name+"/"+policy, func(t *testing.T) {
				upstream := &capacityShedRecoveryUpstream{overload: tc.overload, success: tc.success}
				accounts := openAIResponsesFailoverTestAccounts()
				for i := range accounts {
					accounts[i].ProxyID = &accounts[i].ID
					accounts[i].Proxy = &service.Proxy{ID: accounts[i].ID, Protocol: "http", Host: fmt.Sprintf("route-%d.example", i+1), Port: 8080, Status: service.StatusActive}
				}
				cfg := &config.Config{RunMode: config.RunModeSimple, Gateway: config.GatewayConfig{OpenAICapacityShedLongRetryAfterPolicy: policy}}
				// Gateway dependencies start background workers that outlive the virtual clock.
				handler := newOpenAIResponsesFailoverTestHandlerWithAccounts(t, upstream, cfg, accounts)
				synctest.Test(t, func(t *testing.T) {
					upstream.started = time.Now()
					c, rec := newAstraProFailoverContext(t, tc.body)
					core, logs := observer.New(zap.WarnLevel)
					c.Request = c.Request.WithContext(logger.IntoContext(c.Request.Context(), zap.New(core)))

					handler.Responses(c)

					retries := logs.FilterMessage("openai.pool_mode_same_account_retry").All()
					switches := logs.FilterMessage("openai.upstream_failover_switching").All()
					first := capacityShedAttempt{accountID: 1, proxyURL: accounts[0].Proxy.URL()}
					if policy == config.OpenAICapacityShedLongRetryAfterPolicySwitch {
						require.Equal(t, []capacityShedAttempt{first, {accountID: 2, proxyURL: accounts[1].Proxy.URL()}}, upstream.attempts)
						require.Equal(t, http.StatusServiceUnavailable, rec.Code)
						require.Empty(t, retries)
						require.NotEmpty(t, switches)
						require.Equal(t, 315*time.Second, switches[0].ContextMap()["upstream_retry_after"])
						return
					}

					require.Equal(t, []capacityShedAttempt{first, {accountID: 1, proxyURL: first.proxyURL, elapsed: 8 * time.Second}}, upstream.attempts)
					require.Equal(t, http.StatusOK, rec.Code)
					require.Contains(t, rec.Body.String(), `"status":"completed"`)
					require.Empty(t, switches)
					require.Len(t, retries, 1)
					fields := retries[0].ContextMap()
					require.Equal(t, 315*time.Second, fields["upstream_retry_after"])
					require.Equal(t, 8*time.Second, fields["retry_delay"])
					require.EqualValues(t, accounts[0].GetPoolModeRetryCount(), fields["retry_limit"])
				})
			})
		}
	}
}

func TestOpenAIGatewayHandlerResponses_LongOverloadRetryAfterExhaustsSameAccountBudget(t *testing.T) {
	gin.SetMode(gin.TestMode)
	accounts := openAIResponsesFailoverTestAccounts()
	retryBudget := accounts[0].GetPoolModeRetryCount()
	var responses []*http.Response
	var wantAccountIDs []int64
	for range retryBudget + 1 {
		responses = append(responses, capacityShedHTTPOverloadResponse("315000"))
		wantAccountIDs = append(wantAccountIDs, accounts[0].ID)
	}
	responses = append(responses, astra200())
	wantAccountIDs = append(wantAccountIDs, accounts[1].ID)
	upstream := newAstraProCapturedUpstream(responses...)
	cfg := &config.Config{RunMode: config.RunModeSimple, Gateway: config.GatewayConfig{
		OpenAICapacityShedLongRetryAfterPolicy: config.OpenAICapacityShedLongRetryAfterPolicyRetry,
	}}
	handler := newOpenAIResponsesFailoverTestHandlerWithAccounts(t, upstream, cfg, accounts)

	synctest.Test(t, func(t *testing.T) {
		c, rec := newAstraProFailoverContext(t, astraProRequestBody)
		start := time.Now()
		handler.Responses(c)

		_, accountIDs, _ := upstream.snapshot()
		require.Equal(t, wantAccountIDs, accountIDs)
		require.Equal(t, time.Duration(retryBudget)*8*time.Second, time.Since(start))
		require.Equal(t, http.StatusOK, rec.Code)
	})
}
