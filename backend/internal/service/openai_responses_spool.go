package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

const responsesSpoolThreshold = 2 << 20

var ErrResponsesBodySpool = errors.New("request body temporary storage unavailable")

// ResponsesBodySpool keeps a replayable snapshot without retaining the source slice.
// Unlink before writing any user data. Each Open has an independent cursor.
type ResponsesBodySpool struct {
	file     *os.File
	size     int64
	digest   [sha256.Size]byte
	borrowed bool
}

// SpoolResponsesBody returns nil to keep the existing memory path for small
// requests and when temporary storage is unavailable. Admission still applies.
func SpoolResponsesBody(cfg *config.Config, stream bool, body []byte) *ResponsesBodySpool {
	if cfg == nil || !cfg.Gateway.ResponsesBodySpool || !stream || len(body) < responsesSpoolThreshold {
		return nil
	}
	return writeResponsesSpool(cfg.Gateway.ResponsesBodySpoolDir, body, sha256.Sum256(body))
}

func writeResponsesSpool(dir string, body []byte, digest [sha256.Size]byte) *ResponsesBodySpool {
	f, err := os.CreateTemp(dir, "sub2api-body-*")
	if err != nil {
		slog.Warn("responses spool unavailable, keeping request in memory", "error", err)
		return nil
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		_ = os.Remove(f.Name())
		slog.Warn("responses spool unavailable, keeping request in memory", "error", err)
		return nil
	}
	if _, err = f.Write(body); err != nil {
		f.Close()
		slog.Warn("responses spool unavailable, keeping request in memory", "error", err)
		return nil
	}
	return &ResponsesBodySpool{file: f, size: int64(len(body)), digest: digest}
}

func (s *ResponsesBodySpool) open() (io.ReadCloser, error) {
	return io.NopCloser(io.NewSectionReader(s.file, 0, s.size)), nil
}

func (s *ResponsesBodySpool) Bytes() ([]byte, error) {
	b := make([]byte, s.size)
	if _, err := s.file.ReadAt(b, 0); err != nil {
		return nil, ErrResponsesBodySpool
	}
	return b, nil
}

func (s *ResponsesBodySpool) Close() {
	if s != nil && !s.borrowed {
		_ = s.file.Close()
	}
}

type responsesSpoolsKey struct{}

// Handler-owned files survive all account attempts for this request.
func WithResponsesBodySpools(ctx context.Context, canonical, session *ResponsesBodySpool) context.Context {
	return context.WithValue(ctx, responsesSpoolsKey{}, [2]*ResponsesBodySpool{canonical, session})
}

func (s *OpenAIGatewayService) spoolResponsesAttempt(ctx context.Context, previous *ResponsesBodySpool, account *Account, req *http.Request, body []byte, stream bool) *ResponsesBodySpool {
	if !account.IsOpenAI() || req.ContentLength != int64(len(body)) || s.cfg == nil || !s.cfg.Gateway.ResponsesBodySpool || !stream || len(body) < responsesSpoolThreshold {
		previous.Close()
		return nil
	}
	digest := sha256.Sum256(body)
	spool := previous
	if previous == nil || previous.size != int64(len(body)) || previous.digest != digest {
		previous.Close()
		spool = nil
		shared, _ := ctx.Value(responsesSpoolsKey{}).([2]*ResponsesBodySpool)
		for _, candidate := range shared {
			if candidate != nil && candidate.size == int64(len(body)) && candidate.digest == digest {
				borrowed := *candidate
				borrowed.borrowed = true
				spool = &borrowed
				break
			}
		}
		if spool == nil {
			spool = writeResponsesSpool(s.cfg.Gateway.ResponsesBodySpoolDir, body, digest)
		}
	}
	if spool != nil {
		_ = req.Body.Close()
		req.GetBody = spool.open
		req.Body, _ = spool.open()
	}
	return spool
}

// releaseInitialBody materializes the lazy deduplication key before spooling.
func (s *openAIResponsesRejectedFieldRetryState) releaseInitialBody() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureInitialHashLocked()
}
