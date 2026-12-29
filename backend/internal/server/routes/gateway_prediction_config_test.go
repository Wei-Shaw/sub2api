package routes

import (
	"github.com/Wei-Shaw/sub2api/internal/handler"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestPredictionConfigRoutes(t *testing.T) {
	router, _, key := newKeyBillingRouteTestRouter(config.RunModeStandard, nil)
	other := newGatewayRoutesTestRouter(service.PlatformAnthropic)
	for _, prefix := range []string{"", "/v1", "/backend-api"} {
		path := prefix + "/wham/predictions/config"
		for _, tc := range []struct {
			token  string
			status int
		}{{"", 401}, {"invalid", 401}, {key, 503}} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, tc.status, w.Code, "%s %s", path, w.Body)
		}
		w := httptest.NewRecorder()
		other.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		require.Equal(t, 403, w.Code)
	}
}

type predictionRoutesUpstream struct{ service.HTTPUpstream }

const upstreamPredictionJSON = `{ "prompt": "original", "prompt_version": "5.3", "unknown": [42] }`

func (predictionRoutesUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(upstreamPredictionJSON))}, nil
}

func TestPredictionConfigRoutesPassthrough(t *testing.T) {
	repo := &pinnedModelsRoutesRepository{account: service.Account{
		ID: 7, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true,
		Credentials: map[string]any{"access_token": "test-token"},
	}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	s := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, cfg,
		nil, nil, nil, nil, nil, predictionRoutesUpstream{}, nil, nil, nil, nil, nil, nil, nil, nil)
	h := &handler.Handlers{Gateway: &handler.GatewayHandler{}, OpenAIGateway: handler.NewOpenAIGatewayHandler(s, nil, nil, nil, nil, nil, nil, nil, cfg), AsyncImage: handler.NewAsyncImageHandler(nil, nil)}
	group := &service.Group{ID: 1, Platform: service.PlatformOpenAI}
	router := gin.New()
	RegisterGatewayRoutes(router, h, servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
		c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{GroupID: &group.ID, Group: group})
		c.Next()
	}), nil, nil, nil, nil, nil, cfg)
	for _, prefix := range []string{"", "/backend-api", "/v1"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", prefix+"/wham/predictions/config", nil))
		require.Equal(t, 200, w.Code)
		require.Equal(t, "application/json", w.Header().Get("Content-Type"))
		require.Equal(t, upstreamPredictionJSON, w.Body.String())
	}
}
