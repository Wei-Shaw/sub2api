package sessiontrace

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func inMemoryRecorder() *Recorder {
	return &Recorder{options: config.SessionRecordingConfig{Enabled: true},
		active: map[string]*capture{}, queue: make(chan *capture, 8)}
}

func TestHTTPObserverDoesNotConsumeOrRewriteTraffic(t *testing.T) {
	const input = `{"model":"alias","input":"a question"}`
	r := inMemoryRecorder()
	id := Identity{UserID: 42, KeyID: 1, Session: "shared"}
	req := httptest.NewRequest(http.MethodPost, "http://example.test/v1/responses?key=test-query-key", strings.NewReader(input))
	req.Header.Set("Authorization", "Bearer test-client-secret")
	before := req.Body
	r.options.GroupIDs = []int64{10}
	original, skip := r.Track(req, id)
	require.Same(t, req, original)
	require.Nil(t, skip)
	require.Equal(t, before, req.Body)
	id.GroupID = 10
	req, end := r.Track(req, id)
	require.NotNil(t, end)
	tape := conn(req.Context()).current()
	require.Empty(t, tape.in.data)
	raw, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, input, string(raw))
	require.NoError(t, req.Body.Close())
	require.True(t, tape.snapshot(false).Summary.Live)
	require.Equal(t, "a question", tape.snapshot(false).Summary.Prompt)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer test-upstream-secret" {
			w.WriteHeader(401)
			return
		}
		if string(v) == input {
			w.WriteHeader(429)
			_, _ = w.Write([]byte(`{"error":{"message":"retry"}}`))
			return
		}
		w.Header().Set("Set-Cookie", "sid=upstream-cookie")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":2,\"output_tokens\":3}}}\n\n")
	}))
	defer up.Close()
	base := up.Client()
	prev := base.Transport
	for i, body := range []string{input, `{"model":"up","input":"a question"}`} {
		o, err := http.NewRequestWithContext(req.Context(), http.MethodPost, up.URL, strings.NewReader(body))
		require.NoError(t, err)
		o.Header.Set("Authorization", "Bearer test-upstream-secret")
		res, err := ObserveHTTP(o, base, int64(41+i)).Do(o)
		require.NoError(t, err)
		if i == 0 {
			require.Equal(t, 429, res.StatusCode)
		} else {
			require.Equal(t, 200, res.StatusCode)
		}
		got, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.NotEmpty(t, got)
		require.NoError(t, res.Body.Close())
		require.Same(t, prev, base.Transport)
	}
	end(200)
	complete := <-r.queue
	d := complete.snapshot(true)
	require.Len(t, d.Packets.Attempts, 2)
	require.True(t, d.Packets.Attempts[0].Sent.Unchanged)
	require.Empty(t, d.Packets.Attempts[0].Sent.Body)
	require.False(t, d.Summary.Failed)
	require.False(t, d.Summary.Live)
	require.Equal(t, "alias", d.Summary.Model)
	require.Equal(t, "up", d.Summary.UpstreamModel)
	require.Equal(t, "ok", d.Summary.Answer)
	require.Equal(t, int64(42), d.Summary.AccountID)
	require.Equal(t, int64(3), d.Summary.Output)
	payload, err := json.Marshal(d)
	require.NoError(t, err)
	for _, secret := range []string{"test-client-secret", "test-query-key", "test-upstream-secret", "upstream-cookie"} {
		require.NotContains(t, string(payload), secret)
	}
	r.release(complete)
	require.Zero(t, r.inUse.Load())
}

func TestWebSocketTurnsAndConcurrentSnapshots(t *testing.T) {
	r := inMemoryRecorder()
	req := httptest.NewRequest("GET", "http://example.test/v1/responses", nil)
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("User-Agent", "codex")
	req, end := r.Track(req, Identity{UserID: 1, KeyID: 2, Session: "thread"})
	ctx := req.Context()
	var ids []string
	for i := range 2 {
		BeginTurn(ctx, []byte(`{"type":"response.create","model":"m","input":"next"}`))
		f := SendFrame(ctx, 1, "wss://example.test/v1/responses", nil, nil, []byte(`{"model":"m"}`))
		require.NotNil(t, f)
		if i == 1 {
			f.Receive([]byte(`{"type":"error","error":{"message":"quota"}}`), nil)
			f = SendFrame(ctx, 2, "wss://example.test/v1/responses", nil, nil, []byte(`{"model":"m"}`))
		}
		var wg sync.WaitGroup
		wg.Go(func() {
			for range 4 {
				_ = conn(ctx).current().snapshot(true)
			}
		})
		f.Receive([]byte(`{"type":"response.output_text.delta","delta":"yes"}`), nil)
		f.Receive([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":2}}}`), nil)
		wg.Wait()
		FinishTurn(ctx, 200)
		done := <-r.queue
		// Stale events on a pooled connection cannot modify finished turns.
		f.Receive([]byte(`{"type":"error"}`), io.ErrUnexpectedEOF)
		s := done.snapshot(true).Summary
		require.Equal(t, i+1, s.Attempts)
		require.Equal(t, "yes", s.Answer)
		require.True(t, s.WebSocket)
		require.False(t, s.Live)
		require.False(t, s.Failed)
		ids = append(ids, s.ID)
		r.release(done)
	}
	require.NotEqual(t, ids[0], ids[1])
	BeginTurn(ctx, []byte(`{"type":"response.create","model":"m"}`))
	end(101)
	done := <-r.queue
	require.True(t, done.snapshot(true).Summary.Failed)
	r.release(done)
	require.Zero(t, r.inUse.Load())
}

func TestLimitsAndCompressedBody(t *testing.T) {
	var zipped bytes.Buffer
	w := gzip.NewWriter(&zipped)
	_, err := w.Write([]byte(`{"model":"m","input":"test"}`))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	b := buffer{message: Message{Headers: http.Header{"Content-Encoding": {"gzip"}}}, data: zipped.Bytes()}
	require.Equal(t, `{"model":"m","input":"test"}`, b.decode(strings.NewReplacer(), requestLimit).Body)
	require.True(t, b.decode(strings.NewReplacer(), 10).Truncated)
	r := inMemoryRecorder()
	req, end := r.Track(httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"test","messages":"`+strings.Repeat("x", requestLimit)+`"}`)), Identity{UserID: 1, KeyID: 2})
	n, err := io.Copy(io.Discard, req.Body)
	require.NoError(t, err)
	require.Greater(t, n, int64(requestLimit))
	end(200)
	tape := <-r.queue
	d := tape.snapshot(true)
	require.Equal(t, "test", d.Summary.Model)
	require.Equal(t, "size", d.Packets.Received.Omitted)
	require.Empty(t, d.Packets.Received.Body)
	r.release(tape)
	require.Zero(t, r.inUse.Load())
}

func BenchmarkSessionListSnapshot(b *testing.B) {
	const source = `{"model":"example","input":[{"role":"user","content":"`
	body := source + strings.Repeat("message ", 16384) + `"}]}`
	tape := &capture{identity: Identity{UserID: 1, KeyID: 1}, in: buffer{data: []byte(body), message: Message{Size: int64(len(body))}}}
	b.ReportAllocs()
	for b.Loop() {
		_ = tape.snapshot(false)
	}
}

func TestDisabledAndShutdown(t *testing.T) {
	r := NewRecorder(nil, config.SessionRecordingConfig{}, nil)
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"m"}`))
	got, end := r.Track(req, Identity{UserID: 1, KeyID: 1})
	require.Same(t, req, got)
	require.Nil(t, end)
	require.False(t, Tracking(req.Context()))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, r.Shutdown(ctx))
	require.NoError(t, r.Shutdown(ctx))
	require.False(t, r.register(&capture{}))
}

func TestSkippedMultipart(t *testing.T) {
	req := httptest.NewRequest("POST", "/v1/images/edits", strings.NewReader("body"))
	req.Header.Set("Content-Type", "Multipart/form-data; boundary=test")
	got, end := inMemoryRecorder().Track(req, Identity{UserID: 1, KeyID: 1})
	require.Same(t, req, got)
	require.Nil(t, end)
}

func TestCapturePressureDoesNotDelayGateway(t *testing.T) {
	r := inMemoryRecorder()
	r.queue = make(chan *capture)
	body := `{"model":"sample","input":"hello"}`
	req, end := r.Track(httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body)), Identity{UserID: 1, KeyID: 1})
	got, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, body, string(got))
	didFinish := make(chan struct{})
	go func() { end(200); close(didFinish) }()
	select {
	case <-didFinish:
	case <-time.After(time.Second):
		t.Fatal("response completion stalled on a full recording queue")
	}
	require.Empty(t, r.active)
	require.Zero(t, r.inUse.Load())
	require.Equal(t, int64(1), r.dropped.Load())
}

func TestStreamCompletionAndReadErrors(t *testing.T) {
	const partial = `data: {"type":"response.output_text.delta","delta":"ok"}` + "\n\n"
	const completed = `data: {"type":"response.completed","response":{"status":"completed"}}` + "\n\n"
	const failed = `data: {"type":"response.failed","response":{"status":"failed"}}` + "\n\n"
	const streamError = `data: {"type":"error","error":{"message":"interrupted"}}` + "\n\n"
	for _, tt := range []struct {
		name, stream                 string
		readErr                      error
		upstream, downstream         int
		attemptFailed, requestFailed bool
	}{
		{"closed after completion", partial + completed, http.ErrBodyReadAfterClose, 200, 200, false, false},
		{"cancelled after completion", partial + completed, context.Canceled, 200, 200, false, false},
		{"terminal without status", `data: {"type":"response.done","response":{}}` + "\n\n", io.ErrUnexpectedEOF, 200, 200, false, false},
		{"message stop", `data: {"type":"message_stop"}` + "\n\n", context.Canceled, 200, 200, false, false},
		{"chat completion", `data: {"choices":[{"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n", http.ErrBodyReadAfterClose, 200, 200, false, false},
		{"closed before completion", partial, http.ErrBodyReadAfterClose, 200, 200, true, true},
		{"incomplete event", partial + `data: {"type":"response.completed","response":`, io.ErrUnexpectedEOF, 200, 200, true, true},
		{"failed event", partial + failed, io.EOF, 200, 200, true, true},
		{"error after partial text", partial + streamError, io.EOF, 200, 200, true, true},
		{"error followed by done", partial + streamError + completed, context.Canceled, 200, 200, true, true},
		{"upstream error", completed, context.Canceled, 503, 503, true, true},
		{"downstream error", completed, context.Canceled, 200, 502, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := inMemoryRecorder()
			req := httptest.NewRequest(http.MethodPost, "http://example.test/v1/messages", strings.NewReader(`{"model":"example"}`))
			req, end := r.Track(req, Identity{UserID: 1, KeyID: 2})
			_, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			tape := conn(req.Context()).current()
			attempt := tape.begin(1, req)
			attempt.received.message.Status = tt.upstream
			tape.append(&attempt.received, []byte(tt.stream), attempt, nil)
			// The scanner may read again while the handler closes the body
			// after an SSE terminal event. The recorder must see both reads.
			tape.append(&attempt.received, nil, attempt, tt.readErr)
			end(tt.downstream)
			done := <-r.queue
			defer r.release(done)
			d := done.snapshot(true)
			require.Len(t, d.Packets.Attempts, 1)
			require.Equal(t, tt.attemptFailed, d.Packets.Attempts[0].Failed, "attempt")
			require.Equal(t, tt.requestFailed, d.Summary.Failed, "summary")
			require.Equal(t, tt.stream, d.Packets.Attempts[0].Returned.Body)
		})
	}
}
