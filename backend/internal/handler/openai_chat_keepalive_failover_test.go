//go:build unit

package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const chatKeepaliveEmptyStop = `data: {"type":"response.completed","response":{"id":"resp_pc","object":"response","model":"gpt-5.4","status":"completed","output":[]}}` + "\n\n"

// chatKeepaliveStallThenEnd spans two ticks: the first one can land just short of
// the idle interval measured from the response.created event.
func chatKeepaliveStallThenEnd(terminal string) *http.Response {
	pr, pw := io.Pipe()
	go func() {
		_, _ = io.WriteString(pw, preContentHandlerCreated)
		time.Sleep(2300 * time.Millisecond)
		_, _ = io.WriteString(pw, terminal)
		_ = pw.Close()
	}()
	return preContentSSEResponse(pr)
}

// serveChatKeepaliveFailover stalls the first account past a keepalive, ends it
// with terminal, and lets any later account succeed. The request is large enough
// (>= 64 KiB) for the silent-refusal detector to hold back the role chunk, so the
// keepalive is the only thing written.
func serveChatKeepaliveFailover(t *testing.T, accountCount int, terminal string) (*httptest.ResponseRecorder, *preContentFailoverUpstream) {
	t.Helper()
	return serveMessagesScenario(t, preContentFailoverScenario{
		path:     "/v1/chat/completions",
		accounts: preContentAccounts(accountCount),
		requestBody: `{"model":"gpt-5.4","messages":[{"role":"user","content":"` +
			strings.Repeat("a", 70*1024) + `"}],"stream":true}`,
		respond: func(call int) (*http.Response, error) {
			if call == 1 {
				return chatKeepaliveStallThenEnd(terminal), nil
			}
			return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerSuccess))), nil
		},
	})
}

func TestOpenAIChatFailsOverAfterKeepaliveOnlyWrite(t *testing.T) {
	for _, tt := range []struct {
		name     string
		terminal string
	}{
		{name: "upstream failure", terminal: preContentHandlerFailed},
		{name: "silent refusal", terminal: chatKeepaliveEmptyStop},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec, upstream := serveChatKeepaliveFailover(t, 2, tt.terminal)

			body := rec.Body.String()
			require.Equal(t, 2, upstream.calls(), "body: %q", body)
			require.True(t, strings.HasPrefix(body, ":\n\n"), "body: %q", body)
			require.Contains(t, body, "answer from second account")
			require.NotContains(t, body, "event: error")
			require.Equal(t, 1, strings.Count(body, "data: [DONE]"), "body: %q", body)
		})
	}
}

func TestOpenAIChatKeepaliveThenFailoverExhaustedEndsWithSSEError(t *testing.T) {
	rec, upstream := serveChatKeepaliveFailover(t, 1, preContentHandlerFailed)

	body := rec.Body.String()
	require.Equal(t, 1, upstream.calls(), "body: %q", body)
	require.True(t, strings.HasPrefix(body, ":\n\n"), "body: %q", body)
	require.Contains(t, body, "event: error\ndata: {")
	requireNoBareJSONLine(t, body)
}

func requireNoBareJSONLine(t *testing.T, body string) {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		require.False(t, strings.HasPrefix(line, "{"), "bare JSON line in SSE body: %q", line)
	}
}

// The second account's plain HTTP 400 must not be appended to the SSE body as JSON.
func TestOpenAIChatKeepaliveThenSecondAccountHTTPErrorIsSSE(t *testing.T) {
	rec, upstream := serveMessagesScenario(t, preContentFailoverScenario{
		path:        "/v1/chat/completions",
		accounts:    preContentAccounts(2),
		requestBody: `{"model":"gpt-5.4","messages":[{"role":"user","content":"` + strings.Repeat("a", 70*1024) + `"}],"stream":true}`,
		respond: func(call int) (*http.Response, error) {
			if call == 1 {
				return chatKeepaliveStallThenEnd(preContentHandlerFailed), nil
			}
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"bad tool schema"}}`)),
			}, nil
		},
	})

	body := rec.Body.String()
	require.Equal(t, 2, upstream.calls(), "body: %q", body)
	require.Equal(t, 1, strings.Count(body, `"error":`), "body: %q", body)
	require.Contains(t, body, "data: {\"error\":")
	requireNoBareJSONLine(t, body)
}

// Composite pools delegate OpenAI accounts to the same chat stream, so their
// handler has to tell keepalives from output as well.
func TestCompositePoolChatKeepaliveFailover(t *testing.T) {
	for _, tt := range []struct {
		name  string
		count int
	}{
		{name: "switches account", count: 2},
		{name: "exhausted ends with SSE error", count: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var accounts []*service.Account
			for _, account := range preContentAccounts(tt.count) {
				account.Credentials["base_url"] = "https://upstream.example"
				account.AccountGroups = []service.AccountGroup{{AccountID: account.ID, GroupID: 41011}}
				accounts = append(accounts, &account)
			}
			h := newCompositePoolMessagesHarness(t, accounts)
			h.handler.cfg.Gateway.StreamKeepaliveInterval = 1
			h.openAIUpstream.respond = func(_ compositePoolUpstreamCall, index int) *http.Response {
				if index == 0 {
					return chatKeepaliveStallThenEnd(preContentHandlerFailed)
				}
				return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerSuccess)))
			}
			c, rec := h.newRequest(t, "/v1/chat/completions",
				`{"model":"gpt-5.4","stream":true,"messages":[{"role":"user","content":"`+strings.Repeat("a", 70*1024)+`"}]}`,
				service.PlatformAnthropic, service.PlatformOpenAI)
			h.handler.ChatCompletions(c)

			body := rec.Body.String()
			require.Len(t, h.openAIUpstream.snapshot(), tt.count, "body: %q", body)
			require.True(t, strings.HasPrefix(body, ":\n\n"), "body: %q", body)
			requireNoBareJSONLine(t, body)
			if tt.count > 1 {
				require.Contains(t, body, "answer from second account")
				require.NotContains(t, body, `"error":`)
				return
			}
			require.Contains(t, body, `"error":{`)
		})
	}
}

func TestCompositePoolMessagesAndResponsesKeepaliveFailover(t *testing.T) {
	t.Run("messages_delegated_switches_account_after_ping", func(t *testing.T) {
		for _, tt := range []struct {
			name  string
			count int
		}{
			{name: "switches account", count: 2},
			{name: "exhausted ends with error event", count: 1},
		} {
			t.Run(tt.name, func(t *testing.T) {
				var accounts []*service.Account
				for _, account := range preContentAccounts(tt.count) {
					account.Credentials["base_url"] = "https://upstream.example"
					account.AccountGroups = []service.AccountGroup{{AccountID: account.ID, GroupID: 41011}}
					accounts = append(accounts, &account)
				}
				h := newCompositePoolMessagesHarness(t, accounts)
				h.group.AllowMessagesDispatch = true
				h.handler.cfg.Gateway.StreamKeepaliveInterval = 1
				h.openAIUpstream.respond = func(_ compositePoolUpstreamCall, index int) *http.Response {
					if index == 0 {
						return chatKeepaliveStallThenEnd(preContentHandlerFailed)
					}
					return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerSuccess)))
				}
				c, rec := h.newRequest(t, "/v1/messages",
					`{"model":"gpt-5.4","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`,
					service.PlatformAnthropic, service.PlatformOpenAI)
				h.handler.Messages(c)

				body := rec.Body.String()
				require.Len(t, h.openAIUpstream.snapshot(), tt.count, "body: %q", body)
				require.Contains(t, body, "event: ping")
				requireNoBareJSONLine(t, body)
				if tt.count > 1 {
					require.Contains(t, body, "answer from second account")
					require.NotContains(t, body, "event: error")
					return
				}
				require.Contains(t, body, "event: error")
			})
		}
	})

	t.Run("responses_delegated_switches_and_exhausted_emits_sse", func(t *testing.T) {
		for _, tt := range []struct {
			name  string
			count int
		}{
			{name: "switches account", count: 2},
			{name: "exhausted ends with response.failed", count: 1},
		} {
			t.Run(tt.name, func(t *testing.T) {
				var accounts []*service.Account
				for _, account := range preContentAccounts(tt.count) {
					account.Credentials["base_url"] = "https://upstream.example"
					account.AccountGroups = []service.AccountGroup{{AccountID: account.ID, GroupID: 41011}}
					accounts = append(accounts, &account)
				}
				h := newCompositePoolMessagesHarness(t, accounts)
				h.handler.cfg.Gateway.StreamKeepaliveInterval = 1
				h.openAIUpstream.respond = func(_ compositePoolUpstreamCall, index int) *http.Response {
					if index == 0 {
						return chatKeepaliveStallThenEnd(preContentHandlerFailed)
					}
					return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerSuccess)))
				}
				c, rec := h.newRequest(t, "/v1/responses",
					`{"model":"gpt-5.4","stream":true,"input":"hello"}`,
					service.PlatformAnthropic, service.PlatformOpenAI)
				h.handler.Responses(c)

				body := rec.Body.String()
				require.Len(t, h.openAIUpstream.snapshot(), tt.count, "body: %q", body)
				require.True(t, strings.HasPrefix(body, ":\n\n") || strings.HasPrefix(body, ": keepalive\n\n"), "body: %q", body)
				requireNoBareJSONLine(t, body)
				if tt.count > 1 {
					require.Contains(t, body, "answer from second account")
					require.NotContains(t, body, "event: response.failed")
					return
				}
				require.Contains(t, body, "event: response.failed")
			})
		}
	})

	t.Run("streaming_aware_helpers_emit_sse_when_stream_started", func(t *testing.T) {
		h := &GatewayHandler{}

		recCC := httptest.NewRecorder()
		cCC, _ := gin.CreateTestContext(recCC)
		cCC.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		cCC.Header("Content-Type", "text/event-stream")
		_, _ = cCC.Writer.Write([]byte(":\n\n"))
		h.chatCompletionsStreamingAwareError(cCC, http.StatusServiceUnavailable, "api_error", "No available accounts", true)
		requireNoBareJSONLine(t, recCC.Body.String())
		require.Contains(t, recCC.Body.String(), `"No available accounts"`)

		recRes := httptest.NewRecorder()
		cRes, _ := gin.CreateTestContext(recRes)
		cRes.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		cRes.Header("Content-Type", "text/event-stream")
		_, _ = cRes.Writer.Write([]byte(":\n\n"))
		h.responsesStreamingAwareError(cRes, http.StatusServiceUnavailable, "api_error", "No available accounts", true)
		requireNoBareJSONLine(t, recRes.Body.String())
		require.Contains(t, recRes.Body.String(), "event: response.failed")
		require.Contains(t, recRes.Body.String(), `"No available accounts"`)
	})

	t.Run("error_responses_after_committed_slot_wait_ping_emit_sse_across_endpoints", func(t *testing.T) {
		h := &GatewayHandler{}

		// /v1/chat/completions direct chatCompletionsErrorResponse after user-slot ping
		recCC := httptest.NewRecorder()
		cCC, _ := gin.CreateTestContext(recCC)
		cCC.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		cCC.Header("Content-Type", "text/event-stream")
		_, _ = cCC.Writer.Write([]byte(":\n\n"))
		h.chatCompletionsErrorResponse(cCC, http.StatusForbidden, "billing_error", "insufficient balance")
		requireNoBareJSONLine(t, recCC.Body.String())
		require.Contains(t, recCC.Body.String(), "event: error\n")
		require.Contains(t, recCC.Body.String(), `"insufficient balance"`)

		// /v1/responses direct responsesErrorResponse after user-slot ping
		recRes := httptest.NewRecorder()
		cRes, _ := gin.CreateTestContext(recRes)
		cRes.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		cRes.Header("Content-Type", "text/event-stream")
		_, _ = cRes.Writer.Write([]byte(":\n\n"))
		h.responsesErrorResponse(cRes, http.StatusForbidden, "billing_error", "insufficient balance")
		requireNoBareJSONLine(t, recRes.Body.String())
		require.Contains(t, recRes.Body.String(), "event: response.failed\n")
		require.Contains(t, recRes.Body.String(), `"insufficient balance"`)

		// /v1/messages direct errorResponse after user-slot ping
		recMsg := httptest.NewRecorder()
		cMsg, _ := gin.CreateTestContext(recMsg)
		cMsg.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		cMsg.Header("Content-Type", "text/event-stream")
		_, _ = cMsg.Writer.Write([]byte("event: ping\ndata: {\"type\":\"ping\"}\n\n"))
		h.errorResponse(cMsg, http.StatusForbidden, "permission_error", "This group does not allow /v1/messages dispatch")
		requireNoBareJSONLine(t, recMsg.Body.String())
		require.Contains(t, recMsg.Body.String(), "event: error\n")
		require.Contains(t, recMsg.Body.String(), `"This group does not allow /v1/messages dispatch"`)
	})
}
