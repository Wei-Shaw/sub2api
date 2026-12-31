package openaivideo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
)

type recordedRequest struct {
	Method string
	URL    string
	Host   string
	Header http.Header
	Body   string
}

type fakeTransport struct {
	mu       sync.Mutex
	requests []recordedRequest
	handle   func(req recordedRequest, index int) *http.Response
}

func (f *fakeTransport) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
	}
	if req.ContentLength >= 0 && req.Body != nil && int64(len(body)) != req.ContentLength {
		return nil, fmt.Errorf("content length %d does not match body %d", req.ContentLength, len(body))
	}
	recorded := recordedRequest{
		Method: req.Method,
		URL:    req.URL.String(),
		Host:   req.Host,
		Header: req.Header.Clone(),
		Body:   string(body),
	}
	f.mu.Lock()
	f.requests = append(f.requests, recorded)
	index := len(f.requests) - 1
	f.mu.Unlock()
	resp := f.handle(recorded, index)
	if resp == nil {
		return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL)
	}
	resp.Request = req
	return resp, nil
}

func (f *fakeTransport) all() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedRequest(nil), f.requests...)
}

func response(status int, contentType, body string, headers ...string) *http.Response {
	header := http.Header{}
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		header.Set(headers[i], headers[i+1])
	}
	return &http.Response{
		StatusCode:    status,
		Header:        header,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func noSleep(t *testing.T) *[]time.Duration {
	t.Helper()
	var sleeps []time.Duration
	previous := sleepContext
	sleepContext = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	t.Cleanup(func() { sleepContext = previous })
	return &sleeps
}

func newRemote(tr *fakeTransport) Remote {
	return Remote{
		Do:        tr.Do,
		Token:     "test-token",
		AccountID: "acct-1",
	}
}

func assertJSONEqual(t *testing.T, name, got, want string) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal([]byte(got), &gotValue); err != nil {
		t.Fatalf("%s: invalid JSON %q: %v", name, got, err)
	}
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatalf("%s: invalid expected JSON: %v", name, err)
	}
	gotNorm, _ := json.Marshal(gotValue)
	wantNorm, _ := json.Marshal(wantValue)
	if string(gotNorm) != string(wantNorm) {
		t.Fatalf("%s = %s, want %s", name, gotNorm, wantNorm)
	}
}

const signedUploadURL = "https://acct.blob.core.windows.net/files/file_abc?sig=secret-signature"

func TestSessionCloseDetachesFromCallerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // already canceled before close() is invoked
	called := false
	r := Remote{
		Token:     "test-token",
		AccountID: "acct-1",
		Do: func(req *http.Request) (*http.Response, error) {
			called = true
			if req.Method != http.MethodDelete {
				t.Fatalf("unexpected method %s", req.Method)
			}
			if req.Context().Err() != nil {
				t.Fatalf("DELETE cleanup context inherited caller cancellation: %v", req.Context().Err())
			}
			if _, hasDeadline := req.Context().Deadline(); !hasDeadline {
				t.Fatal("DELETE cleanup context missing mcpCloseTimeout deadline")
			}
			return response(http.StatusNoContent, "", ""), nil
		},
	}
	s := mcpSession{remote: r, sessionID: "fixture"}
	s.close(ctx)
	if !called {
		t.Fatal("missing session DELETE after caller cancellation")
	}
}

func TestFinalizeWaitsForUpstream(t *testing.T) {
	noSleep(t)
	previous := nowFunc
	t.Cleanup(func() { nowFunc = previous })
	now := time.Unix(0, 0)
	nowFunc = func() time.Time { return now }
	tr := &fakeTransport{handle: func(_ recordedRequest, index int) *http.Response {
		if index == 0 {
			now = now.Add(time.Minute)
			return response(http.StatusOK, "application/json", `{"status":"retry"}`)
		}
		return response(http.StatusOK, "application/json", `{"status":"success","download_url":"https://example.invalid/video"}`)
	}}
	r := newRemote(tr)
	if err := r.finalize(t.Context(), "file_test", nil); err != nil {
		t.Fatal(err)
	}
	if len(tr.all()) != 2 {
		t.Fatal("expected retry followed by success")
	}
}

func TestUploadCreatesPutsAndFinalizes(t *testing.T) {
	sleeps := noSleep(t)
	transport := &fakeTransport{}
	finalizeCalls := 0
	transport.handle = func(req recordedRequest, _ int) *http.Response {
		switch {
		case req.Method == http.MethodPost && req.URL == "https://chatgpt.com/backend-api/files":
			return response(http.StatusOK, "application/json", `{"file_id":"file_abc","upload_url":"`+signedUploadURL+`","upload_headers":{"Content-Type":"video/mp4","x-ms-meta-purpose":"codex","Authorization":"Bearer leaked","ChatGPT-Account-ID":"other"}}`)
		case req.Method == http.MethodPut && req.URL == signedUploadURL:
			return response(http.StatusCreated, "", "")
		case req.Method == http.MethodPost && req.URL == "https://chatgpt.com/backend-api/files/file_abc/uploaded":
			finalizeCalls++
			if finalizeCalls == 1 {
				return response(http.StatusOK, "application/json", `{"status":"retry"}`)
			}
			return response(http.StatusOK, "application/json", `{"status":"success","download_url":"https://files.oaiusercontent.com/file_abc","file_name":"video.mp4","mime_type":"video/mp4"}`)
		}
		return nil
	}

	ref, err := newRemote(transport).Upload(context.Background(), []byte("hello"), "gpt-6.3-astra")
	if err != nil {
		t.Fatalf("Upload() error = %v", err)
	}
	if ref != "sediment://file_abc" {
		t.Fatalf("Upload() = %q, want sediment://file_abc", ref)
	}
	requests := transport.all()
	if len(requests) != 4 {
		t.Fatalf("requests = %d, want 4", len(requests))
	}

	create := requests[0]
	assertJSONEqual(t, "create body", create.Body, `{"file_name":"video.mp4","file_size":5,"use_case":"codex","codex_connector_id":"connector_openai_video_tool","codex_action_name":"video_view","codex_model":"gpt-6.3-astra"}`)
	if create.Header.Get("Authorization") != "Bearer test-token" || create.Header.Get("ChatGPT-Account-ID") != "acct-1" || create.Host != "chatgpt.com" {
		t.Fatalf("create auth headers/host = %v / %s", create.Header, create.Host)
	}

	put := requests[1]
	if put.Body != "hello" {
		t.Fatalf("PUT body = %q", put.Body)
	}
	if put.Header.Get("Authorization") != "" || put.Header.Get("ChatGPT-Account-ID") != "" {
		t.Fatalf("PUT leaked credentials: %v", put.Header)
	}
	if put.Header.Get("x-ms-blob-type") != "BlockBlob" || put.Header.Get("Content-Type") != "video/mp4" || put.Header.Get("x-ms-meta-purpose") != "codex" {
		t.Fatalf("PUT headers = %v", put.Header)
	}
	if len(put.Header.Get("x-ms-client-request-id")) != 36 {
		t.Fatalf("PUT x-ms-client-request-id = %q", put.Header.Get("x-ms-client-request-id"))
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != finalizeRetryDelay {
		t.Fatalf("sleeps = %v, want one finalize retry delay", *sleeps)
	}
}

func TestUploadRejectsUnsafeUploadURLsAndOmitsSignatures(t *testing.T) {
	noSleep(t)
	cases := []string{
		"http://acct.blob.core.windows.net/x",
		"https://evil.example.com/x",
		"https://blob.core.windows.net/x",
		"https://acct.blob.core.windows.net.evil.com/x",
		"https://user:pass@acct.blob.core.windows.net/x",
		"https://acct.blob.core.windows.net:8443/x",
		"https://127.0.0.1/x",
		"https://a..blob.core.windows.net/x",
		"not a url",
	}
	for _, uploadURL := range cases {
		t.Run(uploadURL, func(t *testing.T) {
			transport := &fakeTransport{handle: func(req recordedRequest, _ int) *http.Response {
				if req.Method == http.MethodPost && strings.HasSuffix(req.URL, "/backend-api/files") {
					return response(http.StatusOK, "application/json", `{"file_id":"file_abc","upload_url":"`+uploadURL+`"}`)
				}
				return nil
			}}
			if _, err := newRemote(transport).Upload(context.Background(), []byte("hello"), ""); err == nil {
				t.Fatal("Upload() error = nil, want rejection")
			}
			if len(transport.all()) != 1 {
				t.Fatalf("requests = %d, want only create request", len(transport.all()))
			}
		})
	}

	transport := &fakeTransport{handle: func(req recordedRequest, _ int) *http.Response {
		switch {
		case strings.HasSuffix(req.URL, "/backend-api/files"):
			return response(http.StatusOK, "application/json", `{"file_id":"file_abc","upload_url":"`+signedUploadURL+`"}`)
		case req.Method == http.MethodPut:
			return response(http.StatusInternalServerError, "", "try again", "x-ms-request-id", "azure-request", "x-ms-error-code", "ServerBusy")
		}
		return nil
	}}
	_, err := newRemote(transport).Upload(context.Background(), []byte("hello"), "")
	if err == nil {
		t.Fatal("Upload() error = nil")
	}
	if strings.Contains(err.Error(), "secret-signature") || strings.Contains(err.Error(), "try again") {
		t.Fatalf("error leaks upload details: %q", err.Error())
	}
}

func TestPutBlobRetriesAndHonorsCancellation(t *testing.T) {
	target, err := validateUploadURL(signedUploadURL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &fakeTransport{handle: func(_ recordedRequest, _ int) *http.Response {
		return response(http.StatusServiceUnavailable, "", "busy", "Retry-After", "300")
	}}
	t.Run("attempt limit", func(t *testing.T) {
		sleeps := noSleep(t)
		errPut := putBlob(t.Context(), transport.Do, target, nil, []byte("hello"))
		if errPut == nil || !strings.Contains(errPut.Error(), "status 503") {
			t.Fatalf("putBlob() error = %v, want status 503", errPut)
		}
		if puts := len(transport.all()); puts != 5 || len(*sleeps) != 4 {
			t.Fatalf("puts = %d sleeps = %v, want 5 attempts and 4 delays", puts, *sleeps)
		}
	})
	t.Run("cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		previous := sleepContext
		t.Cleanup(func() { sleepContext = previous })
		sleepContext = func(waitCtx context.Context, _ time.Duration) error {
			cancel()
			return waitCtx.Err()
		}
		before := len(transport.all())
		if errPut := putBlob(ctx, transport.Do, target, nil, []byte("hello")); !errors.Is(errPut, context.Canceled) {
			t.Fatalf("putBlob() error = %v, want context.Canceled", errPut)
		}
		if puts := len(transport.all()) - before; puts != 1 {
			t.Fatalf("puts = %d, want 1", puts)
		}
	})
}

func imageBlocks(count int) string {
	blocks := []string{`{"type":"text","text":"{\"next_cursor\":null}"}`}
	for i := range count {
		blocks = append(blocks, fmt.Sprintf(`{"type":"image","mimeType":"image/jpeg","data":"%s"}`, frameData(i)))
	}
	return strings.Join(blocks, ",")
}

func frameData(i int) string {
	return fmt.Sprintf("ZnJhbWU%c", 'A'+i)
}

func mcpHandler(t *testing.T, toolResponse func() *http.Response) func(recordedRequest, int) *http.Response {
	t.Helper()
	return func(req recordedRequest, _ int) *http.Response {
		if req.URL != "https://chatgpt.com/backend-api/ps/mcp" {
			return nil
		}
		if req.Method == http.MethodDelete {
			return response(http.StatusNoContent, "", "")
		}
		switch ojson.Get(req.Body, "method").String() {
		case "initialize":
			return response(http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"apps"}}}`, "Mcp-Session-Id", "sess-1")
		case "notifications/initialized":
			return response(http.StatusAccepted, "", "")
		case "tools/call":
			return toolResponse()
		}
		t.Errorf("unexpected MCP body %s", req.Body)
		return nil
	}
}

func TestViewStreamableHTTPWithSSEAndValidation(t *testing.T) {
	transport := &fakeTransport{}
	sse := ": keepalive\n\n" +
		"event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progress\":1}}\n\n" +
		"event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":99,\"result\":{}}\n\n" +
		"event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\n" +
		"data: \"result\":{\"content\":[" + imageBlocks(14) + "]}}\n\n"
	transport.handle = mcpHandler(t, func() *http.Response {
		return response(http.StatusOK, "text/event-stream", sse)
	})

	frames, err := newRemote(transport).View(context.Background(), "sediment://file_abc", 1.5, 9, 2)
	if err != nil {
		t.Fatalf("View() error = %v", err)
	}
	if len(frames) != maxFrames {
		t.Fatalf("frames = %d, want %d", len(frames), maxFrames)
	}
	for i, frame := range frames {
		if want := "data:image/jpeg;base64," + frameData(i); frame != want {
			t.Fatalf("frame[%d] = %q, want %q", i, frame, want)
		}
	}
	requests := transport.all()
	if len(requests) != 4 {
		t.Fatalf("requests = %d, want initialize, initialized, tools/call, DELETE", len(requests))
	}
	for _, req := range requests[1:] {
		if req.Header.Get("Mcp-Session-Id") != "sess-1" || req.Header.Get("MCP-Protocol-Version") != "2025-06-18" {
			t.Fatalf("%s session headers = %v", req.Method, req.Header)
		}
	}

	errCases := map[string]string{
		"tool error":    `{"jsonrpc":"2.0","id":1,"result":{"isError":true,"content":[{"type":"text","text":"source not found"}]}}`,
		"rpc error":     `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"unknown tool"}}`,
		"no frames":     `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"metadata only"}]}}`,
		"bad mime":      `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"image","mimeType":"text/html","data":"QQ=="}]}}`,
		"bad base64":    `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"image","mimeType":"image/png","data":"@@=="}]}}`,
		"mismatched id": `{"jsonrpc":"2.0","id":7,"result":{"content":[]}}`,
	}
	for name, body := range errCases {
		t.Run(name, func(t *testing.T) {
			tr := &fakeTransport{handle: mcpHandler(t, func() *http.Response {
				return response(http.StatusOK, "application/json", body)
			})}
			if _, err := newRemote(tr).View(context.Background(), "sediment://file_abc", 0, 0, 0); err == nil {
				t.Fatal("View() error = nil")
			}
		})
	}
}

func TestFinalizeTimeoutStopsStuckRetryLoop(t *testing.T) {
	prevTimeout := finalizeTimeout
	finalizeTimeout = 40 * time.Millisecond
	t.Cleanup(func() { finalizeTimeout = prevTimeout })

	tr := &fakeTransport{handle: func(_ recordedRequest, _ int) *http.Response {
		return response(http.StatusOK, "application/json", `{"status":"retry"}`)
	}}
	ctx := t.Context()
	err := newRemote(tr).finalize(ctx, "file_stuck", nil)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("finalize() error = %v, want timed out", err)
	}
	norm := VideoFailure(ctx, err)
	statusErr, ok := errors.AsType[UpstreamStatusError](norm)
	if !ok || statusErr.BeforeUpload() || statusErr.StatusCode() != http.StatusBadGateway {
		t.Fatalf("VideoFailure() = %#v, want post-upload 502 UpstreamStatusError", norm)
	}
}

func TestBlobRetryAfterClampedAndOverflowSafe(t *testing.T) {
	prevNow := nowFunc
	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowFunc = prevNow })

	for name, val := range map[string]string{
		"large seconds":   "300",
		"uint64 overflow": "999999999999999999999999999999",
		"far future date": fixedNow.Add(24 * time.Hour).UTC().Format(http.TimeFormat),
	} {
		h := make(http.Header)
		h.Set("Retry-After", val)
		got, ok := blobRetryAfter(h)
		if !ok || got != maxBlobRetryDelay {
			t.Fatalf("%s: blobRetryAfter(%q) = (%v, %v), want (%v, true)", name, val, got, ok, maxBlobRetryDelay)
		}
	}
}

func TestValidStdBase64RejectsCRLFInFinalQuartet(t *testing.T) {
	for _, invalid := range []string{
		"\n\n\n\n",
		"\r\n\r\n",
		"AAAA\n\n\n\n",
		"AAAA\r\n\r\n",
		"QQ=\n",
		"QQ\n=",
	} {
		if validStdBase64(invalid) {
			t.Fatalf("validStdBase64(%q) = true, want false", invalid)
		}
		body := `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"image","mimeType":"image/png","data":` + strconvQuote(invalid) + `}]}}`
		tr := &fakeTransport{handle: mcpHandler(t, func() *http.Response {
			return response(http.StatusOK, "application/json", body)
		})}
		if _, err := newRemote(tr).View(context.Background(), "sediment://file_abc", 0, 1, 1); err == nil {
			t.Fatalf("View() accepted invalid base64 %q", invalid)
		}
	}
}

func strconvQuote(s string) string {
	b := []byte{'"'}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\n':
			b = append(b, '\\', 'n')
		case '\r':
			b = append(b, '\\', 'r')
		default:
			b = append(b, s[i])
		}
	}
	return string(append(b, '"'))
}

func TestViewEnforcesRemainingFrameBudgetDuringReadAndDecodeAndIdleTimeout(t *testing.T) {
	t.Run("oversized MCP body stops reading before buffering 64 MiB", func(t *testing.T) {
		var readBytes atomic.Int64
		// Stream claims 20 MiB of base64 while remaining budget is 64 KiB (+ 512 KiB envelope cap).
		bigChunk := []byte(strings.Repeat("AAAA", 16*1024)) // 64 KiB
		tr := &fakeTransport{handle: mcpHandler(t, func() *http.Response {
			pr, pw := io.Pipe()
			go func() {
				defer func() { _ = pw.Close() }()
				_, _ = pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"image","mimeType":"image/png","data":"`))
				for range 320 { // up to 20 MiB if not aborted
					n, err := pw.Write(bigChunk)
					readBytes.Add(int64(n))
					if err != nil {
						return
					}
				}
			}()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       pr,
			}
		})}
		ctx := WithFrameByteBudget(t.Context(), 64<<10)
		_, err := newRemote(tr).View(ctx, "sediment://file_abc", 0, 1, 1)
		if _, ok := errors.AsType[TurnError](err); !ok {
			t.Fatalf("View() error = %#v, want TurnError", err)
		}
		// Must stop right around 64 KiB + 512 KiB (+ pipe chunk), nowhere near 20-64 MiB.
		if got := readBytes.Load(); got > 2<<20 {
			t.Fatalf("oversized MCP response buffered %d bytes, want <= 2 MiB", got)
		}
	})

	t.Run("frame budget enforced during decode before copying data URLs", func(t *testing.T) {
		// Response fits in envelope read limit, but image exceeds tight 64-byte remaining frame budget.
		frameB64 := strings.Repeat("QUFB", 32) // 128 bytes
		body := `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"image","mimeType":"image/png","data":"` + frameB64 + `"}]}}`
		tr := &fakeTransport{handle: mcpHandler(t, func() *http.Response {
			return response(http.StatusOK, "application/json", body)
		})}
		ctx := WithFrameByteBudget(t.Context(), 64)
		_, err := newRemote(tr).View(ctx, "sediment://file_abc", 0, 1, 1)
		if _, ok := errors.AsType[TurnError](err); !ok {
			t.Fatalf("View() error = %#v, want TurnError", err)
		}
	})

	t.Run("stalled MCP stream triggers idle read timeout and cancels request", func(t *testing.T) {
		reqCanceled := make(chan struct{})
		r := Remote{
			Token:           "test-token",
			AccountID:       "acct-1",
			IdleReadTimeout: 45 * time.Millisecond,
			Do: func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodDelete {
					return response(http.StatusNoContent, "", ""), nil
				}
				raw, _ := io.ReadAll(req.Body)
				switch ojson.Get(string(raw), "method").String() {
				case "initialize":
					return response(http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`, "Mcp-Session-Id", "sess-idle"), nil
				case "notifications/initialized":
					return response(http.StatusAccepted, "", ""), nil
				case "tools/call":
					pr, pw := io.Pipe()
					go func() {
						_, _ = pw.Write([]byte(": keepalive\n\n"))
						<-req.Context().Done()
						close(reqCanceled)
						_ = pw.CloseWithError(req.Context().Err())
					}()
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       pr,
					}, nil
				}
				return nil, errors.New("unexpected method")
			},
		}
		ctx := t.Context()
		_, err := r.View(ctx, "sediment://file_abc", 0, 1, 1)
		if !errors.Is(err, ErrIdleTimeout) {
			t.Fatalf("View() error = %v, want ErrIdleTimeout", err)
		}
		select {
		case <-reqCanceled:
		case <-time.After(time.Second):
			t.Fatal("stalled MCP request context was not canceled")
		}
		norm := VideoFailure(ctx, err)
		statusErr, ok := errors.AsType[UpstreamStatusError](norm)
		if !ok || statusErr.BeforeUpload() || statusErr.StatusCode() != http.StatusBadGateway {
			t.Fatalf("VideoFailure(ErrIdleTimeout) = %#v, want post-upload 502", norm)
		}
	})

	t.Run("stalled MCP response headers time out and still delete created session", func(t *testing.T) {
		var deleteSawSession atomic.Bool
		r := Remote{
			Token:           "test-token",
			AccountID:       "acct-1",
			HeaderTimeout:   40 * time.Millisecond,
			IdleReadTimeout: time.Second,
			Do: func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodDelete {
					if req.Header.Get("Mcp-Session-Id") == "sess-hdr" && req.Context().Err() == nil {
						deleteSawSession.Store(true)
					}
					return response(http.StatusNoContent, "", ""), nil
				}
				raw, _ := io.ReadAll(req.Body)
				switch ojson.Get(string(raw), "method").String() {
				case "initialize":
					return response(http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`, "Mcp-Session-Id", "sess-hdr"), nil
				case "notifications/initialized":
					return response(http.StatusAccepted, "", ""), nil
				case "tools/call":
					<-req.Context().Done()
					return nil, req.Context().Err()
				}
				return nil, errors.New("unexpected method")
			},
		}
		_, err := r.View(t.Context(), "sediment://file_abc", 0, 1, 1)
		if !errors.Is(err, ErrIdleTimeout) {
			t.Fatalf("View() error = %v, want ErrIdleTimeout", err)
		}
		if !deleteSawSession.Load() {
			t.Fatal("expected MCP session DELETE after header timeout")
		}
	})

	t.Run("upload create and blob PUT enforce stage deadlines including body reads", func(t *testing.T) {
		prevCreate, prevAttempt, prevUpload := createTimeout, blobAttemptTimeout, blobUploadTimeout
		t.Cleanup(func() {
			createTimeout = prevCreate
			blobAttemptTimeout = prevAttempt
			blobUploadTimeout = prevUpload
		})
		createTimeout = 40 * time.Millisecond
		blobAttemptTimeout = 40 * time.Millisecond
		blobUploadTimeout = 90 * time.Millisecond

		// 1. Stalled create response body read terminates via createTimeout.
		rCreate := Remote{
			Token:     "test-token",
			AccountID: "acct-1",
			Do: func(req *http.Request) (*http.Response, error) {
				pr, _ := io.Pipe() // never written or closed by upstream
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       pr,
				}, nil
			},
		}
		_, errCreate := rCreate.Upload(t.Context(), []byte("hello"), "gpt-5.4")
		if errCreate == nil || !strings.Contains(errCreate.Error(), "timed out") {
			t.Fatalf("stalled create body Upload() error = %v, want timed out", errCreate)
		}

		// 2. Stalled blob PUT terminates via blobAttemptTimeout/blobUploadTimeout and remains post-upload 502.
		rPut := Remote{
			Token:     "test-token",
			AccountID: "acct-1",
			Do: func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodPost && req.URL.String() == filesURL {
					return response(http.StatusOK, "application/json", `{"file_id":"file_abc","upload_url":"`+signedUploadURL+`"}`), nil
				}
				if req.Method == http.MethodPut {
					<-req.Context().Done()
					return nil, req.Context().Err()
				}
				return nil, errors.New("unexpected request")
			},
		}
		_, errPut := rPut.Upload(t.Context(), []byte("hello"), "gpt-5.4")
		if errPut == nil || strings.Contains(errPut.Error(), "secret-signature") {
			t.Fatalf("stalled PUT Upload() error = %v", errPut)
		}
		norm := VideoFailure(t.Context(), errPut)
		statusErr, ok := errors.AsType[UpstreamStatusError](norm)
		if !ok || statusErr.BeforeUpload() || statusErr.StatusCode() != http.StatusBadGateway {
			t.Fatalf("VideoFailure(stalled PUT) = %#v, want post-upload 502", norm)
		}
	})

	t.Run("overlapping MCP read buffer and decoded frames are both reserved before allocation", func(t *testing.T) {
		frameB64 := strings.Repeat("QUFB", 16*1024) // 64 KiB base64
		body := `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"image","mimeType":"image/png","data":"` + frameB64 + `"}]}}`
		tr := &fakeTransport{handle: mcpHandler(t, func() *http.Response {
			return response(http.StatusOK, "application/json", body)
		})}
		store := NewStore()
		// 96 KiB fits either the 64 KiB MCP read chunk OR the ~64 KiB decoded frame alone,
		// but NOT both overlapping buffers (~128 KiB) while framesFromResult runs.
		store.maxWorking = 96 << 10
		lease := store.NewWorkingLease()
		defer lease.ReleaseAll()

		ctx := WithWorkingLease(t.Context(), lease)
		_, err := newRemote(tr).View(ctx, "sediment://file_abc", 0, 1, 1)
		if _, ok := errors.AsType[MemoryLimitError](err); !ok {
			t.Fatalf("View() with tight overlapping budget = %#v, want MemoryLimitError", err)
		}
		if got := store.WorkingUsed(); got != 0 {
			t.Fatalf("WorkingUsed after failed View = %d, want 0", got)
		}

		// With 256 KiB budget, View succeeds and releases readHeld while keeping framesHeld.
		store.maxWorking = 256 << 10
		frames, err := newRemote(tr).View(ctx, "sediment://file_abc", 0, 1, 1)
		if err != nil || len(frames) != 1 {
			t.Fatalf("View() with 256 KiB budget: err=%v len=%d", err, len(frames))
		}
		if got := store.WorkingUsed(); got != int64(len(frames[0])) {
			t.Fatalf("WorkingUsed after View = %d, want retained frame len %d", got, len(frames[0]))
		}
		lease.ReleaseAll()
		if got := store.WorkingUsed(); got != 0 {
			t.Fatalf("WorkingUsed after ReleaseAll = %d, want 0", got)
		}
	})

	t.Run("SSE frame stream reserves reader and data capacity and retries transient 408/429/500 blob PUTs", func(t *testing.T) {
		frameB64 := strings.Repeat("QUFB", 16*1024) // 64 KiB base64
		sseBody := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"image\",\"mimeType\":\"image/png\",\"data\":\"" + frameB64 + "\"}]}}\n\n"
		tr := &fakeTransport{handle: mcpHandler(t, func() *http.Response {
			return response(http.StatusOK, "text/event-stream", sseBody)
		})}
		store := NewStore()
		// 120 KiB fits 32 KiB reader buffer + ~65 KiB event data alone, but NOT + ~64 KiB decoded frame.
		store.maxWorking = 120 << 10
		lease := store.NewWorkingLease()
		ctx := WithWorkingLease(t.Context(), lease)
		if _, err := newRemote(tr).View(ctx, "sediment://file_abc", 0, 1, 1); err == nil {
			t.Fatal("expected tight SSE working budget to fail with MemoryLimitError")
		}
		if got := store.WorkingUsed(); got != 0 {
			t.Fatalf("WorkingUsed after failed SSE View = %d, want 0", got)
		}

		store.maxWorking = 256 << 10
		frames, err := newRemote(tr).View(ctx, "sediment://file_abc", 0, 1, 1)
		if err != nil || len(frames) != 1 {
			t.Fatalf("SSE View() err=%v len=%d", err, len(frames))
		}
		lease.ReleaseAll()

		// Verify 408, 429, and 500 on blob PUT are retried before succeeding.
		noSleep(t)
		target, err := validateUploadURL(signedUploadURL)
		if err != nil {
			t.Fatal(err)
		}
		statuses := []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusCreated}
		idx := 0
		putTr := &fakeTransport{handle: func(_ recordedRequest, _ int) *http.Response {
			code := statuses[idx]
			idx++
			return response(code, "", "", "Retry-After", "1")
		}}
		if err := putBlob(t.Context(), putTr.Do, target, nil, []byte("hello")); err != nil {
			t.Fatalf("putBlob retry across 408/429/500 failed: %v", err)
		}
		if idx != len(statuses) {
			t.Fatalf("putBlob attempts = %d, want %d", idx, len(statuses))
		}
	})

	t.Run("reserves full replacement buffer capacity during JSON and SSE slice growth", func(t *testing.T) {
		frameB64 := strings.Repeat("QUFB", 16*1024) // 64 KiB base64 -> total payload > 64 KiB triggers 64->128 KiB growth (192 KiB overlap)
		jsonBody := `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"image","mimeType":"image/png","data":"` + frameB64 + `"}]}}`
		jsonTr := &fakeTransport{handle: mcpHandler(t, func() *http.Response {
			return response(http.StatusOK, "application/json", jsonBody)
		})}
		store := NewStore()
		// 180 KiB fits final 128 KiB capacity alone, but NOT 64 KiB old + 128 KiB replacement coexistence (192 KiB).
		store.maxWorking = 180 << 10
		lease := store.NewWorkingLease()
		ctx := WithWorkingLease(t.Context(), lease)
		if _, err := newRemote(jsonTr).View(ctx, "sediment://file_abc", 0, 1, 1); !errors.As(err, new(MemoryLimitError)) {
			t.Fatalf("JSON growth with 180 KiB budget = %#v, want MemoryLimitError for 192 KiB overlap", err)
		}
		if got := store.WorkingUsed(); got != 0 {
			t.Fatalf("WorkingUsed after rejected JSON growth = %d, want 0", got)
		}

		sseBody := "event: message\ndata: " + jsonBody + "\n\n"
		sseTr := &fakeTransport{handle: mcpHandler(t, func() *http.Response {
			return response(http.StatusOK, "text/event-stream", sseBody)
		})}
		// 200 KiB fits 32 KiB reader + 128 KiB grown buffer (160 KiB), but NOT 32 KiB reader + 64 KiB old + 128 KiB replacement (224 KiB).
		store.maxWorking = 200 << 10
		if _, err := newRemote(sseTr).View(ctx, "sediment://file_abc", 0, 1, 1); !errors.As(err, new(MemoryLimitError)) {
			t.Fatalf("SSE growth with 200 KiB budget = %#v, want MemoryLimitError for 224 KiB overlap", err)
		}
		lease.ReleaseAll()

		if got := (Remote{DisableIdleReadTimeout: true}).effectiveIdleReadTimeout(); got != 0 {
			t.Fatalf("DisableIdleReadTimeout effectiveIdleReadTimeout = %v, want 0", got)
		}
		if got := (Remote{DisableIdleReadTimeout: true}).effectiveHeaderTimeout(); got != 0 {
			t.Fatalf("DisableIdleReadTimeout effectiveHeaderTimeout = %v, want 0", got)
		}

		// Malformed MCP result without a content array must NOT be classified as ErrNoVideoFrames.
		for _, badResult := range []string{
			`{}`,
			`{"content":null}`,
			`{"content":"bad"}`,
			`{"isError":"yes","content":[]}`,
			`{"content":["bad"]}`,
		} {
			_, _, errDecode := framesFromResult([]byte(badResult), 0, nil)
			if errDecode == nil || errors.Is(errDecode, ErrNoVideoFrames) {
				t.Fatalf("framesFromResult(%s) = %v, want non-ErrNoVideoFrames decode error", badResult, errDecode)
			}
		}
		if _, _, errEmpty := framesFromResult([]byte(`{"content":[]}`), 0, nil); !errors.Is(errEmpty, ErrNoVideoFrames) {
			t.Fatalf("framesFromResult(empty content array) = %v, want ErrNoVideoFrames", errEmpty)
		}
	})
}

func TestProbeVideoToolAndUnknownToolClassification(t *testing.T) {
	t.Run("stateless single-RTT tools/list positive, negative, pagination, and UserAgent header", func(t *testing.T) {
		tr := &fakeTransport{handle: func(req recordedRequest, index int) *http.Response {
			if req.URL != mcpURL || req.Method != http.MethodPost {
				t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
			}
			if req.Header.Get("User-Agent") != "codex_cli_rs/0.179.0" {
				t.Fatalf("User-Agent = %q, want codex_cli_rs/0.179.0", req.Header.Get("User-Agent"))
			}
			if req.Header.Get("MCP-Protocol-Version") != mcpProtocolVersion {
				t.Fatalf("MCP-Protocol-Version = %q, want %s", req.Header.Get("MCP-Protocol-Version"), mcpProtocolVersion)
			}
			if index == 0 {
				return response(http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":100,"result":{"tools":[{"name":"automations.peek"}],"nextCursor":"page-2"}}`)
			}
			if ojson.Get(req.Body, "params.cursor").String() != "page-2" {
				t.Fatalf("missing cursor on second page: %s", req.Body)
			}
			return response(http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":101,"result":{"tools":[{"name":"video_understanding.video_view"}]}}`)
		}}
		r := newRemote(tr)
		r.UserAgent = "codex_cli_rs/0.179.0"
		ok, err := r.ProbeVideoTool(t.Context())
		if err != nil || !ok {
			t.Fatalf("ProbeVideoTool() = (%v, %v), want (true, nil)", ok, err)
		}
		if len(tr.all()) != 2 {
			t.Fatalf("requests = %d, want 2 paginated tools/list calls", len(tr.all()))
		}

		trMissing := &fakeTransport{handle: func(_ recordedRequest, _ int) *http.Response {
			return response(http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":100,"result":{"tools":[{"name":"automations.peek"}]}}`)
		}}
		okMissing, errMissing := newRemote(trMissing).ProbeVideoTool(t.Context())
		if errMissing != nil || okMissing {
			t.Fatalf("ProbeVideoTool(missing) = (%v, %v), want (false, nil)", okMissing, errMissing)
		}
		if len(trMissing.all()) != 1 {
			t.Fatalf("requests = %d, want 1 stateless tools/list call", len(trMissing.all()))
		}
	})

	t.Run("falls back to stateful initialize handshake and cleans up session", func(t *testing.T) {
		var sawDelete bool
		tr := &fakeTransport{handle: func(req recordedRequest, index int) *http.Response {
			if req.Method == http.MethodDelete {
				sawDelete = true
				return response(http.StatusNoContent, "", "")
			}
			method := ojson.Get(req.Body, "method").String()
			switch {
			case index == 0 && method == "tools/list":
				return response(http.StatusBadRequest, "application/json", `{"error":"session required"}`)
			case method == "initialize":
				return response(http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`, "Mcp-Session-Id", "sess-probe")
			case method == "notifications/initialized":
				return response(http.StatusNoContent, "", "")
			case method == "tools/list":
				return response(http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":100,"result":{"tools":[{"name":"video_understanding.video_view"}]}}`)
			default:
				t.Fatalf("unexpected request #%d: method=%s body=%s", index, method, req.Body)
				return nil
			}
		}}
		ok, err := newRemote(tr).ProbeVideoTool(t.Context())
		if err != nil || !ok || !sawDelete {
			t.Fatalf("ProbeVideoTool(fallback) = (%v, %v), sawDelete=%v", ok, err, sawDelete)
		}
	})

	t.Run("probe 429 is normalized to pre-upload status error for failover", func(t *testing.T) {
		tr := &fakeTransport{handle: func(_ recordedRequest, _ int) *http.Response {
			return response(http.StatusTooManyRequests, "application/json", `{"error":"rate_limited"}`)
		}}
		_, err := newRemote(tr).ProbeVideoTool(t.Context())
		statusErr, ok := errors.AsType[UpstreamStatusError](err)
		if !ok || !statusErr.BeforeUpload() || statusErr.StatusCode() != http.StatusTooManyRequests {
			t.Fatalf("ProbeVideoTool(429) = %#v, want BeforeUpload 429", err)
		}
	})

	t.Run("View classifies -32001 Unknown tool as account-neutral ErrVideoToolUnsupported", func(t *testing.T) {
		tr := &fakeTransport{handle: mcpHandler(t, func() *http.Response {
			return response(http.StatusOK, "text/event-stream", "event: message\ndata: "+`{"jsonrpc":"2.0","id":1,"error":{"code":-32001,"message":"Unknown tool","data":{"name":"video_understanding.video_view"}}}`+"\n\n")
		})}
		_, err := newRemote(tr).View(t.Context(), "sediment://file_abc", 0, 1, 1)
		if !errors.Is(err, ErrVideoToolUnsupported) {
			t.Fatalf("View(-32001) = %v, want ErrVideoToolUnsupported", err)
		}
		if !IsAccountNeutralError(err) || !errors.Is(VideoFailure(t.Context(), err), ErrVideoToolUnsupported) {
			t.Fatalf("ErrVideoToolUnsupported must be account-neutral and preserved by VideoFailure")
		}

		// A generic MCP internal error (-32603) must NOT be misclassified as ErrVideoToolUnsupported.
		trInternal := &fakeTransport{handle: mcpHandler(t, func() *http.Response {
			return response(http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"Internal error"}}`)
		})}
		_, errInternal := newRemote(trInternal).View(t.Context(), "sediment://file_abc", 0, 1, 1)
		if errInternal == nil || errors.Is(errInternal, ErrVideoToolUnsupported) {
			t.Fatalf("View(-32603) = %v, want non-ErrVideoToolUnsupported error", errInternal)
		}
	})

	t.Run("handles >1 MiB tools/list workspace catalogs with WorkingLease accounting and does not double-retry 403 or 502", func(t *testing.T) {
		largeDesc := strings.Repeat("x", 1500*1024) // ~1.5 MiB > old 1 MiB maxJSONResponseBytes
		largePayload := `{"jsonrpc":"2.0","id":100,"result":{"tools":[{"name":"slack.search","description":"` + largeDesc + `"},{"name":"video_understanding.video_view"}]}}`

		store := NewStore()
		lease := store.NewWorkingLease()
		ctx := WithWorkingLease(t.Context(), lease)

		trLarge := &fakeTransport{handle: func(_ recordedRequest, _ int) *http.Response {
			return response(http.StatusOK, "application/json", largePayload)
		}}
		supported, err := newRemote(trLarge).ProbeVideoTool(ctx)
		if err != nil || !supported {
			t.Fatalf("ProbeVideoTool(1.5 MiB) = (%v, %v), want (true, nil)", supported, err)
		}
		if used := store.WorkingUsed(); used != 0 {
			t.Fatalf("WorkingUsed after ProbeVideoTool = %d, want 0", used)
		}

		// Tight WorkingLease must reject oversized tools/list without falling back to a second initialize call.
		store.maxWorking = 256 << 10
		trTight := &fakeTransport{handle: func(_ recordedRequest, _ int) *http.Response {
			return response(http.StatusOK, "application/json", largePayload)
		}}
		if _, errTight := newRemote(trTight).ProbeVideoTool(ctx); !errors.As(errTight, new(MemoryLimitError)) {
			t.Fatalf("ProbeVideoTool(tight working budget) = %#v, want MemoryLimitError", errTight)
		}
		if len(trTight.all()) != 1 {
			t.Fatalf("tight working budget made %d requests, want 1", len(trTight.all()))
		}
		if used := store.WorkingUsed(); used != 0 {
			t.Fatalf("WorkingUsed after rejected ProbeVideoTool = %d, want 0", used)
		}
		lease.ReleaseAll()

		for _, code := range []int{http.StatusForbidden, http.StatusBadGateway} {
			trStatus := &fakeTransport{handle: func(_ recordedRequest, _ int) *http.Response {
				return response(code, "application/json", `{"error":"blocked"}`)
			}}
			if _, errStatus := newRemote(trStatus).ProbeVideoTool(t.Context()); errStatus == nil {
				t.Fatalf("ProbeVideoTool(%d) = nil, want error", code)
			}
			if len(trStatus.all()) != 1 {
				t.Fatalf("ProbeVideoTool(%d) made %d requests, want 1 (no initialize retry)", code, len(trStatus.all()))
			}
		}
	})
}
