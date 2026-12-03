package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	safetyReviewFailedFrame = `{"type":"response.failed","sequence_number":3,"response":{"id":"resp_sr","status":"failed","error":{"type":"invalid_request_error","code":"workspace_suspended","message":"blocked","misalignment":{"detailed_explanation":"another user's private project summary"}}}}`
	safetyReviewErrorFrame  = `{"type":"error","error":{"type":"invalid_request_error","code":"workspace_suspended","message":"blocked","misalignment":{"detailed_explanation":"another user's private project summary"}}}`
	cleanFailedFrame        = `{"type":"response.failed","response":{"id":"resp_clean","created_at":1700000000,"status":"failed","error":{"code":"workspace_suspended","message":"blocked"}}}`
	creditErrorFrame        = `{"type":"error","code":"credit_balance_exhausted","error":"private billing message","billing_url":"private billing URL"}`
	creditFailedFrame       = `{"type":"response.failed","sequence_number":4,"billing_url":"private billing URL","response":{"id":"resp_key","model":"gpt-5.1","created_at":42,"usage":{"total_tokens":9,"server_side_tool_usage_details":{"private":"billing"}},"error":{"code":"credit_balance_exhausted","message":"private billing message","extra":"private"}}}`
)

func requireSafetyReviewStripped(t *testing.T, frame []byte) {
	t.Helper()
	require.NotContains(t, string(frame), "misalignment\"", string(frame))
	require.NotContains(t, string(frame), "private project summary")
	errPath := "error"
	if gjson.GetBytes(frame, "type").String() == "response.failed" {
		errPath = "response.error"
	}
	require.Equal(t, "workspace_suspended", gjson.GetBytes(frame, errPath+".code").String())
	require.Equal(t, "blocked", gjson.GetBytes(frame, errPath+".message").String())
}

func TestProxyResponsesWebSocketFromClient_StripsSafetyReviewDetailsForClient(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name     string
		upstream []string
		check    func(t *testing.T, frames []string)
	}{
		{
			name:     "misalignment_stripped",
			upstream: []string{safetyReviewErrorFrame, safetyReviewFailedFrame},
			check: func(t *testing.T, frames []string) {
				require.Len(t, frames, 2)
				for _, f := range frames {
					requireSafetyReviewStripped(t, []byte(f))
				}
			},
		},
		{
			name:     "clean_frame_unchanged",
			upstream: []string{cleanFailedFrame},
			check: func(t *testing.T, frames []string) {
				require.Equal(t, []string{cleanFailedFrame}, frames)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newOpenAIWSV2TestConfig()
			cfg.Security.URLAllowlist.Enabled = false
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
			cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

			events := make([][]byte, 0, len(tt.upstream))
			for _, e := range tt.upstream {
				events = append(events, []byte(e))
			}
			pool := newOpenAIWSConnPool(cfg)
			pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: &openAIWSCaptureConn{events: events}})
			account := Account{
				ID: 5411, Name: "openai-ingress-safety-review", Platform: PlatformOpenAI,
				Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "sk-test"},
				Extra:       map[string]any{"responses_websockets_v2_enabled": true},
			}
			repo := &openAIWSIngressCapacityShedRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}}}
			svc := &OpenAIGatewayService{
				accountRepo: repo, rateLimitService: &RateLimitService{accountRepo: repo},
				httpUpstream: &httpUpstreamRecorder{}, cache: &stubGatewayCache{}, cfg: cfg,
				openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
				openaiWSPool: pool,
			}

			serverDone := make(chan struct{})
			wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(serverDone)
				conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
				if err != nil {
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
					return
				}
				_ = svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, &account, "sk-test", firstMessage, nil)
			}))
			defer wsServer.Close()

			dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
			clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
			cancelDial()
			require.NoError(t, err)
			defer func() { _ = clientConn.CloseNow() }()

			writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
			require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","stream":false}`)))
			cancelWrite()

			var frames []string
			for len(frames) < len(tt.upstream) {
				readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				_, message, readErr := clientConn.Read(readCtx)
				cancel()
				if readErr != nil {
					break
				}
				frames = append(frames, string(message))
			}
			_ = clientConn.CloseNow()
			tt.check(t, frames)
			select {
			case <-serverDone:
			case <-time.After(5 * time.Second):
				t.Fatal("waiting for ingress websocket shutdown timed out")
			}
		})
	}
}

func TestProxyOpenAIWSHTTPBridgeTurnStripsSafetyReviewDetailsForClient(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name  string
		frame string
		clean bool
	}{
		{name: "error_frame", frame: safetyReviewErrorFrame},
		{name: "response_failed_frame", frame: safetyReviewFailedFrame},
		{name: "clean_frame_unchanged", frame: cleanFailedFrame, clean: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader("data: " + tt.frame + "\n\n")),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{ID: 12, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
			payload := []byte(`{"type":"response.create","model":"gpt-5","input":"hi"}`)
			var writes [][]byte

			_, _ = svc.proxyOpenAIWSHTTPBridgeTurn(
				context.Background(), c, account, "sk-test", payload, len(payload),
				"gpt-5", "", "", "", "", 2, nil,
				func(message []byte) error {
					writes = append(writes, append([]byte(nil), message...))
					return nil
				},
			)
			require.Len(t, writes, 1)
			if tt.clean {
				require.Equal(t, tt.frame, string(writes[0]))
				return
			}
			requireSafetyReviewStripped(t, writes[0])
		})
	}
}

func TestOpenAIWSClientFrameConnWriteFrameStripsSafetyReviewDetails(t *testing.T) {
	tests := []struct {
		name  string
		frame string
		clean bool
	}{
		{name: "error", frame: safetyReviewErrorFrame},
		{name: "response_failed", frame: safetyReviewFailedFrame},
		{name: "clean_unchanged", frame: cleanFailedFrame, clean: true},
		{name: "credit_error", frame: creditErrorFrame},
		{name: "credit_failed", frame: creditFailedFrame},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serverErr := make(chan error, 1)
			wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					serverErr <- err
					return
				}
				defer func() { _ = conn.CloseNow() }()
				fc := &openAIWSClientFrameConn{account: &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, conn: conn, interTurnStarted: make(chan struct{}, 1)}
				serverErr <- fc.WriteFrame(r.Context(), coderws.MessageText, []byte(tt.frame))
			}))
			defer wsServer.Close()

			dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
			clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
			cancelDial()
			require.NoError(t, err)
			defer func() { _ = clientConn.CloseNow() }()

			readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
			_, got, err := clientConn.Read(readCtx)
			cancelRead()
			require.NoError(t, err)
			require.NoError(t, <-serverErr)
			if tt.frame == creditErrorFrame || tt.frame == creditFailedFrame {
				require.Contains(t, string(got), openAIUpstreamAccessUnavailableClientMessage)
				require.NotContains(t, string(got), openAICreditBalanceExhaustedCode)
				require.NotContains(t, string(got), "private")
				if tt.frame == creditFailedFrame {
					require.Equal(t, int64(9), gjson.GetBytes(got, "response.usage.total_tokens").Int())
					require.Equal(t, "resp_key", gjson.GetBytes(got, "response.id").String())
				}
				return
			}
			if tt.clean {
				require.Equal(t, tt.frame, string(got))
				return
			}
			requireSafetyReviewStripped(t, got)
		})
	}
}

func newSafetyReviewForwardV2Service(t *testing.T, events ...string) (*OpenAIGatewayService, *Account) {
	t.Helper()
	cfg := newOpenAIWSV2TestConfig()
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	raw := make([][]byte, 0, len(events))
	for _, e := range events {
		raw = append(raw, []byte(e))
	}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: &openAIWSCaptureConn{events: raw}})
	svc := &OpenAIGatewayService{
		cfg: cfg, httpUpstream: &httpUpstreamRecorder{}, cache: &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
		openaiWSPool: pool,
	}
	account := &Account{
		ID: 5412, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
		Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}
	return svc, account
}

func TestOpenAIWSV2CreditFailureForHTTPClient(t *testing.T) {
	const created = `{"type":"response.created","response":{"id":"resp_key","object":"response","created_at":1700000000,"status":"in_progress","output":[]}}`
	for _, tc := range []struct {
		name          string
		stream        bool
		events        []string
		wantCreatedAt int64
	}{
		{"nonstream error", false, []string{creditErrorFrame}, 0},
		{"nonstream failed", false, []string{creditFailedFrame}, 0},
		{"pre-output failed", true, []string{creditFailedFrame}, 0},
		{"post-output error", true, []string{`{"type":"response.output_text.delta","delta":"partial"}`, creditErrorFrame}, 0},
		{"post-output failed", true, []string{`{"type":"response.output_text.delta","delta":"partial"}`, creditFailedFrame}, 0},
		{"post-output error keeps upstream created_at", true, []string{created, `{"type":"response.output_text.delta","delta":"partial"}`, creditErrorFrame}, 1700000000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, account := newSafetyReviewForwardV2Service(t, tc.events...)
			repo := &openAIStream403AccountRepo{}
			svc.rateLimitService = &RateLimitService{accountRepo: repo}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.98.0")
			body := `{"model":"gpt-5.1","stream":` + strconv.FormatBool(tc.stream) + `,"input":"hello"}`
			_, err := svc.Forward(context.Background(), c, account, []byte(body))
			require.Error(t, err)
			require.Equal(t, 1, repo.setErrorCalls)
			if len(tc.events) == 1 {
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Equal(t, http.StatusBadGateway, failover.ClientStatusCode)
				require.False(t, c.Writer.Written())
				return
			}
			require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.failed"`))
			require.Contains(t, rec.Body.String(), openAIUpstreamAccessUnavailableClientMessage)
			require.NotContains(t, rec.Body.String(), "private")
			require.NotContains(t, rec.Body.String(), openAICreditBalanceExhaustedCode)
			if tc.wantCreatedAt > 0 {
				var failed []byte
				for _, line := range strings.Split(rec.Body.String(), "\n") {
					if data, ok := extractOpenAISSEDataLine(line); ok && gjson.Get(data, "type").String() == "response.failed" {
						failed = []byte(data)
					}
				}
				require.NotNil(t, failed, rec.Body.String())
				require.Equal(t, tc.wantCreatedAt, gjson.GetBytes(failed, "response.created_at").Int())
			}
		})
	}
}

func TestOpenAIGatewayService_Forward_WSv2_StripsSafetyReviewDetailsForHTTPClient(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name   string
		stream bool
		frame  string
		clean  bool
	}{
		{name: "stream_response_failed", stream: true, frame: safetyReviewFailedFrame},
		{name: "stream_error", stream: true, frame: safetyReviewErrorFrame},
		{name: "stream_clean_unchanged", stream: true, frame: cleanFailedFrame, clean: true},
		{name: "nonstream_response_failed", stream: false, frame: safetyReviewFailedFrame},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, account := newSafetyReviewForwardV2Service(t, tt.frame)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.98.0")
			body := `{"model":"gpt-5.1","stream":` + map[bool]string{true: "true", false: "false"}[tt.stream] + `,"input":"hello"}`

			_, _ = svc.Forward(context.Background(), c, account, []byte(body))

			out := rec.Body.String()
			if tt.stream {
				out = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), "data:"))
			}
			if tt.clean {
				require.Equal(t, tt.frame, out)
				return
			}
			require.NotContains(t, out, "misalignment\"", out)
			require.NotContains(t, out, "private project summary")
			if tt.stream {
				requireSafetyReviewStripped(t, []byte(out))
				return
			}
			require.Equal(t, "workspace_suspended", gjson.Get(out, "error.code").String(), out)
			require.Equal(t, "blocked", gjson.Get(out, "error.message").String(), out)
		})
	}
}
