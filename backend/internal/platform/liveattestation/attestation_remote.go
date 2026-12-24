package liveattestation

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	HealthPath                  = "/v1/health"
	AttestationPath             = "/v1/attestation"
	DefaultRemoteTimeoutSeconds = 15
	MaxRemoteTimeoutSeconds     = 120
	MaxAttestationBytes         = 16 * 1024

	CodeChatGPTAppMissing   = "chatgpt_app_missing"
	CodeUnsupportedPlatform = "unsupported_platform"
	CodeUnauthorized        = "unauthorized"
	CodeBusy                = "busy"
	CodeTimeout             = "timeout"
	CodeProviderError       = "provider_error"

	// 留出 JSON 字符串转义和响应字段的空间。
	maxRemoteResponseBytes = 128 * 1024
)

// HTTPResponse 是 Sub2API 与签名守护进程共用的响应结构。
type HTTPResponse struct {
	Status          string `json:"status,omitempty"`
	ChatGPTAppReady bool   `json:"chatgpt_app_ready,omitempty"`
	Attestation     string `json:"attestation,omitempty"`
	Code            string `json:"code,omitempty"`
}

type RemoteOptions struct {
	RemoteURL             string
	AuthToken             string
	TLSCAFile             string
	TLSCertFile           string
	TLSKeyFile            string
	TimeoutSeconds        int
	AllowInsecureLoopback bool
}

// Validate 校验远端选项。空 RemoteURL 表示继续使用本地平台 Provider。
func (o RemoteOptions) Validate() error {
	if o.RemoteURL == "" {
		return nil
	}
	_, err := o.endpoint()
	return err
}

func (o RemoteOptions) endpoint() (*url.URL, error) {
	if o.RemoteURL == "" {
		return nil, errors.New("remote_url is required")
	}
	endpoint, err := url.Parse(o.RemoteURL)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.ForceQuery ||
		endpoint.RawQuery != "" || strings.Contains(o.RemoteURL, "#") ||
		(endpoint.Path != "" && endpoint.Path != "/") || endpoint.RawPath != "" {
		return nil, errors.New("remote_url must be an absolute origin without credentials, a path, query or fragment")
	}
	host := endpoint.Hostname()
	address, addressErr := netip.ParseAddr(host)
	invalidBracketedHost := strings.ContainsAny(endpoint.Host, "[]") && (addressErr != nil || !address.Is6())
	unbracketedIPv6 := strings.Contains(host, ":") && !strings.HasPrefix(endpoint.Host, "[")
	if invalidBracketedHost || unbracketedIPv6 {
		return nil, errors.New("remote_url has an invalid host")
	}
	if strings.HasSuffix(endpoint.Host, ":") {
		return nil, errors.New("remote_url has an invalid port")
	}
	if port := endpoint.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, errors.New("remote_url has an invalid port")
		}
	}
	allowLoopbackHTTP := endpoint.Scheme == "http" && o.AllowInsecureLoopback && address.Zone() == "" && address.Unmap().IsLoopback()
	if endpoint.Scheme != "https" && !allowLoopbackHTTP {
		return nil, errors.New("remote_url requires HTTPS unless allow_insecure_loopback is enabled for a loopback IP address")
	}
	if (o.TLSCertFile == "") != (o.TLSKeyFile == "") {
		return nil, errors.New("tls_cert_file and tls_key_file must be configured together")
	}
	if endpoint.Scheme == "http" && (o.TLSCAFile != "" || o.TLSCertFile != "") {
		return nil, errors.New("TLS file options require an HTTPS remote_url")
	}
	if o.TimeoutSeconds < 0 || o.TimeoutSeconds > MaxRemoteTimeoutSeconds {
		return nil, fmt.Errorf("timeout_seconds must be between 1 and %d", MaxRemoteTimeoutSeconds)
	}
	if o.AuthToken != "" && !ValidBearerToken(o.AuthToken) {
		return nil, errors.New("auth_token must use the Bearer token format")
	}
	return endpoint, nil
}

// ValidBearerToken 校验 RFC 6750 的 Bearer token 语法。
func ValidBearerToken(token string) bool {
	token = strings.TrimRight(token, "=")
	return token != "" && strings.IndexFunc(token, func(r rune) bool {
		return !isBearerTokenRune(r)
	}) == -1
}

func isBearerTokenRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
		strings.ContainsRune("-._~+/", r)
}

// ValidAttestation 校验要写入上游请求头的签名长度和字符。
func ValidAttestation(value string) bool {
	return len(value) <= MaxAttestationBytes && strings.TrimSpace(value) != "" &&
		strings.IndexFunc(value, unicode.IsControl) == -1
}

type remoteProvider struct {
	baseURL   url.URL
	authToken string
	client    *http.Client
}

var _ Provider = (*remoteProvider)(nil)

func NewRemoteProvider(options RemoteOptions) (Provider, error) {
	endpoint, err := options.endpoint()
	if err != nil {
		return nil, err
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if options.TLSCAFile != "" {
		pem, err := os.ReadFile(options.TLSCAFile)
		if err != nil {
			return nil, fmt.Errorf("read tls_ca_file: %w", err)
		}
		tlsConfig.RootCAs = x509.NewCertPool()
		if !tlsConfig.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("tls_ca_file contains no valid PEM certificates")
		}
	}
	if options.TLSCertFile != "" {
		pair, err := tls.LoadX509KeyPair(options.TLSCertFile, options.TLSKeyFile)
		if err != nil {
			return nil, fmt.Errorf("load tls_cert_file and tls_key_file: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{pair}
	}
	timeout := options.TimeoutSeconds
	if timeout == 0 {
		timeout = DefaultRemoteTimeoutSeconds
	}
	return &remoteProvider{
		baseURL:   *endpoint,
		authToken: options.AuthToken,
		client: &http.Client{
			Timeout: time.Duration(timeout) * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			// 专用 Transport 不读取代理环境变量，避免经环境代理传输签名凭证。
			Transport: &http.Transport{
				TLSClientConfig:        tlsConfig,
				ForceAttemptHTTP2:      true,
				DisableCompression:     true,
				IdleConnTimeout:        90 * time.Second,
				MaxResponseHeaderBytes: 32 * 1024,
			},
		},
	}, nil
}

func (p *remoteProvider) Check(ctx context.Context) error {
	result, err := p.request(ctx, http.MethodGet, HealthPath)
	if err != nil {
		return err
	}
	if result.Status != "ok" || !result.ChatGPTAppReady {
		return errors.New("remote Live attestation signer is not ready")
	}
	return nil
}

func (p *remoteProvider) Generate(ctx context.Context) (string, error) {
	result, err := p.request(ctx, http.MethodPost, AttestationPath)
	if err != nil {
		return "", err
	}
	if !ValidAttestation(result.Attestation) {
		return "", errors.New("remote Live attestation signer returned an invalid attestation")
	}
	return result.Attestation, nil
}

func (p *remoteProvider) request(ctx context.Context, method, path string) (HTTPResponse, error) {
	endpoint := p.baseURL
	endpoint.Path = path
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), nil)
	if err != nil {
		return HTTPResponse{}, errors.New("cannot create remote Live attestation request")
	}
	req.Header.Set("Accept", "application/json")
	if p.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+p.authToken)
	}
	//nolint:gosec // G704: endpoint is operator-configured and validated in NewRemoteProvider with fixed path and redirects disabled
	resp, err := p.client.Do(req)
	if err != nil {
		return HTTPResponse{}, safeRemoteIOError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return HTTPResponse{}, fmt.Errorf("remote Live attestation signer rejected redirect (HTTP %d)", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteResponseBytes+1))
	if err != nil {
		return HTTPResponse{}, safeRemoteIOError(err)
	}
	if len(body) > maxRemoteResponseBytes {
		return HTTPResponse{}, errors.New("remote Live attestation signer response is too large")
	}
	var result HTTPResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return HTTPResponse{}, fmt.Errorf("remote Live attestation signer returned an invalid JSON response (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK || result.Code != "" {
		return HTTPResponse{}, remoteResponseError(resp.StatusCode, result.Code)
	}
	return result, nil
}

func safeRemoteIOError(err error) error {
	var verificationError *tls.CertificateVerificationError
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("remote Live attestation request: %w", context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("remote Live attestation request: %w", context.DeadlineExceeded)
	case errors.As(err, &verificationError):
		return errors.New("remote Live attestation signer certificate verification failed")
	default:
		return errors.New("remote Live attestation request failed")
	}
}

type remoteCapabilityError struct {
	reason string
	cause  error
}

func (e *remoteCapabilityError) Error() string { return e.reason }
func (e *remoteCapabilityError) Unwrap() error { return e.cause }

func remoteResponseError(status int, code string) error {
	switch code {
	case CodeChatGPTAppMissing:
		return &remoteCapabilityError{"remote Live attestation signer requires the official ChatGPT app", ErrChatGPTAppMissing}
	case CodeUnsupportedPlatform:
		return &remoteCapabilityError{"remote Live attestation signer requires Apple Silicon macOS", ErrUnsupportedPlatform}
	case CodeUnauthorized:
		return errors.New("remote Live attestation signer rejected authentication")
	case CodeBusy:
		return errors.New("remote Live attestation signer is busy")
	case CodeTimeout:
		return fmt.Errorf("remote Live attestation signer: %w", context.DeadlineExceeded)
	case CodeProviderError:
		return errors.New("remote Live attestation signer failed to access the DeviceCheck provider")
	default:
		return fmt.Errorf("remote Live attestation signer returned an unexpected response (HTTP %d)", status)
	}
}
