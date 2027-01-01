//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestBuildUpstreamRequestThinkingTokenCountBeta(t *testing.T) {
	const tokenCount = "thinking-token-count-2026-05-13"
	for _, tc := range []struct {
		name, header string
		drop         map[string]struct{}
		want         int
	}{
		{"requested", tokenCount, nil, 1},
		{"duplicate", tokenCount + ", " + tokenCount, nil, 1},
		{"not requested", "", nil, 0},
		{"similar name", tokenCount + "-other", nil, 0},
		{"dropped by policy", tokenCount, map[string]struct{}{tokenCount: {}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			c.Request.Header.Set("anthropic-beta", tc.header+",unrelated-beta")
			if tc.drop != nil {
				c.Set(betaPolicyFilterSetKey, tc.drop)
			}
			account := &Account{ID: 702, Platform: PlatformAnthropic, Type: AccountTypeOAuth,
				Credentials: map[string]any{"access_token": "test-token"}, Status: StatusActive, Schedulable: true}
			body := []byte(`{"model":"claude-opus-5-6","max_tokens":1024,"stream":true,"thinking":{"type":"adaptive","display":"summarized"},"messages":[{"role":"user","content":"hi"}]}`)
			svc := &GatewayService{cfg: &config.Config{}}
			req, _, err := svc.buildUpstreamRequest(context.Background(), c, account, body,
				"test-token", "oauth", "claude-opus-5-6", true, true)
			require.NoError(t, err)
			header := getHeaderRaw(req.Header, "anthropic-beta")
			require.Equal(t, tc.want, strings.Count(header, tokenCount))
			require.False(t, containsBetaToken(header, "unrelated-beta"))
			require.True(t, containsBetaToken(header, "oauth-2025-04-20"))
		})
	}
}
