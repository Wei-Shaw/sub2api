//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateMonitorEndpoint_BasePath(t *testing.T) {
	for _, endpoint := range []string{
		"http://8.8.8.8/anthropic",
		"http://8.8.8.8/anthropic/v1",
		"https://8.8.8.8",
		"https://8.8.8.8/anthropic",
		"https://8.8.8.8/anthropic/",
		"https://8.8.8.8/anthropic/v1",
		"https://8.8.8.8/tenant%2Fone/anthropic",
	} {
		t.Run(endpoint, func(t *testing.T) {
			require.NoError(t, validateEndpoint(endpoint))
		})
	}

	for _, tc := range []struct {
		endpoint string
		want     error
	}{
		{"ftp://8.8.8.8/anthropic", ErrChannelMonitorEndpointScheme},
		{"http://127.0.0.1/anthropic", ErrChannelMonitorEndpointPrivate},
		{"http://10.0.0.1/anthropic", ErrChannelMonitorEndpointPrivate},
		{"http://169.254.169.254/anthropic", ErrChannelMonitorEndpointPrivate},
		{"http://[::1]/anthropic", ErrChannelMonitorEndpointPrivate},
		{"http://[fd00::1]/anthropic", ErrChannelMonitorEndpointPrivate},
		{"http://8.8.8.8/anthropic?key=secret", ErrChannelMonitorEndpointPath},
		{"http://8.8.8.8/anthropic#fragment", ErrChannelMonitorEndpointPath},
		{"https://8.8.8.8/anthropic?key=secret", ErrChannelMonitorEndpointPath},
		{"https://8.8.8.8/anthropic#fragment", ErrChannelMonitorEndpointPath},
		{"https://127.0.0.1/anthropic", ErrChannelMonitorEndpointPrivate},
		{"https://10.0.0.1/anthropic", ErrChannelMonitorEndpointPrivate},
		{"https://169.254.169.254/anthropic", ErrChannelMonitorEndpointPrivate},
		{"https://[::1]/anthropic", ErrChannelMonitorEndpointPrivate},
		{"https://[fd00::1]/anthropic", ErrChannelMonitorEndpointPrivate},
		{"https:///anthropic", ErrChannelMonitorInvalidEndpoint},
	} {
		t.Run(tc.endpoint, func(t *testing.T) {
			require.ErrorIs(t, validateEndpoint(tc.endpoint), tc.want)
		})
	}
}

func TestJoinMonitorURL_DoesNotMatchHostOrEncodedSlash(t *testing.T) {
	require.Equal(t, "https://v1/v1/messages", joinURL("https://v1", "/v1/messages"))
	require.Equal(t, "https://relay.example/tenant%2Fv1/v1/messages",
		joinURL("https://relay.example/tenant%2Fv1", "/v1/messages"))
}

func TestJoinMonitorURL_VersionSuffixBase(t *testing.T) {
	// base 以版本段结尾（如火山方舟 /api/v3）：只追加去 /v1 前缀的相对路径。
	require.Equal(t, "https://ark.example/api/v3/chat/completions",
		joinURL("https://ark.example/api/v3", "/v1/chat/completions"))
	require.Equal(t, "https://ark.example/api/v3/responses",
		joinURL("https://ark.example/api/v3", "/v1/responses"))
	require.Equal(t, "https://ark.example/api/v3beta/chat/completions",
		joinURL("https://ark.example/api/v3beta", "/v1/chat/completions"))
	// 非 /v1 前缀的路径保持原样拼接。
	require.Equal(t, "https://open.bigmodel.cn/api/paas/v4/chat/completions",
		joinURL("https://open.bigmodel.cn/api/paas/v4", "/chat/completions"))
	// 版本后缀去重 / trailing slash / 无版本段行为不变。
	require.Equal(t, "https://api.openai.com/v1/chat/completions",
		joinURL("https://api.openai.com/v1", "/v1/chat/completions"))
	require.Equal(t, "https://ark.example/api/v3/chat/completions",
		joinURL("https://ark.example/api/v3/", "/v1/chat/completions"))
	require.Equal(t, "https://api.deepseek.com/v1/chat/completions",
		joinURL("https://api.deepseek.com", "/v1/chat/completions"))
}

func TestNormalizeMonitorEndpoint_PreservesBasePath(t *testing.T) {
	require.Equal(t, "https://api.deepseek.com/anthropic",
		normalizeEndpoint("  https://api.deepseek.com/anthropic/  "))
	require.Equal(t, "https://relay.example/tenant%2Fone/anthropic/v1",
		normalizeEndpoint("https://relay.example/tenant%2Fone/anthropic/v1/"))
}

func TestCallProvider_BasePath(t *testing.T) {
	swapMonitorHTTPClient(t)
	requests := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.RequestURI
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(server.Close)

	for _, tc := range []struct {
		name     string
		provider string
		apiMode  string
		basePath string
		wantPath string
	}{
		{"anthropic origin", MonitorProviderAnthropic, "", "", "/v1/messages"},
		{"anthropic prefix", MonitorProviderAnthropic, "", "/anthropic", "/anthropic/v1/messages"},
		{"anthropic trailing slash", MonitorProviderAnthropic, "", "/anthropic/", "/anthropic/v1/messages"},
		{"anthropic version", MonitorProviderAnthropic, "", "/anthropic/v1", "/anthropic/v1/messages"},
		{"version lookalike", MonitorProviderAnthropic, "", "/anthropic/v10", "/anthropic/v10/v1/messages"},
		{"encoded prefix", MonitorProviderAnthropic, "", "/tenant%2Fone/anthropic", "/tenant%2Fone/anthropic/v1/messages"},
		{"openai chat version", MonitorProviderOpenAI, "", "/relay/v1/", "/relay/v1/chat/completions"},
		{"openai responses version", MonitorProviderOpenAI, MonitorAPIModeResponses, "/relay/v1", "/relay/v1/responses"},
		{"gemini version", MonitorProviderGemini, "", "/relay/v1beta", "/relay/v1beta/models/test-model:generateContent"},
		{"zhipu version", MonitorProviderZhipu, "", "/api/paas/v4", "/api/paas/v4/chat/completions"},
		{"zhipu coding plan", MonitorProviderZhipu, "", "/api/coding/paas/v4", "/api/coding/paas/v4/chat/completions"},
		{"zhipu relay origin", MonitorProviderZhipu, "", "", "/v1/chat/completions"},
		{"zhipu relay version", MonitorProviderZhipu, "", "/relay/v1", "/relay/v1/chat/completions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, status, err := callProvider(context.Background(), tc.provider,
				server.URL+tc.basePath, "test-key", "test-model", "hello", &CheckOptions{APIMode: tc.apiMode})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, status)
			require.Equal(t, tc.wantPath, <-requests)
		})
	}
}

func TestMonitorRequestPath_Zhipu(t *testing.T) {
	adapter := providerAdapters[MonitorProviderZhipu]
	for endpoint, want := range map[string]string{
		"https://open.bigmodel.cn":                    providerZhipuPath,
		"https://api.z.ai":                            providerZhipuPath,
		"https://open.bigmodel.cn/api/coding/paas/v4": "/chat/completions",
		"https://birdapi.up.railway.app":              providerOpenAIPath,
		"https://notbigmodel.cn":                      providerOpenAIPath,
		"https://relay.example.com/v1":                providerOpenAIPath,
	} {
		require.Equal(t, want, monitorRequestPath(MonitorProviderZhipu, endpoint, adapter, "glm-5.3-flash"), endpoint)
	}
	require.Equal(t, providerOpenAIPath,
		monitorRequestPath(MonitorProviderDeepseek, "https://birdapi.up.railway.app", providerAdapters[MonitorProviderDeepseek], "m"))
}
