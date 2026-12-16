package service

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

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
}

func (r *videoBridgeTestChannelRepo) ListAll(context.Context) ([]Channel, error) {
	return r.channels, nil
}

func (r *videoBridgeTestChannelRepo) GetGroupPlatforms(context.Context, []int64) (map[int64]string, error) {
	return r.platforms, nil
}

type videoBridgeTestAccountRepo struct {
	AccountRepository
	accounts      []Account
	setErrorCalls int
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
			name: "apikey account is unsupported",
			mutate: func(a *Account) *Account {
				a.Type = AccountTypeAPIKey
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

	t.Run("apikey account opt-in does not enable staging", func(t *testing.T) {
		apiKeyAcc := Account{
			ID:          202,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Status:      StatusActive,
			Schedulable: true,
			GroupIDs:    []int64{groupID},
			Credentials: map[string]any{"api_key": "sk-test"},
			Extra:       map[string]any{"codex_video_read_bridge": true},
		}
		svc := makeService(false, nil, []Account{apiKeyAcc})
		require.False(t, svc.IsCodexVideoReadBridgeEnabledForAPIKey(ctx, openAIKey))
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
