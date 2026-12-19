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
	start, end, gap, shared := 0, 0, 0, 0
	for token := range bytes.SplitAfterSeq(body, []byte{'"'}) {
		end += len(token)
		if bytes.HasSuffix(token, []byte(`\"`)) {
			continue
		}
		if end-start > 1024 {
			chunk := body[start:end]
			i := bytes.Index(base, chunk)
			if i < 0 {
				break
			}
			parts = append(parts, body[gap:start], base[i:i+len(chunk)])
			base = base[i+len(chunk):]
			shared += len(chunk)
			gap = end
		}
		start = end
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
	defer func() { _ = r.Close() }()
	var buf [32 << 10]byte
	for chunk := range slices.Chunk(body, len(buf)) {
		dst := buf[:len(chunk)]
		if _, err := io.ReadFull(r, dst); err != nil || !bytes.Equal(dst, chunk) {
			return false
		}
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
	open := func() io.ReadCloser {
		// Buffers.Read consumes the slice headers. Give each replay its own cursor
		// and hide WriteTo so HTTP can coalesce small gaps into buffered writes.
		p := slices.Clone(parts)
		return io.NopCloser(struct{ io.Reader }{&p})
	}
	_ = req.Body.Close()
	req.Body = open()
	req.GetBody = func() (io.ReadCloser, error) { return open(), nil }
	return parts
}
