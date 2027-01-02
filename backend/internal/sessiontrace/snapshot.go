package sessiontrace

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
)

// Captured bytes are append-only. Hold a lock only to snapshot lengths and
// metadata. Decompression, JSON parsing and redaction never block a reader.
func (t *capture) snapshot(full bool) Detail {
	t.mu.Lock()
	if !full && t.liveSummary != nil && t.ended.IsZero() {
		s := *t.liveSummary
		t.mu.Unlock()
		s.DurationMS = max(0, time.Since(s.Started).Milliseconds())
		return Detail{Summary: s}
	}
	start, end := t.started, t.ended
	routing := t.routing
	in := t.in
	values := append([]string(nil), t.scrub.values...)
	attempts := make([]attempt, len(t.attempts))
	for i, a := range t.attempts {
		attempts[i] = *a
	}
	code := t.status
	t.mu.Unlock()
	s := Summary{ID: t.id, Route: t.identity.Route, Started: start, Live: end.IsZero(), Status: code, WebSocket: t.ws,
		UserID: t.identity.UserID, KeyID: t.identity.KeyID, GroupID: t.identity.GroupID, Attempts: len(attempts), Tools: []Tool{}}
	if end.IsZero() {
		end = time.Now()
	}
	s.DurationMS = max(0, end.Sub(start).Milliseconds())
	r := (&scrubber{values: values}).replacer()
	id := t.identity
	id.Session = cleanText(r, id.Session)
	s.User = clip(cleanText(r, id.User), 180)
	s.KeyName = clip(cleanText(r, id.KeyName), 180)
	id.KeyName = s.KeyName
	s.RequestID = clip(cleanText(r, id.RequestID), 128)
	p := Packets{Received: in.decode(r, requestLimit), Attempts: make([]Exchange, 0, len(attempts))}
	classify(&s, id, p.Received)
	if s.Model == "" && len(in.data) > 0 && in.message.Omitted != "" && in.message.Headers.Get("Content-Encoding") == "" {
		s.Model = clip(cleanText(r, gjson.GetBytes(in.data, "model").String()), 256)
	}
	s.Failed = code >= 400
	s.Model = first(s.Model, clip(cleanText(r, routing.Model), 256))
	s.UpstreamModel = clip(cleanText(r, routing.UpstreamModel), 256)
	s.AccountID = routing.AccountID
	if id.MetadataOnly || (!s.Live && s.Model == "" && len(attempts) == 0) {
		s.NoBody = true
		return Detail{Summary: s}
	}
	if !full {
		if len(attempts) > 0 {
			s.AccountID = attempts[len(attempts)-1].account
		}
		// The incoming body is immutable once read. Subsequent live polls
		// reuse only the bounded summary, not the raw body or streamed reply.
		t.mu.Lock()
		if t.in.message.Size == in.message.Size && len(attempts) == len(t.attempts) && len(values) == len(t.scrub.values) && t.ended.IsZero() {
			t.liveSummary = &s
		}
		t.mu.Unlock()
		return Detail{Summary: s}
	}
	d := Detail{Packets: &p, Replies: make([]Reply, 0, len(attempts))}
	remaining := traceLimit
	for i, a := range attempts {
		until := a.last
		if until.IsZero() {
			until = end
		}
		x := Exchange{AccountID: a.account, Failed: a.failed, DurationMS: max(0, until.Sub(a.start).Milliseconds())}
		if !a.first.IsZero() {
			x.FirstByteMS = max(0, a.first.Sub(a.start).Milliseconds())
		}
		x.Sent = a.sent.decode(r, min(bodyLimit, remaining))
		remaining -= len(x.Sent.Body)
		x.Returned = a.received.decode(r, min(bodyLimit, remaining))
		remaining -= len(x.Returned.Body)
		reply := x.finalizeReply()
		d.Replies = append(d.Replies, reply)
		if i == len(attempts)-1 {
			s.AccountID = a.account
			s.UpstreamModel = clip(first(gjson.Get(x.Sent.Body, "model").String(), fromPath(x.Sent.URL), reply.Model, s.UpstreamModel), 256)
			s.Model = first(s.Model, s.UpstreamModel)
			s.FirstByteMS = x.FirstByteMS
			s.Input, s.Cached, s.Output = reply.Input, reply.Cached, reply.Output
			s.Answer = clip(reply.Text, 4096)
			s.AnswerTruncated = len(reply.Text) > 4096
			for _, v := range reply.Tools {
				s.Tools = append(s.Tools, Tool{ID: v.ID, Name: v.Name, Preview: v.Preview})
			}
			s.Failed = s.Failed || x.Failed
		}
		if x.Sent.Body != "" && x.Sent.Body == p.Received.Body {
			x.Sent.Unchanged = true
			x.Sent.Body = ""
		}
		p.Attempts = append(p.Attempts, x)
	}
	d.Summary = s
	return d
}

func (b buffer) decode(r *strings.Replacer, limit int) Message {
	m := b.message
	m.Headers = m.Headers.Clone()
	cleanHeaders(r, m.Headers)
	m.URL = cleanText(r, m.URL)
	if m.Omitted != "" || len(b.data) == 0 {
		return m
	}
	if limit <= 0 {
		m.Omitted = "capacity"
		return m
	}
	raw := b.data
	if enc := strings.ToLower(strings.TrimSpace(m.Headers.Get("Content-Encoding"))); enc != "" && enc != "identity" {
		var err error
		raw, err = inflate(enc, raw, limit)
		if err != nil && len(raw) == 0 {
			m.Omitted = "encoding"
			return m
		}
		m.Truncated = m.Truncated || err != nil
	}
	if len(raw) > limit {
		m.Truncated = true
		raw = raw[:limit]
		if limit == requestLimit {
			m.Omitted = "size"
			return m
		}
	}
	if !utf8.Valid(raw) && bytes.IndexByte(raw, 0) >= 0 {
		m.Omitted = "binary"
		return m
	}
	m.Body = cleanText(r, strings.ToValidUTF8(string(raw), "�"))
	return m
}

func inflate(enc string, body []byte, limit int) ([]byte, error) {
	var rd io.Reader
	switch enc {
	case "gzip", "x-gzip":
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		defer func() { _ = gz.Close() }()
		rd = gz
	case "deflate":
		zr, err := zlib.NewReader(bytes.NewReader(body))
		if err != nil {
			zr = flate.NewReader(bytes.NewReader(body))
		}
		defer func() { _ = zr.Close() }()
		rd = zr
	case "br":
		rd = brotli.NewReader(bytes.NewReader(body))
	case "zstd":
		zr, err := zstd.NewReader(bytes.NewReader(body), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(32<<20))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		rd = zr
	default:
		return nil, io.ErrUnexpectedEOF
	}
	return io.ReadAll(io.LimitReader(rd, int64(limit)+1))
}
