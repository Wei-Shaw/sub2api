//go:build unit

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

const wsLimitTestMiB = int64(1024 * 1024)

func openAIWSLimitHeader(value string) http.Header {
	headers := http.Header{}
	headers.Set(openAIWSMaxMessageBytesHeader, value)
	return headers
}

// recordOpenAIWSLimitForTest stores a limit for accountID and removes it when
// the test finishes, keeping the shared registry clean.
func recordOpenAIWSLimitForTest(t *testing.T, accountID int64, limit int64) {
	t.Helper()
	recordOpenAIWSUpstreamMessageLimit(accountID, openAIWSLimitHeader(strconv.FormatInt(limit, 10)))
	t.Cleanup(func() { recordOpenAIWSUpstreamMessageLimit(accountID, nil) })
}

func newOpenAIWSBridgeTestService(threshold int64) *OpenAIGatewayService {
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = threshold
	return &OpenAIGatewayService{cfg: cfg}
}

func TestParseOpenAIWSMaxMessageBytes(t *testing.T) {
	tests := []struct {
		name    string
		headers http.Header
		want    int64
		ok      bool
	}{
		{name: "nil headers"},
		{name: "missing", headers: http.Header{}},
		{name: "valid", headers: openAIWSLimitHeader("134217728"), want: 134217728, ok: true},
		{name: "surrounding spaces", headers: openAIWSLimitHeader(" 1048576 "), want: 1048576, ok: true},
		{name: "zero", headers: openAIWSLimitHeader("0")},
		{name: "negative", headers: openAIWSLimitHeader("-1")},
		{name: "not a number", headers: openAIWSLimitHeader("128MiB")},
		{name: "implausibly large", headers: openAIWSLimitHeader(strconv.FormatInt(openAIWSUpstreamMessageLimitMax+1, 10))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseOpenAIWSMaxMessageBytes(tt.headers)
			require.Equal(t, tt.ok, ok)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestOpenAIWSUpstreamMessageLimitRegistry(t *testing.T) {
	registry := &openAIWSUpstreamMessageLimitRegistry{limits: map[int64]openAIWSUpstreamMessageLimit{}}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	registry.record(1, openAIWSLimitHeader("134217728"), now)
	registry.record(2, openAIWSLimitHeader("16777216"), now)

	limit, ok := registry.lookup(1, now.Add(time.Hour))
	require.True(t, ok)
	require.Equal(t, int64(134217728), limit)
	limit, ok = registry.lookup(2, now)
	require.True(t, ok)
	require.Equal(t, int64(16777216), limit)

	_, ok = registry.lookup(3, now)
	require.False(t, ok, "accounts without a handshake have no limit")
	_, ok = registry.lookup(1, now.Add(openAIWSUpstreamMessageLimitTTL+time.Second))
	require.False(t, ok, "expired limits are ignored")

	registry.record(1, http.Header{}, now)
	_, ok = registry.lookup(1, now)
	require.False(t, ok, "a handshake without the header clears the stored limit")

	registry.record(0, openAIWSLimitHeader("1048576"), now)
	_, ok = registry.lookup(0, now)
	require.False(t, ok, "invalid account IDs are not stored")
}

func TestOpenAIWSHTTPBridgeThreshold(t *testing.T) {
	tests := []struct {
		name       string
		configured int64
		upstream   int64
		want       int64
		wantSource string
	}{
		{name: "nothing known", want: openAIWSHTTPBridgeThresholdBytesDefault, wantSource: openAIWSBridgeThresholdSourceDefault},
		{name: "configured only", configured: 20 * wsLimitTestMiB, want: 20 * wsLimitTestMiB, wantSource: openAIWSBridgeThresholdSourceConfig},
		{name: "upstream only", upstream: 128 * wsLimitTestMiB, want: 127 * wsLimitTestMiB, wantSource: openAIWSBridgeThresholdSourceUpstream},
		{name: "configured caps upstream", configured: 20 * wsLimitTestMiB, upstream: 128 * wsLimitTestMiB, want: 20 * wsLimitTestMiB, wantSource: openAIWSBridgeThresholdSourceConfig},
		{name: "upstream below configured", configured: 20 * wsLimitTestMiB, upstream: 10 * wsLimitTestMiB, want: 9 * wsLimitTestMiB, wantSource: openAIWSBridgeThresholdSourceUpstream},
		{name: "upstream below margin", upstream: wsLimitTestMiB / 2, want: wsLimitTestMiB / 2, wantSource: openAIWSBridgeThresholdSourceUpstream},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := &Account{ID: int64(910000 + i), Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			if tt.upstream > 0 {
				recordOpenAIWSLimitForTest(t, account.ID, tt.upstream)
			}
			got, source := newOpenAIWSBridgeTestService(tt.configured).openAIWSHTTPBridgeThreshold(account)
			require.Equal(t, tt.want, got)
			require.Equal(t, tt.wantSource, source)
		})
	}

	got, source := (&OpenAIGatewayService{}).openAIWSHTTPBridgeThreshold(nil)
	require.Equal(t, openAIWSHTTPBridgeThresholdBytesDefault, got)
	require.Equal(t, openAIWSBridgeThresholdSourceDefault, source)
}

func TestShouldBridgeOpenAIWSHTTPFollowsUpstreamLimit(t *testing.T) {
	svc := newOpenAIWSBridgeTestService(0)
	payloadBytes := int(51 * wsLimitTestMiB)

	known := &Account{ID: 920001, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	recordOpenAIWSLimitForTest(t, known.ID, 128*wsLimitTestMiB)
	require.False(t, svc.shouldBridgeOpenAIWSHTTP(known, payloadBytes, ""),
		"a first message below the announced upstream limit stays on WebSocket")
	require.True(t, svc.shouldBridgeOpenAIWSHTTP(known, int(127*wsLimitTestMiB), ""),
		"a first message at the margin below the upstream limit is bridged")

	unknown := &Account{ID: 920002, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	require.True(t, svc.shouldBridgeOpenAIWSHTTP(unknown, payloadBytes, ""),
		"without an announced limit the historical threshold applies")

	capped := newOpenAIWSBridgeTestService(20 * wsLimitTestMiB)
	require.True(t, capped.shouldBridgeOpenAIWSHTTP(known, payloadBytes, ""),
		"an explicit threshold still caps the upstream limit")
}

func TestShouldBridgeOpenAIWSPassthroughFirstMessageFollowsUpstreamLimit(t *testing.T) {
	svc := newOpenAIWSBridgeTestService(0)
	payload := []byte(`{"type":"response.create","model":"gpt-5","input":"` + strings.Repeat("x", int(3*wsLimitTestMiB)) + `"}`)

	small := &Account{ID: 930001, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	recordOpenAIWSLimitForTest(t, small.ID, 2*wsLimitTestMiB)
	require.True(t, svc.shouldBridgeOpenAIWSPassthroughFirstMessage(small, payload))

	large := &Account{ID: 930002, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	recordOpenAIWSLimitForTest(t, large.ID, 8*wsLimitTestMiB)
	require.False(t, svc.shouldBridgeOpenAIWSPassthroughFirstMessage(large, payload))
}

type openAIWSLimitHeaderDialer struct {
	headers http.Header
}

func (d *openAIWSLimitHeaderDialer) Dial(context.Context, string, http.Header, string) (openAIWSClientConn, int, http.Header, error) {
	return &openAIWSFakeConn{}, http.StatusSwitchingProtocols, cloneHeader(d.headers), nil
}

func TestOpenAIWSConnPoolDialRecordsUpstreamMessageLimit(t *testing.T) {
	pool := newOpenAIWSConnPool(&config.Config{})
	pool.setClientDialerForTest(&openAIWSLimitHeaderDialer{headers: openAIWSLimitHeader("134217728")})
	account := &Account{ID: 940001, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	t.Cleanup(func() { recordOpenAIWSUpstreamMessageLimit(account.ID, nil) })

	conn, err := pool.dialConn(context.Background(), openAIWSAcquireRequest{Account: account, WSURL: "wss://example.test/responses"})
	require.NoError(t, err)
	t.Cleanup(conn.close)

	limit, ok := openAIWSUpstreamMessageLimits.lookup(account.ID, time.Now())
	require.True(t, ok)
	require.Equal(t, int64(134217728), limit)
}

func TestSetOpenAIWSClientMaxMessageBytesHeader(t *testing.T) {
	headers := http.Header{}
	SetOpenAIWSClientMaxMessageBytesHeader(headers, 64*wsLimitTestMiB)
	require.Equal(t, "67108864", headers.Get(openAIWSMaxMessageBytesHeader))

	empty := http.Header{}
	SetOpenAIWSClientMaxMessageBytesHeader(empty, 0)
	require.Empty(t, empty.Get(openAIWSMaxMessageBytesHeader))
	SetOpenAIWSClientMaxMessageBytesHeader(nil, 64*wsLimitTestMiB)
}

// TestOpenAIWSPassthroughLargeFirstMessageFollowsUpstreamLimit sends a first
// message above the historical 15 MiB threshold through the WebSocket ingress
// and checks that it stays on the upstream WebSocket when the account's last
// handshake announced a larger limit, and is bridged to HTTP otherwise.
func TestOpenAIWSPassthroughLargeFirstMessageFollowsUpstreamLimit(t *testing.T) {
	tests := []struct {
		name          string
		accountID     int64
		upstreamLimit int64
		wantBridge    bool
	}{
		{name: "announced limit keeps WebSocket", accountID: 950001, upstreamLimit: 128 * wsLimitTestMiB},
		{name: "unknown limit bridges to HTTP", accountID: 950002, wantBridge: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			if tt.upstreamLimit > 0 {
				recordOpenAIWSLimitForTest(t, tt.accountID, tt.upstreamLimit)
			}
			t.Cleanup(func() { recordOpenAIWSUpstreamMessageLimit(tt.accountID, nil) })

			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = false
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.MaxLineSize = defaultMaxLineSize
			cfg.Gateway.OpenAIWS.Enabled = true
			cfg.Gateway.OpenAIWS.APIKeyEnabled = true
			cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
			cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
			cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
			cfg.Gateway.OpenAIWS.ClientReadLimitBytes = 64 * wsLimitTestMiB
			cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true

			upstreamConn := &openAIWSCaptureConn{events: [][]byte{
				[]byte(`{"type":"response.completed","response":{"id":"resp_large_ws","model":"gpt-5","usage":{"input_tokens":1,"output_tokens":1}}}`),
			}}
			dialer := &openAIWSCaptureDialer{conn: upstreamConn}
			sseBody := strings.Join([]string{
				`data: {"type":"response.created","response":{"id":"resp_large_bridge","model":"gpt-5"}}`,
				"",
				`data: {"type":"response.completed","response":{"id":"resp_large_bridge","model":"gpt-5","usage":{"input_tokens":1,"output_tokens":1}}}`,
				"",
			}, "\n")
			httpUpstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sseBody)),
			}}
			svc := &OpenAIGatewayService{
				cfg:                       cfg,
				httpUpstream:              httpUpstream,
				cache:                     &stubGatewayCache{},
				openaiWSResolver:          NewOpenAIWSProtocolResolver(cfg),
				toolCorrector:             NewCodexToolCorrector(),
				openaiWSPassthroughDialer: dialer,
			}
			account := &Account{
				ID:          tt.accountID,
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 1,
				Credentials: map[string]any{"api_key": "sk-test"},
				Extra: map[string]any{
					"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModePassthrough,
				},
			}

			errCh := make(chan error, 1)
			wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					errCh <- err
					return
				}
				defer func() { _ = conn.CloseNow() }()
				conn.SetReadLimit(ResolveOpenAIWSClientReadLimitBytes(cfg))
				_, firstMessage, err := conn.Read(r.Context())
				if err != nil {
					errCh <- err
					return
				}
				rec := httptest.NewRecorder()
				ginCtx, _ := gin.CreateTestContext(rec)
				ginCtx.Request = r
				errCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, nil)
			}))
			defer wsServer.Close()

			payload := []byte(`{"type":"response.create","model":"gpt-5","stream":true,"input":"` + strings.Repeat("x", int(16*wsLimitTestMiB)) + `"}`)
			require.Greater(t, int64(len(payload)), openAIWSHTTPBridgeThresholdBytesDefault)

			clientConn, _, err := coderws.Dial(context.Background(), "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
			require.NoError(t, err)
			defer func() { _ = clientConn.CloseNow() }()
			writeCtx, cancelWrite := context.WithTimeout(context.Background(), 20*time.Second)
			require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, payload))
			cancelWrite()

			wantResponseID := "resp_large_ws"
			if tt.wantBridge {
				wantResponseID = "resp_large_bridge"
			}
			for {
				readCtx, cancelRead := context.WithTimeout(context.Background(), 10*time.Second)
				_, event, readErr := clientConn.Read(readCtx)
				cancelRead()
				require.NoError(t, readErr)
				if gjson.GetBytes(event, "type").String() == "response.completed" {
					require.Equal(t, wantResponseID, gjson.GetBytes(event, "response.id").String())
					break
				}
			}
			require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))

			select {
			case proxyErr := <-errCh:
				if proxyErr != nil {
					require.Contains(t, proxyErr.Error(), "StatusNormalClosure")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("timed out waiting for websocket proxy to finish")
			}

			if tt.wantBridge {
				require.Zero(t, dialer.DialCount())
				require.NotNil(t, httpUpstream.lastReq)
			} else {
				require.Equal(t, 1, dialer.DialCount())
				require.Nil(t, httpUpstream.lastReq)
			}
		})
	}
}
