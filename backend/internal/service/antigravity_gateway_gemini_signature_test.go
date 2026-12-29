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
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newAntigravityGeminiTestEnv(model string, body []byte, settings map[string]string, responses ...*http.Response) (*AntigravityGatewayService, *queuedHTTPUpstreamStub, *gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	if len(responses) == 0 {
		responses = []*http.Response{{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{}}}\n\n")),
		}}
	}
	upstream := &queuedHTTPUpstreamStub{responses: responses}
	svc := &AntigravityGatewayService{
		settingService: NewSettingService(&antigravitySettingRepoStub{values: settings}, &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}),
		tokenProvider:  &AntigravityTokenProvider{},
		httpUpstream:   upstream,
	}
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodPost, "/antigravity/v1beta/models/"+model+":streamGenerateContent", bytes.NewReader(body))
	return svc, upstream, c, writer
}

func testAntigravityOAuthAccount(id int64, mapping map[string]any) *Account {
	creds := map[string]any{
		"access_token": "token",
		"project_id":   "proj-test",
	}
	if mapping != nil {
		creds["model_mapping"] = mapping
	}
	return &Account{
		ID:          id,
		Name:        "agy-test",
		Platform:    PlatformAntigravity,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Concurrency: 1,
		Credentials: creds,
	}
}

func TestForwardGemini_ClaudePreservesSignaturesAndOrder(t *testing.T) {
	body := []byte(`{"contents":[
		{"role":"user","parts":[{"text":"check files"}]},
		{"role":"model","parts":[
			{"text":"inspecting readme","thought":true,"thoughtSignature":"sig-turn-1"},
			{"text":"I will read README.md"},
			{"functionCall":{"name":"read_file","args":{"path":"README.md"}}}
		]},
		{"role":"user","parts":[{"functionResponse":{"name":"read_file","response":{"ok":true}}}]},
		{"role":"model","parts":[
			{"text":"checking config","thought":true,"thoughtSignature":"sig-turn-2"},
			{"functionCall":{"id":"toolu_existing","name":"read_file","args":{"path":"config.yaml"}}}
		]},
		{"role":"user","parts":[{"functionResponse":{"id":"toolu_existing","name":"read_file","response":{"ok":true}}}]}
	]}`)

	svc, upstream, c, _ := newAntigravityGeminiTestEnv("my-opus-alias", body, nil)
	account := testAntigravityOAuthAccount(11, map[string]any{"my-opus-alias": "claude-opus-4-6-thinking"})

	_, err := svc.ForwardGemini(context.Background(), c, account, "my-opus-alias", "streamGenerateContent", true, body, false)
	require.NoError(t, err)
	require.Len(t, upstream.requestBodies, 1)
	require.NotContains(t, string(upstream.requestBodies[0]), antigravity.DummyThoughtSignature)

	var wrapped struct {
		Model   string          `json:"model"`
		Request json.RawMessage `json:"request"`
	}
	require.NoError(t, json.Unmarshal(upstream.requestBodies[0], &wrapped))
	require.Equal(t, "claude-opus-4-6-thinking", wrapped.Model)

	parts := geminiPartsOf(t, wrapped.Request)
	require.Len(t, parts, 5)
	require.Len(t, parts[1], 3)
	require.Equal(t, "sig-turn-1", parts[1][0]["thoughtSignature"])
	require.Equal(t, "I will read README.md", parts[1][1]["text"])
	require.Nil(t, parts[1][2]["thoughtSignature"])
	filledID := idOf(parts[1][2], "functionCall")
	require.NotEmpty(t, filledID)
	require.Equal(t, filledID, idOf(parts[2][0], "functionResponse"))

	require.Equal(t, "sig-turn-2", parts[3][0]["thoughtSignature"])
	require.Nil(t, parts[3][1]["thoughtSignature"])
	require.Equal(t, "toolu_existing", idOf(parts[3][1], "functionCall"))
	require.Equal(t, "toolu_existing", idOf(parts[4][0], "functionResponse"))
}

func TestForwardGemini_ClaudeSignature400NoRetry(t *testing.T) {
	body := []byte(`{"contents":[
		{"role":"user","parts":[{"text":"hi"}]},
		{"role":"model","parts":[
			{"text":"step 1","thought":true,"thoughtSignature":"sig-valid-5"},
			{"functionCall":{"id":"toolu_1","name":"read_file","args":{"path":"a.go"}}}
		]},
		{"role":"user","parts":[{"functionResponse":{"id":"toolu_1","name":"read_file","response":{"ok":true}}}]}
	]}`)

	errResp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req-1"}},
		Body:       io.NopCloser(strings.NewReader(`{"response":{"error":{"code":400,"message":"messages.7.content.0: Invalid 'signature' in 'thinking' block","status":"INVALID_ARGUMENT"}}}`)),
	}
	svc, upstream, c, writer := newAntigravityGeminiTestEnv("team-opus", body, nil, errResp)
	account := testAntigravityOAuthAccount(12, map[string]any{"team-opus": "claude-opus-4-6-thinking"})

	result, err := svc.ForwardGemini(context.Background(), c, account, "team-opus", "streamGenerateContent", true, body, false)
	require.Nil(t, result)
	require.Error(t, err)
	require.Len(t, upstream.requestBodies, 1)
	require.NotContains(t, string(upstream.requestBodies[0]), antigravity.DummyThoughtSignature)
	require.Equal(t, http.StatusBadRequest, writer.Code)
	require.Contains(t, writer.Body.String(), "messages.7.content.0")

	raw, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	events, ok := raw.([]*OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.Len(t, events, 1)
	require.Equal(t, "http_error", events[0].Kind)
}

func TestForwardGemini_GeminiMappedAliasKeepsDummySignature(t *testing.T) {
	body := []byte(`{"contents":[
		{"role":"user","parts":[{"text":"run tool"}]},
		{"role":"model","parts":[{"functionCall":{"name":"read_file","args":{"path":"README.md"}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"read_file","response":{"ok":true}}}]}
	]}`)

	svc, upstream, c, _ := newAntigravityGeminiTestEnv("claude-alias", body, nil)
	account := testAntigravityOAuthAccount(13, map[string]any{"claude-alias": "gemini-3.1-pro-high"})

	_, err := svc.ForwardGemini(context.Background(), c, account, "claude-alias", "streamGenerateContent", true, body, false)
	require.NoError(t, err)
	require.Len(t, upstream.requestBodies, 1)
	require.Contains(t, string(upstream.requestBodies[0]), antigravity.DummyThoughtSignature)
}

func TestForwardGemini_FallbackReevaluatesSignatures(t *testing.T) {
	body := []byte(`{"contents":[
		{"role":"user","parts":[{"text":"run tool"}]},
		{"role":"model","parts":[
			{"text":"plan","thought":true,"thoughtSignature":"real-sig"},
			{"functionCall":{"id":"toolu_1","name":"read_file","args":{"path":"a.go"}}}
		]},
		{"role":"user","parts":[{"functionResponse":{"id":"toolu_1","name":"read_file","response":{"ok":true}}}]}
	]}`)

	cases := []struct {
		name              string
		primary           string
		fallback          string
		wantPrimaryDummy  bool
		wantFallbackDummy bool
	}{
		{"gemini to claude", "gemini-3.1-pro-high", "claude-opus-4-6-thinking", true, false},
		{"claude to gemini", "claude-opus-4-6-thinking", "gemini-3.1-pro-high", false, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			notFound := &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":404,"message":"model not found"}}`)),
			}
			okResp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{}}}\n\n")),
			}
			settings := map[string]string{
				SettingKeyEnableModelFallback:      "true",
				SettingKeyFallbackModelAntigravity: tc.fallback,
			}
			svc, upstream, c, _ := newAntigravityGeminiTestEnv("alias", body, settings, notFound, okResp)
			account := testAntigravityOAuthAccount(15, map[string]any{"alias": tc.primary})

			_, err := svc.ForwardGemini(context.Background(), c, account, "alias", "streamGenerateContent", true, body, false)
			require.NoError(t, err)
			require.Len(t, upstream.requestBodies, 2)
			require.Equal(t, tc.wantPrimaryDummy, strings.Contains(string(upstream.requestBodies[0]), antigravity.DummyThoughtSignature))
			require.Equal(t, tc.wantFallbackDummy, strings.Contains(string(upstream.requestBodies[1]), antigravity.DummyThoughtSignature))
			require.Contains(t, string(upstream.requestBodies[1]), `"thoughtSignature":"real-sig"`)
		})
	}
}
