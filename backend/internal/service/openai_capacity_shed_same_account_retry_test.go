package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const capacityShedOverloadedMessage = "Our servers are currently overloaded. Please try again later."

func newCapacityShedRetryTestService(retries, delayMS int) *OpenAIGatewayService {
	return &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		MaxLineSize:                          defaultMaxLineSize,
		OpenAICapacityShedSameAccountRetries: retries,
		OpenAICapacityShedRetryDelayMS:       delayMS,
	}}}
}

// HTTP 503 降载 + 分钟级 Retry-After：默认关闭时保持切号，开启后按配置同号重放。
func TestOpenAICapacityShedConfiguredSameAccountRetryHTTP(t *testing.T) {
	payload := []byte(`{"error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"` + capacityShedOverloadedMessage + `"}}`)
	headers := http.Header{"Retry-After": []string{"343"}}

	for _, tc := range []struct {
		name          string
		retries       int
		delayMS       int
		account       *Account
		shouldDisable bool
		wantRetry     bool
		wantMax       int
		wantDelay     time.Duration
	}{
		{name: "disabled_by_default", retries: 0, delayMS: 1500, account: &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, wantRetry: false},
		{name: "enabled_oauth", retries: 2, delayMS: 1500, account: &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, wantRetry: true, wantMax: 2, wantDelay: 1500 * time.Millisecond},
		{name: "enabled_apikey", retries: 3, delayMS: 1000, account: &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, wantRetry: true, wantMax: 3, wantDelay: time.Second},
		{name: "model_cooldown_wins", retries: 2, delayMS: 1500, account: &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, shouldDisable: true, wantRetry: false},
		{name: "non_openai_platform", retries: 2, delayMS: 1500, account: &Account{ID: 4, Platform: PlatformAnthropic, Type: AccountTypeOAuth}, wantRetry: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := newCapacityShedRetryTestService(tc.retries, tc.delayMS)
			err := svc.newOpenAIAccountFailoverError(tc.account, http.StatusServiceUnavailable, headers, payload, capacityShedOverloadedMessage, tc.shouldDisable, false)

			require.True(t, err.RequestScopedTransient)
			require.Equal(t, 343*time.Second, err.UpstreamRetryAfter)
			require.Equal(t, tc.wantRetry, err.RetryableOnSameAccount)
			if tc.wantRetry {
				require.Equal(t, tc.wantMax, err.SameAccountRetryMax)
				require.Equal(t, tc.wantDelay, err.SameAccountRetryDelay)
			}
		})
	}
}

// 短 Retry-After 本就允许同号重试：配置不应改动内置的预算与间隔。
func TestOpenAICapacityShedConfiguredRetryKeepsShortRetryAfterBudget(t *testing.T) {
	payload := []byte(`{"error":{"code":"server_is_overloaded","message":"` + capacityShedOverloadedMessage + `"}}`)
	svc := newCapacityShedRetryTestService(2, 1500)
	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	err := svc.newOpenAIAccountFailoverError(account, http.StatusServiceUnavailable, http.Header{"Retry-After": []string{"6"}}, payload, capacityShedOverloadedMessage, false, false)

	require.True(t, err.RetryableOnSameAccount)
	require.Zero(t, err.SameAccountRetryMax)
	require.Equal(t, 6*time.Second, err.SameAccountRetryDelay)
}

// 非降载类错误不受该配置影响。
func TestOpenAICapacityShedConfiguredRetryIgnoresOtherErrors(t *testing.T) {
	payload := []byte(`{"error":{"type":"server_error","code":"internal_error","message":"something broke"}}`)
	svc := newCapacityShedRetryTestService(2, 1500)
	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	err := svc.newOpenAIAccountFailoverError(account, http.StatusInternalServerError, http.Header{"Retry-After": []string{"343"}}, payload, "something broke", false, false)

	require.False(t, err.RetryableOnSameAccount)
	require.Zero(t, err.SameAccountRetryMax)
}

// 上游真实形态：HTTP 200 后 SSE 里出现 error 帧（尚无客户端输出）。
func TestOpenAIStreamCapacityShedConfiguredSameAccountRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		for _, tc := range []struct {
			name      string
			retries   int
			wantRetry bool
		}{
			{name: "disabled", retries: 0, wantRetry: false},
			{name: "enabled", retries: 2, wantRetry: true},
		} {
			t.Run(fmt.Sprintf("passthrough=%t/%s", passthrough, tc.name), func(t *testing.T) {
				svc := newCapacityShedRetryTestService(tc.retries, 1500)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				stream := strings.Join([]string{
					"event: response.created",
					`data: {"type":"response.created","response":{"id":"resp_1"}}`,
					"",
					"event: error",
					`data: {"type":"error","error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"` + capacityShedOverloadedMessage + `","headers":{"retry-after":"343"}}}`,
					"",
				}, "\n")
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader(stream)),
				}
				account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Name: "acc"}

				var err error
				if passthrough {
					_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "model", "model")
				} else {
					_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "model", "model")
				}
				var failoverErr *UpstreamFailoverError
				require.ErrorAs(t, err, &failoverErr)
				require.True(t, failoverErr.RequestScopedTransient)
				require.Equal(t, 343*time.Second, failoverErr.UpstreamRetryAfter)
				require.Equal(t, tc.wantRetry, failoverErr.RetryableOnSameAccount)
				if tc.wantRetry {
					require.Equal(t, 2, failoverErr.SameAccountRetryMax)
					require.Equal(t, 1500*time.Millisecond, failoverErr.SameAccountRetryDelay)
				}
				// 降载错误在 failover 阶段不应写出任何客户端字节。
				require.Empty(t, rec.Body.String())
			})
		}
	}
}
