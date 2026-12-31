package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIAPIKeyVideoReadURLHelpers(t *testing.T) {
	urlCases := []struct {
		base string
		want string
	}{
		{"https://api.openai.com", "https://api.openai.com/v1/files"},
		{"https://api.openai.com/v1", "https://api.openai.com/v1/files"},
		{"https://api.openai.com/v1/", "https://api.openai.com/v1/files"},
		{"https://relay.example.com/openai/v1", "https://relay.example.com/openai/v1/files"},
		{"https://relay.example.com/v1/responses", "https://relay.example.com/v1/files"},
		{"https://relay.example.com/openai/v1/responses", "https://relay.example.com/openai/v1/files"},
		{"https://relay.example.com/responses", "https://relay.example.com/v1/files"},
		{"https://relay.example.com/v4", "https://relay.example.com/v4/files"},
		{"https://relay.example.com/v1?api-version=2026", "https://relay.example.com/v1/files?api-version=2026"},
	}
	for _, tc := range urlCases {
		require.Equal(t, tc.want, buildOpenAIFilesURL(tc.base), "base=%s", tc.base)
	}

	delURL, err := appendOpenAIFilesIDURL("https://relay.example.com/v1/files?api-version=2026", "file-abc_123")
	require.NoError(t, err)
	require.Equal(t, "https://relay.example.com/v1/files/file-abc_123?api-version=2026", delURL)

	require.True(t, isValidUpstreamVideoFileID("file-0123456789abcdef"))
	require.True(t, isValidUpstreamVideoFileID("file_abc123"))
	for _, bad := range []string{"", ".", "..", "file/../x", "file/1", `file\1`, "file?a=1", "file#x", "file%2f1", "file 1", "file\r\n1", strings.Repeat("a", 257)} {
		require.False(t, isValidUpstreamVideoFileID(bad), "expected invalid id: %q", bad)
	}

	require.Equal(t, "clip.mp4", sanitizeMultipartHeaderFilename(`/tmp/dir/clip.mp4`))
	require.Equal(t, "clip.mp4", sanitizeMultipartHeaderFilename(`C:\dir\clip.mp4`))
	require.Equal(t, "demo.mp4", sanitizeMultipartHeaderFilename("de\"mo\r\n.mp4"))
	require.Equal(t, "video.mp4", sanitizeMultipartHeaderFilename(".."))
}

func headerValueCaseInsensitive(h http.Header, name string) string {
	for k, vals := range h {
		if strings.EqualFold(k, name) && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

func TestForwardOpenAIAPIKeyVideoReadRelayEndToEnd(t *testing.T) {
	gin.SetMode(gin.TestMode)

	videoBytes := testVideoMP4Bytes()
	const localFileID = "file-aabbccddeeff001122334455"
	const upstreamFileID = "file-upstream998877665544"

	for _, tc := range []struct {
		name              string
		passthrough       bool
		requestModel      string
		modelMapping      map[string]any
		wantUpstreamModel string
		wantResponseModel string
		wantCustomHeader  string
	}{
		{
			name:              "standard api key relay maps model, uploads multipart, forwards responses, and cleans up file",
			passthrough:       false,
			requestModel:      "public-video-model",
			modelMapping:      map[string]any{"public-video-model": "gpt-5.4"},
			wantUpstreamModel: "gpt-5.4",
			wantResponseModel: "public-video-model",
			wantCustomHeader:  "relay-v1",
		},
		{
			name:              "passthrough api key relay preserves model and executes upload-forward-delete lifecycle",
			passthrough:       true,
			requestModel:      "gpt-5.4",
			wantUpstreamModel: "gpt-5.4",
			wantResponseModel: "gpt-5.4",
			wantCustomHeader:  "relay-v1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &scriptedVideoUpstream{}
			upstream.handler = func(req *http.Request, body []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && req.URL.String() == "https://relay.example.com/v1/files":
					require.Equal(t, "Bearer sk-upstream-relay", req.Header.Get("Authorization"))
					require.Equal(t, tc.wantCustomHeader, headerValueCaseInsensitive(req.Header, "X-Relay-Tag"))
					require.Greater(t, req.ContentLength, int64(len(videoBytes)))

					mediaType, params, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
					require.NoError(t, err)
					require.Equal(t, "multipart/form-data", mediaType)
					mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
					parts := map[string][]byte{}
					var uploadedFilename string
					for {
						part, errPart := mr.NextPart()
						if errors.Is(errPart, io.EOF) {
							break
						}
						require.NoError(t, errPart)
						data, errRead := io.ReadAll(part)
						require.NoError(t, errRead)
						parts[part.FormName()] = data
						if part.FormName() == "file" {
							uploadedFilename = part.FileName()
						}
						_ = part.Close()
					}
					require.Equal(t, "user_data", string(parts["purpose"]))
					require.Equal(t, videoBytes, parts["file"])
					require.Equal(t, "sample-clip.mp4", uploadedFilename)

					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"id":"` + upstreamFileID + `","object":"file","purpose":"user_data","status":"processed"}`)),
					}, nil

				case req.Method == http.MethodPost && req.URL.String() == "https://relay.example.com/v1/responses":
					require.Equal(t, "Bearer sk-upstream-relay", req.Header.Get("Authorization"))
					require.Equal(t, tc.wantCustomHeader, headerValueCaseInsensitive(req.Header, "X-Relay-Tag"))
					require.Equal(t, "application/json", req.Header.Get("Accept"))
					require.Empty(t, req.Header.Get(responsesLiteHeaderKey))
					require.Empty(t, req.Header.Get("X-Codex-Turn-State"))

					require.Equal(t, tc.wantUpstreamModel, gjson.GetBytes(body, "model").String())
					require.Equal(t, "Inspect carefully.", gjson.GetBytes(body, "instructions").String())
					require.Equal(t, "video_read", gjson.GetBytes(body, "tools.0.type").String())
					require.Equal(t, "server", gjson.GetBytes(body, "tools.0.execution").String())
					require.Equal(t, upstreamFileID, gjson.GetBytes(body, "input.0.content.1.file_id").String())
					require.NotContains(t, string(body), localFileID)

					return &http.Response{
						StatusCode: http.StatusOK,
						Header: http.Header{
							"Content-Type": []string{"application/json"},
							"X-Request-Id": []string{"req-relay-video-1"},
						},
						Body: io.NopCloser(strings.NewReader(`{
							"id": "resp_relay_video_1",
							"object": "response",
							"status": "completed",
							"model": "` + tc.wantUpstreamModel + `",
							"instructions": "Inspect carefully.",
							"service_tier": "default",
							"output": [
								{"type":"video_read_call","id":"vrc_1","call_id":"call_1","status":"completed","execution":"server","start_seconds":0,"end_seconds":2,"modalities":["frames"],"frames":{"fps":1}},
								{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Relay inspected the video successfully."}]}
							],
							"usage": {
								"input_tokens": 420,
								"input_tokens_details": {"cached_tokens": 120},
								"output_tokens": 65,
								"total_tokens": 485
							}
						}`)),
					}, nil

				case req.Method == http.MethodDelete && req.URL.String() == "https://relay.example.com/v1/files/"+upstreamFileID:
					require.Equal(t, "Bearer sk-upstream-relay", req.Header.Get("Authorization"))
					require.Equal(t, tc.wantCustomHeader, headerValueCaseInsensitive(req.Header, "X-Relay-Tag"))
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"id":"` + upstreamFileID + `","object":"file","deleted":true}`)),
					}, nil

				default:
					t.Fatalf("unexpected upstream request: %s %s", req.Method, req.URL.String())
					return nil, nil
				}
			}

			cfg := &config.Config{}
			cfg.Gateway.CodexVideoReadBridgeEnabled = false // global off; account opt-in drives it
			svc := &OpenAIGatewayService{
				cfg:          cfg,
				httpUpstream: upstream,
			}

			creds := map[string]any{
				"api_key":                 "sk-upstream-relay",
				"base_url":                "https://relay.example.com/v1",
				"header_override_enabled": true,
				"header_overrides": map[string]any{
					"X-Relay-Tag": tc.wantCustomHeader,
				},
			}
			if tc.modelMapping != nil {
				creds["model_mapping"] = tc.modelMapping
			}
			extra := map[string]any{
				CodexVideoReadBridgeExtraKey: true,
			}
			if tc.passthrough {
				extra["openai_passthrough"] = true
			}
			account := &Account{
				ID:          701,
				Name:        "relay-apikey",
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 4,
				Credentials: creds,
				Extra:       extra,
			}

			reqBody := []byte(`{
				"model": "` + tc.requestModel + `",
				"instructions": "Inspect carefully.",
				"tools": [{"type": "video_read", "execution": "server"}],
				"input": [{
					"type": "message",
					"role": "user",
					"content": [
						{"type": "input_text", "text": "What is in the clip?"},
						{"type": "input_video_reference", "execution": "server", "file_id": "` + localFileID + `"}
					]
				}]
			}`)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(responsesLiteHeaderKey, "1")
			req.Header.Set("X-Codex-Turn-State", "stale-turn-state")
			ctx := openaivideo.WithFileWithName(req.Context(), localFileID, "sample-clip.mp4", videoBytes)
			ctx = openaivideo.WithClientModel(ctx, tc.requestModel)
			lease, leaseErr := svc.VideoStore().AcquireWorkingLease()
			require.NoError(t, leaseErr)
			defer lease.ReleaseAll()
			ctx = openaivideo.WithWorkingLease(ctx, lease)
			req = req.WithContext(ctx)
			c.Request = req

			result, err := svc.Forward(ctx, c, account, reqBody)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
			require.Equal(t, tc.wantResponseModel, gjson.GetBytes(rec.Body.Bytes(), "model").String())
			require.Equal(t, "Inspect carefully.", gjson.GetBytes(rec.Body.Bytes(), "instructions").String())
			require.Greater(t, gjson.GetBytes(rec.Body.Bytes(), "created_at").Int(), int64(0))
			require.Equal(t, "Relay inspected the video successfully.", gjson.GetBytes(rec.Body.Bytes(), "output.1.content.0.text").String())

			require.Equal(t, "req-relay-video-1", result.RequestID)
			require.Equal(t, "resp_relay_video_1", result.ResponseID)
			require.Equal(t, 420, result.Usage.InputTokens)
			require.Equal(t, 120, result.Usage.CacheReadInputTokens)
			require.Equal(t, 65, result.Usage.OutputTokens)
			require.Equal(t, tc.wantUpstreamModel, result.UpstreamModel)
			require.Equal(t, tc.wantUpstreamModel, result.UpstreamResponseModel)
			require.False(t, result.Stream)

			calls := upstream.snapshot()
			require.Len(t, calls, 3, "expected upload -> responses -> delete")
			require.Equal(t, http.MethodPost, calls[0].method)
			require.True(t, calls[0].redirectsDisabled)
			require.Equal(t, http.MethodPost, calls[1].method)
			require.True(t, calls[1].redirectsDisabled)
			require.Equal(t, http.MethodDelete, calls[2].method)
			require.True(t, calls[2].redirectsDisabled)
			require.Equal(t, int64(0), svc.VideoStore().WorkingUsed())
		})
	}
}

func TestForwardOpenAIAPIKeyVideoReadPreUploadAndPostUploadBoundaries(t *testing.T) {
	gin.SetMode(gin.TestMode)

	videoBytes := testVideoMP4Bytes()
	const localFileID = "file-11223344556677889900aabb"
	const upstreamFileID = "file-up-boundary-01"

	newBody := func(model string) []byte {
		return []byte(`{
			"model": "` + model + `",
			"tools": [{"type": "video_read", "execution": "server"}],
			"input": [{
				"type": "message",
				"role": "user",
				"content": [
					{"type": "input_text", "text": "Inspect"},
					{"type": "input_video_reference", "execution": "server", "file_id": "` + localFileID + `"}
				]
			}]
		}`)
	}

	newAccount := func() *Account {
		return &Account{
			ID:          710,
			Name:        "relay-boundary",
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Status:      StatusActive,
			Schedulable: true,
			Concurrency: 4,
			Credentials: map[string]any{
				"api_key":  "sk-relay",
				"base_url": "https://relay.example.com",
			},
			Extra: map[string]any{CodexVideoReadBridgeExtraKey: true},
		}
	}

	t.Run("spark model rejected before upload", func(t *testing.T) {
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
				t.Fatalf("unexpected upstream call: %s %s", req.Method, req.URL.String())
				return nil, nil
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := newBody("gpt-5.3-codex-spark")
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		ctx := openaivideo.WithFile(req.Context(), localFileID, videoBytes)
		c.Request = req.WithContext(ctx)

		_, err := svc.Forward(ctx, c, newAccount(), body)
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), "does not support video_read")
		require.Empty(t, upstream.snapshot())
	})

	t.Run("files endpoint 404 returns account-neutral compatibility failover", func(t *testing.T) {
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, "https://relay.example.com/v1/files", req.URL.String())
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"not_found_error","message":"Files API is not enabled"}}`)),
				}, nil
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := newBody("gpt-5.4")
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		ctx := openaivideo.WithFile(req.Context(), localFileID, videoBytes)
		c.Request = req.WithContext(ctx)

		_, err := svc.Forward(ctx, c, newAccount(), body)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusNotFound, failoverErr.StatusCode)
		require.True(t, failoverErr.ShouldRetryNextAccount())
		require.False(t, failoverErr.ShouldReportAccountScheduleFailure())
		require.False(t, c.Writer.Written(), "failover must leave response uncommitted for next account")
	})

	t.Run("files endpoint 413 returns local non-failover error", func(t *testing.T) {
		upstream := &scriptedVideoUpstream{
			handler: func(_ *http.Request, _ []byte, _ int) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusRequestEntityTooLarge,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"file_too_large","message":"too large"}}`)),
				}, nil
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := newBody("gpt-5.4")
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		ctx := openaivideo.WithFile(req.Context(), localFileID, videoBytes)
		c.Request = req.WithContext(ctx)

		_, err := svc.Forward(ctx, c, newAccount(), body)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(err, &failoverErr))
		require.True(t, openaivideo.IsAccountNeutralError(err))
		require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	})

	t.Run("post-upload 429 on responses stops without failover and cleans up upstream file", func(t *testing.T) {
		var deleted atomic.Bool
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1/files"):
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"id":"` + upstreamFileID + `"}`)),
					}, nil
				case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1/responses"):
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited upstream"}}`)),
					}, nil
				case req.Method == http.MethodDelete && strings.HasSuffix(req.URL.Path, "/v1/files/"+upstreamFileID):
					deleted.Store(true)
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"deleted":true}`)),
					}, nil
				default:
					t.Fatalf("unexpected request: %s %s", req.Method, req.URL.String())
					return nil, nil
				}
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := newBody("gpt-5.4")
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		ctx := openaivideo.WithFile(req.Context(), localFileID, videoBytes)
		c.Request = req.WithContext(ctx)

		_, err := svc.Forward(ctx, c, newAccount(), body)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(err, &failoverErr), "post-upload failure must not fail over")
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.True(t, deleted.Load(), "upstream file must be cleaned up on post-upload error")
	})

	t.Run("post-upload 403 content_policy_violation returns account-neutral ModerationError and cleans up", func(t *testing.T) {
		var deleted atomic.Bool
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1/files"):
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"id":"` + upstreamFileID + `"}`)),
					}, nil
				case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1/responses"):
					return &http.Response{
						StatusCode: http.StatusForbidden,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"content_policy_violation","message":"blocked frame"}}`)),
					}, nil
				case req.Method == http.MethodDelete && strings.HasSuffix(req.URL.Path, "/v1/files/"+upstreamFileID):
					deleted.Store(true)
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"deleted":true}`)),
					}, nil
				default:
					t.Fatalf("unexpected request: %s %s", req.Method, req.URL.String())
					return nil, nil
				}
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := newBody("gpt-5.4")
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		ctx := openaivideo.WithFile(req.Context(), localFileID, videoBytes)
		c.Request = req.WithContext(ctx)

		_, err := svc.Forward(ctx, c, newAccount(), body)
		require.True(t, openaivideo.IsAccountNeutralError(err))
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Equal(t, "content_policy_violation", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
		require.True(t, deleted.Load())
	})

	t.Run("client disconnect mid-responses still drains usage and deletes upstream file", func(t *testing.T) {
		var deleted atomic.Bool
		reqCtx, cancelReq := context.WithCancel(context.Background())
		upstream := &scriptedVideoUpstream{
			handler: func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
				switch {
				case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1/files"):
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"id":"` + upstreamFileID + `"}`)),
					}, nil
				case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1/responses"):
					// Simulate client disconnecting while upstream completes its call.
					cancelReq()
					time.Sleep(15 * time.Millisecond)
					require.NoError(t, req.Context().Err(), "detached drain context must survive client cancel")
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body: io.NopCloser(strings.NewReader(`{
							"id":"resp_drain_1","object":"response","status":"completed","model":"gpt-5.4",
							"output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"done"}]}],
							"usage":{"input_tokens":310,"output_tokens":40,"total_tokens":350}
						}`)),
					}, nil
				case req.Method == http.MethodDelete && strings.HasSuffix(req.URL.Path, "/v1/files/"+upstreamFileID):
					require.NoError(t, req.Context().Err(), "cleanup delete must use WithoutCancel context")
					deleted.Store(true)
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"deleted":true}`)),
					}, nil
				default:
					t.Fatalf("unexpected request: %s %s", req.Method, req.URL.String())
					return nil, nil
				}
			},
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := newBody("gpt-5.4")
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body)).WithContext(reqCtx)
		ctx := openaivideo.WithFile(req.Context(), localFileID, videoBytes)
		c.Request = req.WithContext(ctx)

		res, err := svc.Forward(ctx, c, newAccount(), body)
		require.ErrorIs(t, err, context.Canceled)
		require.NotNil(t, res, "completed upstream usage must still be returned for billing on disconnect")
		require.True(t, res.ClientDisconnect)
		require.Equal(t, 310, res.Usage.InputTokens)
		require.Equal(t, 40, res.Usage.OutputTokens)
		require.True(t, deleted.Load(), "upstream staged file must still be deleted after disconnect")
	})
}
