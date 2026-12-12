package handler

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type staticOpenAIHTTPUpstream struct {
	resp *http.Response
}

func (u *staticOpenAIHTTPUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.resp, nil
}

func (u *staticOpenAIHTTPUpstream) DoWithTLS(_ *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.resp, nil
}

func newTestOpenAIGatewayServiceForHandler(upstream service.HTTPUpstream) *service.OpenAIGatewayService {
	return service.NewOpenAIGatewayService(
		nil, nil, nil, nil, nil, nil, nil,
		&config.Config{},
		nil, nil, nil, nil, nil,
		upstream,
		nil, nil, nil, nil, nil, nil, nil, nil,
	)
}

func TestShouldReportOpenAIHTTPAccountFailure_SkipsRequestScopedClientErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("request scoped client error is not reported as account failure", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		service.MarkOpsRequestScopedError(c, "invalid_request_error")
		require.False(t, shouldReportOpenAIHTTPAccountFailure(c, errors.New("non-streaming openai protocol error: bad request")))
	})

	t.Run("non-request-scoped upstream error is reported as account failure", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		require.True(t, shouldReportOpenAIHTTPAccountFailure(c, errors.New("non-streaming openai protocol error: upstream failure")))
	})

	t.Run("nil error is not reported", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		require.False(t, shouldReportOpenAIHTTPAccountFailure(c, nil))
	})
}

func TestOpsErrorLoggerMiddleware_OpenAINonStreamingSSEDeterministic400AttributedToClient(t *testing.T) {
	setupOpsErrorLogTestQueue(t, 1)
	gin.SetMode(gin.TestMode)

	sseBody := strings.Join([]string{
		"event: error",
		`data: {"type":"error","error":{"type":"invalid_request_error","message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'."}}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")

	svc := newTestOpenAIGatewayServiceForHandler(&staticOpenAIHTTPUpstream{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sseBody)),
	}})
	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(ops))
	router.POST("/v1/responses", func(c *gin.Context) {
		// Prior failover upstream error context must not override request-scoped client attribution.
		service.SetOpsUpstreamError(c, http.StatusUnauthorized, "token_revoked", "")
		account := &service.Account{
			ID:          14305,
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			Status:      service.StatusActive,
			Schedulable: true,
			Credentials: map[string]any{
				"access_token": "tok-test",
			},
		}
		_, err := svc.Forward(c.Request.Context(), c, account, []byte(`{"model":"gpt-5.4","stream":false,"input":"hello","text":{"format":{"type":"json_object"}}}`))
		require.Error(t, err)
		require.False(t, shouldReportOpenAIHTTPAccountFailure(c, err))
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(`{"model":"gpt-5.4","stream":false}`)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), `"invalid_request_error"`)
	require.Contains(t, rec.Body.String(), "json_object")

	require.Equal(t, int64(1), OpsErrorLogQueueLength())
	entry := (<-opsErrorLogQueue).entry
	require.Equal(t, http.StatusBadRequest, entry.StatusCode)
	require.Equal(t, "invalid_request_error", entry.ErrorType)
	require.Equal(t, "request", entry.ErrorPhase)
	require.Equal(t, "client", entry.ErrorOwner)
	require.Equal(t, "P3", entry.Severity)
}

func TestOpsErrorLoggerMiddleware_OpenAIStreamingDeterministic400CodeOnlyAttributedToClient(t *testing.T) {
	setupOpsErrorLogTestQueue(t, 1)
	gin.SetMode(gin.TestMode)

	sseBody := strings.Join([]string{
		"event: response.failed",
		`data: {"type":"response.failed","response":{"id":"resp_stream_400","object":"response","model":"gpt-5.4","status":"failed","output":[],"error":{"code":"invalid_prompt","message":"Response input messages must contain the word 'json' in some form to use 'text.format' of type 'json_object'."}}}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")

	svc := newTestOpenAIGatewayServiceForHandler(&staticOpenAIHTTPUpstream{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sseBody)),
	}})
	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(ops))
	router.POST("/v1/responses", func(c *gin.Context) {
		account := &service.Account{
			ID:          14306,
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			Status:      service.StatusActive,
			Schedulable: true,
			Credentials: map[string]any{"access_token": "tok-test"},
		}
		_, err := svc.Forward(c.Request.Context(), c, account, []byte(`{"model":"gpt-5.4","stream":true,"input":"hello","text":{"format":{"type":"json_object"}}}`))
		require.Error(t, err)
		require.False(t, shouldReportOpenAIHTTPAccountFailure(c, err))
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(`{"model":"gpt-5.4","stream":true}`)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, int64(1), OpsErrorLogQueueLength())
	entry := (<-opsErrorLogQueue).entry
	require.Equal(t, http.StatusBadRequest, entry.StatusCode)
	require.Equal(t, "invalid_request_error", entry.ErrorType)
	require.Equal(t, "request", entry.ErrorPhase)
	require.Equal(t, "client", entry.ErrorOwner)
	require.Equal(t, "P3", entry.Severity)
}

func TestSetOpsSelectedAccount_ClearsRequestScopedErrorMark(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	service.MarkOpsRequestScopedError(c, "invalid_request_error")
	require.True(t, service.IsOpsRequestScopedError(c))

	setOpsSelectedAccount(c, 99, service.PlatformOpenAI)
	require.False(t, service.IsOpsRequestScopedError(c))
	require.True(t, shouldReportOpenAIHTTPAccountFailure(c, errors.New("upstream error: 502")))
}
