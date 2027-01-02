package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGatewayFilesRouteUsesDeepseek(t *testing.T) {
	tests := []struct {
		name               string
		platform           string
		anthropicFilesBeta bool
		videoBridgeEnabled bool
		want               bool
	}{
		{"deepseek without beta, bridge off", service.PlatformDeepseek, false, false, true},
		{"deepseek without beta, bridge on", service.PlatformDeepseek, false, true, true},
		{"deepseek with beta, bridge off", service.PlatformDeepseek, true, false, true},
		{"deepseek with beta, bridge on", service.PlatformDeepseek, true, true, true},
		{"composite without beta, bridge off", service.PlatformComposite, false, false, true},
		{"composite without beta, bridge on", service.PlatformComposite, false, true, false},
		{"composite with beta, bridge off", service.PlatformComposite, true, false, true},
		{"composite with beta, bridge on", service.PlatformComposite, true, true, true},
		{"openai without beta, bridge off", service.PlatformOpenAI, false, false, false},
		{"openai without beta, bridge on", service.PlatformOpenAI, false, true, false},
		{"openai with beta, bridge off", service.PlatformOpenAI, true, false, false},
		{"openai with beta, bridge on", service.PlatformOpenAI, true, true, false},
		{"other platform without beta, bridge off", service.PlatformAnthropic, false, false, false},
		{"other platform without beta, bridge on", service.PlatformAnthropic, false, true, false},
		{"other platform with beta, bridge off", service.PlatformAnthropic, true, false, false},
		{"other platform with beta, bridge on", service.PlatformAnthropic, true, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t,
				tt.want,
				gatewayFilesRouteUsesDeepseek(tt.platform, tt.anthropicFilesBeta, tt.videoBridgeEnabled),
			)
		})
	}
}

func TestGatewayFilesSharedRoutesRegisteredExactlyOnce(t *testing.T) {
	router := newGatewayRoutesTestRouter(service.PlatformComposite)

	var postFiles, deleteFile int
	for _, route := range router.Routes() {
		switch {
		case route.Method == http.MethodPost && route.Path == "/v1/files":
			postFiles++
		case route.Method == http.MethodDelete && route.Path == "/v1/files/:file_id":
			deleteFile++
		}
	}
	require.Equal(t, 1, postFiles, "POST /v1/files must be registered exactly once")
	require.Equal(t, 1, deleteFile, "DELETE /v1/files/:file_id must be registered exactly once")
}

func TestGatewayFilesDispatchRoutes(t *testing.T) {
	t.Run("non-deepseek platform bridge off returns upstream disabled error", func(t *testing.T) {
		h := newVideoRouteHarness(t, false, service.PlatformOpenAI, nil)
		w := httptest.NewRecorder()
		h.router.ServeHTTP(w, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))

		require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "Files API is not enabled")
		require.NotContains(t, w.Body.String(), "DeepSeek tools API")
	})

	t.Run("deepseek platform enters DeepSeek file management", func(t *testing.T) {
		h := newVideoRouteHarness(t, false, service.PlatformDeepseek, nil)
		w := httptest.NewRecorder()
		h.router.ServeHTTP(w, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))

		require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "No available DeepSeek accounts")
	})

	t.Run("composite with anthropic files beta enters DeepSeek file management", func(t *testing.T) {
		h := newVideoRouteHarness(t, false, service.PlatformComposite, nil)
		req := buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes())
		req.Header.Set("Anthropic-Beta", "Files-API-2025-04-14")
		w := httptest.NewRecorder()
		h.router.ServeHTTP(w, req)

		require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "No available DeepSeek accounts")
	})

	t.Run("composite without beta and bridge off enters DeepSeek file management", func(t *testing.T) {
		h := newVideoRouteHarness(t, false, service.PlatformComposite, nil)
		w := httptest.NewRecorder()
		h.router.ServeHTTP(w, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))

		require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "No available DeepSeek accounts")
	})

	t.Run("composite without beta and bridge on enters staged video upload", func(t *testing.T) {
		h := newVideoRouteHarness(t, true, service.PlatformComposite, nil)
		w := httptest.NewRecorder()
		h.router.ServeHTTP(w, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))

		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NotEmpty(t, gjson.GetBytes(w.Body.Bytes(), "id").String())
	})
}
