//go:build unit

package service

import (
	"context"
	"errors"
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

func TestApplyOpenAIStreamMissingTerminalPolicy_CustomErrorCodeMatches(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{
		ID:       7,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(502)},
		},
	}

	svc.applyOpenAIStreamMissingTerminalPolicy(context.Background(), account, "gpt-5.4", openAIStreamMissingTerminalMessage)

	require.Equal(t, 1, repo.setErrCalls)
	require.Contains(t, repo.lastErrorMsg, openAIStreamMissingTerminalMessage)
}

func TestApplyOpenAIStreamMissingTerminalPolicy_NoPolicyLeavesAccountSchedulable(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{ID: 8, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

	svc.applyOpenAIStreamMissingTerminalPolicy(context.Background(), account, "gpt-5.4", openAIStreamMissingTerminalMessage)

	require.Zero(t, repo.setErrCalls)
}

func TestApplyOpenAIStreamMissingTerminalPolicy_UnlistedCustomErrorCodeLeavesAccountSchedulable(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{
		ID:       9,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(http.StatusTooManyRequests)},
			"temp_unschedulable_enabled": true,
			"temp_unschedulable_rules": []any{map[string]any{
				"error_code":       float64(http.StatusBadGateway),
				"keywords":         []any{"terminal event"},
				"duration_minutes": float64(10),
				"scope":            TempUnschedScopeAccount,
			}},
		},
	}

	svc.applyOpenAIStreamMissingTerminalPolicy(context.Background(), account, "gpt-5.4", openAIStreamMissingTerminalMessage)

	require.Zero(t, repo.setErrCalls)
	require.Zero(t, repo.tempCalls, "the custom error code gate runs before temp rules")
	require.Empty(t, repo.modelRateLimitCalls)
}

func TestApplyOpenAIStreamMissingTerminalPolicy_CanceledContextLeavesAccountSchedulable(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{
		ID:       16,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(http.StatusBadGateway)},
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	svc.applyOpenAIStreamMissingTerminalPolicy(ctx, account, "gpt-5.4", openAIStreamMissingTerminalMessage)

	require.Zero(t, repo.setErrCalls)
}

func TestApplyOpenAIStreamMissingTerminalPolicy_ModelScopedTempRuleCoolsRequestedModel(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{
		ID:       10,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"temp_unschedulable_enabled": true,
			"temp_unschedulable_rules": []any{map[string]any{
				"error_code":       float64(http.StatusBadGateway),
				"keywords":         []any{"terminal event"},
				"duration_minutes": float64(10),
				"scope":            TempUnschedScopeModel,
			}},
		},
	}

	svc.applyOpenAIStreamMissingTerminalPolicy(context.Background(), account, "gpt-5.4", openAIStreamMissingTerminalMessage)

	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, "gpt-5.4", repo.modelRateLimitCalls[0].scope)
	require.Zero(t, repo.tempCalls, "model-scoped rule must not pause the whole account")
	require.Zero(t, repo.setErrCalls)
}

type readErrorBody struct {
	data []byte
	err  error
	sent bool
}

func (r *readErrorBody) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, r.data), nil
	}
	return 0, r.err
}

func (r *readErrorBody) Close() error { return nil }

func newPassthroughStreamTestContext(t *testing.T) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	return c
}

func newPassthroughStreamTestService(repo *errorPolicyRepoStub) *OpenAIGatewayService {
	return &OpenAIGatewayService{
		rateLimitService: &RateLimitService{accountRepo: repo},
	}
}

func TestHandleStreamingResponsePassthrough_MissingTerminalAppliesPolicy(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := newPassthroughStreamTestService(repo)
	c := newPassthroughStreamTestContext(t)
	account := &Account{
		ID:       11,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(http.StatusBadGateway)},
		},
	}
	body := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	_, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, 1, repo.setErrCalls)
	require.Contains(t, repo.lastErrorMsg, openAIStreamMissingTerminalMessage)
}

func TestHandleStreamingResponsePassthrough_ReadErrorAppliesPolicy(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := newPassthroughStreamTestService(repo)
	c := newPassthroughStreamTestContext(t)
	account := &Account{
		ID:       12,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(http.StatusBadGateway)},
		},
	}
	body := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_2\"}}\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       &readErrorBody{data: []byte(body), err: errors.New("upstream read failed")},
	}

	_, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, 1, repo.setErrCalls)
	require.Contains(t, repo.lastErrorMsg, "upstream read failed")
}

func TestHandleStreamingResponsePassthrough_ConnectionResetSkipsPolicy(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := newPassthroughStreamTestService(repo)
	c := newPassthroughStreamTestContext(t)
	account := &Account{
		ID:       13,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(http.StatusBadGateway)},
		},
	}
	body := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_3\"}}\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       &readErrorBody{data: []byte(body), err: io.ErrUnexpectedEOF},
	}

	_, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Zero(t, repo.setErrCalls, "connection resets are transport incidents, not account faults")
}

func newNormalStreamTestService(repo *errorPolicyRepoStub) *OpenAIGatewayService {
	return &OpenAIGatewayService{
		cfg: &config.Config{Gateway: config.GatewayConfig{
			MaxLineSize: defaultMaxLineSize,
		}},
		rateLimitService: &RateLimitService{accountRepo: repo},
	}
}

func newNormalStreamPreambleBody() string {
	return strings.Join([]string{
		"event: response.created",
		`data: {"type":"response.created","response":{"id":"resp_1"}}`,
		"",
		"event: response.in_progress",
		`data: {"type":"response.in_progress","response":{"id":"resp_1"}}`,
		"",
	}, "\n")
}

func TestHandleStreamingResponse_MissingTerminalAppliesPolicy(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := newNormalStreamTestService(repo)
	c := newPassthroughStreamTestContext(t)
	account := &Account{
		ID:       14,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(http.StatusBadGateway)},
		},
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"X-Request-Id": []string{"rid-normal-missing-terminal"}},
		Body:       io.NopCloser(strings.NewReader(newNormalStreamPreambleBody())),
	}

	_, err := svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, 1, repo.setErrCalls)
	require.Contains(t, repo.lastErrorMsg, openAIStreamMissingTerminalMessage)
}

func TestHandleStreamingResponse_ReadErrorAppliesPolicy(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := newNormalStreamTestService(repo)
	c := newPassthroughStreamTestContext(t)
	account := &Account{
		ID:       17,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(http.StatusBadGateway)},
		},
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"X-Request-Id": []string{"rid-normal-read-error"}},
		Body:       &readErrorBody{data: []byte(newNormalStreamPreambleBody()), err: errors.New("upstream read failed")},
	}

	_, err := svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.False(t, failoverErr.ConnectionResetBeforeOutput)
	require.Equal(t, 1, repo.setErrCalls)
	require.Contains(t, repo.lastErrorMsg, "upstream read failed")
}

func TestHandleStreamingResponse_MissingTerminalUsesMappedModelForPolicy(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := newNormalStreamTestService(repo)
	c := newPassthroughStreamTestContext(t)
	account := &Account{
		ID:       18,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"temp_unschedulable_enabled": true,
			"temp_unschedulable_rules": []any{map[string]any{
				"error_code":       float64(http.StatusBadGateway),
				"keywords":         []any{"terminal event"},
				"duration_minutes": float64(10),
				"scope":            TempUnschedScopeModel,
			}},
		},
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"X-Request-Id": []string{"rid-mapped-model"}},
		Body:       io.NopCloser(strings.NewReader(newNormalStreamPreambleBody())),
	}

	_, err := svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "client-model", "upstream-model")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, "upstream-model", repo.modelRateLimitCalls[0].scope)
}

func TestHandleStreamingResponse_ClientDisconnectSkipsPolicy(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := newNormalStreamTestService(repo)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	c.Writer = &failingGinWriter{ResponseWriter: c.Writer, failAfter: 0}
	account := &Account{
		ID:       19,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(http.StatusBadGateway)},
		},
	}
	body := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","delta":"hi"}` + "\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"X-Request-Id": []string{"rid-client-disconnect"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	_, err := svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Zero(t, repo.setErrCalls, "a failed downstream write is not an account fault")
}

func TestHandleStreamingResponse_ConnectionResetSkipsPolicy(t *testing.T) {
	repo := &errorPolicyRepoStub{}
	svc := newNormalStreamTestService(repo)
	c := newPassthroughStreamTestContext(t)
	account := &Account{
		ID:       15,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(http.StatusBadGateway)},
		},
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"X-Request-Id": []string{"rid-normal-reset"}},
		Body:       &readErrorBody{data: []byte(newNormalStreamPreambleBody()), err: io.ErrUnexpectedEOF},
	}

	_, err := svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.True(t, failoverErr.ConnectionResetBeforeOutput)
	require.Zero(t, repo.setErrCalls)
}
