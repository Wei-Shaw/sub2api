package service

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"slices"
)

type responsesBaseKey struct{}

// WithResponsesBase borrows the immutable body already retained for account failover.
func WithResponsesBase(ctx context.Context, base []byte) context.Context {
	return context.WithValue(ctx, responsesBaseKey{}, base)
}

// shareResponsesBody searches only forward in base. Quote boundaries are just
// hints: only exact byte matches are shared, even with escapes or reordered JSON.
func shareResponsesBody(base, body []byte) net.Buffers {
	if bytes.Equal(base, body) {
		return net.Buffers{base}
	}
	var parts net.Buffers
	gap, shared := 0, 0
	for start, pos := 0, 0; pos < len(body); {
		n := bytes.IndexByte(body[pos:], '"')
		if n < 0 {
			break
		}
		end := pos + n
		pos = end + 1
		if end > 0 && body[end-1] == '\\' {
			continue
		}
		chunkStart := start
		chunk := body[start:end]
		start = pos
		if len(chunk) < 1024 {
			continue
		}
		i := bytes.Index(base, chunk)
		if i < 0 {
			break
		}
		parts = append(parts, body[gap:chunkStart], base[i:i+len(chunk)])
		base = base[i+len(chunk):]
		shared += len(chunk)
		gap = end
	}
	if shared*2 < len(body) {
		return nil
	}
	parts = append(parts, body[gap:])
	// Even a tiny gap pointing into body would retain the entire allocation.
	for i := 0; i < len(parts); i += 2 {
		parts[i] = bytes.Clone(parts[i])
	}
	return parts
}

// Request builders can apply additional wire-only changes after Forward.
// Check a fresh reader so a mismatch leaves the original upload untouched.
func matchesResponsesUpload(req *http.Request, body []byte) bool {
	if req.GetBody == nil || req.ContentLength != int64(len(body)) {
		return false
	}
	r, err := req.GetBody()
	if err != nil {
		return false
	}
	defer r.Close()
	var buf [32 << 10]byte
	for len(body) > 0 {
		n := min(len(buf), len(body))
		if _, err := io.ReadFull(r, buf[:n]); err != nil || !bytes.Equal(buf[:n], body[:n]) {
			return false
		}
		body = body[n:]
	}
	n, err := r.Read(buf[:1])
	return n == 0 && err == io.EOF
}

func shareResponsesUpload(ctx context.Context, req *http.Request, body []byte, state *openAIResponsesRejectedFieldRetryState) net.Buffers {
	base, _ := ctx.Value(responsesBaseKey{}).([]byte)
	if len(base) == 0 || len(body) < 512<<10 || &base[0] == &body[0] || !matchesResponsesUpload(req, body) {
		return nil
	}
	parts := shareResponsesBody(base, body)
	if parts == nil {
		return nil
	}

	state.mu.Lock()
	state.ensureInitialHashLocked()
	state.mu.Unlock()
	req.GetBody = func() (io.ReadCloser, error) {
		// Buffers.Read consumes the slice headers. Give each replay its own cursor
		// and hide WriteTo so HTTP can coalesce small gaps into buffered writes.
		p := slices.Clone(parts)
		return io.NopCloser(struct{ io.Reader }{&p}), nil
	}
	_ = req.Body.Close()
	req.Body, _ = req.GetBody()
	return parts
}
