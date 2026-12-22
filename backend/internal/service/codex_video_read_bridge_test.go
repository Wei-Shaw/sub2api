package service

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const testVideoFrameBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"

func testVideoMP4Bytes() []byte {
	box := func(typ string, parts ...[]byte) []byte {
		joined := bytes.Join(parts, nil)
		out := make([]byte, 8, 8+len(joined))
		out = append(out, joined...)
		binary.BigEndian.PutUint32(out[:4], uint32(len(out)))
		copy(out[4:8], typ)
		return out
	}
	ftyp := box("ftyp", []byte("isom\x00\x00\x02\x00isommp42"))
	hdlr := box("hdlr", make([]byte, 8), []byte("vide"), make([]byte, 13))
	moov := box("moov", box("trak", box("mdia", hdlr)))
	mdat := box("mdat", bytes.Repeat([]byte{0x5A}, 256))
	return bytes.Join([][]byte{ftyp, moov, mdat}, nil)
}

type videoBridgeTestChannelRepo struct {
	ChannelRepository
	channels  []Channel
	platforms map[int64]string
	listErr   error
}

func (r *videoBridgeTestChannelRepo) ListAll(context.Context) ([]Channel, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.channels, nil
}

func (r *videoBridgeTestChannelRepo) GetGroupPlatforms(context.Context, []int64) (map[int64]string, error) {
	return r.platforms, nil
}

type videoBridgeTestAccountRepo struct {
	AccountRepository
	accounts            []Account
	setErrorCalls       int
	listCandidatesCalls int
}

func (r *videoBridgeTestAccountRepo) ListSchedulableByGroupIDAndPlatform(_ context.Context, groupID int64, platform string) ([]Account, error) {
	var out []Account
	for _, acc := range r.accounts {
		if acc.Platform != platform || !acc.IsSchedulable() {
			continue
		}
		for _, gid := range acc.GroupIDs {
			if gid == groupID {
				out = append(out, acc)
				break
			}
		}
	}
	return out, nil
}

func (r *videoBridgeTestAccountRepo) ListSchedulableUngroupedByPlatform(_ context.Context, platform string) ([]Account, error) {
	var out []Account
	for _, acc := range r.accounts {
		if acc.Platform == platform && acc.IsSchedulable() && len(acc.GroupIDs) == 0 {
			out = append(out, acc)
		}
	}
	return out, nil
}

func (r *videoBridgeTestAccountRepo) ListModelAvailabilityCandidates(_ context.Context, groupID *int64, platforms []string, includeGrouped bool) ([]Account, error) {
	r.listCandidatesCalls++
	var out []Account
	for _, acc := range r.accounts {
		if acc.Status != StatusActive || !acc.Schedulable {
			continue
		}
		if len(platforms) > 0 {
			matched := false
			for _, p := range platforms {
				if acc.Platform == p {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		if groupID == nil {
			if !includeGrouped && len(acc.GroupIDs) > 0 {
				continue
			}
			out = append(out, acc)
			continue
		}
		for _, gid := range acc.GroupIDs {
			if gid == *groupID {
				out = append(out, acc)
				break
			}
		}
	}
	return out, nil
}

func (r *videoBridgeTestAccountRepo) SetError(context.Context, int64, string) error {
	r.setErrorCalls++
	return nil
}

type capturedVideoUpstreamReq struct {
	method            string
	url               string
	host              string
	headers           http.Header
	body              []byte
	redirectsDisabled bool
	accountID         int64
}

type scriptedVideoUpstream struct {
	mu      sync.Mutex
	reqs    []capturedVideoUpstreamReq
	handler func(req *http.Request, body []byte, seq int) (*http.Response, error)
}

func (u *scriptedVideoUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
	}
	u.mu.Lock()
	seq := len(u.reqs)
	u.reqs = append(u.reqs, capturedVideoUpstreamReq{
		method:            req.Method,
		url:               req.URL.String(),
		host:              req.Host,
		headers:           req.Header.Clone(),
		body:              body,
		redirectsDisabled: HTTPUpstreamRedirectsDisabled(req.Context()),
		accountID:         accountID,
	})
	fn := u.handler
	u.mu.Unlock()
	return fn(req, body, seq)
}

func (u *scriptedVideoUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func (u *scriptedVideoUpstream) snapshot() []capturedVideoUpstreamReq {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]capturedVideoUpstreamReq, len(u.reqs))
	copy(out, u.reqs)
	return out
}

func TestSupportsOpenAIEndpointCapabilityCodexVideoRead(t *testing.T) {
	validBase := func() *Account {
		return &Account{
			ID:       1,
			Platform: PlatformOpenAI,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"access_token":       "oauth-access-token",
				"chatgpt_account_id": "acct_123",
			},
		}
	}

	tests := []struct {
		name   string
		mutate func(*Account) *Account
		want   bool
	}{
		{
			name:   "direct openai oauth with chatgpt_account_id is supported",
			mutate: func(a *Account) *Account { return a },
			want:   true,
		},
		{
			name:   "nil account is unsupported",
			mutate: func(*Account) *Account { return nil },
			want:   false,
		},
		{
			name: "non-openai platform is unsupported",
			mutate: func(a *Account) *Account {
				a.Platform = PlatformAnthropic
				return a
			},
			want: false,
		},
		{
			name: "apikey account without explicit opt-in is unsupported",
			mutate: func(a *Account) *Account {
				a.Type = AccountTypeAPIKey
				a.Credentials = map[string]any{"api_key": "sk-test"}
				return a
			},
			want: false,
		},
		{
			name: "apikey account with explicit opt-in is supported",
			mutate: func(a *Account) *Account {
				a.Type = AccountTypeAPIKey
				a.Credentials = map[string]any{"api_key": "sk-test", "base_url": "https://relay.example.com"}
				a.Extra = map[string]any{"codex_video_read_bridge": true}
				return a
			},
			want: true,
		},
		{
			name: "apikey account with explicit opt-in and passthrough is supported",
			mutate: func(a *Account) *Account {
				a.Type = AccountTypeAPIKey
				a.Credentials = map[string]any{"api_key": "sk-test", "base_url": "https://relay.example.com"}
				a.Extra = map[string]any{"codex_video_read_bridge": true, "openai_passthrough": true}
				return a
			},
			want: true,
		},
		{
			name: "apikey account with explicit false is unsupported",
			mutate: func(a *Account) *Account {
				a.Type = AccountTypeAPIKey
				a.Credentials = map[string]any{"api_key": "sk-test"}
				a.Extra = map[string]any{"codex_video_read_bridge": false}
				return a
			},
			want: false,
		},
		{
			name: "apikey account with opt-in but responses disabled is unsupported",
			mutate: func(a *Account) *Account {
				a.Type = AccountTypeAPIKey
				a.Credentials = map[string]any{"api_key": "sk-test"}
				a.Extra = map[string]any{
					"codex_video_read_bridge": true,
					"openai_responses_mode":   "force_chat_completions",
				}
				return a
			},
			want: false,
		},
		{
			name: "apikey account with opt-in but embeddings-only capabilities is unsupported",
			mutate: func(a *Account) *Account {
				a.Type = AccountTypeAPIKey
				a.Credentials = map[string]any{
					"api_key":             "sk-test",
					"openai_capabilities": []string{"embeddings"},
				}
				a.Extra = map[string]any{"codex_video_read_bridge": true}
				return a
			},
			want: false,
		},
		{
			name: "non-openai apikey account with opt-in is unsupported",
			mutate: func(a *Account) *Account {
				a.Platform = PlatformAnthropic
				a.Type = AccountTypeAPIKey
				a.Credentials = map[string]any{"api_key": "sk-ant"}
				a.Extra = map[string]any{"codex_video_read_bridge": true}
				return a
			},
			want: false,
		},
		{
			name: "setup_token account is unsupported",
			mutate: func(a *Account) *Account {
				a.Type = AccountTypeSetupToken
				return a
			},
			want: false,
		},
		{
			name: "missing chatgpt_account_id is unsupported",
			mutate: func(a *Account) *Account {
				delete(a.Credentials, "chatgpt_account_id")
				return a
			},
			want: false,
		},
		{
			name: "openai pat credential is unsupported",
			mutate: func(a *Account) *Account {
				a.Credentials["auth_mode"] = OpenAIAuthModePersonalAccessToken
				return a
			},
			want: false,
		},
		{
			name: "agent identity account is unsupported",
			mutate: func(a *Account) *Account {
				a.Credentials["auth_mode"] = OpenAIAuthModeAgentIdentity
				return a
			},
			want: false,
		},
		{
			name: "passthrough account is unsupported",
			mutate: func(a *Account) *Account {
				a.Extra = map[string]any{"openai_passthrough": true}
				return a
			},
			want: false,
		},
		{
			name: "shadow account is unsupported",
			mutate: func(a *Account) *Account {
				parentID := int64(99)
				a.ParentAccountID = &parentID
				return a
			},
			want: false,
		},
		{
			name: "account extra override false disables capability",
			mutate: func(a *Account) *Account {
				a.Extra = map[string]any{"codex_video_read_bridge": false}
				return a
			},
			want: false,
		},
		{
			name: "nested openai override false disables capability",
			mutate: func(a *Account) *Account {
				a.Extra = map[string]any{
					"openai": map[string]any{"codex_video_read_bridge_enabled": false},
				}
				return a
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			acc := tt.mutate(validBase())
			require.Equal(t, tt.want, acc.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityCodexVideoRead))
		})
	}
}

func TestCodexVideoReadBridgeFeatureGatePrecedence(t *testing.T) {
	ctx := context.Background()
	groupID := int64(501)
	openAIKey := &APIKey{
		ID:      11,
		GroupID: &groupID,
		Group:   &Group{ID: groupID, Platform: PlatformOpenAI},
	}
	anthropicKey := &APIKey{
		ID:      12,
		GroupID: &groupID,
		Group:   &Group{ID: groupID, Platform: PlatformAnthropic},
	}

	makeService := func(global bool, channelOverride *bool, accounts []Account) *OpenAIGatewayService {
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = global

		var channelSvc *ChannelService
		if channelOverride != nil {
			channelSvc = NewChannelService(&videoBridgeTestChannelRepo{
				channels: []Channel{{
					ID:       1,
					Status:   StatusActive,
					GroupIDs: []int64{groupID},
					FeaturesConfig: map[string]any{
						"codex_video_read_bridge": *channelOverride,
					},
				}},
				platforms: map[int64]string{groupID: PlatformOpenAI},
			}, nil, nil, nil, nil)
		}
		return &OpenAIGatewayService{
			cfg:            cfg,
			channelService: channelSvc,
			accountRepo:    &videoBridgeTestAccountRepo{accounts: accounts},
		}
	}

	boolPtr := func(v bool) *bool { return &v }
	oauthAccount := func(override *bool) *Account {
		acc := &Account{
			ID:          101,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			GroupIDs:    []int64{groupID},
			Credentials: map[string]any{
				"access_token":       "tok",
				"chatgpt_account_id": "acct_1",
			},
		}
		if override != nil {
			acc.Extra = map[string]any{"codex_video_read_bridge": *override}
		}
		return acc
	}

	t.Run("default global false", func(t *testing.T) {
		svc := makeService(false, nil, nil)
		require.False(t, svc.IsCodexVideoReadBridgeEnabled(ctx, oauthAccount(nil), openAIKey))
		require.False(t, svc.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, openAIKey))
	})

	t.Run("global true", func(t *testing.T) {
		svc := makeService(true, nil, nil)
		require.True(t, svc.IsCodexVideoReadBridgeEnabled(ctx, oauthAccount(nil), openAIKey))
		require.True(t, svc.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, openAIKey))
		require.False(t, svc.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, anthropicKey))
	})

	t.Run("channel override beats global", func(t *testing.T) {
		svcEnable := makeService(false, boolPtr(true), nil)
		require.True(t, svcEnable.IsCodexVideoReadBridgeEnabled(ctx, oauthAccount(nil), openAIKey))
		require.True(t, svcEnable.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, openAIKey))

		svcDisable := makeService(true, boolPtr(false), nil)
		require.False(t, svcDisable.IsCodexVideoReadBridgeEnabled(ctx, oauthAccount(nil), openAIKey))
		require.False(t, svcDisable.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, openAIKey))
	})

	t.Run("account override beats channel and global", func(t *testing.T) {
		optInAcc := *oauthAccount(boolPtr(true))
		svc := makeService(false, boolPtr(false), []Account{optInAcc})
		require.True(t, svc.IsCodexVideoReadBridgeEnabled(ctx, &optInAcc, openAIKey))
		require.True(t, svc.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, openAIKey))

		optOutAcc := *oauthAccount(boolPtr(false))
		svcGlobalOn := makeService(true, boolPtr(true), []Account{optOutAcc})
		require.False(t, svcGlobalOn.IsCodexVideoReadBridgeEnabled(ctx, &optOutAcc, openAIKey))
	})

	t.Run("apikey account requires explicit opt-in and never inherits channel or global", func(t *testing.T) {
		apiKeyDefault := Account{
			ID:          201,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Status:      StatusActive,
			Schedulable: true,
			GroupIDs:    []int64{groupID},
			Credentials: map[string]any{"api_key": "sk-default"},
		}
		svcGlobalOn := makeService(true, boolPtr(true), []Account{apiKeyDefault})
		require.False(t, svcGlobalOn.IsCodexVideoReadBridgeEnabled(ctx, &apiKeyDefault, openAIKey))
		require.Equal(t, "video_read_bridge_disabled", openAIVideoReadAccountBridgeVetoReason(ctx, svcGlobalOn, &groupID, &apiKeyDefault))

		apiKeyOptIn := Account{
			ID:          202,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Status:      StatusActive,
			Schedulable: true,
			GroupIDs:    []int64{groupID},
			Credentials: map[string]any{"api_key": "sk-optin"},
			Extra:       map[string]any{"codex_video_read_bridge": true},
		}
		svcGlobalOff := makeService(false, boolPtr(false), []Account{apiKeyOptIn})
		require.True(t, svcGlobalOff.IsCodexVideoReadBridgeEnabled(ctx, &apiKeyOptIn, openAIKey))
		require.Empty(t, openAIVideoReadAccountBridgeVetoReason(ctx, svcGlobalOff, &groupID, &apiKeyOptIn))
		require.True(t, svcGlobalOff.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, openAIKey))
		require.False(t, svcGlobalOff.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, anthropicKey))

		// An API key account whose Responses API is disabled must not enable group staging.
		apiKeyChatOnly := apiKeyOptIn
		apiKeyChatOnly.Extra = map[string]any{
			"codex_video_read_bridge": true,
			"openai_responses_mode":   "force_chat_completions",
		}
		svcChatOnly := makeService(false, nil, []Account{apiKeyChatOnly})
		require.False(t, svcChatOnly.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, openAIKey))
	})
}

func TestForwardOpenAICodexVideoReadFullLoop(t *testing.T) {
	gin.SetMode(gin.TestMode)

	videoBytes := testVideoMP4Bytes()
	const stagedFileID = "file-aabbccddeeff001122334455"
	const remoteFileID = "file_remote_codex_01"
	var codexTurn int

	upstream := &scriptedVideoUpstream{}
	upstream.handler = func(req *http.Request, body []byte, _ int) (*http.Response, error) {
		switch {
		case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(
					`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`,
				)),
			}, nil

		case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
			return &http.Response{
				StatusCode: http.StatusCreated,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil

		case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`)),
			}, nil

		case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
			codexTurn++
			if codexTurn == 1 {
				sse := "event: response.completed\n" +
					`data: {"type":"response.completed","response":{"id":"resp_turn_1","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"rs_1","type":"reasoning","encrypted_content":"enc_turn_1","summary":[{"type":"summary_text","text":"inspecting clip"}]},{"id":"fc_1","type":"function_call","call_id":"call_vr_1","name":"video_read","arguments":"{\"start\":0,\"end\":2,\"fps\":1}"}],"usage":{"input_tokens":110,"output_tokens":30,"total_tokens":140}}}` + "\n\n"
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type": []string{"text/event-stream; charset=utf-8"},
						"X-Request-Id": []string{"req-turn-1"},
					},
					Body: io.NopCloser(strings.NewReader(sse)),
				}, nil
			}
			sse := "event: response.completed\n" +
				`data: {"type":"response.completed","response":{"id":"resp_turn_2","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"rs_2","type":"reasoning","summary":[{"type":"summary_text","text":"analyzing extracted frames"}]},{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Two frames verified."}]}],"usage":{"input_tokens":240,"output_tokens":45,"total_tokens":285}}}` + "\n\n"
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type": []string{"text/event-stream; charset=utf-8"},
					"X-Request-Id": []string{"req-turn-2"},
				},
				Body: io.NopCloser(strings.NewReader(sse)),
			}, nil

		case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
			if req.Method == http.MethodDelete {
				return &http.Response{
					StatusCode: http.StatusNoContent,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			}
			method := gjson.GetBytes(body, "method").String()
			switch method {
			case "initialize":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type":   []string{"application/json"},
						"Mcp-Session-Id": []string{"mcp-sess-42"},
					},
					Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`)),
				}, nil
			case "notifications/initialized":
				return &http.Response{
					StatusCode: http.StatusAccepted,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			case "tools/call":
				mcpResp := map[string]any{
					"jsonrpc": "2.0",
					"id":      1,
					"result": map[string]any{
						"isError": false,
						"content": []map[string]any{
							{"type": "text", "text": "Frame at 0.00s:"},
							{"type": "image", "mimeType": "image/png", "data": testVideoFrameBase64},
							{"type": "text", "text": "Frame at 1.00s:"},
							{"type": "image", "mimeType": "image/png", "data": testVideoFrameBase64},
						},
					},
				}
				raw, _ := json.Marshal(mcpResp)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(raw)),
				}, nil
			}
		}
		t.Fatalf("unexpected upstream call: %s %s", req.Method, req.URL.String())
		return nil, nil
	}

	cfg := &config.Config{}
	cfg.Gateway.CodexVideoReadBridgeEnabled = true
	svc := &OpenAIGatewayService{
		cfg:          cfg,
		httpUpstream: upstream,
	}
	account := &Account{
		ID:          77,
		Name:        "codex-oauth",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Credentials: map[string]any{
			"access_token":       "oauth-secret-token",
			"chatgpt_account_id": "acct_codex_77",
			"model_mapping": map[string]any{
				"custom-video-pro": "gpt-5.4-high",
			},
		},
	}

	reqBody := []byte(`{
		"model": "custom-video-pro",
		"instructions": "Describe the frames accurately.",
		"tools": [{"type": "video_read", "execution": "server"}],
		"input": [{
			"type": "message",
			"role": "user",
			"content": [
				{"type": "input_text", "text": "Inspect this clip."},
				{"type": "input_video_reference", "execution": "server", "file_id": "` + stagedFileID + `"}
			]
		}]
	}`)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(openaivideo.WithFile(req.Context(), stagedFileID, videoBytes))
	c.Request = req

	result, err := svc.Forward(req.Context(), c, account, reqBody)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	// Validate captured upstream requests and security invariants.
	reqs := upstream.snapshot()
	require.Len(t, reqs, 9)
	for i, captured := range reqs {
		require.True(t, captured.redirectsDisabled, "request %d (%s %s) must disable redirects", i, captured.method, captured.url)
		require.Equal(t, account.ID, captured.accountID)
	}

	// Request 0: POST /backend-api/files
	require.Equal(t, "https://chatgpt.com/backend-api/files", reqs[0].url)
	require.Equal(t, "Bearer oauth-secret-token", reqs[0].headers.Get("Authorization"))
	require.Equal(t, "acct_codex_77", reqs[0].headers.Get("ChatGPT-Account-ID"))
	require.Equal(t, int64(len(videoBytes)), gjson.GetBytes(reqs[0].body, "file_size").Int())

	// Request 1: PUT signed blob URL must strip all ChatGPT credentials.
	require.Equal(t, http.MethodPut, reqs[1].method)
	require.Empty(t, reqs[1].headers.Get("Authorization"))
	require.Empty(t, reqs[1].headers.Get("ChatGPT-Account-ID"))
	require.Equal(t, "BlockBlob", reqs[1].headers.Get("x-ms-blob-type"))
	require.Equal(t, videoBytes, reqs[1].body)

	// Request 3: Turn 1 Codex OAuth inference request.
	require.Equal(t, chatgptCodexURL, reqs[3].url)
	require.Equal(t, "chatgpt.com", reqs[3].host)
	require.Equal(t, "gpt-5.4", gjson.GetBytes(reqs[3].body, "model").String())
	require.False(t, gjson.GetBytes(reqs[3].body, "store").Bool())
	require.True(t, gjson.GetBytes(reqs[3].body, "stream").Bool())
	require.Equal(t, "function", gjson.GetBytes(reqs[3].body, "tools.0.type").String())
	require.Equal(t, "video_read", gjson.GetBytes(reqs[3].body, "tools.0.name").String())
	require.NotNil(t, result.ReasoningEffort)
	require.Equal(t, "high", *result.ReasoningEffort)

	// Request 7: MCP DELETE session cleanup.
	require.Equal(t, http.MethodDelete, reqs[7].method)
	require.Equal(t, "mcp-sess-42", reqs[7].headers.Get("Mcp-Session-Id"))

	// Request 8: Turn 2 Codex OAuth inference request includes encrypted reasoning and function_call_output frames.
	require.Equal(t, chatgptCodexURL, reqs[8].url)
	require.Contains(t, string(reqs[8].body), "enc_turn_1")
	require.Contains(t, string(reqs[8].body), "data:image/png;base64,"+testVideoFrameBase64)

	// Final client payload checks.
	respBytes := rec.Body.Bytes()
	require.Equal(t, "custom-video-pro", gjson.GetBytes(respBytes, "model").String())
	require.Equal(t, "video_read", gjson.GetBytes(respBytes, "tools.0.type").String())
	require.Equal(t, "video_read_call", gjson.GetBytes(respBytes, "output.0.type").String())
	require.Equal(t, "completed", gjson.GetBytes(respBytes, "output.0.status").String())
	require.Equal(t, "reasoning", gjson.GetBytes(respBytes, "output.1.type").String())
	require.Equal(t, "message", gjson.GetBytes(respBytes, "output.2.type").String())
	require.Equal(t, "Two frames verified.", gjson.GetBytes(respBytes, "output.2.content.0.text").String())
	require.Equal(t, int64(350), gjson.GetBytes(respBytes, "usage.input_tokens").Int())
	require.Equal(t, int64(75), gjson.GetBytes(respBytes, "usage.output_tokens").Int())
	require.Equal(t, int64(425), gjson.GetBytes(respBytes, "usage.total_tokens").Int())

	// Billing result must observe aggregated usage across turns and raw upstream model without false conflict.
	require.Equal(t, "req-turn-2", result.RequestID)
	require.Equal(t, 350, result.Usage.InputTokens)
	require.Equal(t, 75, result.Usage.OutputTokens)
	require.Equal(t, "gpt-5.4", result.UpstreamResponseModel)
	require.False(t, result.UpstreamResponseModelConflict)
	require.False(t, result.Stream)
}

func TestForwardOpenAICodexVideoReadRejectsIneligibleBeforeUpload(t *testing.T) {
	gin.SetMode(gin.TestMode)

	videoBytes := testVideoMP4Bytes()
	const stagedFileID = "file-11223344556677889900aabb"

	newReqBody := func(model string) []byte {
		return []byte(`{
			"model": "` + model + `",
			"tools": [{"type": "video_read", "execution": "server"}],
			"input": [{
				"type": "message",
				"role": "user",
				"content": [
					{"type": "input_text", "text": "Check clip."},
					{"type": "input_video_reference", "execution": "server", "file_id": "` + stagedFileID + `"}
				]
			}]
		}`)
	}

	t.Run("spark model rejected before upload", func(t *testing.T) {
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
				t.Fatalf("unexpected upstream request: %s %s", req.Method, req.URL.String())
				return nil, nil
			},
		}
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		account := &Account{
			ID:       10,
			Platform: PlatformOpenAI,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"access_token":       "tok",
				"chatgpt_account_id": "acct_10",
			},
		}
		body := newReqBody("gpt-5.3-codex-spark")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		req = req.WithContext(openaivideo.WithFile(req.Context(), stagedFileID, videoBytes))
		c.Request = req

		_, err := svc.Forward(req.Context(), c, account, body)
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Empty(t, upstream.snapshot())
	})

	t.Run("apikey account rejected with 422 before upload", func(t *testing.T) {
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
				t.Fatalf("unexpected upstream request: %s %s", req.Method, req.URL.String())
				return nil, nil
			},
		}
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		account := &Account{
			ID:          11,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-test"},
		}
		body := newReqBody("gpt-5.4")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		req = req.WithContext(openaivideo.WithFile(req.Context(), stagedFileID, videoBytes))
		c.Request = req

		_, err := svc.Forward(req.Context(), c, account, body)
		require.Error(t, err)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		require.Empty(t, upstream.snapshot())
	})

	t.Run("redirect on file create fails without following", func(t *testing.T) {
		upstream := &scriptedVideoUpstream{
			handler: func(_ *http.Request, _ []byte, _ int) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusTemporaryRedirect,
					Header:     http.Header{"Location": []string{"https://evil.example.com/steal"}},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			},
		}
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		account := &Account{
			ID:       12,
			Platform: PlatformOpenAI,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"access_token":       "tok",
				"chatgpt_account_id": "acct_12",
			},
		}
		body := newReqBody("gpt-5.4")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		req = req.WithContext(openaivideo.WithFile(req.Context(), stagedFileID, videoBytes))
		c.Request = req

		_, err := svc.Forward(req.Context(), c, account, body)
		require.Error(t, err)
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Len(t, upstream.snapshot(), 1)
	})

	t.Run("partial usage returned when mcp view fails after turn 1", func(t *testing.T) {
		const remoteFileID = "file_remote_partial_1"
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body: io.NopCloser(strings.NewReader(
							`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`,
						)),
					}, nil
				case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
					return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`)),
					}, nil
				case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
					sse := "event: response.completed\n" +
						`data: {"type":"response.completed","response":{"id":"resp_partial_1","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"fc_1","type":"function_call","call_id":"call_vr_1","name":"video_read","arguments":"{\"start\":0,\"end\":2,\"fps\":1}"}],"usage":{"input_tokens":150,"input_tokens_details":{"cached_tokens":50},"output_tokens":35,"total_tokens":185}}}` + "\n\n"
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{"req-partial-1"}},
						Body:       io.NopCloser(strings.NewReader(sse)),
					}, nil
				case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
					return &http.Response{
						StatusCode: http.StatusBadGateway,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":"mcp down"}`)),
					}, nil
				}
				t.Fatalf("unexpected request: %s %s", req.Method, req.URL.String())
				return nil, nil
			},
		}
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		account := &Account{
			ID:       13,
			Platform: PlatformOpenAI,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"access_token":       "tok",
				"chatgpt_account_id": "acct_13",
			},
		}
		body := newReqBody("gpt-5.4")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		req = req.WithContext(openaivideo.WithFile(req.Context(), stagedFileID, videoBytes))
		c.Request = req

		result, err := svc.Forward(req.Context(), c, account, body)
		require.Error(t, err)
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.NotNil(t, result, "already-consumed turn 1 tokens must be returned for billing")
		require.Equal(t, 150, result.Usage.InputTokens)
		require.Equal(t, 50, result.Usage.CacheReadInputTokens)
		require.Equal(t, 35, result.Usage.OutputTokens)
		require.Equal(t, "resp_partial_1", result.ResponseID)
	})
}

func TestCodexVideoReadBridgeChannelErrorFailsClosedAndRateLimitPreservesOptIn(t *testing.T) {
	gid := int64(501)
	group := &Group{ID: gid, Platform: PlatformOpenAI, Status: StatusActive}
	apiKey := &APIKey{ID: 1, GroupID: &gid, Group: group}

	t.Run("channel lookup error fails closed even when global flag is true", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		chSvc := NewChannelService(&videoBridgeTestChannelRepo{listErr: errors.New("db down")}, nil, nil, nil, nil)
		svc := &OpenAIGatewayService{cfg: cfg, channelService: chSvc}

		require.False(t, svc.IsCodexVideoReadBridgeEnabled(context.Background(), nil, apiKey))
		require.False(t, svc.IsCodexVideoReadBridgeEnabledForAPIKey(context.Background(), apiKey))
	})

	t.Run("transient rate limit on opted-in account keeps api-key feature gate enabled", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = false
		resetAt := time.Now().Add(5 * time.Minute)
		repo := &videoBridgeTestAccountRepo{
			accounts: []Account{{
				ID:               88,
				Platform:         PlatformOpenAI,
				Type:             AccountTypeOAuth,
				Status:           StatusActive,
				Schedulable:      true,
				GroupIDs:         []int64{gid},
				RateLimitResetAt: &resetAt,
				Credentials:      map[string]any{"access_token": "tok", "chatgpt_account_id": "acct_88"},
				Extra:            map[string]any{"codex_video_read_bridge": true},
			}},
		}
		svc := &OpenAIGatewayService{cfg: cfg, accountRepo: repo}
		require.False(t, repo.accounts[0].IsSchedulable(), "precondition: account is transiently rate-limited")
		require.True(t, svc.IsCodexVideoReadBridgeEnabledForAPIKey(context.Background(), apiKey))
	})
}

func TestCodexVideoReadBridgeIncrementalSSEDefaultReasoningAndClientModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const stagedFileID = "file-00112233445566778899ccdd"
	const remoteFileID = "file_remote_inc_1"
	videoBytes := testVideoMP4Bytes()

	var codexTurn int
	var codexBodies [][]byte
	var mu sync.Mutex

	newOpenEndedSSEResponse := func(ssePayload string, reqID string) *http.Response {
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write([]byte(ssePayload))
			// Intentionally keep pw open until reader closes pr, verifying that
			// readOpenAIVideoTurnResponseBody stops immediately on terminal SSE event.
		}()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type": []string{"text/event-stream; charset=utf-8"},
				"X-Request-Id": []string{reqID},
			},
			Body: pr,
		}
	}

	upstream := &scriptedVideoUpstream{
		handler: func(req *http.Request, body []byte, _ int) (*http.Response, error) {
			switch {
			case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`)),
				}, nil
			case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
				return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`)),
				}, nil
			case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
				mu.Lock()
				codexTurn++
				turn := codexTurn
				codexBodies = append(codexBodies, append([]byte(nil), body...))
				mu.Unlock()
				if turn == 1 {
					sse := "event: response.completed\n" +
						`data: {"type":"response.completed","response":{"id":"resp_inc_1","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"rs_1","type":"reasoning","encrypted_content":"enc_default_1","summary":[]},{"id":"fc_1","type":"function_call","call_id":"call_vr_1","name":"video_read","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}],"usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120}}}` + "\n\n"
					return newOpenEndedSSEResponse(sse, "req-inc-1"), nil
				}
				sse := "event: response.completed\n" +
					`data: {"type":"response.completed","response":{"id":"resp_inc_2","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":200,"output_tokens":25,"total_tokens":225}}}` + "\n\n"
				return newOpenEndedSSEResponse(sse, "req-inc-2"), nil
			case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
				if req.Method == http.MethodDelete {
					return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
				switch gjson.GetBytes(body, "method").String() {
				case "initialize":
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}, "Mcp-Session-Id": []string{"mcp-inc"}},
						Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`)),
					}, nil
				case "notifications/initialized":
					return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case "tools/call":
					raw, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0",
						"id":      1,
						"result": map[string]any{
							"isError": false,
							"content": []map[string]any{{"type": "image", "mimeType": "image/png", "data": testVideoFrameBase64}},
						},
					})
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(raw))}, nil
				}
			}
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL.String())
			return nil, nil
		},
	}

	cfg := &config.Config{}
	cfg.Gateway.CodexVideoReadBridgeEnabled = true
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	account := &Account{
		ID:       91,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":       "tok",
			"chatgpt_account_id": "acct_91",
		},
	}

	// Body omits "reasoning", carries existing "include", and has channel-mapped model "gpt-5.4"
	// while client originally requested "public-video-alias".
	reqBody := []byte(`{
		"model": "gpt-5.4",
		"include": ["web_search_call.action.sources"],
		"tools": [{"type": "video_read", "execution": "server"}],
		"input": [{"type": "message", "role": "user", "content": [
			{"type": "input_text", "text": "inspect"},
			{"type": "input_video_reference", "execution": "server", "file_id": "` + stagedFileID + `"}
		]}]
	}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
	ctx := openaivideo.WithFile(req.Context(), stagedFileID, videoBytes)
	ctx = openaivideo.WithClientModel(ctx, "public-video-alias")
	c.Request = req.WithContext(ctx)

	doneCh := make(chan struct{})
	var result *OpenAIForwardResult
	var forwardErr error
	go func() {
		defer close(doneCh)
		result, forwardErr = svc.Forward(c.Request.Context(), c, account, reqBody)
	}()

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("Forward hung waiting for EOF on open-ended Codex SSE stream")
	}

	require.NoError(t, forwardErr)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "public-video-alias", gjson.GetBytes(rec.Body.Bytes(), "model").String())
	require.Len(t, result.TurnUsages, 2)
	require.Equal(t, 100, result.TurnUsages[0].InputTokens)
	require.Equal(t, 200, result.TurnUsages[1].InputTokens)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, codexBodies, 2)
	for i, b := range codexBodies {
		var includes []string
		for _, item := range gjson.GetBytes(b, "include").Array() {
			includes = append(includes, item.String())
		}
		require.Contains(t, includes, "web_search_call.action.sources", "turn %d must preserve client include", i+1)
		require.Contains(t, includes, "reasoning.encrypted_content", "turn %d must include reasoning.encrypted_content even without explicit reasoning config", i+1)
	}
	require.Equal(t, "enc_default_1", gjson.GetBytes(codexBodies[1], "input.1.encrypted_content").String())
}

func TestCodexVideoReadBridgePerTurnLongContextPricing(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, subRepo, nil)
	swapInOpenAILadderCatalog(t, svc)

	apiKey := openAIRecordUsageAPIKeyWithGroup(svc, 11, true)
	user := &User{ID: 20}
	account := &Account{
		ID:       30,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Extra:    map[string]any{openAILongContextBillingEnabledKey: true},
	}

	// Single turn of 150k input tokens (below 272k GPT-5.4 long-context threshold).
	require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID:     "resp_single_150k",
			Model:         "gpt-5.4",
			BillingModel:  "gpt-5.4",
			UpstreamModel: "gpt-5.4",
			Usage:         OpenAIUsage{InputTokens: 150000, OutputTokens: 1000},
		},
		APIKey:  apiKey,
		User:    user,
		Account: account,
	}))
	single150kLog := usageRepo.lastLog
	require.NotNil(t, single150kLog)
	require.False(t, single150kLog.LongContextBillingApplied)

	// Single turn of 300k input tokens (crosses >272k long-context tier).
	require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID:     "resp_single_300k",
			Model:         "gpt-5.4",
			BillingModel:  "gpt-5.4",
			UpstreamModel: "gpt-5.4",
			Usage:         OpenAIUsage{InputTokens: 300000, OutputTokens: 2000},
		},
		APIKey:  apiKey,
		User:    user,
		Account: account,
	}))
	single300kLog := usageRepo.lastLog
	require.NotNil(t, single300kLog)
	require.True(t, single300kLog.LongContextBillingApplied)
	require.Greater(t, single300kLog.TotalCost, 2*single150kLog.TotalCost)

	// Two video_read turns of 150k input tokens each: aggregate tokens are 300k,
	// but neither turn exceeded the 272k threshold so cost must equal 2 * single150k.
	require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID:     "resp_video_two_turns_150k",
			Model:         "gpt-5.4",
			BillingModel:  "gpt-5.4",
			UpstreamModel: "gpt-5.4",
			Usage:         OpenAIUsage{InputTokens: 300000, OutputTokens: 2000},
			TurnUsages: []OpenAIUsage{
				{InputTokens: 150000, OutputTokens: 1000},
				{InputTokens: 150000, OutputTokens: 1000},
			},
		},
		APIKey:  apiKey,
		User:    user,
		Account: account,
	}))
	multiTurnLog := usageRepo.lastLog
	require.NotNil(t, multiTurnLog)
	require.Equal(t, 300000, multiTurnLog.InputTokens)
	require.Equal(t, 2000, multiTurnLog.OutputTokens)
	require.False(t, multiTurnLog.LongContextBillingApplied)
	require.InDelta(t, 2*single150kLog.TotalCost, multiTurnLog.TotalCost, 1e-9)
}

func TestCodexVideoReadBridgeCyberPolicyAndFailedTurnUsageSettlement(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const stagedFileID = "file-00112233445566778899eeff"
	videoBytes := testVideoMP4Bytes()
	reqBody := []byte(`{
		"model": "gpt-5.4",
		"tools": [{"type": "video_read", "execution": "server"}],
		"input": [{"type": "message", "role": "user", "content": [
			{"type": "input_text", "text": "inspect"},
			{"type": "input_video_reference", "execution": "server", "file_id": "` + stagedFileID + `"}
		]}]
	}`)

	t.Run("http 400 cyber_policy on turn 2 marks cyber without account error and settles turn 1 tokens", func(t *testing.T) {
		const remoteFileID = "file_remote_cyber_http"
		var turn int
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, body []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`))}, nil
				case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
					return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`))}, nil
				case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
					turn++
					if turn == 1 {
						sse := "event: response.completed\n" +
							`data: {"type":"response.completed","response":{"id":"resp_cy_1","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"fc_1","type":"function_call","call_id":"call_vr_1","name":"video_read","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}],"usage":{"input_tokens":110,"output_tokens":20,"total_tokens":130}}}` + "\n\n"
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
					}
					return &http.Response{
						StatusCode: http.StatusBadRequest,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","code":"cyber_policy","message":"Blocked by cyber policy"}}`)),
					}, nil
				case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
					if req.Method == http.MethodDelete {
						return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					}
					switch gjson.GetBytes(body, "method").String() {
					case "initialize":
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}, "Mcp-Session-Id": []string{"mcp-cy"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`))}, nil
					case "notifications/initialized":
						return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					case "tools/call":
						raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"isError": false, "content": []map[string]any{{"type": "image", "mimeType": "image/png", "data": testVideoFrameBase64}}}})
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(raw))}, nil
					}
				}
				t.Fatalf("unexpected request: %s %s", req.Method, req.URL.String())
				return nil, nil
			},
		}
		accountRepo := &videoBridgeTestAccountRepo{}
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, accountRepo: accountRepo}
		account := &Account{ID: 95, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acct_95"}}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
		c.Request = req.WithContext(openaivideo.WithFile(req.Context(), stagedFileID, videoBytes))

		res, err := svc.Forward(c.Request.Context(), c, account, reqBody)
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Equal(t, "cyber_policy", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
		require.Equal(t, 0, accountRepo.setErrorCalls)
		mark := GetOpsCyberPolicy(c)
		require.NotNil(t, mark)
		require.Equal(t, http.StatusBadRequest, mark.UpstreamStatus)
		require.Equal(t, 110, mark.UpstreamInTok)
		require.NotNil(t, res)
		require.Equal(t, 110, res.Usage.InputTokens)
	})

	t.Run("sse response.failed settles failed turn usage and marks cyber_policy when applicable", func(t *testing.T) {
		for _, isCyber := range []bool{true, false} {
			code := "server_error"
			wantStatus := http.StatusBadGateway
			if isCyber {
				code = "cyber_policy"
				wantStatus = http.StatusBadRequest
			}
			const remoteFileID = "file_remote_sse_failed"
			upstream := &scriptedVideoUpstream{
				handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
					switch {
					case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`))}, nil
					case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
						return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`))}, nil
					case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
						sse := "event: response.failed\n" +
							`data: {"type":"response.failed","response":{"id":"resp_fail_1","status":"failed","error":{"code":"` + code + `","message":"terminal failure"},"usage":{"input_tokens":95,"output_tokens":12,"total_tokens":107}}}` + "\n\n"
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{"req-sse-fail"}},
							Body:       io.NopCloser(strings.NewReader(sse)),
						}, nil
					}
					t.Fatalf("unexpected request: %s %s", req.Method, req.URL.String())
					return nil, nil
				},
			}
			cfg := &config.Config{}
			cfg.Gateway.CodexVideoReadBridgeEnabled = true
			svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
			account := &Account{ID: 96, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acct_96"}}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
			c.Request = req.WithContext(openaivideo.WithFile(req.Context(), stagedFileID, videoBytes))

			res, err := svc.Forward(c.Request.Context(), c, account, reqBody)
			require.Error(t, err)
			require.Equal(t, wantStatus, rec.Code)
			require.NotNil(t, res, "failed SSE turn carrying response.usage must be settled")
			require.Equal(t, 95, res.Usage.InputTokens)
			require.Equal(t, 12, res.Usage.OutputTokens)
			if isCyber {
				mark := GetOpsCyberPolicy(c)
				require.NotNil(t, mark)
				require.Equal(t, 95, mark.UpstreamInTok)
				require.Equal(t, 12, mark.UpstreamOutTok)
				require.Equal(t, "cyber_policy", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
			} else {
				require.Nil(t, GetOpsCyberPolicy(c))
			}
		}
	})
}

func TestCodexVideoReadBridgeRound2Regressions(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("opt-in lookup caches default-off database result per group", func(t *testing.T) {
		gid := int64(610)
		apiKey := &APIKey{ID: 1, GroupID: &gid, Group: &Group{ID: gid, Platform: PlatformOpenAI, Status: StatusActive}}
		repo := &videoBridgeTestAccountRepo{
			accounts: []Account{{
				ID:          1,
				Platform:    PlatformOpenAI,
				Type:        AccountTypeOAuth,
				Status:      StatusActive,
				Schedulable: true,
				GroupIDs:    []int64{gid},
				Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acct_1"},
			}},
		}
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = false
		svc := &OpenAIGatewayService{cfg: cfg, accountRepo: repo}

		for range 5 {
			require.False(t, svc.IsCodexVideoReadBridgeEnabledForAPIKey(context.Background(), apiKey))
		}
		require.Equal(t, 1, repo.listCandidatesCalls, "default-off repeated checks must hit per-group opt-in cache")

		repo.accounts[0].Extra = map[string]any{"codex_video_read_bridge": true}
		svc.InvalidateVideoOptInCache()
		require.True(t, svc.IsCodexVideoReadBridgeEnabledForAPIKey(context.Background(), apiKey))
		require.Equal(t, 2, repo.listCandidatesCalls)
	})

	t.Run("composite pool channel mapping resolves Spark before candidate filtering", func(t *testing.T) {
		gid := int64(620)
		chRepo := &videoBridgeTestChannelRepo{
			channels: []Channel{{
				ID:       1,
				Name:     "pool-ch",
				Status:   StatusActive,
				GroupIDs: []int64{gid},
				ModelMapping: map[string]map[string]string{
					PlatformOpenAI: {
						"pool-public-video": "gpt-5.3-codex-spark",
						"gpt-5.4":           "gpt-5.3-codex-spark",
					},
				},
			}},
			platforms: map[int64]string{gid: PlatformComposite},
		}
		chSvc := NewChannelService(chRepo, nil, nil, nil, nil)
		accSparkViaChannelAlias := Account{
			ID:          21,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			GroupIDs:    []int64{gid},
			Credentials: map[string]any{
				"access_token":       "tok",
				"chatgpt_account_id": "acct_21",
				"model_mapping":      map[string]any{"pool-public-video": "gpt-5.4"},
			},
		}
		accSparkViaChannelNative := Account{
			ID:          22,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			GroupIDs:    []int64{gid},
			Credentials: map[string]any{
				"access_token":       "tok2",
				"chatgpt_account_id": "acct_22",
			},
		}
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		svc := &OpenAIGatewayService{
			cfg:            cfg,
			channelService: chSvc,
			accountRepo:    &videoBridgeTestAccountRepo{accounts: []Account{accSparkViaChannelAlias, accSparkViaChannelNative}},
		}

		poolCtx := WithCompositeCandidatePlatforms(context.Background(), []string{PlatformOpenAI, PlatformAnthropic})
		poolCtx = svc.withOpenAIVideoSchedulingChannelContext(poolCtx, &gid)

		require.True(t, isOpenAIVideoReadModelUnsupportedForAccount(poolCtx, nil, nil, &accSparkViaChannelAlias, "pool-public-video"))
		reason := openAICompatibleAccountEligibilityFailureReasonBeforeProfit(
			poolCtx, &accSparkViaChannelAlias, PlatformOpenAI, "pool-public-video", false, OpenAIEndpointCapabilityCodexVideoRead,
		)
		require.Equal(t, "video_read_spark_unsupported", reason)

		require.True(t, isOpenAIVideoReadModelUnsupportedForAccount(poolCtx, nil, nil, &accSparkViaChannelNative, "gpt-5.4"))
		nativeReason := openAICompatibleAccountEligibilityFailureReasonBeforeProfit(
			poolCtx, &accSparkViaChannelNative, PlatformOpenAI, "gpt-5.4", false, OpenAIEndpointCapabilityCodexVideoRead,
		)
		require.Equal(t, "video_read_spark_unsupported", nativeReason)

		apiKey := &APIKey{ID: 2, GroupID: &gid, Group: &Group{ID: gid, Platform: PlatformComposite}}
		sparkModel, unsupported := svc.OpenAIVideoReadSparkModelUnsupported(poolCtx, apiKey, "pool-public-video")
		require.True(t, unsupported)
		require.Equal(t, "gpt-5.3-codex-spark", sparkModel)

		nativeSparkModel, nativeUnsupported := svc.OpenAIVideoReadSparkModelUnsupported(poolCtx, apiKey, "gpt-5.4")
		require.True(t, nativeUnsupported)
		require.Equal(t, "gpt-5.3-codex-spark", nativeSparkModel)
	})

	t.Run("stalled Codex SSE stream enforces stream_data_interval_timeout", func(t *testing.T) {
		const stagedFileID = "file-00112233445566778899aaaa"
		const remoteFileID = "file_remote_stalled_sse"
		videoBytes := testVideoMP4Bytes()

		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`))}, nil
				case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
					return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`))}, nil
				case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
					pr, pw := io.Pipe()
					go func() {
						_, _ = pw.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\"}\n\n"))
						<-req.Context().Done()
						_ = pw.CloseWithError(req.Context().Err())
					}()
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       pr,
					}, nil
				}
				t.Fatalf("unexpected request: %s %s", req.Method, req.URL.String())
				return nil, nil
			},
		}

		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		cfg.Gateway.StreamDataIntervalTimeout = 1
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		account := &Account{ID: 98, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acct_98"}}

		reqBody := []byte(`{
			"model": "gpt-5.4",
			"tools": [{"type": "video_read", "execution": "server"}],
			"input": [{"type": "message", "role": "user", "content": [
				{"type": "input_text", "text": "inspect"},
				{"type": "input_video_reference", "execution": "server", "file_id": "` + stagedFileID + `"}
			]}]
		}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
		c.Request = req.WithContext(openaivideo.WithFile(req.Context(), stagedFileID, videoBytes))

		start := time.Now()
		_, err := svc.Forward(c.Request.Context(), c, account, reqBody)
		require.Error(t, err)
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Less(t, time.Since(start), 3*time.Second)
	})

	t.Run("per-turn service_tier resolution prices priority turn 1 and flex turn 2 individually", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		userRepo := &openAIRecordUsageUserRepoStub{}
		subRepo := &openAIRecordUsageSubRepoStub{}
		svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, subRepo, nil)
		swapInOpenAILadderCatalog(t, svc)

		gid := int64(630)
		chRepo := &videoBridgeTestChannelRepo{
			channels:  []Channel{{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}}},
			platforms: map[int64]string{gid: PlatformOpenAI},
		}
		svc.channelService = NewChannelService(chRepo, nil, nil, nil, nil)

		apiKey := &APIKey{ID: 10, GroupID: &gid, Group: &Group{ID: gid, Platform: PlatformOpenAI, RateMultiplier: 1.0}}
		user := &User{ID: 20}
		// APIKey credential trusts upstream observed tier downgrades (priority -> flex).
		account := &Account{ID: 30, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

		tierPriority := "priority"
		tierFlex := "flex"

		// Reference single-turn priority cost:
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result:  &OpenAIForwardResult{RequestID: "r_prio", Model: "gpt-5.4", BillingModel: "gpt-5.4", UpstreamModel: "gpt-5.4", ServiceTier: &tierPriority, Usage: OpenAIUsage{InputTokens: 1000, OutputTokens: 500}},
			APIKey:  apiKey,
			User:    user,
			Account: account,
		}))
		prioCost := usageRepo.lastLog.TotalCost
		require.NotNil(t, usageRepo.lastLog.AccountStatsCost)
		prioStats := *usageRepo.lastLog.AccountStatsCost

		// Reference single-turn flex cost:
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result:  &OpenAIForwardResult{RequestID: "r_flex", Model: "gpt-5.4", BillingModel: "gpt-5.4", UpstreamModel: "gpt-5.4", ServiceTier: &tierFlex, Usage: OpenAIUsage{InputTokens: 1000, OutputTokens: 500}},
			APIKey:  apiKey,
			User:    user,
			Account: account,
		}))
		flexCost := usageRepo.lastLog.TotalCost
		require.NotNil(t, usageRepo.lastLog.AccountStatsCost)
		flexStats := *usageRepo.lastLog.AccountStatsCost
		require.Greater(t, prioCost, flexCost)

		// Mixed 2-turn request: Turn 1 served at priority, Turn 2 downgraded to flex.
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:                   "r_mixed_tiers",
				Model:                       "gpt-5.4",
				BillingModel:                "gpt-5.4",
				UpstreamModel:               "gpt-5.4",
				ServiceTier:                 &tierPriority,
				UpstreamResponseServiceTier: "flex",
				Usage:                       OpenAIUsage{InputTokens: 2000, OutputTokens: 1000},
				TurnUsages: []OpenAIUsage{
					{InputTokens: 1000, OutputTokens: 500, RequestedServiceTier: "priority", ObservedServiceTier: "priority"},
					{InputTokens: 1000, OutputTokens: 500, RequestedServiceTier: "priority", ObservedServiceTier: "flex"},
				},
			},
			APIKey:  apiKey,
			User:    user,
			Account: account,
		}))
		mixedLog := usageRepo.lastLog
		require.InDelta(t, prioCost+flexCost, mixedLog.TotalCost, 1e-9)
		require.NotNil(t, mixedLog.AccountStatsCost)
		require.InDelta(t, prioStats+flexStats, *mixedLog.AccountStatsCost, 1e-9)

		// Reference single-turn standard cost:
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result:  &OpenAIForwardResult{RequestID: "r_std", Model: "gpt-5.4", BillingModel: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: OpenAIUsage{InputTokens: 1000, OutputTokens: 500}},
			APIKey:  apiKey,
			User:    user,
			Account: account,
		}))
		stdCost := usageRepo.lastLog.TotalCost
		require.Less(t, stdCost, prioCost)

		// Turn 1 priority + Turn 2 standard (empty Requested/Observed with HasTurnServiceTier=true)
		// must NOT inherit result.ServiceTier ("priority") on Turn 2.
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:     "r_prio_then_std",
				Model:         "gpt-5.4",
				BillingModel:  "gpt-5.4",
				UpstreamModel: "gpt-5.4",
				ServiceTier:   &tierPriority,
				Usage:         OpenAIUsage{InputTokens: 2000, OutputTokens: 1000},
				TurnUsages: []OpenAIUsage{
					{InputTokens: 1000, OutputTokens: 500, RequestedServiceTier: "priority", ObservedServiceTier: "priority", HasTurnServiceTier: true},
					{InputTokens: 1000, OutputTokens: 500, HasTurnServiceTier: true},
				},
			},
			APIKey:  apiKey,
			User:    user,
			Account: account,
		}))
		require.InDelta(t, prioCost+stdCost, usageRepo.lastLog.TotalCost, 1e-9)
	})
}

func testHostedVideoRequestJSON(model, fileID string) []byte {
	return []byte(`{
		"model": "` + model + `",
		"tools": [{"type": "video_read", "execution": "server"}],
		"input": [{"type": "message", "role": "user", "content": [
			{"type": "input_text", "text": "inspect"},
			{"type": "input_video_reference", "execution": "server", "file_id": "` + fileID + `"}
		]}]
	}`)
}

func newOAuthVideoAccount(id int64, extra map[string]any) *Account {
	return &Account{
		ID:          id,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Extra:       extra,
		Credentials: map[string]any{
			"access_token":       "tok",
			"chatgpt_account_id": "acct_video",
		},
	}
}

func TestCodexVideoReadBridgeRound3Regressions(t *testing.T) {
	t.Run("multi-turn and frame budget inflight estimate exceeds single-turn estimate", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		userRepo := &openAIRecordUsageUserRepoStub{}
		subRepo := &openAIRecordUsageSubRepoStub{}
		svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, subRepo, nil)
		swapInOpenAILadderCatalog(t, svc)
		svc.cfg.Billing.InflightReservation.Enabled = true
		svc.cfg.Billing.InflightReservation.DefaultMaxTokens = 8192
		svc.cfg.Billing.InflightReservation.MaxInputTokens = 200000
		svc.cfg.Billing.InflightReservation.MaxOutputTokens = 128000

		gid := int64(710)
		apiKey := &APIKey{
			ID:      1,
			GroupID: &gid,
			Group:   &Group{ID: gid, Platform: PlatformOpenAI, RateMultiplier: 1.0},
			User:    &User{ID: 2, Balance: 50},
		}

		singleEst, ok := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{
			Model:     "gpt-5.4",
			BodyBytes: 1024,
			Kind:      InflightEstimateToken,
		})
		require.True(t, ok)

		videoEst, ok := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{
			Model:              "gpt-5.4",
			BodyBytes:          1024,
			Kind:               InflightEstimateToken,
			Turns:              openaivideo.MaxInferenceTurns,
			ExtraTurnBodyBytes: openaivideo.DefaultMaxTurnFrameBytes,
		})
		require.True(t, ok)
		require.Greater(t, videoEst, singleEst*5, "multi-turn + frame budget reservation must account for 5 turns and extracted frames")

		// Uncapped MaxInputTokens==0 / MaxOutputTokens==0 must neither inflate 16 MiB base64 into 16.86M tokens
		// nor overflow signed int when a huge MaxTokens value is supplied.
		svc.cfg.Billing.InflightReservation.MaxInputTokens = 0
		svc.cfg.Billing.InflightReservation.MaxOutputTokens = 0
		uncappedEst, ok := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{
			Model:              "gpt-5.4",
			BodyBytes:          1024,
			Kind:               InflightEstimateToken,
			Turns:              openaivideo.MaxInferenceTurns,
			ExtraTurnBodyBytes: openaivideo.DefaultMaxTurnFrameBytes,
		})
		require.True(t, ok)
		require.InDelta(t, videoEst, uncappedEst, 1e-9, "MaxInputTokens==0 must cap synthesized follow-up frame turns to default multi-turn input cap")

		overflowEst, ok := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{
			Model:              "gpt-5.4",
			BodyBytes:          1024,
			MaxTokens:          1 << 61,
			Kind:               InflightEstimateToken,
			Turns:              openaivideo.MaxInferenceTurns,
			ExtraTurnBodyBytes: openaivideo.DefaultMaxTurnFrameBytes,
		})
		require.True(t, ok)
		require.Greater(t, overflowEst, uncappedEst, "huge MaxTokens must saturate rather than overflowing turnBody negative")
	})

	t.Run("strips inbound Responses-Lite and X-Codex-Turn-State headers from internal stateless turns", func(t *testing.T) {
		const stagedFileID = "file-00112233445566778899aaad"
		const remoteFileID = "file_remote_strip_lite"
		videoBytes := testVideoMP4Bytes()

		var sawLiteHeader atomic.Bool
		var sawTurnStateHeader atomic.Bool
		codexTurns := 0
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, body []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`))}, nil
				case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
					return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`))}, nil
				case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
					if req.Method == http.MethodDelete {
						return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					}
					switch gjson.GetBytes(body, "method").String() {
					case "initialize":
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}, "Mcp-Session-Id": []string{"sess-lite"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`))}, nil
					case "notifications/initialized":
						return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					default:
						raw, _ := json.Marshal(map[string]any{
							"jsonrpc": "2.0",
							"id":      1,
							"result":  map[string]any{"isError": false, "content": []map[string]any{{"type": "image", "mimeType": "image/png", "data": testVideoFrameBase64}}},
						})
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(raw))}, nil
					}
				case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
					if req.Header.Get(responsesLiteHeaderKey) != "" {
						sawLiteHeader.Store(true)
					}
					if req.Header.Get("X-Codex-Turn-State") != "" {
						sawTurnStateHeader.Store(true)
					}
					codexTurns++
					if codexTurns == 1 {
						sse := "event: response.completed\n" +
							`data: {"type":"response.completed","response":{"id":"resp_t1","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"video_read","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}],"usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}}` + "\n\n"
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
					}
					sse := "event: response.completed\n" +
						`data: {"type":"response.completed","response":{"id":"resp_t2","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"msg_2","type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":80,"output_tokens":12,"total_tokens":92}}}` + "\n\n"
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
				}
				return nil, errors.New("unexpected request")
			},
		}

		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		reqBody := testHostedVideoRequestJSON("gpt-5.4", stagedFileID)
		ctx := openaivideo.WithFile(context.Background(), stagedFileID, videoBytes)
		httpReq := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)).WithContext(ctx)
		httpReq.Header.Set(responsesLiteHeaderKey, "true")
		httpReq.Header.Set("X-Codex-Turn-State", "ts_stale_inbound")
		c.Request = httpReq

		res, err := svc.Forward(ctx, c, newOAuthVideoAccount(1, nil), reqBody)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, sawLiteHeader.Load(), "inbound Responses-Lite header must be stripped on internal video_read turns")
		require.False(t, sawTurnStateHeader.Load(), "inbound X-Codex-Turn-State header must be stripped on internal video_read turns")
	})

	t.Run("empty completed response after video_read fails closed while preserving prior-turn usage", func(t *testing.T) {
		const stagedFileID = "file-00112233445566778899aaab"
		const remoteFileID = "file_remote_empty_turn2"
		videoBytes := testVideoMP4Bytes()

		codexTurns := 0
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, body []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`))}, nil
				case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
					return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`))}, nil
				case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
					if req.Method == http.MethodDelete {
						return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					}
					switch gjson.GetBytes(body, "method").String() {
					case "initialize":
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}, "Mcp-Session-Id": []string{"sess-empty"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`))}, nil
					case "notifications/initialized":
						return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					default:
						raw, _ := json.Marshal(map[string]any{
							"jsonrpc": "2.0",
							"id":      1,
							"result": map[string]any{
								"isError": false,
								"content": []map[string]any{
									{"type": "image", "mimeType": "image/png", "data": testVideoFrameBase64},
								},
							},
						})
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(raw))}, nil
					}
				case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
					codexTurns++
					if codexTurns == 1 {
						sse := "event: response.completed\n" +
							`data: {"type":"response.completed","response":{"id":"resp_t1","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"video_read","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}],"usage":{"input_tokens":120,"output_tokens":15,"total_tokens":135}}}` + "\n\n"
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
					}
					// Empty completed response with no output items and no usage.
					sse := "event: response.completed\n" +
						`data: {"type":"response.completed","response":{"id":"resp_t2_empty","object":"response","status":"completed","model":"gpt-5.4","output":[]}}` + "\n\n"
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
				}
				t.Fatalf("unexpected request: %s %s", req.Method, req.URL.String())
				return nil, nil
			},
		}

		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		reqBody := testHostedVideoRequestJSON("gpt-5.4", stagedFileID)
		ctx := openaivideo.WithFile(context.Background(), stagedFileID, videoBytes)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)).WithContext(ctx)

		partialRes, err := svc.Forward(ctx, c, newOAuthVideoAccount(1, nil), reqBody)
		require.Error(t, err)
		require.Equal(t, http.StatusBadGateway, rec.Code, "%s", rec.Body.String())
		require.NotNil(t, partialRes, "prior-turn usage must be preserved on empty Turn 2 failure")
		require.Equal(t, 120, partialRes.Usage.InputTokens)
		require.Equal(t, 15, partialRes.Usage.OutputTokens)
		require.Len(t, partialRes.TurnUsages, 1)
	})

	t.Run("mid-turn client disconnect drains dispatched inference usage and stops subsequent rounds", func(t *testing.T) {
		const stagedFileID = "file-00112233445566778899aaac"
		const remoteFileID = "file_remote_disconnect_drain"
		videoBytes := testVideoMP4Bytes()

		clientCtx, cancelClient := context.WithCancel(context.Background())
		defer cancelClient()

		var mcpCalls atomic.Int32
		var codexCalls atomic.Int32
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`))}, nil
				case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
					return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`))}, nil
				case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
					mcpCalls.Add(1)
					return nil, errors.New("MCP frame read must not start after client disconnected during Turn 1")
				case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
					codexCalls.Add(1)
					pr, pw := io.Pipe()
					go func() {
						defer func() { _ = pw.Close() }()
						_, _ = pw.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\"}\n\n"))
						// Client disconnects mid-stream before response.completed arrives!
						cancelClient()
						time.Sleep(15 * time.Millisecond)
						if req.Context().Err() != nil {
							return
						}
						sse := "event: response.completed\n" +
							`data: {"type":"response.completed","response":{"id":"resp_drained","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"video_read","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}],"usage":{"input_tokens":210,"output_tokens":25,"total_tokens":235}}}` + "\n\n"
						_, _ = pw.Write([]byte(sse))
					}()
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       pr,
					}, nil
				}
				t.Fatalf("unexpected request: %s %s", req.Method, req.URL.String())
				return nil, nil
			},
		}

		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		cfg.Gateway.StreamDataIntervalTimeout = 2
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		reqBody := testHostedVideoRequestJSON("gpt-5.4", stagedFileID)
		ctx := openaivideo.WithFile(clientCtx, stagedFileID, videoBytes)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)).WithContext(ctx)

		partialRes, err := svc.Forward(ctx, c, newOAuthVideoAccount(1, nil), reqBody)
		require.ErrorIs(t, err, context.Canceled)
		require.NotNil(t, partialRes, "dispatched Turn 1 usage must be drained and billed after mid-turn disconnect")
		require.True(t, partialRes.ClientDisconnect)
		require.Equal(t, 210, partialRes.Usage.InputTokens)
		require.Equal(t, 25, partialRes.Usage.OutputTokens)
		require.Len(t, partialRes.TurnUsages, 1)
		require.Equal(t, int32(1), codexCalls.Load())
		require.Equal(t, int32(0), mcpCalls.Load(), "frame reads and subsequent turns must stop after disconnect")
	})

	t.Run("scheduler eligibility filters unconfigured OAuth accounts before slot acquisition when global switch is off", func(t *testing.T) {
		gid := int64(720)
		accUnconfigured := *newOAuthVideoAccount(1, nil)
		accUnconfigured.Priority = 1
		accUnconfigured.GroupIDs = []int64{gid}

		accDisabled := *newOAuthVideoAccount(2, nil)
		accDisabled.Priority = 2
		accDisabled.GroupIDs = []int64{gid}
		accDisabled.Extra = map[string]any{"codex_video_read_bridge": false}

		accOptIn := *newOAuthVideoAccount(3, nil)
		accOptIn.Priority = 3
		accOptIn.GroupIDs = []int64{gid}
		accOptIn.Extra = map[string]any{"codex_video_read_bridge": true}

		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = false // global off
		svc := &OpenAIGatewayService{
			cfg:         cfg,
			accountRepo: &videoBridgeTestAccountRepo{accounts: []Account{accUnconfigured, accDisabled, accOptIn}},
		}
		schedCtx := svc.withOpenAIVideoSchedulingChannelContext(context.Background(), &gid)

		require.Equal(t, "video_read_bridge_disabled", openAICompatibleAccountEligibilityFailureReasonBeforeProfit(
			schedCtx, &accUnconfigured, PlatformOpenAI, "gpt-5.4", false, OpenAIEndpointCapabilityCodexVideoRead,
		))
		require.Equal(t, "capability_mismatch", openAICompatibleAccountEligibilityFailureReasonBeforeProfit(
			schedCtx, &accDisabled, PlatformOpenAI, "gpt-5.4", false, OpenAIEndpointCapabilityCodexVideoRead,
		))
		require.Equal(t, "", openAICompatibleAccountEligibilityFailureReasonBeforeProfit(
			schedCtx, &accOptIn, PlatformOpenAI, "gpt-5.4", false, OpenAIEndpointCapabilityCodexVideoRead,
		))

		sched := &defaultOpenAIAccountScheduler{service: svc}
		req := OpenAIAccountScheduleRequest{
			GroupID:            &gid,
			Platform:           PlatformOpenAI,
			RequestedModel:     "gpt-5.4",
			RequiredCapability: OpenAIEndpointCapabilityCodexVideoRead,
		}
		ok1, reason1 := sched.isAccountRequestCompatibleReason(context.Background(), &accUnconfigured, req)
		require.False(t, ok1)
		require.Equal(t, "video_read_bridge_disabled", reason1)

		ok3, reason3 := sched.isAccountRequestCompatibleReason(context.Background(), &accOptIn, req)
		require.True(t, ok3)
		require.Equal(t, "", reason3)
	})

	t.Run("preserves full earlier SSE frame usage details and partial SSE usage on stream failure", func(t *testing.T) {
		const stagedFileID = "file-00112233445566778899aaae"
		const remoteFileID = "file_remote_sse_usage_full"
		videoBytes := testVideoMP4Bytes()

		// Case A: usage with cache_write_tokens + TTL + reasoning_tokens arrives on an earlier SSE frame,
		// while response.completed carries no usage object.
		codexTurns := 0
		upstreamFull := &scriptedVideoUpstream{
			handler: func(req *http.Request, body []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`))}, nil
				case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
					return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`))}, nil
				case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
					if req.Method == http.MethodDelete {
						return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					}
					switch gjson.GetBytes(body, "method").String() {
					case "initialize":
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}, "Mcp-Session-Id": []string{"sess-u"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`))}, nil
					case "notifications/initialized":
						return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					default:
						raw, _ := json.Marshal(map[string]any{
							"jsonrpc": "2.0",
							"id":      1,
							"result":  map[string]any{"isError": false, "content": []map[string]any{{"type": "image", "mimeType": "image/png", "data": testVideoFrameBase64}}},
						})
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(raw))}, nil
					}
				case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
					codexTurns++
					if codexTurns == 1 {
						sse := "event: response.in_progress\n" +
							`data: {"type":"response.in_progress","response":{"usage":{"input_tokens":300,"input_tokens_details":{"cached_tokens":50,"cache_write_tokens":120,"cache_write_tokens_details":{"ttl_30m_tokens":80,"ttl_12h_tokens":40}},"output_tokens":20,"output_tokens_details":{"reasoning_tokens":8},"total_tokens":320}}}` + "\n\n" +
							"event: response.completed\n" +
							`data: {"type":"response.completed","response":{"id":"resp_t1","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"video_read","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}]}}` + "\n\n"
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
					}
					sse := "event: response.completed\n" +
						`data: {"type":"response.completed","response":{"id":"resp_t2","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"msg_2","type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":100,"output_tokens":10,"total_tokens":110}}}` + "\n\n"
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
				}
				return nil, errors.New("unexpected request")
			},
		}

		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstreamFull}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		reqBody := testHostedVideoRequestJSON("gpt-5.4", stagedFileID)
		ctx := openaivideo.WithFile(context.Background(), stagedFileID, videoBytes)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)).WithContext(ctx)

		res, err := svc.Forward(ctx, c, newOAuthVideoAccount(1, nil), reqBody)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Len(t, res.TurnUsages, 2)
		require.Equal(t, 120, res.TurnUsages[0].CacheCreationInputTokens)
		require.Equal(t, 80, res.TurnUsages[0].CacheCreation30mInputTokens)
		require.Equal(t, 40, res.TurnUsages[0].CacheCreation12hInputTokens)
		require.Equal(t, 50, res.TurnUsages[0].CacheReadInputTokens)
		require.Equal(t, int64(120), gjson.GetBytes(rec.Body.Bytes(), "usage.input_tokens_details.cache_write_tokens").Int())
		require.Equal(t, int64(80), gjson.GetBytes(rec.Body.Bytes(), "usage.input_tokens_details.cache_write_tokens_details.ttl_30m_tokens").Int())
		require.Equal(t, int64(8), gjson.GetBytes(rec.Body.Bytes(), "usage.output_tokens_details.reasoning_tokens").Int())

		// Case B: stream resets mid-turn after delivering SSE usage -> partial usage is retained for billing!
		upstreamReset := &scriptedVideoUpstream{
			handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`))}, nil
				case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
					return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`))}, nil
				case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
					pr, pw := io.Pipe()
					go func() {
						_, _ = pw.Write([]byte("event: response.in_progress\n" +
							`data: {"type":"response.in_progress","response":{"service_tier":"priority","usage":{"input_tokens":180,"output_tokens":22,"total_tokens":202}}}` + "\n\n"))
						_ = pw.CloseWithError(io.ErrUnexpectedEOF)
					}()
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: pr}, nil
				}
				return nil, errors.New("unexpected request")
			},
		}
		svcReset := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstreamReset}
		recReset := httptest.NewRecorder()
		cReset, _ := gin.CreateTestContext(recReset)
		reqBodyPrio := bytes.Replace(reqBody, []byte(`"model"`), []byte(`"service_tier": "priority", "model"`), 1)
		ctxReset := openaivideo.WithFile(context.Background(), stagedFileID, videoBytes)
		cReset.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBodyPrio)).WithContext(ctxReset)

		partialRes, errReset := svcReset.Forward(ctxReset, cReset, newOAuthVideoAccount(1, nil), reqBodyPrio)
		require.Error(t, errReset)
		require.NotNil(t, partialRes, "interrupted stream must retain already-received SSE usage")
		require.Equal(t, 180, partialRes.Usage.InputTokens)
		require.Equal(t, 22, partialRes.Usage.OutputTokens)
		require.Len(t, partialRes.TurnUsages, 1)
		require.Equal(t, "priority", partialRes.TurnUsages[0].RequestedServiceTier)
		require.Equal(t, "", partialRes.TurnUsages[0].ObservedServiceTier)
	})

	t.Run("single billable turn followed by usage-less failure prices at first turn tier", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		userRepo := &openAIRecordUsageUserRepoStub{}
		subRepo := &openAIRecordUsageSubRepoStub{}
		svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, subRepo, nil)
		swapInOpenAILadderCatalog(t, svc)

		gid := int64(740)
		chRepo := &videoBridgeTestChannelRepo{
			channels:  []Channel{{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}}},
			platforms: map[int64]string{gid: PlatformOpenAI},
		}
		svc.channelService = NewChannelService(chRepo, nil, nil, nil, nil)

		apiKey := &APIKey{ID: 10, GroupID: &gid, Group: &Group{ID: gid, Platform: PlatformOpenAI, RateMultiplier: 1.0}}
		user := &User{ID: 20}
		account := &Account{ID: 30, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

		tierPriority := "priority"
		tierFlex := "flex"

		// Reference single-turn priority cost:
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result:  &OpenAIForwardResult{RequestID: "r_ref_prio", Model: "gpt-5.4", BillingModel: "gpt-5.4", UpstreamModel: "gpt-5.4", ServiceTier: &tierPriority, Usage: OpenAIUsage{InputTokens: 1000, OutputTokens: 500}},
			APIKey:  apiKey,
			User:    user,
			Account: account,
		}))
		prioCost := usageRepo.lastLog.TotalCost
		prioStats := *usageRepo.lastLog.AccountStatsCost

		// Turn 1 succeeded at priority, Turn 2 failed at flex with NO usage (so len(TurnUsages) == 1 while request-level tier says flex).
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:                   "r_one_turn_then_flex_fail",
				Model:                       "gpt-5.4",
				BillingModel:                "gpt-5.4",
				UpstreamModel:               "gpt-5.4",
				ServiceTier:                 &tierFlex,
				UpstreamResponseServiceTier: "flex",
				Usage:                       OpenAIUsage{InputTokens: 1000, OutputTokens: 500},
				TurnUsages: []OpenAIUsage{
					{InputTokens: 1000, OutputTokens: 500, RequestedServiceTier: "priority", ObservedServiceTier: "priority", HasTurnServiceTier: true},
				},
			},
			APIKey:  apiKey,
			User:    user,
			Account: account,
		}))
		require.InDelta(t, prioCost, usageRepo.lastLog.TotalCost, 1e-9, "sole billable turn must keep its own priority tier")
		require.NotNil(t, usageRepo.lastLog.AccountStatsCost)
		require.InDelta(t, prioStats, *usageRepo.lastLog.AccountStatsCost, 1e-9)
		require.NotNil(t, usageRepo.lastLog.ServiceTier)
		require.Equal(t, "priority", *usageRepo.lastLog.ServiceTier, "usageLog.ServiceTier must reflect the sole billable turn rather than a usage-less failed turn")

		// Free Fast path with sole billable priority turn followed by usage-less flex failure:
		// TotalCost stays priority while ActualCost is capped at standard (not flex).
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result:  &OpenAIForwardResult{RequestID: "r_ref_std", Model: "gpt-5.4", BillingModel: "gpt-5.4", UpstreamModel: "gpt-5.4", Usage: OpenAIUsage{InputTokens: 1000, OutputTokens: 500}},
			APIKey:  apiKey,
			User:    user,
			Account: account,
		}))
		stdActualCost := usageRepo.lastLog.ActualCost

		freeFastKey := &APIKey{ID: 11, GroupID: &gid, Group: &Group{ID: gid, Platform: PlatformOpenAI, RateMultiplier: 1.0, FreeOpenAIFast: true}}
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:                   "r_freefast_one_turn_then_flex_fail",
				Model:                       "gpt-5.4",
				BillingModel:                "gpt-5.4",
				UpstreamModel:               "gpt-5.4",
				ServiceTier:                 &tierFlex,
				UpstreamResponseServiceTier: "flex",
				Usage:                       OpenAIUsage{InputTokens: 1000, OutputTokens: 500},
				TurnUsages: []OpenAIUsage{
					{InputTokens: 1000, OutputTokens: 500, RequestedServiceTier: "priority", ObservedServiceTier: "priority", HasTurnServiceTier: true},
				},
			},
			APIKey:  freeFastKey,
			User:    user,
			Account: account,
		}))
		require.InDelta(t, prioCost, usageRepo.lastLog.TotalCost, 1e-9)
		require.InDelta(t, stdActualCost, usageRepo.lastLog.ActualCost, 1e-9)
	})
}

func TestCodexVideoReadBridgeRound5Regressions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const stagedFileID = "file-001122334455667788995501"
	videoBytes := testVideoMP4Bytes()

	t.Run("honors configured zero stream_data_interval_timeout to disable idle timeout", func(t *testing.T) {
		require.Equal(t, openaivideo.DefaultIdleReadTimeout, resolveOpenAIVideoStreamIdleTimeout(nil))
		cfgZero := &config.Config{}
		cfgZero.Gateway.StreamDataIntervalTimeout = 0
		require.Zero(t, resolveOpenAIVideoStreamIdleTimeout(cfgZero))
		cfgCustom := &config.Config{}
		cfgCustom.Gateway.StreamDataIntervalTimeout = 45
		require.Equal(t, 45*time.Second, resolveOpenAIVideoStreamIdleTimeout(cfgCustom))
	})

	t.Run("restores public client model even when unmapped client and upstream models match", func(t *testing.T) {
		const remoteFileID = "file_remote_r5_model"
		codexTurns := 0
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, body []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`))}, nil
				case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
					return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`))}, nil
				case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
					if req.Method == http.MethodDelete {
						return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					}
					switch gjson.GetBytes(body, "method").String() {
					case "initialize":
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}, "Mcp-Session-Id": []string{"sess-r5-m"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`))}, nil
					case "notifications/initialized":
						return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					default:
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"image","mimeType":"image/png","data":"` + testVideoFrameBase64 + `"}]}}`))}, nil
					}
				case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
					codexTurns++
					if codexTurns == 1 {
						sse := "event: response.completed\n" +
							`data: {"type":"response.completed","response":{"id":"resp_m1","object":"response","status":"completed","model":"gpt-5.4-2026-03-05","output":[{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_1","name":"video_read","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}],"usage":{"input_tokens":80,"output_tokens":10,"total_tokens":90}}}` + "\n\n"
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
					}
					sse := "event: response.completed\n" +
						`data: {"type":"response.completed","response":{"id":"resp_m2","object":"response","status":"completed","model":"gpt-5.4-2026-03-05","parallel_tool_calls":false,"tool_choice":"none","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":120,"output_tokens":15,"total_tokens":135}}}` + "\n\n"
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
				default:
					return nil, errors.New("unexpected request: " + req.Method + " " + req.URL.String())
				}
			},
		}
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}

		reqBody := testHostedVideoRequestJSON("gpt-5.4", stagedFileID)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx := openaivideo.WithClientModel(openaivideo.WithFile(context.Background(), stagedFileID, videoBytes), "gpt-5.4")
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)).WithContext(ctx)

		res, err := svc.Forward(ctx, c, newOAuthVideoAccount(1, nil), reqBody)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "gpt-5.4", gjson.GetBytes(rec.Body.Bytes(), "model").String(), "response body must restore public model name")
		require.Equal(t, "gpt-5.4-2026-03-05", res.UpstreamResponseModel, "internal telemetry retains upstream reported snapshot model")
		require.True(t, gjson.GetBytes(rec.Body.Bytes(), "parallel_tool_calls").Bool())
		require.Equal(t, "auto", gjson.GetBytes(rec.Body.Bytes(), "tool_choice").String())
	})

	t.Run("forward preserves turn 1 priority tier when turn 2 fails at flex without usage", func(t *testing.T) {
		const remoteFileID = "file_remote_r5_tier"
		codexTurns := 0
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, body []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`))}, nil
				case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
					return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`))}, nil
				case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
					if req.Method == http.MethodDelete {
						return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					}
					switch gjson.GetBytes(body, "method").String() {
					case "initialize":
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}, "Mcp-Session-Id": []string{"sess-r5-t"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`))}, nil
					case "notifications/initialized":
						return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					default:
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"image","mimeType":"image/png","data":"` + testVideoFrameBase64 + `"}]}}`))}, nil
					}
				case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
					codexTurns++
					if codexTurns == 1 {
						sse := "event: response.completed\n" +
							`data: {"type":"response.completed","response":{"id":"resp_t1","object":"response","status":"completed","model":"gpt-5.4","service_tier":"priority","output":[{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_1","name":"video_read","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}],"usage":{"input_tokens":500,"output_tokens":100,"total_tokens":600}}}` + "\n\n"
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
					}
					sseFail := "event: response.cancelled\n" +
						`data: {"type":"response.cancelled","response":{"id":"resp_t2_cancel","object":"response","status":"cancelled","model":"gpt-5.4-other","service_tier":"flex"}}` + "\n\n"
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sseFail))}, nil
				default:
					return nil, errors.New("unexpected request: " + req.Method + " " + req.URL.String())
				}
			},
		}
		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = true
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}

		reqBody := bytes.Replace(testHostedVideoRequestJSON("gpt-5.4", stagedFileID), []byte(`"model": "gpt-5.4"`), []byte(`"model": "gpt-5.4", "service_tier": "priority"`), 1)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx := openaivideo.WithFile(context.Background(), stagedFileID, videoBytes)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)).WithContext(ctx)

		partialRes, err := svc.Forward(ctx, c, newOAuthVideoAccount(1, nil), reqBody)
		require.Error(t, err)
		require.NotNil(t, partialRes)
		require.Len(t, partialRes.TurnUsages, 1)
		require.Equal(t, "priority", partialRes.TurnUsages[0].ObservedServiceTier)
		require.Equal(t, "priority", partialRes.UpstreamResponseServiceTier, "usage-less cancelled turn 2 must not overwrite request-level observed tier")
		require.Equal(t, "gpt-5.4", partialRes.UpstreamResponseModel)
		require.False(t, partialRes.UpstreamResponseModelConflict)
	})

	t.Run("multi-turn reservation accounts for priority tier, long-context ladder, and small single-turn MaxInputTokens", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		userRepo := &openAIRecordUsageUserRepoStub{}
		subRepo := &openAIRecordUsageSubRepoStub{}
		svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, subRepo, nil)
		swapInOpenAILadderCatalog(t, svc)
		svc.cfg.Billing.InflightReservation.Enabled = true
		svc.cfg.Billing.InflightReservation.DefaultMaxTokens = 8192
		svc.cfg.Billing.InflightReservation.MaxInputTokens = 16000
		svc.cfg.Billing.InflightReservation.MaxOutputTokens = 128000

		gid := int64(755)
		apiKey := &APIKey{
			ID:      1,
			GroupID: &gid,
			Group:   &Group{ID: gid, Platform: PlatformOpenAI, RateMultiplier: 1.0},
			User:    &User{ID: 2, Balance: 100},
		}

		stdEst, ok := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{
			Model:              "gpt-5.4",
			BodyBytes:          1024,
			Kind:               InflightEstimateToken,
			Turns:              openaivideo.MaxInferenceTurns,
			ExtraTurnBodyBytes: openaivideo.DefaultMaxTurnFrameBytes,
		})
		require.True(t, ok)
		require.Greater(t, stdEst, 2.0, "small single-turn MaxInputTokens must not crush multi-turn 16 MiB frame budget")

		prioEst, ok := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{
			Model:              "gpt-5.4",
			BodyBytes:          1024,
			Kind:               InflightEstimateToken,
			Turns:              openaivideo.MaxInferenceTurns,
			ExtraTurnBodyBytes: openaivideo.DefaultMaxTurnFrameBytes,
			ServiceTier:        "priority",
		})
		require.True(t, ok)
		require.InDelta(t, stdEst*2, prioEst, 1e-6, "priority video_read reservation must include 2x priority tier pricing")

		forcedFastKey := &APIKey{
			ID:      2,
			GroupID: &gid,
			Group:   &Group{ID: gid, Platform: PlatformOpenAI, RateMultiplier: 1.0, ForceOpenAIFast: true, LongContextPricingEnabled: true},
			User:    &User{ID: 2, Balance: 100},
		}
		forcedFastEst, ok := svc.EstimateInflightReservation(context.Background(), forcedFastKey, InflightEstimateRequest{
			Model:              "gpt-5.4",
			BodyBytes:          1024,
			Kind:               InflightEstimateToken,
			Turns:              openaivideo.MaxInferenceTurns,
			ExtraTurnBodyBytes: openaivideo.DefaultMaxTurnFrameBytes,
		})
		require.True(t, ok)
		require.InDelta(t, prioEst, forcedFastEst, 1e-6, "group ForceOpenAIFast must reserve 2x priority tier")

		// Large 100k-token prompt (MaxInputTokens raised to 200k) + 200k frame budget crosses >272k long-context ladder.
		svc.cfg.Billing.InflightReservation.MaxInputTokens = 200000
		longCtxEst, ok := svc.EstimateInflightReservation(context.Background(), forcedFastKey, InflightEstimateRequest{
			Model:              "gpt-5.4",
			BodyBytes:          400000, // 100,000 base input tokens + 200,000 frame budget > 272,000
			Kind:               InflightEstimateToken,
			Turns:              openaivideo.MaxInferenceTurns,
			ExtraTurnBodyBytes: openaivideo.DefaultMaxTurnFrameBytes,
		})
		require.True(t, ok)
		require.Greater(t, longCtxEst, forcedFastEst*2, "crossing 272k tokens on follow-up turns must trigger long-context reservation ladder")
	})

	t.Run("legacy selectAccountForModelWithExclusions attaches video scheduling context and skips ineligible accounts", func(t *testing.T) {
		gid := int64(756)
		accUnconfigured := *newOAuthVideoAccount(1, nil)
		accUnconfigured.Priority = 1
		accUnconfigured.GroupIDs = []int64{gid}

		accSpark := *newOAuthVideoAccount(2, map[string]any{"codex_video_read_bridge": true})
		accSpark.Priority = 2
		accSpark.GroupIDs = []int64{gid}
		accSpark.Credentials["model_mapping"] = map[string]any{"gpt-5.4": "gpt-5.3-codex-spark"}

		accOptIn := *newOAuthVideoAccount(3, map[string]any{"codex_video_read_bridge": true})
		accOptIn.Priority = 3
		accOptIn.GroupIDs = []int64{gid}

		cfg := &config.Config{}
		cfg.Gateway.CodexVideoReadBridgeEnabled = false
		svc := &OpenAIGatewayService{
			cfg:         cfg,
			accountRepo: &videoBridgeTestAccountRepo{accounts: []Account{accUnconfigured, accSpark, accOptIn}},
		}
		selected, err := svc.selectAccountForModelWithExclusions(
			context.Background(), &gid, PlatformOpenAI, "", "gpt-5.4", nil, false, 0, OpenAIEndpointCapabilityCodexVideoRead, false,
		)
		require.NoError(t, err)
		require.NotNil(t, selected)
		require.Equal(t, int64(3), selected.ID, "legacy selection entrypoint must skip both unconfigured and Spark-mapped accounts")
	})

	t.Run("round 6: time-pricing PricingAt reservation, retained outgoing buffer lease, coalesced opt-in cache, and zero-copy/leased SSE reader", func(t *testing.T) {
		// 1. Multi-turn estimate honors frozen PricingAt for channel time-pricing multipliers.
		gid := int64(766)
		inPrice := 2.5e-6
		outPrice := 15e-6
		chRepo := &videoBridgeTestChannelRepo{
			channels: []Channel{{
				ID:       1,
				Status:   StatusActive,
				GroupIDs: []int64{gid},
				ModelPricing: []ChannelModelPricing{{
					Platform:    PlatformOpenAI,
					Models:      []string{"gpt-5.4"},
					BillingMode: BillingModeToken,
					InputPrice:  &inPrice,
					OutputPrice: &outPrice,
					TimePricing: &ChannelTimePricing{
						Timezone: "UTC",
						Periods: []ChannelTimePricingPeriod{{
							StartTime:  "10:00",
							EndTime:    "12:00",
							Multiplier: 2.5,
						}},
					},
				}},
			}},
			platforms: map[int64]string{gid: PlatformOpenAI},
		}
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newOpenAIRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
		svc.channelService = NewChannelService(chRepo, nil, nil, nil, nil)
		svc.resolver = NewModelPricingResolver(svc.channelService, svc.billingService)
		svc.cfg.Billing.InflightReservation.Enabled = true
		svc.cfg.Billing.InflightReservation.DefaultMaxTokens = 8192

		apiKey := &APIKey{
			ID:      1,
			GroupID: &gid,
			Group:   &Group{ID: gid, Platform: PlatformOpenAI, RateMultiplier: 1.0},
			User:    &User{ID: 2, Balance: 100},
		}
		estReq := InflightEstimateRequest{
			Model:              "gpt-5.4",
			BodyBytes:          1024,
			Kind:               InflightEstimateToken,
			Turns:              openaivideo.MaxInferenceTurns,
			ExtraTurnBodyBytes: openaivideo.DefaultMaxTurnFrameBytes,
		}
		offPeakCtx := context.WithValue(context.Background(), openAIPricingAtCtxKey{}, time.Date(2026, 8, 17, 8, 0, 0, 0, time.UTC))
		peakCtx := context.WithValue(context.Background(), openAIPricingAtCtxKey{}, time.Date(2026, 8, 17, 11, 0, 0, 0, time.UTC))

		offPeakEst, ok := svc.EstimateInflightReservation(offPeakCtx, apiKey, estReq)
		require.True(t, ok)
		peakEst, ok := svc.EstimateInflightReservation(peakCtx, apiKey, estReq)
		require.True(t, ok)
		require.InDelta(t, offPeakEst*2.5, peakEst, 1e-6, "multi-turn reservation must apply channel TimePricing at frozen PricingAt")

		// Single-turn requests must also honor channel TimePricing at frozen PricingAt.
		singleReq := InflightEstimateRequest{Model: "gpt-5.4", BodyBytes: 1024, Kind: InflightEstimateToken}
		singleOff, ok := svc.EstimateInflightReservation(offPeakCtx, apiKey, singleReq)
		require.True(t, ok)
		singlePeak, ok := svc.EstimateInflightReservation(peakCtx, apiKey, singleReq)
		require.True(t, ok)
		require.InDelta(t, singleOff*2.5, singlePeak, 1e-6, "single-turn reservation must also apply channel TimePricing at frozen PricingAt")

		// 2. openAIVideoGroupOptInCache coalesces concurrent misses for the same key.
		var cache openAIVideoGroupOptInCache
		var loaderCalls atomic.Int32
		startGate := make(chan struct{})
		releaseLoader := make(chan struct{})
		var loaderEntered sync.Once
		key := openAIVideoOptInCacheKey{groupID: gid, hasGroup: true}

		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-startGate
				got := cache.getOrLoad(key, func() (bool, bool) {
					loaderCalls.Add(1)
					loaderEntered.Do(func() {})
					<-releaseLoader
					return true, true
				})
				require.True(t, got)
			}()
		}
		close(startGate)
		time.Sleep(20 * time.Millisecond)
		close(releaseLoader)
		wg.Wait()
		require.Equal(t, int32(1), loaderCalls.Load(), "concurrent cache misses must share one loader execution")

		// 3. Multi-line SSE terminal event reserves join buffer against WorkingLease and O(N) newline scan completes cleanly.
		store := openaivideo.NewStore()
		lease := store.NewWorkingLease()
		defer lease.ReleaseAll()
		multiLineSSE := "event: response.completed\n" +
			"data: {\n" +
			`data: "type":"response.completed","response":{"id":"r_ml","status":"completed"}` + "\n" +
			"data: }\n\n"
		rawRead, errRead := readOpenAIVideoTurnResponseBody(strings.NewReader(multiLineSSE), true, 1<<20, lease)
		require.NoError(t, errRead)
		require.Equal(t, multiLineSSE, string(rawRead))

		// 4. Outgoing preparedBody reservation stays charged while response body is being consumed.
		const remoteFileID = "file_remote_r6_hold"
		var usedDuringRespRead atomic.Int64
		codexTurns := 0
		holdStore := openaivideo.NewStore()
		holdLease, errLease := holdStore.AcquireWorkingLease()
		require.NoError(t, errLease)
		defer holdLease.ReleaseAll()

		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, body []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`))}, nil
				case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
					return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`))}, nil
				case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
					if req.Method == http.MethodDelete {
						return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					}
					switch gjson.GetBytes(body, "method").String() {
					case "initialize":
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}, "Mcp-Session-Id": []string{"sess-r6"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`))}, nil
					case "notifications/initialized":
						return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					default:
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"image","mimeType":"image/png","data":"` + testVideoFrameBase64 + `"}]}}`))}, nil
					}
				case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
					codexTurns++
					preparedLen := int64(len(body))
					var sse string
					if codexTurns == 1 {
						sse = "event: response.completed\n" +
							`data: {"type":"response.completed","response":{"id":"resp_h1","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"fc_1","type":"function_call","status":"completed","call_id":"call_1","name":"video_read","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}],"usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}}` + "\n\n"
					} else {
						sse = "event: response.completed\n" +
							`data: {"type":"response.completed","response":{"id":"resp_h2","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":70,"output_tokens":10,"total_tokens":80}}}` + "\n\n"
					}
					pr, pw := io.Pipe()
					go func() {
						prefix := "event: response.completed\n"
						_, _ = pw.Write([]byte(prefix))
						used := holdStore.WorkingUsed()
						if used >= preparedLen+32*1024 {
							usedDuringRespRead.Store(used)
						}
						_, _ = pw.Write([]byte(strings.TrimPrefix(sse, prefix)))
						_ = pw.Close()
					}()
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: pr}, nil
				default:
					return nil, errors.New("unexpected request")
				}
			},
		}
		cfgHold := &config.Config{}
		cfgHold.Gateway.CodexVideoReadBridgeEnabled = true
		cfgHold.Security.URLAllowlist.AllowInsecureHTTP = true
		svcHold := &OpenAIGatewayService{cfg: cfgHold, httpUpstream: upstream}
		reqBody := testHostedVideoRequestJSON("gpt-5.4", stagedFileID)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx := openaivideo.WithWorkingLease(openaivideo.WithFile(context.Background(), stagedFileID, videoBytes), holdLease)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)).WithContext(ctx)

		_, errHold := svcHold.Forward(ctx, c, newOAuthVideoAccount(1, nil), reqBody)
		require.NoError(t, errHold)
		require.Greater(t, usedDuringRespRead.Load(), int64(0), "preparedBody must remain charged in WorkingLease while response stream is consumed")
	})
}

func TestCodexVideoReadBridgeExplicitNilAndAdminCacheInvalidation(t *testing.T) {
	t.Run("explicit top-level nil does not fall through to nested legacy openai override", func(t *testing.T) {
		acc := &Account{
			Platform: PlatformOpenAI,
			Type:     AccountTypeOAuth,
			Extra: map[string]any{
				CodexVideoReadBridgeExtraKey: nil,
				PlatformOpenAI: map[string]any{
					CodexVideoReadBridgeExtraKey: true,
				},
			},
		}
		require.Nil(t, acc.CodexVideoReadBridgeOverride())
	})

	t.Run("adminServiceImpl invalidates OpenAIGatewayService video opt-in cache via runtimeBlocker", func(t *testing.T) {
		ctx := context.Background()
		groupID := int64(909)
		apiKey := &APIKey{
			ID:      1,
			GroupID: &groupID,
			Group:   &Group{ID: groupID, Platform: PlatformOpenAI},
		}
		repo := &videoBridgeTestAccountRepo{
			accounts: []Account{{
				ID:          1,
				Platform:    PlatformOpenAI,
				Type:        AccountTypeOAuth,
				Status:      StatusActive,
				Schedulable: true,
				GroupIDs:    []int64{groupID},
				Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acct_1"},
			}},
		}
		gwSvc := &OpenAIGatewayService{
			cfg:         &config.Config{},
			accountRepo: repo,
		}
		require.False(t, gwSvc.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, apiKey))

		// Simulate account toggle enabled in DB while 5s negative cache entry is still fresh.
		repo.accounts[0].Extra = map[string]any{CodexVideoReadBridgeExtraKey: true}
		require.False(t, gwSvc.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, apiKey), "cached negative result before invalidation")

		adminSvc := &adminServiceImpl{runtimeBlocker: gwSvc}
		adminSvc.invalidateOpenAIVideoOptInCache()

		require.True(t, gwSvc.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, apiKey), "invalidation must immediately expose account opt-in")
	})
}
