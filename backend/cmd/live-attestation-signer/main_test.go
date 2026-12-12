package main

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
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/platform/liveattestation"
	"github.com/stretchr/testify/require"
)

func TestSignerRejectsUnsafeServerOptions(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*serverOptions)
		want   string
	}{
		{"TLS omitted", func(o *serverOptions) { o.allowInsecureLoopback = false }, "TLS is required"},
		{"plaintext external", func(o *serverOptions) { o.listen = ":18443" }, "TLS is required"},
		{"plaintext hostname", func(o *serverOptions) { o.listen = "localhost:18443" }, "numeric loopback"},
		{"missing TLS key", func(o *serverOptions) { o.tlsCert = "server.crt" }, "must be configured together"},
		{"missing TLS cert", func(o *serverOptions) { o.tlsKey = "server.key" }, "must be configured together"},
		{"missing TLS for client CA", func(o *serverOptions) { o.tlsClientCA = "client-ca.crt" }, "requires --tls-cert"},
		{"bad tolerance", func(o *serverOptions) { o.timeout = time.Minute + time.Second }, "--timeout"},
		{"no provider slots", func(o *serverOptions) { o.maxConcurrent = 0 }, "--max-concurrent"},
		{"invalid token", func(o *serverOptions) { o.authToken = "invalid token" }, "invalid bearer token syntax"},
		{"missing TLS files", func(o *serverOptions) { o.tlsCert, o.tlsKey = "server.crt", "server.key" }, "cannot load signer TLS"},
	} {
		t.Run(test.name, func(t *testing.T) {
			options := serverOptions{listen: "127.0.0.1:18443", allowInsecureLoopback: true, timeout: time.Second, maxConcurrent: 1}
			test.change(&options)
			_, err := newSignerServer(options, mockProvider{})
			require.ErrorContains(t, err, test.want)
		})
	}
}

func TestSignerRequiresTrustedClientCertificateAndBearerToken(t *testing.T) {
	dir := t.TempDir()
	serverCA, serverCAKey := newTestAuthority(t)
	clientCA, clientCAKey := newTestAuthority(t)
	serverCertificate, serverKey := issueTestCertificate(t, serverCA, serverCAKey, 2, x509.ExtKeyUsageServerAuth)
	clientCertificate, clientKey := issueTestCertificate(t, clientCA, clientCAKey, 3, x509.ExtKeyUsageClientAuth)
	const token = "test-only-token"
	options := serverOptions{
		listen:        "127.0.0.1:18443",
		tlsCert:       writeTestPEM(t, dir, "server.crt", serverCertificate),
		tlsKey:        writeTestPEM(t, dir, "server.key", serverKey),
		tlsClientCA:   writeTestPEM(t, dir, "client-ca.crt", certificatePEM(clientCA.Raw)),
		authToken:     token,
		timeout:       time.Second,
		maxConcurrent: 1,
	}
	server, err := newSignerServer(options, mockProvider{})
	require.NoError(t, err)
	listener := startTestSigner(t, server)

	trustRoots := x509.NewCertPool()
	trustRoots.AddCert(serverCA)
	trustedClient, err := tls.X509KeyPair(clientCertificate, clientKey)
	require.NoError(t, err)
	otherCertificate, otherKey := issueTestCertificate(t, serverCA, serverCAKey, 4, x509.ExtKeyUsageClientAuth)
	untrustedClient, err := tls.X509KeyPair(otherCertificate, otherKey)
	require.NoError(t, err)
	client := testSignerClient(t, listener, &tls.Config{RootCAs: trustRoots, Certificates: []tls.Certificate{trustedClient}})
	for _, test := range []struct {
		name   string
		method string
		path   string
		token  string
		status int
		want   liveattestation.HTTPResponse
	}{
		{"health", "GET", liveattestation.HealthPath, token, 200, liveattestation.HTTPResponse{Status: "ok", ChatGPTAppReady: true}},
		{"sign", "POST", liveattestation.AttestationPath, token, 200, liveattestation.HTTPResponse{Attestation: testAttestation}},
		{"no token", "GET", liveattestation.HealthPath, "", 401, liveattestation.HTTPResponse{Code: liveattestation.CodeUnauthorized}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), test.method, "https://127.0.0.1"+test.path, nil)
			require.NoError(t, err)
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			response, err := client.Do(request)
			require.NoError(t, err)
			defer func() { _ = response.Body.Close() }()
			require.Equal(t, test.status, response.StatusCode)
			var payload liveattestation.HTTPResponse
			require.NoError(t, json.NewDecoder(response.Body).Decode(&payload))
			require.Equal(t, test.want, payload)
		})
	}
	for _, test := range []struct {
		name    string
		cert    *tls.Certificate
		version uint16
	}{
		{"no client certificate", nil, 0},
		{"untrusted client certificate", &untrustedClient, 0},
		{"legacy TLS", &trustedClient, tls.VersionTLS11},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := &tls.Config{RootCAs: trustRoots, MinVersion: test.version, MaxVersion: test.version}
			if test.cert != nil {
				config.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
					return test.cert, nil
				}
			}
			client := testSignerClient(t, listener, config)
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://127.0.0.1"+liveattestation.HealthPath, nil)
			require.NoError(t, err)
			request.Header.Set("Authorization", "Bearer "+token)
			response, err := client.Do(request)
			if response != nil {
				_ = response.Body.Close()
			}
			require.Error(t, err)
		})
	}
	t.Run("TLS without client authentication", func(t *testing.T) {
		options.listen = ":18443"
		options.tlsClientCA = ""
		options.authToken = ""
		server, err := newSignerServer(options, mockProvider{})
		require.NoError(t, err)
		client := testSignerClient(t, startTestSigner(t, server), &tls.Config{RootCAs: trustRoots})
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://127.0.0.1"+liveattestation.HealthPath, nil)
		require.NoError(t, err)
		response, err := client.Do(request)
		require.NoError(t, err)
		defer func() { _ = response.Body.Close() }()
		require.Equal(t, http.StatusOK, response.StatusCode)
	})
}

func TestSignerGracefulShutdownFinishesActiveOperation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	provider := mockProvider{check: func(ctx context.Context) error {
		close(started)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	}}
	options := serverOptions{listen: "127.0.0.1:0", allowInsecureLoopback: true, timeout: 5 * time.Second, maxConcurrent: 1}
	server, err := newSignerServer(options, provider)
	require.NoError(t, err)
	listener := newPipeListener()
	defer func() { _ = listener.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopping := make(chan struct{})
	server.RegisterOnShutdown(func() { close(stopping) })
	serverResult := make(chan error, 1)
	go func() { serverResult <- serve(ctx, server, listener) }()
	requestResult := make(chan error, 1)
	client := testSignerClient(t, listener, nil)
	go func() {
		response, err := client.Get("http://127.0.0.1" + liveattestation.HealthPath)
		if err == nil {
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if err == nil && response.StatusCode != http.StatusOK {
				err = errors.New("unexpected status " + response.Status)
			}
		}
		requestResult <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not start")
	}
	cancel()
	select {
	case <-stopping:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not start graceful shutdown")
	}
	select {
	case err := <-serverResult:
		t.Fatalf("server exited before the operation completed: %v", err)
	default:
	}
	unblock()
	select {
	case err := <-requestResult:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the active request did not complete")
	}
	select {
	case err := <-serverResult:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not shut down")
	}
}

// pipeListener exercises net/http and TLS over real streams without binding a port.
type pipeListener struct {
	connections chan net.Conn
	closed      chan struct{}
	closeOnce   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{connections: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case connection := <-l.connections:
		return connection, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}
}

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	var err error
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case <-l.closed:
		err = net.ErrClosed
	case l.connections <- server:
		return client, nil
	}
	_ = client.Close()
	_ = server.Close()
	return nil, err
}

func startTestSigner(t *testing.T, server *http.Server) *pipeListener {
	t.Helper()
	listener := newPipeListener()
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- serve(ctx, server, listener) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-result:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			_ = server.Close()
			t.Error("test server did not shut down")
		}
	})
	return listener
}

func testSignerClient(t *testing.T, listener *pipeListener, config *tls.Config) *http.Client {
	t.Helper()
	transport := &http.Transport{
		DialContext:         listener.dial,
		TLSClientConfig:     config,
		TLSHandshakeTimeout: 3 * time.Second,
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}
}

func newTestAuthority(t *testing.T) (*x509.Certificate, ed25519.PrivateKey) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	require.NoError(t, err)
	certificate, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return certificate, privateKey
}

func issueTestCertificate(t *testing.T, ca *x509.Certificate, caKey ed25519.PrivateKey, serial int64, usage x509.ExtKeyUsage) ([]byte, []byte) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		NotBefore:    ca.NotBefore,
		NotAfter:     ca.NotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{usage},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, publicKey, caKey)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	require.NoError(t, err)
	return certificatePEM(der), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

func certificatePEM(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func writeTestPEM(t *testing.T, dir, name string, contents []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, contents, 0600))
	return path
}
