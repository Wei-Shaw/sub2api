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

func setupModelFingerprintRouter(attachService bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := &AccountHandler{}
	if attachService {
		handler.SetOpenAIModelFingerprintService(service.NewOpenAIModelFingerprintService(nil, nil))
	}
	router.GET("/admin/accounts/:id/model-fingerprint", handler.GetModelFingerprint)
	router.POST("/admin/accounts/:id/model-fingerprint/probe", handler.ProbeModelFingerprint)
	router.POST("/admin/accounts/model-fingerprint/batch", handler.ProbeModelFingerprintBatch)
	router.DELETE("/admin/accounts/:id/model-fingerprint/isolation", handler.ClearModelFingerprintIsolation)
	return router
}

func TestAccountHandlerModelFingerprint_RejectsInvalidID(t *testing.T) {
	router := setupModelFingerprintRouter(true)
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/admin/accounts/not-an-id/model-fingerprint"},
		{http.MethodPost, "/admin/accounts/0/model-fingerprint/probe"},
		{http.MethodDelete, "/admin/accounts/-1/model-fingerprint/isolation"},
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, http.StatusBadRequest, recorder.Code, "%s %s", tc.method, tc.path)
	}
}

func TestAccountHandlerModelFingerprint_BatchValidation(t *testing.T) {
	router := setupModelFingerprintRouter(true)
	for _, body := range []string{
		`{}`,
		`{"account_ids":[]}`,
		`{"account_ids":[0]}`,
		`{"account_ids":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,21]}`,
	} {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/accounts/model-fingerprint/batch", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, req)
		require.Equal(t, http.StatusBadRequest, recorder.Code, "body=%s", body)
	}
}

func TestAccountHandlerModelFingerprint_UnavailableServiceReturns503(t *testing.T) {
	router := setupModelFingerprintRouter(false)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/admin/accounts/68/model-fingerprint", nil))
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
}
