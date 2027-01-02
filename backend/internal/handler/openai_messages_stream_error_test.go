//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	errormodel "github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	messagesStreamErrorFallback = "event: error\n" + `data: {"error":{"message":"Upstream request failed","type":"api_error"},"type":"error"}` + "\n\n"
	messagesStreamErrorTooLong  = 4096

	messagesStreamErrorBridgePartial = preContentHandlerCreated +
		`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"partial"}` + "\n\n"
	messagesStreamErrorChatPartial = `data: {"id":"c1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"role":"assistant","content":"partial"}}]}` + "\n\n"
)

type messagesStreamErrorCase struct {
	name string
	// upstream is the kind of API the account speaks: anthropic, responses or chat.
	upstream string
	body     string
	// contentType is text/event-stream when empty.
	contentType string
	// end is what the upstream does after body: cut, close, idle or gone (the client leaves, then cut).
	// gone waits for a forwarded ping first when keepalive is set.
	end       string
	queuePing bool
	keepalive int
	plain     bool
	// noKey makes the gateway fail before it calls the upstream.
	noKey bool
	// first is how an account tried before this one fails: rate limit or credential.
	first string
	// hidden is an upstream status that a rule keeps out of Ops.
	hidden  int
	maxLine int
	usage   *compositePoolUsageLogRepo
}

func serveMessagesStreamError(t *testing.T, tc messagesStreamErrorCase) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	setupOpsErrorLogTestQueue(t, 4)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	account := preContentAccounts(2)[1]
	model := "gpt-5.4"
	switch tc.upstream {
	case "anthropic":
		model = "glm-4.7"
		account.Platform = service.PlatformZhipu
		account.Credentials = map[string]any{
			"api_key": "test-key", "api_protocol": service.APIProtocolAnthropic,
			"api_base_urls": map[string]any{service.APIProtocolAnthropic: "http://upstream.example"},
		}
		if tc.noKey {
			delete(account.Credentials, "api_key")
		}
	case "chat":
		account.Extra = map[string]any{"openai_responses_supported": false}
	}
	var rules *service.ErrorPassthroughService
	var grokTokens *service.GrokTokenProvider
	if tc.first == "credential" {
		account.Platform = service.PlatformGrok
		model = "grok"
	}
	accounts, wantCalls := []service.Account{account}, 1
	if tc.noKey {
		wantCalls = 0
	}
	if tc.first != "" {
		failing := account
		failing.ID, failing.Priority = 9201, 1
		accounts = append(accounts, failing)
	}
	switch tc.first {
	case "rate limit":
		wantCalls = 2
	case "credential":
		accounts[1].Type = service.AccountTypeOAuth
		accounts[1].Credentials = map[string]any{
			"access_token": "expired", "refresh_token": "revoked", "expires_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
		}
	}
	if tc.hidden != 0 {
		rules = service.NewErrorPassthroughService(&errorPassthroughRepoStub{rules: []*errormodel.ErrorPassthroughRule{{
			ID: 1, Name: "hidden", Enabled: true, ErrorCodes: []int{tc.hidden}, MatchMode: errormodel.MatchModeAny,
			PassthroughCode: true, PassthroughBody: true, SkipMonitoring: true,
		}}}, nil)
	}
	upstream := &preContentFailoverUpstream{respond: func(call int) (*http.Response, error) {
		if call < wantCalls {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests, Header: http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited"}}`)),
			}, nil
		}
		var tail io.Reader = strings.NewReader("")
		switch tc.end {
		case "cut":
			tail = iotest.ErrReader(io.ErrUnexpectedEOF)
		case "gone":
			tail = messagesStreamErrorReader(func([]byte) (int, error) {
				time.Sleep(time.Duration(tc.keepalive)*1200*time.Millisecond + 50*time.Millisecond)
				cancel()
				return 0, io.ErrUnexpectedEOF
			})
		case "idle":
			pr, pw := io.Pipe()
			t.Cleanup(func() { _ = pw.Close() })
			tail = pr
		}
		response := preContentSSEResponse(io.NopCloser(io.MultiReader(strings.NewReader(tc.body), tail)))
		if tc.contentType != "" {
			response.Header.Set("Content-Type", tc.contentType)
		}
		return response, nil
	}}

	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.MaxLineSize = max(messagesStreamErrorTooLong, tc.maxLine)
	cfg.Gateway.StreamKeepaliveInterval = tc.keepalive
	if tc.end == "idle" {
		cfg.Gateway.StreamDataIntervalTimeout = 1 + tc.keepalive
	}
	if tc.plain {
		cfg.Gateway.UpstreamResponseReadMaxBytes = 16
	}
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	repo := &preContentFailoverAccountRepo{&grokCredentialHandlerRepo{accounts: accounts, missingOnGet: map[int64]bool{}}}
	if tc.first == "credential" {
		grokTokens = service.NewGrokTokenProvider(repo, &grokCredentialHandlerTokenCache{})
		grokTokens.SetRefreshAPI(service.NewOAuthRefreshAPI(repo, &grokCredentialHandlerTokenCache{}), &grokCredentialHandlerRefresher{mode: "all_revoked"})
	}
	if tc.usage == nil {
		tc.usage = &compositePoolUsageLogRepo{}
	}
	gateway := service.NewOpenAIGatewayService(
		repo,
		tc.usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCache, upstream,
		service.NewDeferredService(nil, nil, 0), nil, grokTokens, nil, nil, nil, nil, nil,
	)
	rec := httptest.NewRecorder()
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
			return !tc.queuePing || rec.Body.Len() > 0, nil
		},
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	})
	h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, rules, nil, nil, cfg)
	h.concurrencyHelper = NewConcurrencyHelper(concurrency, SSEPingFormatComment, 5*time.Millisecond)

	groupID := int64(9601)
	apiKey := &service.APIKey{
		ID: 9602, GroupID: &groupID,
		User:  &service.User{ID: 9603, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: account.Platform, Status: service.StatusActive, AllowMessagesDispatch: true},
	}
	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)))
	router.POST("/v1/messages", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		h.Messages(c)
	})
	stream := "true"
	if tc.plain {
		stream = "false"
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(
		`{"model":"`+model+`","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":`+stream+`}`)).WithContext(ctx)
	router.ServeHTTP(rec, req)
	require.Equal(t, wantCalls, upstream.calls())
	return rec
}

type messagesStreamErrorReader func([]byte) (int, error)

func (f messagesStreamErrorReader) Read(p []byte) (int, error) { return f(p) }

// messagesStreamErrorEvents splits an SSE body into its events and checks that each one is whole.
func messagesStreamErrorEvents(t *testing.T, body string) []string {
	t.Helper()
	require.True(t, strings.HasSuffix(body, "\n\n"), body)
	var events []string
	for _, event := range strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n") {
		if event == strings.TrimSpace(string(SSEPingFormatComment)) {
			continue
		}
		events = append(events, event+"\n\n")
		if event == "event: message_stop" || event == "data: [DONE]" {
			continue
		}
		_, data, ok := strings.Cut("\n"+event, "\ndata: ")
		require.True(t, ok, event)
		require.True(t, gjson.Valid(strings.ReplaceAll(data, "\ndata: ", "\n")), event)
	}
	return events
}

func TestOpenAIMessagesStreamErrorAddedWhenStreamEndsEarly(t *testing.T) {
	const (
		cutEvent = compatStreamUsagePartialStream + "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"half"
		stopName = compatStreamUsagePartialStream + "event: message_stop\n"
		cutSplit = compatStreamUsagePartialStream + "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":\ndata: {\"text\":\"half\"}\n"
	)
	tooLong := "data: " + strings.Repeat("x", 2*messagesStreamErrorTooLong) + "\n\n"
	for _, tc := range []messagesStreamErrorCase{
		{name: "native upstream cut after content", upstream: "anthropic", body: compatStreamUsagePartialStream, end: "cut"},
		{name: "native upstream closes after content", upstream: "anthropic", body: compatStreamUsagePartialStream, end: "close"},
		{name: "native upstream line too long after content", upstream: "anthropic", body: compatStreamUsagePartialStream + tooLong},
		{name: "native upstream cut inside a content event", upstream: "anthropic", body: cutEvent, end: "cut"},
		{name: "native upstream closes inside a content event", upstream: "anthropic", body: cutEvent, end: "close"},
		{name: "native upstream idle inside a content event", upstream: "anthropic", body: cutEvent, end: "idle"},
		{name: "native upstream cut inside message_stop", upstream: "anthropic", body: stopName, end: "cut"},
		{name: "native upstream closes inside message_stop", upstream: "anthropic", body: stopName, end: "close"},
		{name: "native upstream idle inside message_stop", upstream: "anthropic", body: stopName, end: "idle"},
		{name: "native upstream cut inside message_stop data", upstream: "anthropic", body: stopName + `data: {"type":"message_stop"`, end: "cut"},
		{name: "native upstream cut inside split data", upstream: "anthropic", body: cutSplit, end: "cut"},
		{name: "native upstream closes inside split data", upstream: "anthropic", body: cutSplit, end: "close"},
		{name: "native upstream idle inside split data", upstream: "anthropic", body: cutSplit, end: "idle"},
		{name: "native upstream cut after message_stop without data", upstream: "anthropic", body: stopName + "\n", end: "cut"},
		{name: "native upstream closes after message_stop without data", upstream: "anthropic", body: stopName + "\n", end: "close"},
		{name: "native upstream idle after message_stop without data", upstream: "anthropic", body: stopName + "\n", end: "idle"},
		{name: "native upstream with a mixed case content type", upstream: "anthropic", body: cutEvent, contentType: "Text/Event-Stream", end: "cut"},
		{name: "chat upstream cut after content", upstream: "chat", body: messagesStreamErrorChatPartial, end: "cut"},
		{name: "chat upstream idle after content", upstream: "chat", body: messagesStreamErrorChatPartial, end: "idle"},
		{name: "chat upstream line too long after content", upstream: "chat", body: messagesStreamErrorChatPartial + tooLong},
		{name: "responses upstream idle after content", upstream: "responses", body: messagesStreamErrorBridgePartial, end: "idle"},
		{name: "second account, after a hidden rate limit", upstream: "anthropic", body: compatStreamUsagePartialStream, end: "cut", first: "rate limit", hidden: http.StatusTooManyRequests},
		{name: "second account, after a credential failure", upstream: "responses", body: messagesStreamErrorBridgePartial, end: "idle", first: "credential"},
		{name: "queue ping, native upstream line too long", upstream: "anthropic", body: tooLong, queuePing: true},
		{name: "queue ping, native upstream idle", upstream: "anthropic", end: "idle", queuePing: true},
		{name: "queue ping, responses upstream line too long", upstream: "responses", body: tooLong, queuePing: true},
		{name: "queue ping, responses upstream idle", upstream: "responses", end: "idle", queuePing: true},
		{name: "forward ping only", upstream: "responses", end: "idle", keepalive: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveMessagesStreamError(t, tc)

			body := rec.Body.String()
			require.Equal(t, http.StatusOK, rec.Code)
			events := messagesStreamErrorEvents(t, body)
			require.NotEmpty(t, events)
			require.Equal(t, messagesStreamErrorFallback, events[len(events)-1])
			require.Equal(t, 1, strings.Count(body, "event: error"), body)
			require.Equal(t, tc.body != "" && tc.body != tooLong, strings.Contains(body, "partial"), body)
			require.Equal(t, tc.queuePing, strings.HasPrefix(body, string(SSEPingFormatComment)), body)
			require.Equal(t, int64(1), OpsErrorLogEnqueuedTotal())
			entry := (<-opsErrorLogQueue).entry
			require.Equal(t, http.StatusBadGateway, entry.StatusCode)
			require.Equal(t, "Upstream request failed", entry.ErrorMessage)
			require.Equal(t, "upstream/provider/upstream_http", entry.ErrorPhase+"/"+entry.ErrorOwner+"/"+entry.ErrorSource)
			if tc.first != "" {
				require.Equal(t, "[9201,9202]", gjson.Get(*entry.UpstreamErrorsJSON, "#.account_id").Raw)
			}
		})
	}
}

func TestOpenAIMessagesStreamErrorCarriageReturns(t *testing.T) {
	const whole = compatStreamUsagePartialStream + compatStreamUsageCompletion
	last := strings.LastIndex(strings.TrimSuffix(whole, "\n\n"), "\n\n") + 2
	unnamed := regexp.MustCompile("(?m)^event: .*\n").ReplaceAllString(whole, "")
	for name, tc := range map[string]struct{ body, want string }{
		"every line":                 {strings.ReplaceAll(whole, "\n", "\r"), whole},
		"every line, no event lines": {strings.ReplaceAll(unnamed, "\n", "\r"), unnamed},
		"last event":                 {whole[:last] + strings.ReplaceAll(whole[last:], "\n", "\r"), whole},
		"two before every LF":        {strings.ReplaceAll(whole, "\n", "\r\r\n"), whole},
		"three and LF end an event":  {strings.ReplaceAll(whole, "\n\n", "\r\r\r\n"), whole},
	} {
		t.Run(name, func(t *testing.T) {
			usage := &compositePoolUsageLogRepo{}
			rec := serveMessagesStreamError(t, messagesStreamErrorCase{upstream: "anthropic", body: tc.body, end: "close", usage: usage})

			require.Equal(t, tc.want, rec.Body.String())
			require.Zero(t, OpsErrorLogEnqueuedTotal())
			logs := usage.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, 7, logs[0].OutputTokens)
		})
	}
}

func TestOpenAIMessagesStreamErrorBeforeFirstEventIsJSON(t *testing.T) {
	for name, body := range map[string]string{"nothing": "", "part of an event": "event: message_start\ndata: {"} {
		t.Run(name, func(t *testing.T) {
			check := func(rec *httptest.ResponseRecorder) {
				require.Equal(t, http.StatusBadGateway, rec.Code)
				require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
				require.Equal(t, "Upstream request failed", gjson.Get(rec.Body.String(), "error.message").String())
			}
			check(serveMessagesStreamError(t, messagesStreamErrorCase{upstream: "anthropic", body: body, end: "cut"}))

			account := poolOpenAIAccount(9204, 41011, 0)
			account.Platform = service.PlatformOpenCodeGo
			account.Credentials = map[string]any{
				"api_key": "test-key", "base_url": "https://upstream.example", "api_protocol": service.APIProtocolAdaptive,
				"api_base_urls":  map[string]any{service.APIProtocolAnthropic: "https://upstream.example"},
				"model_mapping":  map[string]any{"my-model": "claude-sonnet-4-5"},
				"protocol_rules": []any{map[string]any{"pattern": "claude-*", "protocol": "anthropic"}},
			}
			h := newCompositePoolMessagesHarness(t, []*service.Account{account})
			h.group.AllowMessagesDispatch = true
			h.openAIUpstream.respond = func(compositePoolUpstreamCall, int) *http.Response {
				return preContentSSEResponse(io.NopCloser(io.MultiReader(strings.NewReader(body), unexpectedEOFReader{})))
			}
			c, rec := h.newRequest(t, "/v1/messages", strings.Replace(poolMessagesBody(), `"stream":false`, `"stream":true`, 1), service.PlatformAnthropic, service.PlatformOpenCodeGo)
			h.handler.Messages(c)
			require.Len(t, h.openAIUpstream.snapshot(), 1)
			check(rec)
		})
	}
}

func TestOpenAIMessagesStreamErrorAfterJSONAnswer(t *testing.T) {
	rec := serveMessagesStreamError(t, messagesStreamErrorCase{
		upstream: "anthropic", body: `{"type":"error","error":{"type":"api_error","message":"partial"}}`, contentType: "application/json", queuePing: true,
	})

	require.Contains(t, rec.Body.String(), "partial")
	require.True(t, strings.HasSuffix(rec.Body.String(), messagesStreamErrorFallback), rec.Body.String())
	require.Equal(t, int64(1), OpsErrorLogEnqueuedTotal())
}

func TestOpenAIMessagesStreamErrorBeforeUpstreamCall(t *testing.T) {
	rec := serveMessagesStreamError(t, messagesStreamErrorCase{upstream: "anthropic", queuePing: true, noKey: true})

	require.True(t, strings.HasSuffix(rec.Body.String(), messagesStreamErrorFallback), rec.Body.String())
	require.Equal(t, int64(1), OpsErrorLogEnqueuedTotal())
	entry := (<-opsErrorLogQueue).entry
	require.Equal(t, "internal/platform/gateway", entry.ErrorPhase+"/"+entry.ErrorOwner+"/"+entry.ErrorSource)
}

func TestOpenAIMessagesStreamErrorKeepsUpstreamError(t *testing.T) {
	const (
		data  = `data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}` + "\n"
		split = `data: {"type":"error","error":` + "\n" + `data: {"type":"overloaded_error","message":"Overloaded"}}` + "\n"
	)
	longest := strings.Replace(data, `"}}`, `"},"pad":"`+strings.Repeat("x", opsTerminalSSEFrameProbeLimit-len(data)-len(`,"pad":""`))+`"}`, 1)
	require.Len(t, longest, opsTerminalSSEFrameProbeLimit)
	for _, tc := range []struct {
		messagesStreamErrorCase
		wantLast string
	}{
		{messagesStreamErrorCase{name: "no event line", body: data + "\n", end: "close"}, messagesStreamErrorFallback},
		{messagesStreamErrorCase{name: "no event line, a rule hides 502", body: data + "\n", end: "close", hidden: http.StatusBadGateway}, messagesStreamErrorFallback},
		{messagesStreamErrorCase{name: "no event line, no blank line, as long as Ops reads", body: longest, end: "close", maxLine: 2 * len(longest)}, messagesStreamErrorFallback},
		{messagesStreamErrorCase{name: "no blank line, close", body: "event: error\n" + data, end: "close"}, "event: error\n" + data + "\n"},
		{messagesStreamErrorCase{name: "no blank line, cut", body: "event: error\n" + data, end: "cut"}, "event: error\n" + data + "\n"},
		{messagesStreamErrorCase{name: "no blank line, idle", body: "event: error\n" + data, end: "idle"}, "event: error\n" + data + "\n"},
		{messagesStreamErrorCase{name: "split data, no blank line", body: "event: error\n" + split, end: "cut"}, "event: error\n" + split + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.upstream, tc.body = "anthropic", compatStreamUsagePartialStream+tc.body
			rec := serveMessagesStreamError(t, tc.messagesStreamErrorCase)

			events := messagesStreamErrorEvents(t, rec.Body.String())
			require.Equal(t, tc.wantLast, events[len(events)-1])
			require.Equal(t, 1, strings.Count(rec.Body.String(), "event: error"), rec.Body.String())
			require.Equal(t, int64(1), OpsErrorLogEnqueuedTotal())
			entry := (<-opsErrorLogQueue).entry
			require.Equal(t, http.StatusServiceUnavailable, entry.StatusCode)
			require.Equal(t, "Overloaded", entry.ErrorMessage)
			require.Equal(t, "upstream/provider/upstream_http", entry.ErrorPhase+"/"+entry.ErrorOwner+"/"+entry.ErrorSource)
		})
	}
}

func TestOpenAIMessagesStreamErrorNotAddedTwice(t *testing.T) {
	overloaded := "event: error\n" + `data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}` + "\n\n"
	failed := func(code string) string {
		return `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"` + code + `","message":"from upstream"}}}` + "\n\n"
	}
	for _, tc := range []struct {
		messagesStreamErrorCase
		wantErrors int
		wantOps    string
	}{
		{messagesStreamErrorCase{name: "native upstream error event", upstream: "anthropic", body: compatStreamUsagePartialStream + overloaded, end: "close"}, 1, "Overloaded"},
		{messagesStreamErrorCase{name: "native upstream error event, then cut", upstream: "anthropic", body: compatStreamUsagePartialStream + overloaded, end: "cut", queuePing: true}, 1, "Overloaded"},
		{messagesStreamErrorCase{name: "responses upstream cut after content", upstream: "responses", body: messagesStreamErrorBridgePartial, end: "cut"}, 1, "Upstream stream interrupted"},
		{messagesStreamErrorCase{name: "responses upstream failed frame", upstream: "responses", body: messagesStreamErrorBridgePartial + failed("server_error")}, 1, "from upstream"},
		{messagesStreamErrorCase{name: "responses upstream cyber policy", upstream: "responses", body: messagesStreamErrorBridgePartial + failed("cyber_policy")}, 1, ""},
		{messagesStreamErrorCase{name: "native upstream idle after message_stop", upstream: "anthropic", body: compatStreamUsagePartialStream + compatStreamUsageCompletion, end: "idle"}, 0, ""},
		{messagesStreamErrorCase{name: "native upstream closes without the last blank line", upstream: "anthropic", body: strings.TrimSuffix(compatStreamUsagePartialStream+compatStreamUsageCompletion, "\n"), end: "close"}, 0, ""},
		{messagesStreamErrorCase{name: "client gone", upstream: "anthropic", body: compatStreamUsagePartialStream, end: "gone"}, 0, ""},
		{messagesStreamErrorCase{name: "client gone after a forward ping", upstream: "responses", end: "gone", keepalive: 1}, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveMessagesStreamError(t, tc.messagesStreamErrorCase)

			body := rec.Body.String()
			messagesStreamErrorEvents(t, body)
			require.Equal(t, tc.body != "", strings.Contains(body, "partial"), body)
			require.Equal(t, tc.wantErrors, strings.Count(body, "event: error"), body)
			require.NotContains(t, body, "Upstream request failed")
			if tc.wantOps == "" {
				require.Zero(t, OpsErrorLogEnqueuedTotal())
				return
			}
			require.Equal(t, int64(1), OpsErrorLogEnqueuedTotal())
			require.Equal(t, tc.wantOps, (<-opsErrorLogQueue).entry.ErrorMessage)
		})
	}
}

func TestOpenAIMessagesStreamErrorNotAddedToFinishedStream(t *testing.T) {
	const split = "data: {\ndata: \"type\":\"message_stop\"}\n"
	for name, last := range map[string]string{
		"DONE":                              "data: [DONE]\n",
		"DONE, no newline":                  "data: [DONE]",
		"message_stop, no newline":          "event: message_stop\n" + `data: {"type":"message_stop"}`,
		"split message_stop":                "event: message_stop\n" + split,
		"split message_stop, no event line": split,
	} {
		for _, blank := range []string{"", "\n"} {
			for _, end := range []string{"cut", "close", "idle"} {
				if (blank != "" || end == "idle") && !strings.HasSuffix(last, "\n") {
					continue
				}
				t.Run(name+"/"+strings.TrimSpace(end+" "+strings.Repeat("blank line", len(blank))), func(t *testing.T) {
					rec := serveMessagesStreamError(t, messagesStreamErrorCase{upstream: "anthropic", body: compatStreamUsagePartialStream + last + blank, end: end})

					require.Equal(t, compatStreamUsagePartialStream+strings.TrimSuffix(last, "\n")+"\n\n", rec.Body.String())
					require.Zero(t, OpsErrorLogEnqueuedTotal())
				})
			}
		}
	}
}

func TestOpenAIMessagesStreamErrorNotAppendedToJSON(t *testing.T) {
	for _, upstream := range []string{"anthropic", "chat"} {
		t.Run(upstream, func(t *testing.T) {
			rec := serveMessagesStreamError(t, messagesStreamErrorCase{upstream: upstream, body: `{"content":"longer than the limit"}`, plain: true})

			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
			require.True(t, gjson.Valid(rec.Body.String()), rec.Body.String())
			require.Equal(t, "Upstream response too large", gjson.Get(rec.Body.String(), "error.message").String())
			require.Equal(t, int64(1), OpsErrorLogEnqueuedTotal())
		})
	}
}
