package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/platform/liveattestation"
)

const maxRequestBodyBytes = 1024

type signerHandler struct {
	provider     liveattestation.Provider
	tokenHash    [sha256.Size]byte
	requireToken bool
	slots        chan struct{}
	timeout      time.Duration
}

func newSignerHandler(provider liveattestation.Provider, token string, maxConcurrent int, timeout time.Duration) *signerHandler {
	return &signerHandler{
		provider:     provider,
		tokenHash:    sha256.Sum256([]byte(token)),
		requireToken: token != "",
		slots:        make(chan struct{}, maxConcurrent),
		timeout:      timeout,
	}
}

func (h *signerHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var method string
	switch r.URL.Path {
	case liveattestation.HealthPath:
		method = http.MethodGet
	case liveattestation.AttestationPath:
		method = http.MethodPost
	default:
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	if !h.authorized(r.Header.Values("Authorization")) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, liveattestation.CodeUnauthorized)
		return
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !emptyRequest(w, r) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		if !errors.Is(err, context.Canceled) {
			writeProviderError(w, err)
		}
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		writeError(w, http.StatusTooManyRequests, liveattestation.CodeBusy)
		return
	}

	var result liveattestation.HTTPResponse
	var err error
	if method == http.MethodGet {
		err = h.provider.Check(ctx)
		result.Status = "ok"
		result.ChatGPTAppReady = true
	} else {
		result.Attestation, err = h.provider.Generate(ctx)
		if err == nil && !liveattestation.ValidAttestation(result.Attestation) {
			err = errors.New("invalid provider attestation")
		}
	}
	if errors.Is(r.Context().Err(), context.Canceled) {
		return
	}
	if contextErr := ctx.Err(); contextErr != nil {
		err = contextErr
	}
	if err != nil {
		writeProviderError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *signerHandler) authorized(headers []string) bool {
	if !h.requireToken {
		return true
	}
	if len(headers) != 1 {
		return false
	}
	scheme, token, _ := strings.Cut(headers[0], " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	providedHash := sha256.Sum256([]byte(strings.TrimLeft(token, " ")))
	return subtle.ConstantTimeCompare(providedHash[:], h.tokenHash[:]) == 1
}

func emptyRequest(w http.ResponseWriter, r *http.Request) bool {
	if r.ContentLength > maxRequestBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "request_too_large")
		return false
	}
	limited := http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	size, err := io.Copy(io.Discard, limited)
	var bodyTooLarge *http.MaxBytesError
	if errors.As(err, &bodyTooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "request_too_large")
		return false
	}
	if size != 0 || err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return false
	}
	return true
}

func writeProviderError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, liveattestation.CodeTimeout)
	case errors.Is(err, liveattestation.ErrChatGPTAppMissing):
		writeError(w, http.StatusServiceUnavailable, liveattestation.CodeChatGPTAppMissing)
	case errors.Is(err, liveattestation.ErrUnsupportedPlatform):
		writeError(w, http.StatusServiceUnavailable, liveattestation.CodeUnsupportedPlatform)
	default:
		writeError(w, http.StatusInternalServerError, liveattestation.CodeProviderError)
	}
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, liveattestation.HTTPResponse{Code: code})
}

func writeJSON(w http.ResponseWriter, status int, response liveattestation.HTTPResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(response)
}
