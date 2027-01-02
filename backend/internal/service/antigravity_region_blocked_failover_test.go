//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Google 按出口 IP 判定地区，返回 400 FAILED_PRECONDITION。
const googleRegionBlockedBody = `{"error":{"code":400,"message":"User location is not supported for the API use.","status":"FAILED_PRECONDITION"}}`

func TestIsGoogleRegionBlockedError(t *testing.T) {
	require.True(t, isGoogleRegionBlockedError("user location is not supported for the api use."))
	require.False(t, isGoogleRegionBlockedError("invalid project resource name projects/"))
	require.False(t, isGoogleRegionBlockedError("request contains an invalid argument."))
}

func requireRegionBlockedFailover(t *testing.T, c *gin.Context, err error) {
	t.Helper()
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusBadRequest, failoverErr.StatusCode)
	// 同一账号同一出口重试仍会失败：直接换号，也不触发 TempUnscheduleRetryableError 的临时封禁。
	require.False(t, failoverErr.RetryableOnSameAccount)
	require.True(t, failoverErr.ShouldRetryNextAccount())
	require.Contains(t, string(failoverErr.ResponseBody), "User location is not supported")

	raw, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	events, ok := raw.([]*OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.NotEmpty(t, events)
	require.Equal(t, "failover", events[len(events)-1].Kind)
}

func TestAntigravityForward_RegionBlocked400FailsOverToAnotherAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)

	body, err := json.Marshal(map[string]any{
		"model":      "claude-opus-4-6",
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
		"max_tokens": 1,
		"stream":     false,
	})
	require.NoError(t, err)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))

	resp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"X-Request-Id": []string{"req-region"}},
		Body:       io.NopCloser(bytes.NewReader([]byte(googleRegionBlockedBody))),
	}
	svc := &AntigravityGatewayService{
		settingService: NewSettingService(&antigravitySettingRepoStub{}, &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}),
		tokenProvider:  &AntigravityTokenProvider{},
		httpUpstream:   &httpUpstreamStub{resp: resp},
	}

	result, err := svc.Forward(context.Background(), c, testAntigravityOAuthAccount(31, nil), body, false)
	require.Nil(t, result)
	requireRegionBlockedFailover(t, c, err)
	require.False(t, writer.Body.Len() > 0, "nothing may be written before the handler switches accounts")
}

func TestAntigravityForwardGemini_RegionBlocked400FailsOverToAnotherAccount(t *testing.T) {
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	errResp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req-region"}},
		Body:       io.NopCloser(strings.NewReader(googleRegionBlockedBody)),
	}
	svc, upstream, c, writer := newAntigravityGeminiTestEnv("gemini-2.5-flash", body, nil, errResp)
	account := testAntigravityOAuthAccount(32, map[string]any{"gemini-2.5-flash": "gemini-2.5-flash"})

	result, err := svc.ForwardGemini(context.Background(), c, account, "gemini-2.5-flash", "streamGenerateContent", true, body, false)
	require.Nil(t, result)
	require.Len(t, upstream.requestBodies, 1)
	requireRegionBlockedFailover(t, c, err)
	require.False(t, writer.Body.Len() > 0, "nothing may be written before the handler switches accounts")
}
