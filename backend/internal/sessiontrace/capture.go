package sessiontrace

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const (
	requestLimit = 4 << 20
	bodyLimit    = 8 << 20
	traceLimit   = 20 << 20
	totalLimit   = 64 << 20
	maxAttempts  = 16
	maxActive    = 256
)

type contextKey struct{}

type connection struct {
	mu          sync.Mutex
	recorder    *Recorder
	identity    Identity
	in          Message
	scrub       scrubber
	ws          bool
	pending     []*capture
	startedTurn bool
}

type capture struct {
	mu             sync.Mutex
	recorder       *Recorder
	id             string
	identity       Identity
	routing        Routing
	started, ended time.Time
	status         int
	ws             bool
	scrub          scrubber
	in             buffer
	attempts       []*attempt
	bytes          int64
	liveSummary    *Summary
	lastProgress   time.Time
}

type buffer struct {
	message Message
	data    []byte
}

type attempt struct {
	account            int64
	sent, received     buffer
	start, first, last time.Time
	failed             bool
}

func (r *Recorder) Enabled() bool {
	return r != nil && r.options.Enabled
}

func (r *Recorder) EnabledFor(groupID int64) bool {
	return r.Enabled() && (len(r.options.GroupIDs) == 0 || slices.Contains(r.options.GroupIDs, groupID))
}

// Track only wraps the existing reader. Request size limits, cancellation,
// streaming, GetBody, and body ownership remain with the caller.
func (r *Recorder) Track(req *http.Request, id Identity) (*http.Request, func(int, ...Routing)) {
	if !r.EnabledFor(id.GroupID) || id.KeyID <= 0 || id.UserID <= 0 {
		return req, nil
	}
	ws := strings.EqualFold(req.Header.Get("Upgrade"), "websocket")
	if !id.MetadataOnly && !ws && (req.Method != http.MethodPost || req.Body == nil || strings.HasPrefix(strings.ToLower(req.Header.Get("Content-Type")), "multipart/")) {
		return req, nil
	}
	c := &connection{recorder: r, identity: id, ws: ws}
	c.in = c.scrub.request(req)
	if !ws || id.MetadataOnly {
		t := c.start()
		if t == nil {
			return req, nil
		}
		if !id.MetadataOnly {
			req.Body = &observer{ReadCloser: req.Body, observe: func(data []byte, err error) { t.append(&t.in, data, nil, err) }}
		}
	}
	out := req
	// A metadata-only call must not install an observer on either side of the gateway.
	if !id.MetadataOnly {
		out = req.WithContext(context.WithValue(req.Context(), contextKey{}, c))
	}
	return out, func(code int, route ...Routing) {
		c.mu.Lock()
		defer c.mu.Unlock()
		// Failed upgrades have no client frame to start the normal per-turn
		// capture. Show one metadata row without duplicating completed turns.
		if c.ws && !id.MetadataOnly && !c.startedTurn && code >= 400 {
			c.identity.MetadataOnly = true
			c.start()
		}
		for _, t := range c.pending {
			if c.ws && !id.MetadataOnly && code < 400 {
				code = http.StatusBadGateway
			}
			t.finish(code, route...)
		}
		c.pending = nil
	}
}

func (s *scrubber) request(req *http.Request) Message {
	u := *req.URL
	if u.Host == "" {
		u.Host = req.Host
	}
	if u.Scheme == "" {
		u.Scheme = "http"
		if req.TLS != nil {
			u.Scheme = "https"
		}
	}
	h := s.headers(req.Header)
	if req.Host != "" {
		h.Set("Host", req.Host)
	}
	return Message{Method: req.Method, URL: s.url(u.String()), Protocol: req.Proto, Headers: h}
}

func (c *connection) start() *capture {
	t := &capture{recorder: c.recorder, started: time.Now(), id: uuid.NewString(), identity: c.identity, ws: c.ws,
		scrub: scrubber{values: slices.Clone(c.scrub.values)}, in: buffer{message: c.in}}
	t.in.message.Headers = c.in.Headers.Clone()
	if !c.recorder.register(t) {
		return nil
	}
	c.pending = append(c.pending, t)
	return t
}

func conn(ctx context.Context) *connection {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(contextKey{}).(*connection)
	return c
}

func (c *connection) current() *capture {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) == 0 {
		return nil
	}
	return c.pending[len(c.pending)-1]
}

func (t *capture) append(b *buffer, data []byte, a *attempt, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ended.IsZero() {
		return
	}
	if a != nil {
		a.last = time.Now()
		if err != nil && err != io.EOF {
			a.failed = true
		}
	}
	if b == &t.in && (err == io.EOF || b.message.Size == 0) {
		t.recorder.notify(change{id: t.id})
	}
	if len(data) == 0 {
		return
	}
	if b == &t.in {
		t.liveSummary = nil
	} else if a != nil && t.recorder.watchers.Load() > 0 && a.last.Sub(t.lastProgress) >= 500*time.Millisecond {
		// Only selected, streaming details need a progress hint. No timer or
		// payload copy when the upstream is idle or nobody is listening.
		t.lastProgress = a.last
		t.recorder.notify(change{id: t.id, progress: true})
	}
	b.message.Size += int64(len(data))
	if b.message.Omitted != "" || b.message.Truncated {
		return
	}
	limit := bodyLimit
	if b == &t.in {
		limit = requestLimit
	}
	n := min(len(data), limit-len(b.data))
	if n < len(data) {
		b.message.Truncated = true
		if b == &t.in {
			b.message.Omitted = "size"
			return
		}
	}
	if t.bytes+int64(n) > traceLimit {
		b.message.Omitted = "capacity"
		return
	}
	if t.recorder.inUse.Add(int64(n)) > totalLimit {
		t.recorder.inUse.Add(-int64(n))
		b.message.Omitted = "capacity"
		return
	}
	t.bytes += int64(n)
	b.data = append(b.data, data[:n]...)
}

func (t *capture) finish(status int, route ...Routing) {
	t.mu.Lock()
	if !t.ended.IsZero() {
		t.mu.Unlock()
		return
	}
	t.ended = time.Now()
	t.status = status
	if len(route) > 0 {
		t.routing = route[0]
	}
	t.mu.Unlock()
	t.recorder.submit(t)
}

type observer struct {
	io.ReadCloser
	observe func([]byte, error)
}

func (r *observer) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.observe(p[:n], err)
	return n, err
}

type transport struct {
	base    http.RoundTripper
	account int64
	t       *capture
}

// ObserveHTTP is installed inside request-compression and retry transports,
// so each actual attempt has its own sent/returned pair.
func ObserveHTTP(req *http.Request, client *http.Client, account int64) *http.Client {
	if req == nil || client == nil {
		return client
	}
	t := conn(req.Context()).current()
	if t == nil {
		return client
	}
	clone := *client
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	clone.Transport = &transport{base: base, account: account, t: t}
	return &clone
}

func (t *capture) begin(account int64, req *http.Request) *attempt {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.attempts) >= maxAttempts || !t.ended.IsZero() {
		return nil
	}
	a := &attempt{account: account, start: time.Now(), sent: buffer{message: t.scrub.request(req)}}
	t.liveSummary = nil
	t.attempts = append(t.attempts, a)
	t.recorder.notify(change{id: t.id})
	return a
}

func (tr *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	t := tr.t
	a := t.begin(tr.account, req)
	if a == nil {
		return tr.base.RoundTrip(req)
	}
	if req.Body != nil && req.Body != http.NoBody {
		req = req.WithContext(req.Context())
		req.Body = &observer{ReadCloser: req.Body, observe: func(data []byte, err error) { t.append(&a.sent, data, nil, err) }}
	}
	resp, err := tr.base.RoundTrip(req)
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ended.IsZero() {
		return resp, err
	}
	a.first = time.Now()
	a.last = a.first
	a.failed = err != nil
	if resp != nil {
		t.liveSummary = nil
		a.received.message = Message{Headers: t.scrub.headers(resp.Header), Protocol: resp.Proto, Status: resp.StatusCode}
		if resp.Body != nil && resp.Body != http.NoBody {
			resp.Body = &observer{ReadCloser: resp.Body, observe: func(data []byte, readErr error) { t.append(&a.received, data, a, readErr) }}
		}
	}
	return resp, err
}

// BeginTurn is called on unmodified client frames, before compatibility
// rewrites. A new account or transport attempt does not create a new turn.
func BeginTurn(ctx context.Context, payload []byte) {
	c := conn(ctx)
	if c == nil || !c.ws {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) >= 8 {
		return
	}
	c.startedTurn = true
	t := c.start()
	if t != nil {
		t.append(&t.in, payload, nil, nil)
	}
}

func FinishTurn(ctx context.Context, status int) {
	c := conn(ctx)
	if c == nil || !c.ws {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) > 0 {
		t := c.pending[0]
		c.pending[0] = nil
		c.pending = c.pending[1:]
		t.finish(status)
	}
}

// Frame captures a WebSocket attempt as SSE-compatible events.
type Frame struct {
	t *capture
	a *attempt
}

func SendFrame(ctx context.Context, account int64, rawURL string, headers, handshake http.Header, payload any) *Frame {
	t := conn(ctx).current()
	if t == nil {
		return nil
	}
	var raw []byte
	switch v := payload.(type) {
	case []byte:
		raw = v
	case json.RawMessage:
		raw = v
	default:
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			return nil
		}
	}
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return nil
	}
	req.Header = headers
	a := t.begin(account, req)
	if a == nil {
		return nil
	}
	t.mu.Lock()
	if !t.ended.IsZero() {
		t.mu.Unlock()
		return nil
	}
	t.liveSummary = nil
	a.received.message = Message{Headers: t.scrub.headers(handshake), Protocol: "HTTP/1.1", Status: 101}
	t.mu.Unlock()
	t.append(&a.sent, raw, nil, nil)
	return &Frame{t: t, a: a}
}

func (f *Frame) Receive(raw []byte, err error) {
	if f == nil {
		return
	}
	t, a := f.t, f.a
	t.mu.Lock()
	if !t.ended.IsZero() {
		t.mu.Unlock()
		return
	}
	if a.first.IsZero() {
		a.first = time.Now()
	}
	switch gjson.GetBytes(raw, "type").String() {
	case "response.failed", "error":
		a.failed = true
	}
	t.mu.Unlock()
	if len(raw) > 0 {
		t.append(&a.received, []byte("data: "), a, nil)
		t.append(&a.received, raw, a, nil)
		t.append(&a.received, []byte("\n\n"), a, err)
	} else if err != nil {
		t.append(&a.received, nil, a, err)
	}
}

// Tracking reports whether capture is enabled for this connection.
func Tracking(ctx context.Context) bool { return conn(ctx) != nil }
