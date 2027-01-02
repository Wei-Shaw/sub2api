package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func makeLargeTestPNGDataURI(sizeBytes int, seed byte) string {
	raw := make([]byte, sizeBytes)
	copy(raw, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	for i := 8; i < len(raw); i++ {
		raw[i] = byte((i + int(seed)) % 251)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)
}

func makeOffloadTestAccount(platform, baseURL string, enabled bool) *Account {
	extra := map[string]any{
		openai_compat.ExtraKeyResponsesSupported: true,
	}
	if enabled {
		extra[ResponsesImageFileOffloadExtraKey] = true
	}
	creds := map[string]any{
		"api_key": "sk-test-key",
	}
	if baseURL != "" {
		creds["base_url"] = baseURL
	}
	if platform == PlatformDeepseek {
		creds["api_protocol"] = APIProtocolResponses
	}
	return &Account{
		ID:          27,
		Name:        "deepseek-offload-test",
		Platform:    platform,
		Type:        AccountTypeAPIKey,
		Extra:       extra,
		Credentials: creds,
		Status:      StatusActive,
		Schedulable: true,
	}
}

func newResponsesOffloadHTTPRequest(t *testing.T, targetURL, authHeader string, body []byte) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, targetURL, bytes.NewReader(body))
	require.NoError(t, err)
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Type", "application/json")
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	return req
}

type offloadTestUpstream struct {
	mu      sync.Mutex
	handler func(req *http.Request, body []byte) (*http.Response, error)
}

func (u *offloadTestUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
	}
	return u.handler(req, body)
}

func (u *offloadTestUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func okResponsesJSONResponse() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(bytes.NewReader([]byte(
			`{"id":"resp_ok","object":"response","model":"deepseek-flash","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}`,
		))),
	}
}

func parseMultipartFields(t *testing.T, contentType string, body []byte) (fields map[string]string, fileContentType string, fileBytes []byte) {
	t.Helper()
	_, params, err := mime.ParseMediaType(contentType)
	require.NoError(t, err)
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	fields = make(map[string]string)
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		data, err := io.ReadAll(part)
		require.NoError(t, err)
		if part.FormName() == "file" {
			fileContentType = part.Header.Get("Content-Type")
			fileBytes = data
		} else {
			fields[part.FormName()] = string(data)
		}
	}
	return fields, fileContentType, fileBytes
}

func TestAccountIsResponsesImageFileOffloadEnabled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		account *Account
		want    bool
	}{
		{
			name:    "nil account",
			account: nil,
			want:    false,
		},
		{
			name:    "openai apikey enabled",
			account: makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true),
			want:    true,
		},
		{
			name:    "deepseek native apikey enabled",
			account: makeOffloadTestAccount(PlatformDeepseek, "", true),
			want:    true,
		},
		{
			name:    "kimi apikey enabled",
			account: makeOffloadTestAccount(PlatformKimi, "", true),
			want:    true,
		},
		{
			name:    "disabled by default",
			account: makeOffloadTestAccount(PlatformDeepseek, "", false),
			want:    false,
		},
		{
			name: "non-bool extra ignored",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeAPIKey,
				Extra:    map[string]any{ResponsesImageFileOffloadExtraKey: "true"},
			},
			want: false,
		},
		{
			name: "openai oauth rejected",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeOAuth,
				Extra:    map[string]any{ResponsesImageFileOffloadExtraKey: true},
			},
			want: false,
		},
		{
			name: "openai setup-token rejected",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeSetupToken,
				Extra:    map[string]any{ResponsesImageFileOffloadExtraKey: true},
			},
			want: false,
		},
		{
			name: "anthropic apikey rejected",
			account: &Account{
				Platform: PlatformAnthropic,
				Type:     AccountTypeAPIKey,
				Extra:    map[string]any{ResponsesImageFileOffloadExtraKey: true},
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.account.IsResponsesImageFileOffloadEnabled())
		})
	}
}

func TestDeriveResponsesFilesEndpointURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"https://api.deepseek.com/responses", "https://api.deepseek.com/files", true},
		{"https://api.deepseek.com/v1/responses", "https://api.deepseek.com/v1/files", true},
		{"https://api.openai.com/v1/responses?foo=1", "https://api.openai.com/v1/files", true},
		{"https://open.bigmodel.cn/api/paas/v4/responses/", "https://open.bigmodel.cn/api/paas/v4/files", true},
		{"https://api.openai.com/v1/responses/compact", "", false},
		{"https://api.openai.com/v1/chat/completions", "", false},
	}

	for _, tt := range tests {
		parsed, err := url.Parse(tt.in)
		require.NoError(t, err)
		got, ok := deriveResponsesFilesEndpointURL(parsed)
		require.Equal(t, tt.wantOK, ok, tt.in)
		require.Equal(t, tt.want, got, tt.in)
	}
}

func TestResponsesImageFileOffload_UploadAndCacheHit(t *testing.T) {
	t.Parallel()

	dataURI := makeLargeTestPNGDataURI(20*1024, 1)
	var uploadCount atomic.Int32
	var responsesBodies [][]byte
	var capturedFields map[string]string
	var capturedMIME string
	var capturedFileLen int

	upstream := &offloadTestUpstream{}
	upstream.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		if req.URL.Path == "/v1/files" {
			uploadCount.Add(1)
			fields, mimeType, fileBytes := parseMultipartFields(t, req.Header.Get("Content-Type"), body)
			upstream.mu.Lock()
			capturedFields = fields
			capturedMIME = mimeType
			capturedFileLen = len(fileBytes)
			upstream.mu.Unlock()
			require.Equal(t, "Bearer sk-test-key", req.Header.Get("Authorization"))
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(bytes.NewReader([]byte(
					fmt.Sprintf(`{"id":"file-api-abc123","expires_at":%d}`, time.Now().Add(72*time.Hour).Unix()),
				))),
			}, nil
		}
		require.Equal(t, "/v1/responses", req.URL.Path)
		upstream.mu.Lock()
		responsesBodies = append(responsesBodies, body)
		upstream.mu.Unlock()
		return okResponsesJSONResponse(), nil
	}

	svc := &OpenAIGatewayService{httpUpstream: upstream}
	account := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)

	// Turn 1: uploads image once and replaces image_url with file_id, keeping detail.
	body1 := []byte(`{"model":"deepseek-flash","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"turn1"},{"type":"input_image","image_url":"` + dataURI + `","detail":"high"}]}]}`)
	req1 := newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-test-key", body1)
	resp1, err := svc.doOpenAIUpstream(req1, "", account)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp1.StatusCode)
	_ = resp1.Body.Close()

	require.Equal(t, int32(1), uploadCount.Load())
	require.Equal(t, "user_data", capturedFields["purpose"])
	require.Equal(t, "created_at", capturedFields["expires_after[anchor]"])
	require.Equal(t, "259200", capturedFields["expires_after[seconds]"])
	require.Equal(t, "image/png", capturedMIME)
	require.Equal(t, 20*1024, capturedFileLen)

	require.Len(t, responsesBodies, 1)
	require.Equal(t, "file-api-abc123", gjson.GetBytes(responsesBodies[0], "input.0.content.1.file_id").String())
	require.Equal(t, "high", gjson.GetBytes(responsesBodies[0], "input.0.content.1.detail").String())
	require.False(t, gjson.GetBytes(responsesBodies[0], "input.0.content.1.image_url").Exists())
	require.Less(t, len(responsesBodies[0]), 500)

	// Turn 2: same image in history + nested tool output -> 0 uploads (cache hit).
	body2 := []byte(`{"model":"deepseek-flash","input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"` + dataURI + `"}]},{"type":"function_call_output","call_id":"c1","output":[{"type":"input_image","image_url":"` + dataURI + `"}]}]}`)
	req2 := newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-test-key", body2)
	resp2, err := svc.doOpenAIUpstream(req2, "", account)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp2.StatusCode)
	_ = resp2.Body.Close()

	require.Equal(t, int32(1), uploadCount.Load(), "second turn must reuse cached file_id")
	require.Len(t, responsesBodies, 2)
	require.Equal(t, "file-api-abc123", gjson.GetBytes(responsesBodies[1], "input.0.content.0.file_id").String())
	require.Equal(t, "file-api-abc123", gjson.GetBytes(responsesBodies[1], "input.1.output.0.file_id").String())
}

func TestResponsesImageFileOffload_SkipsWhenNotEligible(t *testing.T) {
	t.Parallel()

	largeURI := makeLargeTestPNGDataURI(20*1024, 2)
	tinyURI := makeLargeTestPNGDataURI(1024, 3) // < 16 KiB
	svgURI := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), 20*1024))

	var uploadCount atomic.Int32
	upstream := &offloadTestUpstream{
		handler: func(req *http.Request, body []byte) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/files") {
				uploadCount.Add(1)
			}
			return okResponsesJSONResponse(), nil
		},
	}
	svc := &OpenAIGatewayService{httpUpstream: upstream}

	// 1. Account disabled
	disabledAcct := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, false)
	body := []byte(`{"model":"deepseek-flash","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + largeURI + `"}]}]}`)
	resp, err := svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-1", body), "", disabledAcct)
	require.NoError(t, err)
	_ = resp.Body.Close()

	// 2. /responses/compact excluded
	enabledAcct := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)
	resp, err = svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses/compact", "Bearer sk-1", body), "", enabledAcct)
	require.NoError(t, err)
	_ = resp.Body.Close()

	// 3. ChatGPT Codex URL excluded
	resp, err = svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, chatgptCodexURL, "Bearer sk-1", body), "", enabledAcct)
	require.NoError(t, err)
	_ = resp.Body.Close()

	// 4. Tiny image & unsupported SVG left inline
	mixedBody := []byte(`{"model":"deepseek-flash","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + tinyURI + `"},{"type":"input_image","image_url":"` + svgURI + `"},{"type":"input_image","file_id":"file-existing"}]}]}`)
	resp, err = svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-1", mixedBody), "", enabledAcct)
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, int32(0), uploadCount.Load())
}

func TestResponsesImageFileOffload_ConcurrentSingleflight(t *testing.T) {
	t.Parallel()

	dataURI := makeLargeTestPNGDataURI(20*1024, 9)
	var uploadCount atomic.Int32

	upstream := &offloadTestUpstream{
		handler: func(req *http.Request, body []byte) (*http.Response, error) {
			if req.URL.Path == "/v1/files" {
				uploadCount.Add(1)
				time.Sleep(40 * time.Millisecond)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"id":"file-sf-1"}`))),
				}, nil
			}
			require.Equal(t, "file-sf-1", gjson.GetBytes(body, "input.0.content.0.file_id").String())
			return okResponsesJSONResponse(), nil
		},
	}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	account := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)

	body := []byte(`{"model":"deepseek-flash","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + dataURI + `"}]}]}`)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-sf", body)
			resp, err := svc.doOpenAIUpstream(req, "", account)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			_ = resp.Body.Close()
		}()
	}
	wg.Wait()
	require.Equal(t, int32(1), uploadCount.Load(), "concurrent identical images must share one singleflight upload")
}

func TestResponsesImageFileOffload_CacheIsolatedByAccountAndAPIKey(t *testing.T) {
	t.Parallel()

	dataURI := makeLargeTestPNGDataURI(20*1024, 11)
	var uploadCount atomic.Int32
	var seenFileIDs []string

	upstream := &offloadTestUpstream{}
	upstream.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		if req.URL.Path == "/v1/files" {
			n := uploadCount.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(fmt.Sprintf(`{"id":"file-iso-%d"}`, n)))),
			}, nil
		}
		upstream.mu.Lock()
		seenFileIDs = append(seenFileIDs, gjson.GetBytes(body, "input.0.content.0.file_id").String())
		upstream.mu.Unlock()
		return okResponsesJSONResponse(), nil
	}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	acct1 := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)
	acct1.ID = 101
	acct2 := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)
	acct2.ID = 102

	body := []byte(`{"model":"deepseek-flash","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + dataURI + `"}]}]}`)

	// Account 1, key A
	resp, err := svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-key-a", body), "", acct1)
	require.NoError(t, err)
	_ = resp.Body.Close()

	// Account 1, rotated key B -> must NOT reuse key A's file_id
	resp, err = svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-key-b", body), "", acct1)
	require.NoError(t, err)
	_ = resp.Body.Close()

	// Account 2, key A -> must NOT reuse account 1's file_id
	resp, err = svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-key-a", body), "", acct2)
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, int32(3), uploadCount.Load())
	require.Equal(t, []string{"file-iso-1", "file-iso-2", "file-iso-3"}, seenFileIDs)
}

func TestResponsesImageFileOffload_UploadCompatibilityFallbacks(t *testing.T) {
	t.Parallel()

	dataURI := makeLargeTestPNGDataURI(20*1024, 13)
	var attempts []map[string]string

	upstream := &offloadTestUpstream{}
	upstream.handler = func(req *http.Request, body []byte) (*http.Response, error) {
		if req.URL.Path == "/v1/files" {
			fields, _, _ := parseMultipartFields(t, req.Header.Get("Content-Type"), body)
			upstream.mu.Lock()
			attempts = append(attempts, fields)
			attemptNum := len(attempts)
			upstream.mu.Unlock()
			switch attemptNum {
			case 1:
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"error":{"message":"unknown parameter: expires_after"}}`))),
				}, nil
			case 2:
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"error":{"message":"purpose 'user_data' is not supported, use vision"}}`))),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"id":"file-vision-ok"}`))),
				}, nil
			}
		}
		require.Equal(t, "file-vision-ok", gjson.GetBytes(body, "input.0.content.0.file_id").String())
		return okResponsesJSONResponse(), nil
	}

	svc := &OpenAIGatewayService{httpUpstream: upstream}
	account := makeOffloadTestAccount(PlatformOpenAI, "https://relay.example.com", true)
	body := []byte(`{"model":"gpt-5","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + dataURI + `"}]}]}`)
	resp, err := svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, "https://relay.example.com/v1/responses", "Bearer sk-relay", body), "", account)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()

	require.Len(t, attempts, 3)
	require.Equal(t, "user_data", attempts[0]["purpose"])
	require.Equal(t, "259200", attempts[0]["expires_after[seconds]"])
	require.Equal(t, "user_data", attempts[1]["purpose"])
	require.Empty(t, attempts[1]["expires_after[seconds]"])
	require.Equal(t, "vision", attempts[2]["purpose"])
	require.Empty(t, attempts[2]["expires_after[seconds]"])
}

func TestResponsesImageFileOffload_FailOpenOnUploadFailure(t *testing.T) {
	t.Parallel()

	dataURI := makeLargeTestPNGDataURI(20*1024, 15)
	var sentResponsesBody []byte

	upstream := &offloadTestUpstream{
		handler: func(req *http.Request, body []byte) (*http.Response, error) {
			if req.URL.Path == "/v1/files" {
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"error":"boom"}`))),
				}, nil
			}
			sentResponsesBody = body
			return okResponsesJSONResponse(), nil
		},
	}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	account := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)

	body := []byte(`{"model":"deepseek-flash","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + dataURI + `"}]}]}`)
	resp, err := svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-failopen", body), "", account)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()

	require.Equal(t, dataURI, gjson.GetBytes(sentResponsesBody, "input.0.content.0.image_url").String())
	require.False(t, gjson.GetBytes(sentResponsesBody, "input.0.content.0.file_id").Exists())
}

func TestResponsesImageFileOffload_StaleFileIDSelfHealingRetry(t *testing.T) {
	t.Parallel()

	dataURI := makeLargeTestPNGDataURI(20*1024, 17)
	var uploadCount atomic.Int32
	var responsesCalls atomic.Int32

	upstream := &offloadTestUpstream{
		handler: func(req *http.Request, body []byte) (*http.Response, error) {
			if req.URL.Path == "/v1/files" {
				n := uploadCount.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(fmt.Sprintf(`{"id":"file-v%d"}`, n)))),
				}, nil
			}
			call := responsesCalls.Add(1)
			gotFileID := gjson.GetBytes(body, "input.0.content.0.file_id").String()
			if call == 1 {
				require.Equal(t, "file-v1", gotFileID)
				return okResponsesJSONResponse(), nil
			}
			if call == 2 {
				// Simulate upstream purging file-v1 before Turn 2.
				require.Equal(t, "file-v1", gotFileID)
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(bytes.NewReader([]byte(
						`{"error":{"message":"input: the following file_ids do not exist or are not created under your account: file-v1"}}`,
					))),
				}, nil
			}
			// Self-healed replay must carry the freshly uploaded file-v2.
			require.Equal(t, "file-v2", gotFileID)
			return okResponsesJSONResponse(), nil
		},
	}

	svc := &OpenAIGatewayService{httpUpstream: upstream}
	account := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)
	body := []byte(`{"model":"deepseek-flash","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + dataURI + `"}]}]}`)

	// Turn 1 populates cache with file-v1.
	resp1, err := svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-heal", body), "", account)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp1.StatusCode)
	_ = resp1.Body.Close()

	// Turn 2 hits stale file-v1, evicts, uploads file-v2, and succeeds transparently.
	resp2, err := svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-heal", body), "", account)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp2.StatusCode)
	_ = resp2.Body.Close()

	require.Equal(t, int32(2), uploadCount.Load())
	require.Equal(t, int32(3), responsesCalls.Load())
}

func TestResponsesImageFileOffload_NonFile400NotRetriedAndBodyPreserved(t *testing.T) {
	t.Parallel()

	dataURI := makeLargeTestPNGDataURI(20*1024, 19)
	var responsesCalls atomic.Int32
	wantErrBody := `{"error":{"message":"model 'bad-model' does not exist"}}`

	upstream := &offloadTestUpstream{
		handler: func(req *http.Request, body []byte) (*http.Response, error) {
			if req.URL.Path == "/v1/files" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"id":"file-ok-1"}`))),
				}, nil
			}
			responsesCalls.Add(1)
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(wantErrBody))),
			}, nil
		},
	}

	svc := &OpenAIGatewayService{httpUpstream: upstream}
	account := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)
	body := []byte(`{"model":"bad-model","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + dataURI + `"}]}]}`)

	resp, err := svc.doOpenAIUpstream(newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-nonfile", body), "", account)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	gotBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, wantErrBody, string(gotBody))
	require.Equal(t, int32(1), responsesCalls.Load())
}

func TestResponsesImageFileCache_LRUEvictionAndExpiry(t *testing.T) {
	t.Parallel()

	now := time.Now()
	cache := newOpenAIResponsesImageFileCache(2)
	cache.set("k1", "f1", now.Add(time.Hour), now)
	cache.set("k2", "f2", now.Add(time.Hour), now)

	// Touch k1 so k2 becomes LRU.
	got, ok := cache.get("k1", now)
	require.True(t, ok)
	require.Equal(t, "f1", got)

	cache.set("k3", "f3", now.Add(time.Hour), now)
	_, ok = cache.get("k2", now)
	require.False(t, ok, "k2 should have been evicted as LRU")
	got, ok = cache.get("k1", now)
	require.True(t, ok)
	require.Equal(t, "f1", got)
	got, ok = cache.get("k3", now)
	require.True(t, ok)
	require.Equal(t, "f3", got)

	// Expired entry returns miss.
	_, ok = cache.get("k1", now.Add(2*time.Hour))
	require.False(t, ok)
}

func TestForwardResponses_DeepSeekNativeAndMappedImageFileOffload(t *testing.T) {
	t.Parallel()

	dataURI := makeLargeTestPNGDataURI(20*1024, 23)
	for _, tc := range []struct {
		name          string
		account       *Account
		wantFilesPath string
		wantRespPath  string
	}{
		{
			name:          "deepseek_native",
			account:       makeOffloadTestAccount(PlatformDeepseek, "", true),
			wantFilesPath: "/files",
			wantRespPath:  "/responses",
		},
		{
			name:          "openai_mapped_deepseek",
			account:       makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true),
			wantFilesPath: "/v1/files",
			wantRespPath:  "/v1/responses",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var uploadCount atomic.Int32
			var lastRespBody []byte

			upstream := &offloadTestUpstream{}
			upstream.handler = func(req *http.Request, body []byte) (*http.Response, error) {
				if req.URL.Path == tc.wantFilesPath {
					uploadCount.Add(1)
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(bytes.NewReader([]byte(`{"id":"file-ds-e2e"}`))),
					}, nil
				}
				require.Equal(t, tc.wantRespPath, req.URL.Path)
				upstream.mu.Lock()
				lastRespBody = body
				upstream.mu.Unlock()
				return okResponsesJSONResponse(), nil
			}

			svc := &OpenAIGatewayService{
				cfg:          deepSeekChatFallbackTestConfig(),
				httpUpstream: upstream,
			}

			body := deepSeekUserImageBody(`{"type":"input_image","image_url":"` + dataURI + `"}`)
			origSnapshot := string(body)

			// Turn 1
			res1, err := svc.Forward(context.Background(), newDeepSeekChatFallbackContext(t, body), tc.account, body)
			require.NoError(t, err)
			require.NotNil(t, res1)
			require.Equal(t, int32(1), uploadCount.Load())
			require.Equal(t, "file-ds-e2e", gjson.GetBytes(lastRespBody, "input.0.content.1.file_id").String())
			require.False(t, gjson.GetBytes(lastRespBody, "input.0.content.1.image_url").Exists())
			require.Equal(t, origSnapshot, string(body), "caller body slice must not be mutated")

			// Turn 2: cache hit
			res2, err := svc.Forward(context.Background(), newDeepSeekChatFallbackContext(t, body), tc.account, body)
			require.NoError(t, err)
			require.NotNil(t, res2)
			require.Equal(t, int32(1), uploadCount.Load())
			require.Equal(t, "file-ds-e2e", gjson.GetBytes(lastRespBody, "input.0.content.1.file_id").String())
		})
	}
}

func TestAccountGetResponsesImageFileOffloadMaxImages(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		account *Account
		want    int
	}{
		{name: "nil account defaults to 512", account: nil, want: DefaultResponsesImageFileOffloadMaxImages},
		{name: "missing extra defaults to 512", account: &Account{}, want: DefaultResponsesImageFileOffloadMaxImages},
		{name: "missing key defaults to 512", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadExtraKey: true}}, want: DefaultResponsesImageFileOffloadMaxImages},
		{name: "nil value defaults to 512", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadMaxImagesExtraKey: nil}}, want: DefaultResponsesImageFileOffloadMaxImages},
		{name: "explicit 0 means unlimited", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadMaxImagesExtraKey: 0}}, want: 0},
		{name: "explicit float64 0 means unlimited", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadMaxImagesExtraKey: float64(0)}}, want: 0},
		{name: "empty string means unlimited", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadMaxImagesExtraKey: ""}}, want: 0},
		{name: "negative means unlimited", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadMaxImagesExtraKey: -10}}, want: 0},
		{name: "positive int", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadMaxImagesExtraKey: 128}}, want: 128},
		{name: "positive float64", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadMaxImagesExtraKey: float64(256)}}, want: 256},
		{name: "positive json.Number", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadMaxImagesExtraKey: json.Number("1024")}}, want: 1024},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.account.GetResponsesImageFileOffloadMaxImages())
		})
	}
}

func TestResponsesImageFileOffload_ConfigurableMaxImages(t *testing.T) {
	t.Parallel()

	img1 := makeLargeTestPNGDataURI(18*1024, 10)
	img2 := makeLargeTestPNGDataURI(18*1024, 11)
	img3 := makeLargeTestPNGDataURI(18*1024, 12)
	body := []byte(fmt.Sprintf(
		`{"model":"deepseek-flash","input":[{"role":"user","content":[{"type":"input_image","image_url":%q},{"type":"input_image","image_url":%q},{"type":"input_image","image_url":%q},{"type":"input_image","image_url":%q}]}]}`,
		img1, img2, img3, img1,
	))

	t.Run("explicit_cap_2_keeps_third_inline_and_dedups_existing", func(t *testing.T) {
		var uploadSeq atomic.Int32
		var forwardedBody []byte
		upstream := &offloadTestUpstream{}
		upstream.handler = func(req *http.Request, b []byte) (*http.Response, error) {
			if req.URL.Path == "/v1/files" {
				seq := uploadSeq.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(fmt.Sprintf(`{"id":"file-cap-%d"}`, seq)))),
				}, nil
			}
			forwardedBody = b
			return okResponsesJSONResponse(), nil
		}

		svc := &OpenAIGatewayService{httpUpstream: upstream}
		account := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)
		account.Extra[ResponsesImageFileOffloadMaxImagesExtraKey] = 2

		req := newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-test-key", body)
		resp, err := svc.doOpenAIUpstreamWithResponsesImageFileOffload(req, "", account)
		require.NoError(t, err)
		require.NotNil(t, resp)
		_ = resp.Body.Close()

		require.Equal(t, int32(2), uploadSeq.Load())
		require.NotEmpty(t, gjson.GetBytes(forwardedBody, "input.0.content.0.file_id").String())
		require.NotEmpty(t, gjson.GetBytes(forwardedBody, "input.0.content.1.file_id").String())
		require.Empty(t, gjson.GetBytes(forwardedBody, "input.0.content.2.file_id").String())
		require.Equal(t, img3, gjson.GetBytes(forwardedBody, "input.0.content.2.image_url").String())
		// Duplicate reference to img1 still reuses its file_id even after hitting cap=2.
		require.Equal(t,
			gjson.GetBytes(forwardedBody, "input.0.content.0.file_id").String(),
			gjson.GetBytes(forwardedBody, "input.0.content.3.file_id").String(),
		)
	})

	t.Run("zero_means_unlimited", func(t *testing.T) {
		var uploadSeq atomic.Int32
		var forwardedBody []byte
		upstream := &offloadTestUpstream{}
		upstream.handler = func(req *http.Request, b []byte) (*http.Response, error) {
			if req.URL.Path == "/v1/files" {
				seq := uploadSeq.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(fmt.Sprintf(`{"id":"file-unlim-%d"}`, seq)))),
				}, nil
			}
			forwardedBody = b
			return okResponsesJSONResponse(), nil
		}

		svc := &OpenAIGatewayService{httpUpstream: upstream}
		account := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)
		account.Extra[ResponsesImageFileOffloadMaxImagesExtraKey] = 0

		req := newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-test-key", body)
		resp, err := svc.doOpenAIUpstreamWithResponsesImageFileOffload(req, "", account)
		require.NoError(t, err)
		require.NotNil(t, resp)
		_ = resp.Body.Close()

		require.Equal(t, int32(3), uploadSeq.Load())
		require.NotEmpty(t, gjson.GetBytes(forwardedBody, "input.0.content.0.file_id").String())
		require.NotEmpty(t, gjson.GetBytes(forwardedBody, "input.0.content.1.file_id").String())
		require.NotEmpty(t, gjson.GetBytes(forwardedBody, "input.0.content.2.file_id").String())
		require.Equal(t,
			gjson.GetBytes(forwardedBody, "input.0.content.0.file_id").String(),
			gjson.GetBytes(forwardedBody, "input.0.content.3.file_id").String(),
		)
	})
}

func TestResponsesImageFileOffload_LazyDecodeAndNormalizedHash(t *testing.T) {
	t.Parallel()

	// Create 18 KiB + 1 byte so standard base64 has "==" padding.
	raw := make([]byte, 18*1024+1)
	copy(raw, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	for i := 8; i < len(raw); i++ {
		raw[i] = byte((i * 7) % 251)
	}
	stdB64 := base64.StdEncoding.EncodeToString(raw)
	rawB64 := base64.RawStdEncoding.EncodeToString(raw)
	wrappedB64 := stdB64[:100] + "\n  " + stdB64[100:]

	p1, ok1 := parseInlineImageDataURI("data:image/png;base64,"+stdB64, 16*1024, 50*1024*1024)
	p2, ok2 := parseInlineImageDataURI("data:image/png;base64,"+rawB64, 16*1024, 50*1024*1024)
	p3, ok3 := parseInlineImageDataURI("data:image/png;base64,"+wrappedB64, 16*1024, 50*1024*1024)
	require.True(t, ok1)
	require.True(t, ok2)
	require.True(t, ok3)
	require.Equal(t, p1.sha256, p2.sha256)
	require.Equal(t, p1.sha256, p3.sha256)
	require.Equal(t, len(raw), p1.approxSize)
	require.Equal(t, len(raw), p2.approxSize)
	require.Equal(t, len(raw), p3.approxSize)

	decoded1, err := p1.decodeRaw(16*1024, 50*1024*1024)
	require.NoError(t, err)
	require.Equal(t, raw, decoded1)

	decoded2, err := p2.decodeRaw(16*1024, 50*1024*1024)
	require.NoError(t, err)
	require.Equal(t, raw, decoded2)

	decoded3, err := p3.decodeRaw(16*1024, 50*1024*1024)
	require.NoError(t, err)
	require.Equal(t, raw, decoded3)

	// Invalid base64 of sufficient length still fails open cleanly at decode time.
	badPayload := strings.Repeat("!", 24*1024)
	badParsed, okBad := parseInlineImageDataURI("data:image/png;base64,"+badPayload, 16*1024, 50*1024*1024)
	require.True(t, okBad)
	_, err = badParsed.decodeRaw(16*1024, 50*1024*1024)
	require.Error(t, err)
}

func TestResponsesImageFileOffload_RateLimit429ShortCircuits(t *testing.T) {
	t.Parallel()

	var parts []string
	for i := 0; i < 16; i++ {
		parts = append(parts, fmt.Sprintf(`{"type":"input_image","image_url":%q}`, makeLargeTestPNGDataURI(18*1024, byte(30+i))))
	}
	body := []byte(`{"model":"deepseek-flash","input":[{"role":"user","content":[` + strings.Join(parts, ",") + `]}]}`)

	var uploadCalls atomic.Int32
	var forwardedBody []byte
	upstream := &offloadTestUpstream{}
	upstream.handler = func(req *http.Request, b []byte) (*http.Response, error) {
		if req.URL.Path == "/v1/files" {
			uploadCalls.Add(1)
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"error":{"message":"rate limit exceeded"}}`))),
			}, nil
		}
		forwardedBody = b
		return okResponsesJSONResponse(), nil
	}

	svc := &OpenAIGatewayService{httpUpstream: upstream}
	account := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)

	req := newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-test-key", body)
	resp, err := svc.doOpenAIUpstreamWithResponsesImageFileOffload(req, "", account)
	require.NoError(t, err)
	require.NotNil(t, resp)
	_ = resp.Body.Close()

	// Should abort well before trying all 16 uploads (at most initial concurrency wave).
	require.LessOrEqual(t, uploadCalls.Load(), int32(defaultResponsesImageFileOffloadUploadConcurrency+2))
	// All images kept inline because uploads failed open.
	require.Equal(t, string(body), string(forwardedBody))
}

func TestAccountGetResponsesImageFileOffloadTTLSeconds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		account *Account
		want    int
	}{
		{name: "nil account defaults to 72h", account: nil, want: 72 * 3600},
		{name: "missing key defaults to 72h", account: &Account{Extra: map[string]any{}}, want: 72 * 3600},
		{name: "nil value defaults to 72h", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadTTLHoursExtraKey: nil}}, want: 72 * 3600},
		{name: "empty string defaults to 72h", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadTTLHoursExtraKey: ""}}, want: 72 * 3600},
		{name: "zero defaults to 72h", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadTTLHoursExtraKey: 0}}, want: 72 * 3600},
		{name: "negative defaults to 72h", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadTTLHoursExtraKey: -5}}, want: 72 * 3600},
		{name: "custom 24h", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadTTLHoursExtraKey: 24}}, want: 24 * 3600},
		{name: "custom 1h minimum", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadTTLHoursExtraKey: 1}}, want: 3600},
		{name: "above 720h clamped to 720h", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadTTLHoursExtraKey: 9999}}, want: 720 * 3600},
		{name: "json.Number 12h", account: &Account{Extra: map[string]any{ResponsesImageFileOffloadTTLHoursExtraKey: json.Number("12")}}, want: 12 * 3600},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.account.GetResponsesImageFileOffloadTTLSeconds())
		})
	}
}

func TestResponsesImageFileOffload_ConfigurableTTLAndCacheExpiry(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_700_000_000, 0)
	// 1h TTL uses 10% safety margin (6m -> 54m effective), not 1h margin (which would collapse to 5m).
	require.Equal(t, now.Add(54*time.Minute), computeResponsesImageCacheExpiry(now, now.Add(time.Hour).Unix(), 3600))
	// 24h TTL caps safety margin at 1h -> 23h effective.
	require.Equal(t, now.Add(23*time.Hour), computeResponsesImageCacheExpiry(now, now.Add(24*time.Hour).Unix(), 24*3600))
	// Missing upstream expires_at falls back to requested TTL with proportional safety margin.
	require.Equal(t, now.Add(54*time.Minute), computeResponsesImageCacheExpiry(now, 0, 3600))

	dataURI := makeLargeTestPNGDataURI(18*1024, 99)
	var capturedSeconds string
	upstream := &offloadTestUpstream{}
	upstream.handler = func(req *http.Request, b []byte) (*http.Response, error) {
		if req.URL.Path == "/v1/files" {
			fields, _, _ := parseMultipartFields(t, req.Header.Get("Content-Type"), b)
			capturedSeconds = fields["expires_after[seconds]"]
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"id":"file-ttl-24h"}`))),
			}, nil
		}
		return okResponsesJSONResponse(), nil
	}

	svc := &OpenAIGatewayService{httpUpstream: upstream}
	account := makeOffloadTestAccount(PlatformOpenAI, DefaultDeepseekBaseURL, true)
	account.Extra[ResponsesImageFileOffloadTTLHoursExtraKey] = 24

	body := []byte(fmt.Sprintf(`{"model":"deepseek-flash","input":[{"role":"user","content":[{"type":"input_image","image_url":%q}]}]}`, dataURI))
	req := newResponsesOffloadHTTPRequest(t, "https://api.deepseek.com/v1/responses", "Bearer sk-test-key", body)
	resp, err := svc.doOpenAIUpstreamWithResponsesImageFileOffload(req, "", account)
	require.NoError(t, err)
	require.NotNil(t, resp)
	_ = resp.Body.Close()

	require.Equal(t, "86400", capturedSeconds)
}
