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
