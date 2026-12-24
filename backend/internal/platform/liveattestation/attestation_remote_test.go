package liveattestation

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRemoteProviderOptions(t *testing.T) {
	tests := []struct {
		name    string
		options RemoteOptions
		want    string
	}{
		{name: "disabled", options: RemoteOptions{TLSCertFile: "unused"}},
		{name: "HTTPS", options: RemoteOptions{RemoteURL: "https://signer.example:18443/", TimeoutSeconds: MaxRemoteTimeoutSeconds}},
		{name: "IPv4 test loopback", options: RemoteOptions{RemoteURL: "http://127.0.0.2:18443", AllowInsecureLoopback: true}},
		{name: "IPv6 test loopback", options: RemoteOptions{RemoteURL: "http://[::1]:18443", AllowInsecureLoopback: true}},
		{name: "whitespace", options: RemoteOptions{RemoteURL: " "}, want: "remote_url"},
		{name: "loopback requires opt in", options: RemoteOptions{RemoteURL: "http://127.0.0.1"}, want: "HTTPS"},
		{name: "private IP is not loopback", options: RemoteOptions{RemoteURL: "http://192.168.1.1", AllowInsecureLoopback: true}, want: "HTTPS"},
		{name: "hostname is not a literal IP", options: RemoteOptions{RemoteURL: "http://localhost", AllowInsecureLoopback: true}, want: "HTTPS"},
		{name: "wrong scheme", options: RemoteOptions{RemoteURL: "ftp://signer.example"}, want: "HTTPS"},
		{name: "URL credentials", options: RemoteOptions{RemoteURL: "https://user:secret@signer.example"}, want: "credentials"},
		{name: "URL path", options: RemoteOptions{RemoteURL: "https://signer.example/proxy"}, want: "path"},
		{name: "URL query", options: RemoteOptions{RemoteURL: "https://signer.example?"}, want: "query"},
		{name: "URL fragment", options: RemoteOptions{RemoteURL: "https://signer.example#"}, want: "fragment"},
		{name: "missing port", options: RemoteOptions{RemoteURL: "https://signer.example:"}, want: "port"},
		{name: "unusable port", options: RemoteOptions{RemoteURL: "https://signer.example:65536"}, want: "port"},
		{name: "invalid IPv6 host", options: RemoteOptions{RemoteURL: "https://[signer.example]"}, want: "remote_url"},
		{name: "only cert", options: RemoteOptions{RemoteURL: "https://signer.example", TLSCertFile: "cert.pem"}, want: "configured together"},
		{name: "only key", options: RemoteOptions{RemoteURL: "https://signer.example", TLSKeyFile: "key.pem"}, want: "configured together"},
		{name: "TLS options with HTTP", options: RemoteOptions{RemoteURL: "http://127.0.0.1", AllowInsecureLoopback: true, TLSCAFile: "ca.pem"}, want: "TLS file options"},
		{name: "negative timeout", options: RemoteOptions{RemoteURL: "https://signer.example", TimeoutSeconds: -1}, want: "timeout_seconds"},
		{name: "excessive timeout", options: RemoteOptions{RemoteURL: "https://signer.example", TimeoutSeconds: MaxRemoteTimeoutSeconds + 1}, want: "timeout_seconds"},
		{name: "invalid Bearer token", options: RemoteOptions{RemoteURL: "https://signer.example", AuthToken: "secret\r\n"}, want: "auth_token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.options.Validate()
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("Validate() error = %v, want %q and no credentials", err, tt.want)
			}
		})
	}
}

func TestRemoteProviderProtocol(t *testing.T) {
	const attestation = `{"v":1,"s":0,"t":"fixture"}`
	server := startRemoteTestServer(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("Accept") != "application/json" {
			t.Error("signer request is missing expected headers")
		}
		if r.ContentLength != 0 || r.URL.RawQuery != "" {
			t.Error("signer request has an unexpected body or query")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/health":
			_ = json.NewEncoder(w).Encode(HTTPResponse{Status: "ok", ChatGPTAppReady: true})
		case "POST /v1/attestation":
			_ = json.NewEncoder(w).Encode(HTTPResponse{Attestation: attestation})
		default:
			t.Errorf("unexpected signer request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	provider := mustNewRemoteProvider(t, server, RemoteOptions{RemoteURL: server.url + "/", AuthToken: "fixture-token", AllowInsecureLoopback: true})
	if err := provider.Check(t.Context()); err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if got, err := provider.Generate(t.Context()); err != nil || got != attestation {
		t.Fatalf("Generate() = %q, %v", got, err)
	}
}

func TestRemoteProviderErrors(t *testing.T) {
	const sensitive = "fixture-sensitive-response"
	tests := []struct {
		name   string
		status int
		body   string
		match  string
		cause  error
	}{
		{"missing app", 503, `{"code":"chatgpt_app_missing","message":"` + sensitive + `"}`, "requires the official ChatGPT app", ErrChatGPTAppMissing},
		{"unsupported", 503, `{"code":"unsupported_platform"}`, "requires Apple Silicon macOS", ErrUnsupportedPlatform},
		{"authentication failure", 401, `{"code":"unauthorized"}`, "rejected authentication", nil},
		{"capacity", 429, `{"code":"busy"}`, "signer is busy", nil},
		{"signing deadline", 504, `{"code":"timeout"}`, "deadline exceeded", context.DeadlineExceeded},
		{"provider failure", 500, `{"code":"provider_error"}`, "failed to access the DeviceCheck provider", nil},
		{"unknown error code", 502, `{"code":"` + sensitive + `"}`, "HTTP 502", nil},
		{"multiple JSON messages", 200, `{"attestation":"` + sensitive + `"} {}`, "invalid JSON", nil},
		{"oversized body", 200, strings.Repeat(sensitive, maxRemoteResponseBytes/len(sensitive)+1), "response is too large", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := startRemoteTestServer(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			provider := mustNewRemoteProvider(t, server, RemoteOptions{RemoteURL: server.url, AllowInsecureLoopback: true})
			for _, err := range []error{provider.Check(t.Context()), generateRemoteError(t, provider)} {
				if err == nil || !strings.Contains(err.Error(), tt.match) || strings.Contains(err.Error(), sensitive) {
					t.Fatalf("request error = %v, want %q and no response content", err, tt.match)
				}
				if tt.cause != nil && !errors.Is(err, tt.cause) {
					t.Fatalf("request error = %v, want %v in error chain", err, tt.cause)
				}
			}
		})
	}
}

func TestRemoteProviderValidatesSuccessFields(t *testing.T) {
	server := startRemoteTestServer(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == HealthPath {
			_, _ = io.WriteString(w, `{"status":"ok","chatgpt_app_ready":false}`)
			return
		}
		_, _ = io.WriteString(w, `{"attestation":"unsafe\r\nvalue"}`)
	}))
	provider := mustNewRemoteProvider(t, server, RemoteOptions{RemoteURL: server.url, AllowInsecureLoopback: true})
	if err := provider.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("Check() error = %v, want not ready", err)
	}
	if err := generateRemoteError(t, provider); err == nil || !strings.Contains(err.Error(), "invalid attestation") {
		t.Fatalf("Generate() error = %v, want invalid attestation", err)
	}
}

func TestRemoteProviderDisallowsRedirects(t *testing.T) {
	var redirected atomic.Bool
	server := startRemoteTestServer(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture-credential" {
			redirected.Store(true)
			return
		}
		http.Redirect(w, r, "/fixture-credential", http.StatusTemporaryRedirect)
	}))
	provider := mustNewRemoteProvider(t, server, RemoteOptions{RemoteURL: server.url, AuthToken: "fixture-token", AllowInsecureLoopback: true})
	for _, err := range []error{provider.Check(t.Context()), generateRemoteError(t, provider)} {
		if err == nil || !strings.Contains(err.Error(), "redirect") || strings.Contains(err.Error(), "fixture-credential") {
			t.Fatalf("request error = %v, want sanitized redirect error", err)
		}
	}
	if redirected.Load() {
		t.Fatal("client followed a redirect")
	}
}

func TestRemoteProviderCancellationAndTimeout(t *testing.T) {
	for _, want := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(want.Error(), func(t *testing.T) {
			started := make(chan struct{})
			ended := make(chan struct{})
			server := startRemoteTestServer(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"attestation":`)
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				close(started)
				<-r.Context().Done()
				close(ended)
			}))
			provider := mustNewRemoteProvider(t, server, RemoteOptions{RemoteURL: server.url, TimeoutSeconds: 1, AllowInsecureLoopback: true})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			completed := make(chan error, 1)
			go func() {
				_, err := provider.Generate(ctx)
				completed <- err
			}()
			waitRemoteTest(t, started)
			if want == context.Canceled {
				cancel()
			}
			select {
			case err := <-completed:
				if !errors.Is(err, want) {
					t.Fatalf("Generate() error = %v, want %v", err, want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("remote client did not return")
			}
			waitRemoteTest(t, ended)
		})
	}
}

func TestRemoteProviderMutualTLS(t *testing.T) {
	temp := t.TempDir()
	clientCertificate, clientKey, clientCAs := testRemoteCertificate(t, temp, "client", x509.ExtKeyUsageClientAuth)
	serverCA, serverKey, _ := testRemoteCertificate(t, temp, "signer.test", x509.ExtKeyUsageServerAuth)
	serverPair, err := tls.LoadX509KeyPair(serverCA, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // G402: test explicitly pins TLS 1.2 so mTLS client-cert rejection fails during handshake
	server := startRemoteTestServer(t, &tls.Config{
		Certificates: []tls.Certificate{serverPair},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    clientCAs,
		MinVersion:   tls.VersionTLS12,
		MaxVersion:   tls.VersionTLS12,
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.VerifiedChains) != 1 {
			t.Error("client did not present a verified certificate")
		}
		_ = json.NewEncoder(w).Encode(HTTPResponse{Status: "ok", ChatGPTAppReady: true})
	}))
	options := RemoteOptions{RemoteURL: server.url, TLSCAFile: serverCA, TLSCertFile: clientCertificate, TLSKeyFile: clientKey}
	if err := mustNewRemoteProvider(t, server, options).Check(t.Context()); err != nil {
		t.Fatalf("Check() with both TLS peers authenticated: %v", err)
	}
	options.TLSCertFile, options.TLSKeyFile = "", ""
	if err := mustNewRemoteProvider(t, server, options).Check(t.Context()); err == nil {
		t.Fatal("Check() accepted a connection without a client certificate")
	}
	options.TLSCAFile = ""
	if err := mustNewRemoteProvider(t, server, options).Check(t.Context()); err == nil || !strings.Contains(err.Error(), "certificate verification failed") {
		t.Fatalf("Check() without custom CA = %v, want certificate verification failure", err)
	}
	options.TLSCAFile = clientKey
	if _, err := NewRemoteProvider(options); err == nil || !strings.Contains(err.Error(), "tls_ca_file") {
		t.Fatalf("NewRemoteProvider() with invalid CA = %v, want tls_ca_file error", err)
	}
}

// The in-memory listener exercises net/http and TLS without binding a port.
type remoteTestServer struct {
	url         string
	connections chan net.Conn
	closed      chan struct{}
	closeOnce   sync.Once
}

func startRemoteTestServer(t *testing.T, tlsConfig *tls.Config, handler http.Handler) *remoteTestServer {
	t.Helper()
	listener := &remoteTestServer{
		url:         "http://127.0.0.1:18443",
		connections: make(chan net.Conn),
		closed:      make(chan struct{}),
	}
	server := &http.Server{Handler: handler, TLSConfig: tlsConfig, ErrorLog: log.New(io.Discard, "", 0)}
	if tlsConfig != nil {
		listener.url = "https://signer.test:18443"
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var err error
		if tlsConfig != nil {
			err = server.ServeTLS(listener, "", "")
		} else {
			err = server.Serve(listener)
		}
		if !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			t.Errorf("mock signer server failed: %v", err)
		}
	}()
	t.Cleanup(func() {
		_ = server.Close()
		_ = listener.Close()
		<-done
	})
	return listener
}

func (s *remoteTestServer) Accept() (net.Conn, error) {
	select {
	case conn := <-s.connections:
		return conn, nil
	case <-s.closed:
		return nil, net.ErrClosed
	}
}

func (s *remoteTestServer) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })
	return nil
}

func (s *remoteTestServer) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 18443}
}

func (s *remoteTestServer) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	var err error
	select {
	case s.connections <- server:
		return client, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-s.closed:
		err = net.ErrClosed
	}
	_ = client.Close()
	_ = server.Close()
	return nil, err
}

func mustNewRemoteProvider(t *testing.T, server *remoteTestServer, options RemoteOptions) Provider {
	t.Helper()
	provider, err := NewRemoteProvider(options)
	if err != nil {
		t.Fatalf("NewRemoteProvider() error = %v", err)
	}
	rp, ok := provider.(*remoteProvider)
	if !ok {
		t.Fatalf("unexpected provider type %T", provider)
	}
	transport, ok := rp.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport type %T", rp.client.Transport)
	}
	transport.DialContext = server.dial
	t.Cleanup(rp.client.CloseIdleConnections)
	return provider
}

func generateRemoteError(t *testing.T, provider Provider) error {
	t.Helper()
	value, err := provider.Generate(t.Context())
	if value != "" {
		t.Error("Generate() unexpectedly returned an attestation")
	}
	return err
}

func waitRemoteTest(t *testing.T, event <-chan struct{}) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(5 * time.Second):
		t.Fatal("signer did not receive the expected event")
	}
}

func testRemoteCertificate(t *testing.T, dir, name string, usage x509.ExtKeyUsage) (string, string, *x509.CertPool) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{usage},
		DNSNames:              []string{name},
	}
	der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return writeRemoteTestPEM(t, dir, name+".pem", "CERTIFICATE", der), writeRemoteTestPEM(t, dir, name+"-key.pem", "PRIVATE KEY", key), pool
}

func writeRemoteTestPEM(t *testing.T, dir, name, blockType string, der []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
