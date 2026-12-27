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
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func geminiPartsOf(t *testing.T, body []byte) [][]map[string]any {
	t.Helper()
	var payload struct {
		Contents []struct {
			Parts []map[string]any `json:"parts"`
		} `json:"contents"`
	}
	require.NoError(t, json.Unmarshal(body, &payload))
	out := make([][]map[string]any, 0, len(payload.Contents))
	for _, c := range payload.Contents {
		out = append(out, c.Parts)
	}
	return out
}

func idOf(part map[string]any, key string) string {
	m, _ := part[key].(map[string]any)
	id, _ := m["id"].(string)
	return id
}

func TestEnsureGeminiFunctionCallIDs_FillsAndPairsMissingIDs(t *testing.T) {
	body := []byte(`{"contents":[
		{"role":"user","parts":[{"text":"list files twice"}]},
		{"role":"model","parts":[
			{"functionCall":{"name":"run_command","args":{"cmd":"ls"}},"thoughtSignature":"sig"},
			{"functionCall":{"name":"run_command","args":{"cmd":"pwd"}}},
			{"functionCall":{"name":"read_file","args":{"path":"a"}}}
		]},
		{"role":"user","parts":[
			{"functionResponse":{"name":"read_file","response":{"ok":true}}},
			{"functionResponse":{"name":"run_command","response":{"out":"a b"}}},
			{"functionResponse":{"name":"run_command","response":{"out":"/tmp"}}}
		]}
	]}`)

	parts := geminiPartsOf(t, ensureGeminiFunctionCallIDs(body))

	call1, call2, call3 := idOf(parts[1][0], "functionCall"), idOf(parts[1][1], "functionCall"), idOf(parts[1][2], "functionCall")
	require.NotEmpty(t, call1)
	require.NotEmpty(t, call2)
	require.NotEmpty(t, call3)
	require.NotEqual(t, call1, call2)
	require.Equal(t, "sig", parts[1][0]["thoughtSignature"])

	require.Equal(t, call3, idOf(parts[2][0], "functionResponse"))
	require.Equal(t, call1, idOf(parts[2][1], "functionResponse"))
	require.Equal(t, call2, idOf(parts[2][2], "functionResponse"))
}

func TestEnsureGeminiFunctionCallIDs_KeepsExistingIDsAndIsStable(t *testing.T) {
	body := []byte(`{"contents":[
		{"role":"model","parts":[{"functionCall":{"id":"toolu_1","name":"run_command","args":{}}}]},
		{"role":"user","parts":[{"functionResponse":{"id":"toolu_1","name":"run_command","response":{}}}]},
		{"role":"model","parts":[{"functionCall":{"name":"run_command","args":{}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"run_command","response":{}}}]}
	]}`)

	first := ensureGeminiFunctionCallIDs(body)
	parts := geminiPartsOf(t, first)
	require.Equal(t, "toolu_1", idOf(parts[0][0], "functionCall"))
	require.Equal(t, "toolu_1", idOf(parts[1][0], "functionResponse"))
	require.NotEmpty(t, idOf(parts[2][0], "functionCall"))
	require.Equal(t, idOf(parts[2][0], "functionCall"), idOf(parts[3][0], "functionResponse"))

	// Same history must produce the same ids on every turn (prompt caching).
	require.Equal(t, string(first), string(ensureGeminiFunctionCallIDs(body)))
}

func TestEnsureGeminiFunctionCallIDs_NoFunctionCallUnchanged(t *testing.T) {
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	require.Equal(t, string(body), string(ensureGeminiFunctionCallIDs(body)))
}

func TestAntigravityGatewayService_ForwardGemini_FillsMissingFunctionCallIDs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"contents":[
		{"role":"user","parts":[{"text":"run ls"}]},
		{"role":"model","parts":[{"functionCall":{"name":"run_command","args":{"cmd":"ls"}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"run_command","response":{"out":"a b"}}}]}
	]}`)
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodPost, "/antigravity/v1beta/models/claude-sonnet-4-6:streamGenerateContent", bytes.NewReader(body))

	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{}}}\n\n")),
	}}}
	svc := &AntigravityGatewayService{
		settingService: NewSettingService(&antigravitySettingRepoStub{}, &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}),
		tokenProvider:  &AntigravityTokenProvider{},
		httpUpstream:   upstream,
	}
	account := &Account{
		ID: 104, Name: "agy-claude", Platform: PlatformAntigravity, Type: AccountTypeOAuth, Status: StatusActive, Concurrency: 1,
		Credentials: map[string]any{"access_token": "token", "project_id": "project-104", "model_mapping": map[string]any{"claude-sonnet-4-6": "claude-sonnet-4-6"}},
	}

	_, err := svc.ForwardGemini(context.Background(), c, account, "claude-sonnet-4-6", "streamGenerateContent", true, body, false)
	require.NoError(t, err)
	require.Len(t, upstream.requestBodies, 1)

	var wrapped struct {
		Request json.RawMessage `json:"request"`
	}
	require.NoError(t, json.Unmarshal(upstream.requestBodies[0], &wrapped))
	parts := geminiPartsOf(t, wrapped.Request)
	callID := idOf(parts[1][0], "functionCall")
	require.NotEmpty(t, callID, "tool_use.id is required by the Claude upstream")
	require.Equal(t, callID, idOf(parts[2][0], "functionResponse"))
}
