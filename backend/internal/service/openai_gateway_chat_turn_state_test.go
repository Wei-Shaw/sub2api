//go:build unit

package service

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newChatTurnStateContext(stream bool) (*gin.Context, *httptest.ResponseRecorder, []byte) {
	body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"stream":%t}`, stream))
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("session-id", "chat-session")
	c.Set("api_key", &APIKey{ID: 7})
	return c, rec, body
}

func chatTurnStateResponse(state string) *http.Response {
	resp := openAICompatSSECompletedResponse("resp_chat", "gpt-5.4")
	resp.Header.Set(openAICodexTurnStateHeader, state)
	return resp
}

func TestChatCompletionsTurnStateCommitAndReplay(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			cache := newSharedTurnCache(t)
			upstream := &httpUpstreamRecorder{resp: chatTurnStateResponse("turn-A")}
			a := &OpenAIGatewayService{cache: cache, httpUpstream: upstream}
			b := &OpenAIGatewayService{cache: cache, httpUpstream: upstream}
			t.Cleanup(a.CloseOpenAIWSPool)
			t.Cleanup(b.CloseOpenAIWSPool)
			one, two := newCodexMaxOutputTokensTestOAuthAccount(), newCodexMaxOutputTokensTestOAuthAccount()
			two.ID++
			c, rec, body := newChatTurnStateContext(stream)
			_, err := a.ForwardAsChatCompletions(t.Context(), c, one, body, "key", "")
			require.NoError(t, err)
			require.Empty(t, upstream.lastReq.Header.Get(openAICodexTurnStateHeader))
			require.Equal(t, "turn-A", rec.Result().Header.Get(openAICodexTurnStateHeader))
			require.Equal(t, one.ID, cache.origins[openAICodexTurnStateSeed(c)])
			if stream {
				require.Contains(t, rec.Body.String(), "data: [DONE]")
			} else {
				require.Contains(t, rec.Result().Header.Get("Content-Type"), "application/json")
			}

			forward := func(account *Account, echo string) string {
				t.Helper()
				c, _, body := newChatTurnStateContext(stream)
				if echo != "" {
					c.Request.Header.Set(openAICodexTurnStateHeader, echo)
				}
				upstream.resp = chatTurnStateResponse("")
				_, err := b.ForwardAsChatCompletions(t.Context(), c, account, body, "key", "")
				require.NoError(t, err)
				return upstream.lastReq.Header.Get(openAICodexTurnStateHeader)
			}
			require.Equal(t, "turn-A", forward(one, ""), "standard client on a second gateway")
			require.Equal(t, "client-value", forward(one, "client-value"), "client echo takes precedence")
			require.Empty(t, forward(two, "turn-A"), "failover must strip the old account's echo")
			require.Empty(t, forward(two, ""), "no cross-account auto-replay")
			a.bindOpenAICompatSessionTurnState(t.Context(), c, two, "key", "turn-B")
			require.Equal(t, "turn-B", forward(two, "turn-A"), "after stripping, replay only the new account's state")
		})
	}
}

func TestChatCompletionsTurnStateWithoutSessionHeader(t *testing.T) {
	cache := newSharedTurnCache(t)
	account := newCodexMaxOutputTokensTestOAuthAccount()
	for _, attempt := range []struct {
		accountID            int64
		echo, upstream, want string
	}{
		{1, "", "from-A", ""},
		{1, "", "", "from-A"},
		{1, "client-A", "", "client-A"},
		{2, "from-A", "", ""},
	} {
		account.ID = attempt.accountID
		c, _, body := newChatTurnStateContext(true)
		c.Request.Header.Del("session-id")
		c.Request.Header.Set(openAICodexTurnStateHeader, attempt.echo)
		upstream := &httpUpstreamRecorder{resp: chatTurnStateResponse(attempt.upstream)}
		s := &OpenAIGatewayService{cache: cache, httpUpstream: upstream}
		t.Cleanup(s.CloseOpenAIWSPool)
		_, err := s.ForwardAsChatCompletions(t.Context(), c, account, body, "cache-key-only", "")
		require.NoError(t, err)
		require.Equal(t, attempt.want, upstream.lastReq.Header.Get(openAICodexTurnStateHeader))
		require.Empty(t, openAICodexTurnStateSeed(c), "the attempt must not leak its key into a later route")
	}
}

func TestChatCompletionsTurnStateNonCodex(t *testing.T) {
	for _, stream := range []bool{false, true} {
		c, rec, body := newChatTurnStateContext(stream)
		cache := newSharedTurnCache(t)
		account := structuredInputRetryTestAccount()
		upstream := &httpUpstreamRecorder{resp: chatTurnStateResponse("private")}
		s := &OpenAIGatewayService{
			cfg: structuredInputRetryTestConfig(), cache: cache, httpUpstream: upstream,
			responseHeaderFilter: responseheaders.CompileHeaderFilter(config.ResponseHeaderConfig{
				Enabled: true, AdditionalAllowed: []string{openAICodexTurnStateHeader},
			}),
		}
		t.Cleanup(s.CloseOpenAIWSPool)
		_, err := s.ForwardAsChatCompletions(t.Context(), c, account, body, "key", "")
		require.NoError(t, err)
		require.Equal(t, "/v1/responses", upstream.lastReq.URL.Path)
		require.Empty(t, rec.Result().Header.Get(openAICodexTurnStateHeader))
		require.Empty(t, cache.compat)
		require.Empty(t, cache.origins)
	}
}

func TestChatCompletionsTurnStateFailedAttempt(t *testing.T) {
	for _, stream := range []bool{false, true} {
		c, rec, body := newChatTurnStateContext(stream)
		cache := newSharedTurnCache(t)
		resp := chatTurnStateResponse("discard")
		resp.Body = io.NopCloser(strings.NewReader(preContentFailoverFailed))
		s := &OpenAIGatewayService{cache: cache, httpUpstream: &httpUpstreamRecorder{resp: resp}}
		t.Cleanup(s.CloseOpenAIWSPool)
		_, err := s.ForwardAsChatCompletions(t.Context(), c, newCodexMaxOutputTokensTestOAuthAccount(), body, "key", "")
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.False(t, c.Writer.Written())
		require.Empty(t, rec.Header().Get(openAICodexTurnStateHeader))
		require.Empty(t, cache.compat)
		require.Empty(t, cache.origins)
		require.Zero(t, s.openaiCompatSessionResponses.ItemCount())
		_, ok := s.openaiCodexTurnStateOrigins.Load(openAICodexTurnStateSeed(c))
		require.False(t, ok)
	}
}

func TestChatCompletionsTurnStateRejectedFieldRetry(t *testing.T) {
	c, rec, _ := newChatTurnStateContext(false)
	body := []byte(`{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"hi"}],"max_tokens":32,"stream":false}`)
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	rejected := newOpenAIRejectedFieldTestResponse(http.StatusBadRequest, `{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: max_output_tokens","param":"max_output_tokens","type":"invalid_request_error"}}`)
	rejected.Header.Set(openAICodexTurnStateHeader, "discard")
	cache := newSharedTurnCache(t)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{rejected, chatTurnStateResponse("")}}
	cfg := &config.Config{}
	cfg.Gateway.MinOutputTokens = 16
	s := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, cache: cache}
	t.Cleanup(s.CloseOpenAIWSPool)
	_, err := s.ForwardAsChatCompletions(t.Context(), c, newCodexMaxOutputTokensTestOAuthAccount(), body, "key", "")
	require.NoError(t, err)
	require.Len(t, upstream.requests, 2)
	require.Empty(t, upstream.lastReq.Header.Get(openAICodexTurnStateHeader))
	require.Empty(t, rec.Result().Header.Get(openAICodexTurnStateHeader))
	require.Empty(t, cache.compat)
	require.Empty(t, cache.origins)
}

func TestChatCompletionsTurnStateKeepalive(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		failover, nonCodexFirst bool
	}{
		{"direct", false, false},
		{"codex-failover", true, false},
		{"non-codex-to-codex", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, rec, body := newChatTurnStateContext(true)
				cache := newSharedTurnCache(t)
				account := newCodexMaxOutputTokensTestOAuthAccount()
				cfg := structuredInputRetryTestConfig()
				if tc.nonCodexFirst {
					account = structuredInputRetryTestAccount()
				}
				cfg.Gateway.StreamKeepaliveInterval = 1
				first := chatTurnStateResponse("first")
				terminal := first.Body
				if tc.failover {
					terminal = io.NopCloser(strings.NewReader(preContentFailoverFailed))
				}
				reader, writer := io.Pipe()
				first.Body = reader
				go func() {
					defer writer.Close()
					time.Sleep(2200 * time.Millisecond)
					_, _ = io.Copy(writer, terminal)
				}()
				upstream := &httpUpstreamRecorder{resp: first}
				s := &OpenAIGatewayService{cfg: cfg, cache: cache, httpUpstream: upstream}
				defer s.CloseOpenAIWSPool()
				_, err := s.ForwardAsChatCompletions(t.Context(), c, account, body, "key", "")
				require.True(t, strings.HasPrefix(rec.Body.String(), ":\n\n"))
				want := "first"
				if tc.failover {
					var retry *UpstreamFailoverError
					require.ErrorAs(t, err, &retry)
					require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c))
					require.Empty(t, rec.Header().Get(openAICodexTurnStateHeader))
					require.Empty(t, cache.compat)
					require.Empty(t, cache.origins)
					want = "winner"
					account = newCodexMaxOutputTokensTestOAuthAccount()
					account.ID++
					upstream.resp = chatTurnStateResponse(want)
					_, err = s.ForwardAsChatCompletions(t.Context(), c, account, body, "key", "")
				}
				require.NoError(t, err)
				require.Contains(t, rec.Body.String(), "data: [DONE]")
				res := rec.Result()
				require.Empty(t, res.Header.Get(openAICodexTurnStateHeader), "keepalive cannot publish an uncommitted account's state")
				if tc.nonCodexFirst {
					require.Empty(t, res.Header.Get("Trailer"))
					require.Equal(t, want, rec.Header().Get(http.TrailerPrefix+http.CanonicalHeaderKey(openAICodexTurnStateHeader)))
				}
				require.Equal(t, want, res.Trailer.Get(openAICodexTurnStateHeader))
				require.Equal(t, want, s.getOpenAICompatSessionTurnState(t.Context(), c, account, "key"))
				require.Equal(t, account.ID, cache.origins[openAICodexTurnStateSeed(c)])
				require.Len(t, cache.compat, 1)
			})
		})
	}
}

func TestMessagesExplicitKeyReplaysTurnStateOutsideAutoInjection(t *testing.T) {
	const model = "gpt-4o"
	account := newCodexMaxOutputTokensTestOAuthAccount()
	first := openAICompatSSECompletedResponse("first", model)
	first.Header.Set(openAICodexTurnStateHeader, "messages-turn")
	upstream := &httpUpstreamRecorder{responses: []*http.Response{first, openAICompatSSECompletedResponse("next", model)}}
	s := &OpenAIGatewayService{httpUpstream: upstream}
	t.Cleanup(s.CloseOpenAIWSPool)
	for _, want := range []string{"", "messages-turn"} {
		_, c, body := newPreContentContext()
		result, err := s.ForwardAsAnthropic(t.Context(), c, account, body, "explicit-key", model)
		require.NoError(t, err)
		require.Equal(t, model, result.UpstreamModel)
		require.False(t, shouldAutoInjectPromptCacheKeyForCompat(result.UpstreamModel))
		require.Equal(t, want, upstream.lastReq.Header.Get(openAICodexTurnStateHeader))
	}
}

func TestMessagesTurnStateFailedAttempt(t *testing.T) {
	_, c, body := newPreContentContext()
	resp := chatTurnStateResponse("discard")
	resp.Body = io.NopCloser(strings.NewReader(preContentCreatedFrame + preContentFailoverFailed))
	s := &OpenAIGatewayService{httpUpstream: &httpUpstreamRecorder{resp: resp}}
	t.Cleanup(s.CloseOpenAIWSPool)
	account := newCodexMaxOutputTokensTestOAuthAccount()
	s.bindOpenAICompatSessionTurnState(t.Context(), c, account, "key", "last-good")
	_, err := s.ForwardAsAnthropic(t.Context(), c, account, body, "key", "gpt-4o")
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, "last-good", s.getOpenAICompatSessionTurnState(t.Context(), c, account, "key"))
}
