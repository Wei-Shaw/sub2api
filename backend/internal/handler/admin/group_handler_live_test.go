//go:build unit

package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGroupHandlerLiveCapabilityRejectsInvalidRemoteWithoutFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewGroupHandlerWithConfig(nil, nil, nil, &config.Config{
		Gateway: config.GatewayConfig{LiveAttestation: config.GatewayLiveAttestationConfig{
			RemoteURL: "http://signer.example.test",
		}},
	})
	router := gin.New()
	router.GET("/groups/live-capability", h.GetLiveCapability)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/groups/live-capability", nil))

	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), `"supported":false`)
	require.Contains(t, response.Body.String(), "gateway.live_attestation")
}
