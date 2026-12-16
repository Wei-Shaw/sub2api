package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestNormalizeOpenAIWSCodexStringInput(t *testing.T) {
	t.Run("non-empty string becomes a single user message", func(t *testing.T) {
		in := []byte(`{"type":"response.create","model":"gpt-5.6-terra","input":"Say OK.","generate":false}`)
		out, changed, err := normalizeOpenAIWSCodexStringInput(in)
		require.NoError(t, err)
		require.True(t, changed)
		input := gjson.GetBytes(out, "input")
		require.True(t, input.IsArray())
		require.Len(t, input.Array(), 1)
		require.Equal(t, "message", input.Get("0.type").String())
		require.Equal(t, "user", input.Get("0.role").String())
		require.Equal(t, "Say OK.", input.Get("0.content").String())
		// 其他字段原样保留
		require.Equal(t, "gpt-5.6-terra", gjson.GetBytes(out, "model").String())
		require.False(t, gjson.GetBytes(out, "generate").Bool())
		require.True(t, gjson.GetBytes(out, "generate").Exists())
	})

	t.Run("blank string becomes empty list", func(t *testing.T) {
		out, changed, err := normalizeOpenAIWSCodexStringInput([]byte(`{"type":"response.create","input":"  "}`))
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, "[]", gjson.GetBytes(out, "input").Raw)
	})

	t.Run("special characters survive", func(t *testing.T) {
		out, changed, err := normalizeOpenAIWSCodexStringInput([]byte(`{"input":"引号\"与\\反斜杠\n换行"}`))
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, "引号\"与\\反斜杠\n换行", gjson.GetBytes(out, "input.0.content").String())
	})

	t.Run("list input untouched", func(t *testing.T) {
		in := []byte(`{"input":[{"type":"message","role":"user","content":"hi"}]}`)
		out, changed, err := normalizeOpenAIWSCodexStringInput(in)
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, string(in), string(out))
	})

	t.Run("missing input untouched", func(t *testing.T) {
		in := []byte(`{"type":"response.create","previous_response_id":"resp_1"}`)
		out, changed, err := normalizeOpenAIWSCodexStringInput(in)
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, string(in), string(out))
	})
}

// 与 HTTP 路径 applyCodexOAuthTransform 的转换结果保持一致，避免两条传输的上游请求分叉。
func TestNormalizeOpenAIWSCodexStringInputMatchesHTTPTransform(t *testing.T) {
	for _, text := range []string{"Say OK.", "   ", "多行\n输入"} {
		reqBody := map[string]any{"model": "gpt-5.6-terra", "input": text}
		applyCodexOAuthTransform(reqBody, false, false)
		httpInput, ok := reqBody["input"].([]any)
		require.True(t, ok)

		out, _, err := normalizeOpenAIWSCodexStringInput([]byte(`{"model":"gpt-5.6-terra","input":` + wsTestJSONString(t, text) + `}`))
		require.NoError(t, err)
		wsInput := gjson.GetBytes(out, "input").Array()
		require.Len(t, wsInput, len(httpInput))
		for i, item := range httpInput {
			m, ok := item.(map[string]any)
			require.True(t, ok)
			require.Equal(t, m["type"], wsInput[i].Get("type").String())
			require.Equal(t, m["role"], wsInput[i].Get("role").String())
			require.Equal(t, m["content"], wsInput[i].Get("content").String())
		}
	}
}

func wsTestJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	require.NoError(t, err)
	return string(b)
}

// 生产复现：Magpie 等客户端的首个 WS 预热帧带字符串 input，OAuth 号直连 codex 后端时
// 被以 "Input must be a list" 拒绝。这里走真实 ingress 管线，断言上游收到的是列表。
func TestWSIngress_OAuthStringInputConvertedBeforeUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	captureConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_ws_str_1","model":"gpt-5.6-terra","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: captureConn})

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     &httpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}
	account := &Account{
		ID:          902,
		Name:        "openai-ws-oauth-string-input",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "oauth-token-1"},
		Extra:       map[string]any{"openai_oauth_responses_websockets_v2_enabled": true},
	}
	require.True(t, account.UsesOpenAICodexProtocol())

	serverErrCh := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			serverErrCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		rec := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(rec)
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		req.Header.Set("User-Agent", "unit-test-agent/1.0")
		ginCtx.Request = req
		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		_, firstMessage, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			serverErrCh <- readErr
			return
		}
		serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, nil)
	}))
	defer wsServer.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText,
		[]byte(`{"type":"response.create","model":"gpt-5.6-terra","stream":true,"store":false,"generate":false,"input":"warmup"}`)))
	cancelWrite()

	readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
	_, event, readErr := clientConn.Read(readCtx)
	cancelRead()
	require.NoError(t, readErr)
	require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())
	require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))

	select {
	case serverErr := <-serverErrCh:
		require.NoError(t, serverErr)
	case <-time.After(5 * time.Second):
		t.Fatal("等待 ingress websocket 结束超时")
	}

	require.Len(t, captureConn.writes, 1)
	requireCodexDeveloperInstructions(t, []byte(requestToJSONString(captureConn.writes[0])), 0, defaultCodexSynthInstructions("gpt-5.6-terra"))
	input, ok := captureConn.writes[0]["input"].([]any)
	require.True(t, ok, "上游收到的 input 必须是列表, got %T", captureConn.writes[0]["input"])
	require.Len(t, input, 2)
	msg, ok := input[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "message", msg["type"])
	require.Equal(t, "user", msg["role"])
	require.Equal(t, "warmup", msg["content"])
}
