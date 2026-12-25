//go:build unit

package service

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChatCompletionsCodexSessionIdentity(t *testing.T) {
	upstream := &httpUpstreamRecorder{}
	s := &OpenAIGatewayService{httpUpstream: upstream}
	t.Cleanup(s.CloseOpenAIWSPool)
	forward := func(account *Account, apiKeyID int64, key, conversation string) string {
		t.Helper()
		c, _, body := newChatTurnStateContext(false)
		c.Set("api_key", &APIKey{ID: apiKeyID})
		c.Request.Header.Set("session-id", key)
		if conversation != "" {
			c.Request.Header.Set("conversation_id", conversation)
		}
		upstream.resp = chatTurnStateResponse("")
		_, err := s.ForwardAsChatCompletions(t.Context(), c, account, body, key, "")
		require.NoError(t, err)
		id := gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String()
		parsed, err := uuid.Parse(id)
		require.NoError(t, err)
		require.Equal(t, uuid.Version(4), parsed.Version())
		h := upstream.lastReq.Header
		require.Equal(t, id, h.Get("session_id"))
		require.NotEqual(t, key, id)
		if conversation == "" {
			require.NotContains(t, h, http.CanonicalHeaderKey("conversation_id"))
		} else {
			require.Equal(t, id, h.Get("conversation_id"))
			require.NotEqual(t, conversation, h.Get("conversation_id"))
		}
		if key != "" {
			require.Equal(t, scopeCodexAccountIdentityValue(account, apiKeyID, "session", key), id)
		}
		return id
	}
	one, two := newCodexMaxOutputTokensTestOAuthAccount(), newCodexMaxOutputTokensTestOAuthAccount()
	two.ID++
	two.Credentials["chatgpt_account_id"] = "different-account"
	first := forward(one, 7, "session", "")
	require.Equal(t, first, forward(one, 7, "session", "client-conversation"))
	require.NotEqual(t, first, forward(two, 7, "session", ""))
	require.NotEqual(t, first, forward(one, 8, "session", ""))
	require.NotEqual(t, first, forward(one, 7, "another-session", ""))
	auto := forward(one, 7, "", "")
	require.Equal(t, auto, forward(one, 7, "", ""))
	forward(openAISetupTokenCompatAccount(81), 7, "session", "")
}

func TestChatCompletionsCodexFingerprintFailover(t *testing.T) {
	for _, mode := range []string{"device", "session", "full"} {
		t.Run(mode, func(t *testing.T) {
			c, _, body := newChatTurnStateContext(false)
			c.Request.Header.Set("session_id", "other-client-session")
			c.Request.Header.Set(openAIWSTurnMetadataHeader, `{"turn_id":"client-turn"}`)
			first := newCodexMaxOutputTokensTestOAuthAccount()
			first.Extra = map[string]any{codexFingerprintModeExtraKey: mode, codexFingerprintSeedExtraKey: testCodexFingerprintSeed}
			next := newCodexMaxOutputTokensTestOAuthAccount()
			next.ID++
			next.Credentials["chatgpt_account_id"] = "different-account"
			failed := chatTurnStateResponse("failed")
			failed.Body = io.NopCloser(strings.NewReader(preContentFailoverFailed))
			upstream := &httpUpstreamRecorder{responses: []*http.Response{failed, chatTurnStateResponse("winner")}}
			s := &OpenAIGatewayService{httpUpstream: upstream}
			t.Cleanup(s.CloseOpenAIWSPool)
			_, err := s.ForwardAsChatCompletions(t.Context(), c, first, body, "key", "")
			var retry *UpstreamFailoverError
			require.ErrorAs(t, err, &retry)
			fp := stagedCodexFingerprintIDs(c, first)
			require.NotNil(t, fp)
			h := upstream.lastReq.Header
			key := gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String()
			require.Equal(t, fp.installationID, h.Get("x-codex-installation-id"))
			require.Equal(t, fp.installationID, gjson.GetBytes(upstream.lastBody, "client_metadata.x-codex-installation-id").String())
			require.Equal(t, key, h.Get("session_id"))
			require.Equal(t, key, h.Get("session-id"))
			require.Equal(t, key, gjson.GetBytes(upstream.lastBody, "client_metadata.session_id").String())
			require.Empty(t, h.Get("conversation_id"))
			if mode == "device" {
				require.Equal(t, scopeCodexAccountIdentityValue(first, 7, "prompt-cache", "key"), key)
			} else {
				require.Equal(t, fp.sessionID, key)
				require.Equal(t, fp.threadID, h.Get("thread-id"))
				require.NotEmpty(t, fp.turnID)
				require.Equal(t, fp.turnID, gjson.Get(h.Get(openAIWSTurnMetadataHeader), "turn_id").String())
				require.Equal(t, fp.turnID, gjson.GetBytes(upstream.lastBody, "client_metadata.turn_id").String())
			}
			_, err = s.ForwardAsChatCompletions(t.Context(), c, next, body, "key", "")
			require.NoError(t, err)
			snapshot, exists := c.Get(codexFingerprintIDsContextKey)
			require.True(t, exists)
			require.Nil(t, snapshot, "off must overwrite the previous attempt, not just ignore the old account")
			h = upstream.lastReq.Header
			require.Empty(t, h.Get("x-codex-installation-id"))
			require.Empty(t, h.Get("thread-id"))
			require.Empty(t, h.Get(openAICodexTurnStateHeader))
			require.False(t, gjson.GetBytes(upstream.lastBody, "client_metadata.turn_id").Exists())
			require.NotEqual(t, key, h.Get("session_id"))
			require.Equal(t, h.Get("session_id"), h.Get("session-id"), "off must reconcile both inbound session headers")
			require.Equal(t, h.Get("session_id"), gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String())
			require.Equal(t, "winner", s.getOpenAICompatSessionTurnState(t.Context(), c, next, "key"))
		})
	}
}

func TestChatCompletionsCodexClientMetadataAndCLI(t *testing.T) {
	for _, tc := range []struct {
		name, userAgent, originator string
		force, want                 bool
	}{
		{"default", "my-client", "", false, false},
		{"user-agent", "codex-tui/0.146.0", "", false, true},
		{"originator", "", "codex_vscode", false, true},
		{"forced", "my-client", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, body := newChatTurnStateContext(false)
			c.Request.Header.Set("User-Agent", tc.userAgent)
			c.Request.Header.Set("originator", tc.originator)
			cfg := &config.Config{}
			cfg.Gateway.ForceCodexCLI = tc.force
			account := newCodexMaxOutputTokensTestOAuthAccount()
			account.Extra = map[string]any{"openai_device_id": "device-123"}
			upstream := &httpUpstreamRecorder{resp: chatTurnStateResponse("")}
			s := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
			t.Cleanup(s.CloseOpenAIWSPool)
			require.Equal(t, tc.want, s.chatCompletionsIsCodexCLI(c))
			_, err := s.ForwardAsChatCompletions(t.Context(), c, account, body, "key", "")
			require.NoError(t, err)
			installation := gjson.GetBytes(upstream.lastBody, "client_metadata.x-codex-installation-id").String()
			require.Equal(t, scopeCodexAccountIdentityValue(account, 7, "installation", "device-123"), installation)
		})
	}
}

func TestChatCompletionsCodexFingerprintRetry(t *testing.T) {
	c, _, _ := newChatTurnStateContext(false)
	body := []byte(`{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"hi"}],"max_tokens":32,"stream":false}`)
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	c.Request.Header.Set(openAIWSTurnMetadataHeader, "{}")
	account := newCodexMaxOutputTokensTestOAuthAccount()
	account.Extra = map[string]any{codexFingerprintModeExtraKey: "session", codexFingerprintSeedExtraKey: testCodexFingerprintSeed}
	rejected := newOpenAIRejectedFieldTestResponse(http.StatusBadRequest, `{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: max_output_tokens","param":"max_output_tokens","type":"invalid_request_error"}}`)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{rejected, chatTurnStateResponse("turn")}}
	cfg := &config.Config{}
	cfg.Gateway.MinOutputTokens = 16
	s := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	t.Cleanup(s.CloseOpenAIWSPool)
	_, err := s.ForwardAsChatCompletions(t.Context(), c, account, body, "raw-key", "")
	require.NoError(t, err)
	require.Len(t, upstream.requests, 2)
	fp := stagedCodexFingerprintIDs(c, account)
	require.NotNil(t, fp)
	for i, req := range upstream.requests {
		require.Equal(t, fp.turnID, gjson.Get(req.Header.Get(openAIWSTurnMetadataHeader), "turn_id").String())
		require.Equal(t, fp.turnID, gjson.GetBytes(upstream.bodies[i], "client_metadata.turn_id").String())
		require.Equal(t, fp.sessionID, req.Header.Get("session_id"))
		require.Equal(t, fp.sessionID, gjson.GetBytes(upstream.bodies[i], "prompt_cache_key").String())
	}
	require.Equal(t, "turn", s.getOpenAICompatSessionTurnState(t.Context(), c, account, "raw-key"))
	require.Empty(t, s.getOpenAICompatSessionTurnState(t.Context(), c, account, fp.sessionID))
}
