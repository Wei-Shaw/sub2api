package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/platform/liveattestation"
)

const serverReadTimeout = 5 * time.Second

type serverOptions struct {
	listen                string
	tlsCert               string
	tlsKey                string
	tlsClientCA           string
	authToken             string
	allowInsecureLoopback bool
	maxConcurrent         int
	timeout               time.Duration
}

func main() {
	flags := flag.NewFlagSet("live-attestation-signer", flag.ExitOnError)
	opts := serverOptions{authToken: os.Getenv("LIVE_ATTESTATION_SIGNER_TOKEN")}
	flags.StringVar(&opts.listen, "listen", "127.0.0.1:18443", "signer listen address")
	flags.StringVar(&opts.tlsCert, "tls-cert", "", "server TLS certificate chain (PEM)")
	flags.StringVar(&opts.tlsKey, "tls-key", "", "server TLS private key (PEM)")
	flags.StringVar(&opts.tlsClientCA, "tls-client-ca", "", "CA bundle for required client certificates (PEM)")
	flags.BoolVar(&opts.allowInsecureLoopback, "allow-insecure-loopback", false, "allow plain HTTP on a numeric loopback address for testing")
	flags.IntVar(&opts.maxConcurrent, "max-concurrent", 2, "maximum simultaneous provider operations (1–64)")
	flags.DurationVar(&opts.timeout, "timeout", 10*time.Second, "provider operation timeout (up to 60s)")
	_ = flags.Parse(os.Args[1:])
	if flags.NArg() != 0 {
		log.Fatal("live attestation signer accepts flags only")
	}

	provider := liveattestation.NewProvider()
	if runtime.GOOS == "darwin" && runtime.GOARCH != "arm64" {
		provider = unsupportedDarwinProvider{}
	}
	server, err := newSignerServer(opts, provider)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("Live attestation signer listening on %s", listener.Addr())
	if err := serve(ctx, server, listener); err != nil {
		log.Fatal(err)
	}
}

type unsupportedDarwinProvider struct{}

func (unsupportedDarwinProvider) Check(context.Context) error {
	return liveattestation.ErrUnsupportedPlatform
}

func (unsupportedDarwinProvider) Generate(context.Context) (string, error) {
	return "", liveattestation.ErrUnsupportedPlatform
}

func newSignerServer(opts serverOptions, provider liveattestation.Provider) (*http.Server, error) {
	if opts.maxConcurrent < 1 || opts.maxConcurrent > 64 {
		return nil, errors.New("--max-concurrent must be between 1 and 64")
	}
	if opts.timeout <= 0 || opts.timeout > time.Minute {
		return nil, errors.New("--timeout must be greater than zero and at most 60s")
	}
	if opts.authToken != "" && !liveattestation.ValidBearerToken(opts.authToken) {
		return nil, errors.New("LIVE_ATTESTATION_SIGNER_TOKEN has invalid bearer token syntax")
	}
	tlsConfig, err := opts.loadTLS()
	if err != nil {
		return nil, err
	}
	return &http.Server{
		Addr:              opts.listen,
		TLSConfig:         tlsConfig,
		Handler:           newSignerHandler(provider, opts.authToken, opts.maxConcurrent, opts.timeout),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      opts.timeout + 2*serverReadTimeout,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 * 1024,
		// Keep traffic and native provider panic details out of the process log.
		ErrorLog: log.New(io.Discard, "", 0),
	}, nil
}

func (opts serverOptions) loadTLS() (*tls.Config, error) {
	host, _, err := net.SplitHostPort(opts.listen)
	if err != nil {
		return nil, errors.New("--listen must be a host:port address")
	}
	loopback := net.ParseIP(host).IsLoopback()
	if (opts.tlsCert == "") != (opts.tlsKey == "") {
		return nil, errors.New("--tls-cert and --tls-key must be configured together")
	}
	if opts.tlsCert == "" {
		if opts.tlsClientCA != "" {
			return nil, errors.New("--tls-client-ca requires --tls-cert and --tls-key")
		}
		if !opts.allowInsecureLoopback || !loopback {
			return nil, errors.New("TLS is required unless --allow-insecure-loopback is set with a numeric loopback listen address")
		}
		return nil, nil
	}
	certificate, err := tls.LoadX509KeyPair(opts.tlsCert, opts.tlsKey)
	if err != nil {
		return nil, errors.New("cannot load signer TLS certificate and key")
	}
	config := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{certificate},
	}
	if opts.tlsClientCA != "" {
		pem, err := os.ReadFile(opts.tlsClientCA)
		if err != nil {
			return nil, errors.New("cannot read --tls-client-ca")
		}
		config.ClientCAs = x509.NewCertPool()
		if !config.ClientCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("--tls-client-ca contains no valid certificates")
		}
		config.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return config, nil
}

func serve(ctx context.Context, server *http.Server, listener net.Listener) error {
	serveErr := make(chan error, 1)
	go func() {
		if server.TLSConfig != nil {
			serveErr <- server.ServeTLS(listener, "", "")
			return
		}
		serveErr <- server.Serve(listener)
	}()

	var err error
	select {
	case err = <-serveErr:
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), server.WriteTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
			return err
		}
		err = <-serveErr
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
