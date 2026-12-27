//go:build unit

package admin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestApplyOAuthCredentials_AnthropicDirectSetupTokenClearsOldRefreshToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := newStubAdminService()
	stub.getAccountResult = &service.Account{
		ID:       7,
		Platform: service.PlatformAnthropic,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":              "old-oauth-access",
			"refresh_token":             "old-oauth-refresh",
			"expires_in":                "28800",
			"expires_at":                "1000",
			"scope":                     "org:create_api_key user:profile user:inference",
			"token_type":                "Bearer",
			"model_mapping":             map[string]any{"claude-sonnet": "claude-sonnet-4"},
			"intercept_warmup_requests": true,
		},
	}

	handler := NewAccountHandler(stub, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router := gin.New()
	router.POST("/accounts/:id/apply-oauth-credentials", handler.ApplyOAuthCredentials)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(
		http.MethodPost,
		"/accounts/7/apply-oauth-credentials",
		bytes.NewBufferString(`{"type":"setup-token","credentials":{"access_token":"sk-ant-oat01-direct-reauth"}}`),
	)
	request.Header.Set("Content-Type", "application/json")

	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, 1, stub.updateAccountCalls)
	require.Equal(t, service.AccountTypeSetupToken, stub.lastUpdateAccountInput.Type)
	require.Equal(t, map[string]any{
		"access_token":              "sk-ant-oat01-direct-reauth",
		"refresh_token":             "",
		"model_mapping":             map[string]any{"claude-sonnet": "claude-sonnet-4"},
		"intercept_warmup_requests": true,
	}, stub.lastUpdateAccountInput.Credentials)
}
