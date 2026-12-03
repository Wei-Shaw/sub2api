package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type openAIWSIngressCreditRepo struct {
	openAIWSIngressCapacityShedRepo
	setErrorCalls atomic.Int32
}

func (r *openAIWSIngressCreditRepo) SetError(context.Context, int64, string) error {
	r.setErrorCalls.Add(1)
	return nil
}

func TestProxyResponsesWebSocketFromClient_CreditBalanceExhausted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const delta = `{"type":"response.output_text.delta","delta":"partial"}`

	tests := []struct {
		name         string
		upstream     []string
		wantFailover bool
		wantFrames   int
	}{
		{name: "error before output", upstream: []string{creditErrorFrame}, wantFailover: true},
		{name: "response.failed before output", upstream: []string{creditFailedFrame}, wantFailover: true},
		{name: "paired failure after output", upstream: []string{delta, creditErrorFrame, creditFailedFrame}, wantFrames: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newOpenAIWSV2TestConfig()
			cfg.Security.URLAllowlist.Enabled = false
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
			cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
			cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0

			events := make([][]byte, 0, len(tt.upstream))
			for _, event := range tt.upstream {
				events = append(events, []byte(event))
			}
			pool := newOpenAIWSConnPool(cfg)
			pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: &openAIWSCaptureConn{events: events}})
			account := &Account{
				ID: 5421, Name: "openai-ingress-credit", Platform: PlatformOpenAI,
				Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "sk-test"},
				Extra: map[string]any{
					"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeCtxPool,
				},
			}
			repo := &openAIWSIngressCreditRepo{}
			repo.accounts = []Account{*account}
			svc := &OpenAIGatewayService{
				accountRepo: repo, rateLimitService: &RateLimitService{accountRepo: repo},
				httpUpstream: &httpUpstreamRecorder{}, cache: &stubGatewayCache{}, cfg: cfg,
				openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
				openaiWSPool: pool,
			}

			serverErrCh := make(chan error, 1)
			wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
				if err != nil {
					serverErrCh <- err
					return
				}
				defer func() { _ = conn.CloseNow() }()
				readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
				_, firstMessage, err := conn.Read(readCtx)
				cancelRead()
				if err != nil {
					serverErrCh <- err
					return
				}
				ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
				ginCtx.Request = r.Clone(r.Context())
				serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, nil)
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
			for len(frames) < tt.wantFrames {
				readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				_, message, readErr := clientConn.Read(readCtx)
				cancel()
				require.NoError(t, readErr)
				frames = append(frames, string(message))
			}
			_ = clientConn.CloseNow()

			select {
			case serverErr := <-serverErrCh:
				var failoverErr *UpstreamFailoverError
				require.Equal(t, tt.wantFailover, errors.As(serverErr, &failoverErr), "server error: %v", serverErr)
				if tt.wantFailover {
					require.Equal(t, OpenAICreditBalanceExhaustedReason, failoverErr.Reason)
					require.True(t, failoverErr.ShouldRetryNextAccount())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("waiting for ingress websocket shutdown timed out")
			}

			require.Equal(t, int32(1), repo.setErrorCalls.Load())
			require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
			joined := strings.Join(frames, "\n")
			require.NotContains(t, joined, "credit_balance_exhausted")
			require.NotContains(t, joined, "private billing")
		})
	}
}
