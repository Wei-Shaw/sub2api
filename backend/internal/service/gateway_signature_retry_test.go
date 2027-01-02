package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGatewayService_Forward_SignatureRetryPreservesTools(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sigErr := []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"Invalid signature in thinking block before tool_use"}}`)
	upstream := &queuedHTTPUpstreamStub{
		responses: []*http.Response{
			{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req-1"}},
				Body:       io.NopCloser(bytes.NewReader(sigErr)),
			},
			{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req-2"}},
				Body:       io.NopCloser(bytes.NewReader(sigErr)),
			},
		},
	}

	cfg := &config.Config{
		Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize},
	}
	svc := &GatewayService{
		cfg:                  cfg,
		responseHeaderFilter: compileResponseHeaderFilter(cfg),
		httpUpstream:         upstream,
		settingService:       NewSettingService(&gatewayTTLSettingRepo{}, cfg),
		rateLimitService:     &RateLimitService{},
		deferredService:      &DeferredService{},
	}

	body := []byte(`{
		"model":"claude-sonnet-4-5",
		"stream":false,
		"max_tokens":1024,
		"thinking":{"type":"enabled","budget_tokens":1024},
		"messages":[
			{"role":"user","content":"list files"},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"plan","signature":"sig_bad"},
				{"type":"tool_use","id":"toolu_1","name":"Bash","signature":"sig_tool_bad","input":{"command":"ls"}}
			]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}
			]}
		]
	}`)
	parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
	require.NoError(t, err)

	account := &Account{
		ID:          502,
		Name:        "anthropic-oauth-sig-tools",
		Platform:    PlatformAnthropic,
		Type:        AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "oauth-token"},
		Status:      StatusActive,
		Schedulable: true,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))

	_, err = svc.Forward(context.Background(), c, account, parsed)
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Len(t, upstream.requestBodies, 2)

	require.Contains(t, string(upstream.requestBodies[0]), `"sig_tool_bad"`)

	retrySent := string(upstream.requestBodies[1])
	require.NotContains(t, retrySent, `"type":"thinking"`)
	require.Contains(t, retrySent, `"type":"tool_use"`)
	require.Contains(t, retrySent, `"type":"tool_result"`)
	require.NotContains(t, retrySent, "(tool_use)")
	require.NotContains(t, retrySent, "(tool_result)")
	require.NotContains(t, retrySent, `"sig_tool_bad"`)
}
