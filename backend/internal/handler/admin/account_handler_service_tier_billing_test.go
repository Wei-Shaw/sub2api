package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAccountAdminBoundariesRejectMalformedOpenAIIgnoreDefaultServiceTierDowngrade(t *testing.T) {
	const malformedExtra = `"extra":{"openai_ignore_default_service_tier_downgrade":"true"}`

	tests := []struct {
		name   string
		method string
		path   string
		body   string
		mount  func(*gin.Engine, *AccountHandler)
		setup  func(*stubAdminService)
		verify func(*testing.T, *stubAdminService)
	}{
		{
			name:   "create",
			method: http.MethodPost,
			path:   "/accounts",
			body:   `{"name":"account","platform":"openai","type":"apikey","credentials":{"api_key":"test"},` + malformedExtra + `}`,
			mount:  func(router *gin.Engine, handler *AccountHandler) { router.POST("/accounts", handler.Create) },
			verify: func(t *testing.T, stub *stubAdminService) {
				require.Empty(t, stub.createdAccounts)
			},
		},
		{
			name:   "update",
			method: http.MethodPut,
			path:   "/accounts/1",
			body:   `{` + malformedExtra + `}`,
			mount:  func(router *gin.Engine, handler *AccountHandler) { router.PUT("/accounts/:id", handler.Update) },
			setup: func(stub *stubAdminService) {
				stub.updateAccountErr = infraerrors.BadRequest("OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_INVALID", "invalid")
			},
			verify: func(t *testing.T, stub *stubAdminService) {
				require.NotNil(t, stub.lastUpdateAccountInput)
				require.Equal(t, "true", stub.lastUpdateAccountInput.Extra[service.OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])
			},
		},
		{
			name:   "bulk update",
			method: http.MethodPost,
			path:   "/accounts/bulk-update",
			body:   `{"account_ids":[1],` + malformedExtra + `}`,
			mount: func(router *gin.Engine, handler *AccountHandler) {
				router.POST("/accounts/bulk-update", handler.BulkUpdate)
			},
			setup: func(stub *stubAdminService) {
				stub.bulkUpdateAccountErr = infraerrors.BadRequest("OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_INVALID", "invalid")
			},
			verify: func(t *testing.T, stub *stubAdminService) {
				require.NotNil(t, stub.lastBulkUpdateAccountInput)
				require.Equal(t, "true", stub.lastBulkUpdateAccountInput.Extra[service.OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])
			},
		},
		{
			name:   "batch create",
			method: http.MethodPost,
			path:   "/accounts/batch",
			body:   `{"accounts":[{"name":"account","platform":"openai","type":"apikey","credentials":{"api_key":"test"},` + malformedExtra + `}]}`,
			mount:  func(router *gin.Engine, handler *AccountHandler) { router.POST("/accounts/batch", handler.BatchCreate) },
			verify: func(t *testing.T, stub *stubAdminService) {
				require.Empty(t, stub.createdAccounts)
			},
		},
		{
			name:   "Codex session import",
			method: http.MethodPost,
			path:   "/accounts/import-codex-session",
			body:   `{"content":"token",` + malformedExtra + `}`,
			mount: func(router *gin.Engine, handler *AccountHandler) {
				router.POST("/accounts/import-codex-session", handler.ImportCodexSession)
			},
			verify: func(t *testing.T, stub *stubAdminService) {
				require.Empty(t, stub.createdAccounts)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			stub := newStubAdminService()
			if tt.setup != nil {
				tt.setup(stub)
			}
			handler := NewAccountHandler(stub, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			router := gin.New()
			tt.mount(router, handler)
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(tt.method, tt.path, bytes.NewBufferString(tt.body))
			request.Header.Set("Content-Type", "application/json")

			router.ServeHTTP(recorder, request)

			require.Equal(t, http.StatusBadRequest, recorder.Code)
			var responseBody struct {
				Reason string `json:"reason"`
			}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &responseBody))
			require.Equal(t, "OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_INVALID", responseBody.Reason)
			if tt.verify != nil {
				tt.verify(t, stub)
			}
		})
	}
}

func TestApplyOAuthCredentialsRejectsOpenAIIgnoreDefaultServiceTierDowngradeBeforeMutation(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantReason string
	}{
		{
			name:       "malformed value",
			body:       `{"type":"oauth","credentials":{"access_token":"new-token"},"extra":{"openai_ignore_default_service_tier_downgrade":"true","email":"user@example.com"}}`,
			wantReason: "OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_INVALID",
		},
		{
			name:       "boolean true on openai oauth",
			body:       `{"type":"oauth","credentials":{"access_token":"new-token"},"extra":{"openai_ignore_default_service_tier_downgrade":true,"email":"user@example.com"}}`,
			wantReason: "OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_ACCOUNT_INVALID",
		},
		{
			name:       "boolean false on openai oauth",
			body:       `{"type":"oauth","credentials":{"access_token":"new-token"},"extra":{"openai_ignore_default_service_tier_downgrade":false,"email":"user@example.com"}}`,
			wantReason: "OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_ACCOUNT_INVALID",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			stub := newStubAdminService()
			stub.getAccountResult = &service.Account{
				ID:       1,
				Platform: service.PlatformOpenAI,
				Type:     service.AccountTypeOAuth,
			}
			handler := NewAccountHandler(stub, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			router := gin.New()
			router.POST("/accounts/:id/apply-oauth-credentials", handler.ApplyOAuthCredentials)
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/accounts/1/apply-oauth-credentials", bytes.NewBufferString(tt.body))
			request.Header.Set("Content-Type", "application/json")

			router.ServeHTTP(recorder, request)

			require.Equal(t, http.StatusBadRequest, recorder.Code)
			var responseBody struct {
				Reason string `json:"reason"`
			}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &responseBody))
			require.Equal(t, tt.wantReason, responseBody.Reason)
			require.Zero(t, stub.updateAccountCalls)
			require.Zero(t, stub.updateAccountExtraCalls)
		})
	}
}

func TestOpenAIOAuthCodexPATBoundaryRejectsMalformedOpenAIIgnoreDefaultServiceTierDowngradeBeforeTokenValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewOpenAIOAuthHandler(nil, newStubAdminService(), nil, nil)
	router := gin.New()
	router.Use(gin.Recovery())
	router.POST("/openai/create-from-codex-pat", handler.CreateAccountFromCodexPAT)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/openai/create-from-codex-pat", bytes.NewBufferString(
		`{"access_token":"token","extra":{"openai_ignore_default_service_tier_downgrade":1}}`,
	))
	request.Header.Set("Content-Type", "application/json")

	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
	var responseBody struct {
		Reason string `json:"reason"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &responseBody))
	require.Equal(t, "OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_INVALID", responseBody.Reason)
}

func TestAccountCreateBoundaryAcceptsValidOpenAIIgnoreDefaultServiceTierDowngradeAndIgnoresOtherPlatforms(t *testing.T) {
	t.Run("openai apikey valid boolean succeeds", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		stub := newStubAdminService()
		handler := NewAccountHandler(stub, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		router := gin.New()
		router.POST("/accounts", handler.Create)
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/accounts", bytes.NewBufferString(
			`{"name":"codex-relay","platform":"openai","type":"apikey","credentials":{"api_key":"test","base_url":"http://127.0.0.1:8080"},"extra":{"openai_ignore_default_service_tier_downgrade":true}}`,
		))
		request.Header.Set("Content-Type", "application/json")

		router.ServeHTTP(recorder, request)

		require.Equal(t, http.StatusOK, recorder.Code)
		require.Len(t, stub.createdAccounts, 1)
		require.Equal(t, true, stub.createdAccounts[0].Extra[service.OpenAIIgnoreDefaultServiceTierDowngradeExtraKey])
	})

	t.Run("non-openai platform is unaffected", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		handler := NewAccountHandler(newStubAdminService(), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		router := gin.New()
		router.POST("/accounts", handler.Create)
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/accounts", bytes.NewBufferString(
			`{"name":"account","platform":"anthropic","type":"apikey","credentials":{"api_key":"test"},"extra":{"openai_ignore_default_service_tier_downgrade":"custom"}}`,
		))
		request.Header.Set("Content-Type", "application/json")

		router.ServeHTTP(recorder, request)

		require.Equal(t, http.StatusOK, recorder.Code)
	})
}
