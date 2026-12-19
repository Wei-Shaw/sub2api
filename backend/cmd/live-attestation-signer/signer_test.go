package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/platform/liveattestation"
	"github.com/stretchr/testify/require"
)

const testAttestation = `{"v":1,"s":0,"t":"v1.test"}`

type mockProvider struct {
	check    func(context.Context) error
	generate func(context.Context) (string, error)
}

func (p mockProvider) Check(ctx context.Context) error {
	if p.check == nil {
		return nil
	}
	return p.check(ctx)
}

func (p mockProvider) Generate(ctx context.Context) (string, error) {
	if p.generate == nil {
		return testAttestation, nil
	}
	return p.generate(ctx)
}

func TestSignerAuthenticatesBothEndpoints(t *testing.T) {
	const token = "test-only-bearer"
	calls := 0
	provider := mockProvider{
		check: func(context.Context) error {
			calls++
			return nil
		},
		generate: func(context.Context) (string, error) {
			calls++
			return testAttestation, nil
		},
	}
	handler := newSignerHandler(provider, token, 1, time.Second)
	for _, endpoint := range []struct {
		method string
		path   string
		want   liveattestation.HTTPResponse
	}{
		{http.MethodGet, liveattestation.HealthPath, liveattestation.HTTPResponse{Status: "ok", ChatGPTAppReady: true}},
		{http.MethodPost, liveattestation.AttestationPath, liveattestation.HTTPResponse{Attestation: testAttestation}},
	} {
		for _, headers := range [][]string{
			nil, {"Basic " + token}, {"Bearer wrong"}, {"Bearer " + token + "X"},
			{"Bearer " + token, "Bearer " + token},
		} {
			req := httptest.NewRequest(endpoint.method, endpoint.path, nil)
			for _, header := range headers {
				req.Header.Add("Authorization", header)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			checkResponse(t, w, http.StatusUnauthorized, liveattestation.HTTPResponse{Code: liveattestation.CodeUnauthorized})
			require.Equal(t, "Bearer", w.Header().Get("WWW-Authenticate"))
			require.NotContains(t, w.Body.String(), token)
		}
		req := httptest.NewRequest(endpoint.method, endpoint.path, nil)
		req.Header.Set("Authorization", "bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		checkResponse(t, w, http.StatusOK, endpoint.want)
	}
	require.Equal(t, 2, calls)
}

func TestSignerRejectsInvalidRequests(t *testing.T) {
	provider := mockProvider{
		check: func(context.Context) error {
			t.Fatal("unexpected Check")
			return nil
		},
		generate: func(context.Context) (string, error) {
			t.Fatal("unexpected Generate")
			return "", nil
		},
	}
	handler := newSignerHandler(provider, "", 1, time.Second)
	for _, test := range []struct {
		name          string
		method        string
		path          string
		body          io.Reader
		status        int
		code          string
		allowedMethod string
	}{
		{"unknown route", "GET", "/v1/unknown", nil, 404, "not_found", ""},
		{"wrong health method", "POST", liveattestation.HealthPath, nil, 405, "method_not_allowed", "GET"},
		{"wrong sign method", "GET", liveattestation.AttestationPath, nil, 405, "method_not_allowed", "POST"},
		{"health body", "GET", liveattestation.HealthPath, strings.NewReader("{}"), 400, "invalid_request", ""},
		{"sign body", "POST", liveattestation.AttestationPath, strings.NewReader("{}"), 400, "invalid_request", ""},
		{"large known body", "POST", liveattestation.AttestationPath, strings.NewReader(strings.Repeat("x", maxRequestBodyBytes+1)), 413, "request_too_large", ""},
		{"large streamed body", "POST", liveattestation.AttestationPath, io.NopCloser(strings.NewReader(strings.Repeat("x", maxRequestBodyBytes+1))), 413, "request_too_large", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(test.method, test.path, test.body))
			checkResponse(t, w, test.status, liveattestation.HTTPResponse{Code: test.code})
			require.Equal(t, test.allowedMethod, w.Header().Get("Allow"))
		})
	}
}

func TestSignerMapsProviderErrorsWithoutReturningDetails(t *testing.T) {
	const nativeErrorDetail = "sensitive-native-detail"
	for _, test := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"missing app", liveattestation.ErrChatGPTAppMissing, 503, liveattestation.CodeChatGPTAppMissing},
		{"unsupported", liveattestation.ErrUnsupportedPlatform, 503, liveattestation.CodeUnsupportedPlatform},
		{"deadline", context.DeadlineExceeded, 504, liveattestation.CodeTimeout},
		{"internal error", errors.New("native error"), 500, liveattestation.CodeProviderError},
	} {
		t.Run(test.name, func(t *testing.T) {
			providerErr := fmt.Errorf("%s: %w", nativeErrorDetail, test.err)
			provider := mockProvider{
				check:    func(context.Context) error { return providerErr },
				generate: func(context.Context) (string, error) { return testAttestation, providerErr },
			}
			handler := newSignerHandler(provider, "", 1, time.Second)
			for _, req := range []*http.Request{
				httptest.NewRequest(http.MethodGet, liveattestation.HealthPath, nil),
				httptest.NewRequest(http.MethodPost, liveattestation.AttestationPath, nil),
			} {
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				checkResponse(t, w, test.status, liveattestation.HTTPResponse{Code: test.code})
				require.NotContains(t, w.Body.String(), nativeErrorDetail)
			}
		})
	}
}

func TestSignerRejectsInvalidAttestations(t *testing.T) {
	for _, attestation := range []string{"", " \t", "x\r\ny", strings.Repeat("x", liveattestation.MaxAttestationBytes+1)} {
		provider := mockProvider{generate: func(context.Context) (string, error) { return attestation, nil }}
		w := httptest.NewRecorder()
		newSignerHandler(provider, "", 1, time.Second).ServeHTTP(w, httptest.NewRequest(http.MethodPost, liveattestation.AttestationPath, nil))
		checkResponse(t, w, http.StatusInternalServerError, liveattestation.HTTPResponse{Code: liveattestation.CodeProviderError})
	}
}

func TestSignerSharesConcurrencyLimitAndReusesReleasedSlots(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	provider := mockProvider{generate: func(ctx context.Context) (string, error) {
		close(started)
		select {
		case <-release:
			return testAttestation, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}}
	handler := newSignerHandler(provider, "", 1, 5*time.Second)
	completed := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, liveattestation.AttestationPath, nil))
		completed <- w
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not start")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, liveattestation.HealthPath, nil))
	checkResponse(t, w, http.StatusTooManyRequests, liveattestation.HTTPResponse{Code: liveattestation.CodeBusy})
	unblock()
	select {
	case first := <-completed:
		checkResponse(t, first, http.StatusOK, liveattestation.HTTPResponse{Attestation: testAttestation})
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not complete")
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, liveattestation.HealthPath, nil))
	checkResponse(t, w, http.StatusOK, liveattestation.HTTPResponse{Status: "ok", ChatGPTAppReady: true})
}

func TestSignerPropagatesCancellationFromHTTPClient(t *testing.T) {
	started := make(chan struct{})
	providerErr := make(chan error, 1)
	provider := mockProvider{generate: func(ctx context.Context) (string, error) {
		close(started)
		<-ctx.Done()
		providerErr <- ctx.Err()
		return "", ctx.Err()
	}}
	options := serverOptions{listen: "127.0.0.1:0", allowInsecureLoopback: true, timeout: 5 * time.Second, maxConcurrent: 1}
	server, err := newSignerServer(options, provider)
	require.NoError(t, err)
	listener := startTestSigner(t, server)
	client := testSignerClient(t, listener, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1"+liveattestation.AttestationPath, nil)
	require.NoError(t, err)
	clientErr := make(chan error, 1)
	go func() {
		response, err := client.Do(req)
		if response != nil {
			_ = response.Body.Close()
		}
		clientErr <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not start")
	}
	cancel()
	select {
	case err := <-providerErr:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not observe cancellation")
	}
	select {
	case err := <-clientErr:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("client did not observe cancellation")
	}
}

func TestSignerTimesOutProviderAndDiscardsLateAttestation(t *testing.T) {
	provider := mockProvider{generate: func(ctx context.Context) (string, error) {
		<-ctx.Done()
		return testAttestation, nil
	}}
	handler := newSignerHandler(provider, "", 1, 20*time.Millisecond)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, liveattestation.AttestationPath, nil))
	checkResponse(t, w, http.StatusGatewayTimeout, liveattestation.HTTPResponse{Code: liveattestation.CodeTimeout})
}

func checkResponse(t *testing.T, w *httptest.ResponseRecorder, status int, want liveattestation.HTTPResponse) {
	t.Helper()
	require.Equal(t, status, w.Code)
	require.Equal(t, "application/json", w.Header().Get("Content-Type"))
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var response liveattestation.HTTPResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Equal(t, want, response)
}
