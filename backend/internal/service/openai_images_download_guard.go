package service

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/imroc/req/v3"
)

// Image download URLs are untrusted input: they come from the client request
// body (walkOpenAIImageInlineAssets) or from an upstream response
// (fetchOpenAIImageDownloadURL). The gateway must never connect to loopback,
// private, link-local, cloud-metadata, unspecified, or multicast destinations,
// otherwise an attacker can probe the internal network or read cloud
// credentials through the metadata service.
//
// The guard below validates the URL before the request and then re-validates
// every direct connection after DNS resolution, so a DNS-rebinding answer
// cannot redirect the dial to an internal address. Error values are generic on
// purpose: they never echo resolved IPs, so the client cannot use error text to
// map the internal network.

const openAIImageDownloadResolveTimeout = 5 * time.Second

var (
	errOpenAIImageDownloadURLInvalid     = errors.New("image download url is invalid")
	errOpenAIImageDownloadURLScheme      = errors.New("image download url scheme is not allowed")
	errOpenAIImageDownloadHostBlocked    = errors.New("image download host is not allowed")
	errOpenAIImageDownloadHostUnverified = errors.New("image download host could not be verified")
	errOpenAIImageDownloadDialBlocked    = errors.New("image download address is not allowed")
	errOpenAIImageDownloadClientMissing  = errors.New("image download client is not configured")
)

// openAIImageHostResolver resolves a hostname for SSRF checks. It is a
// parameter instead of a package variable so tests can inject deterministic
// answers without touching global state or the network.
type openAIImageHostResolver func(ctx context.Context, host string) ([]net.IP, error)

// defaultOpenAIImageHostResolver resolves hostnames with the system resolver.
func defaultOpenAIImageHostResolver(ctx context.Context, host string) ([]net.IP, error) {
	resolveCtx, cancel := context.WithTimeout(ctx, openAIImageDownloadResolveTimeout)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(resolveCtx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		ips = append(ips, addr.IP)
	}
	return ips, nil
}

// validateOpenAIImageDownloadURL rejects image download URLs that are not
// plain HTTP(S) or that point at a non-public destination. IP literals are
// checked directly; hostnames are resolved and every resolved address must be
// public. Resolution failures fail closed.
func validateOpenAIImageDownloadURL(ctx context.Context, rawURL string, resolve openAIImageHostResolver) (*url.URL, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errOpenAIImageDownloadURLInvalid
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, errOpenAIImageDownloadURLInvalid
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	default:
		return nil, errOpenAIImageDownloadURLScheme
	}
	if parsed.Host == "" {
		return nil, errOpenAIImageDownloadURLInvalid
	}
	host := parsed.Hostname()
	if host == "" {
		return nil, errOpenAIImageDownloadURLInvalid
	}
	// Reuses the image-storage guard: localhost/metadata hostnames plus
	// loopback, RFC1918, link-local, ULA, CGNAT and unspecified literals.
	if isBlockedImageDownloadHost(host) {
		return nil, errOpenAIImageDownloadHostBlocked
	}
	if ip := net.ParseIP(stripIPv6Zone(host)); ip != nil {
		if isBlockedOpenAIImageDownloadIP(ip) {
			return nil, errOpenAIImageDownloadHostBlocked
		}
		return parsed, nil
	}
	if resolve == nil {
		resolve = defaultOpenAIImageHostResolver
	}
	ips, err := resolve(ctx, host)
	if err != nil || len(ips) == 0 {
		return nil, errOpenAIImageDownloadHostUnverified
	}
	for _, ip := range ips {
		if isBlockedOpenAIImageDownloadIP(ip) {
			return nil, errOpenAIImageDownloadHostBlocked
		}
	}
	return parsed, nil
}

// isBlockedOpenAIImageDownloadIP reports whether ip is an unsuitable outbound
// destination. isPrivateIP covers loopback/RFC1918/link-local/ULA/CGNAT/
// unspecified; IsMulticast adds globally scoped multicast addresses.
func isBlockedOpenAIImageDownloadIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsMulticast() || isPrivateIP(ip)
}

// newOpenAIImageDownloadClient clones base and installs the SSRF guard on the
// clone. The caller's client is left untouched because it is shared by other
// upstream requests.
//
// Direct connections are checked at dial time against a fresh DNS resolution
// and the validated IP is dialed explicitly, which defeats DNS rebinding.
// Requests that use a configured proxy dial the proxy instead; the proxy host is
// remembered from the proxy function and is allowed, while the target URL is
// still validated before the request and on every redirect hop.
func newOpenAIImageDownloadClient(base *req.Client, resolve openAIImageHostResolver) *req.Client {
	if base == nil {
		return nil
	}
	if resolve == nil {
		resolve = defaultOpenAIImageHostResolver
	}
	guarded := base.Clone()
	fallback := guarded.DialContext
	if fallback == nil {
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		fallback = dialer.DialContext
	}
	guard := &openAIImageDialGuard{resolve: resolve, fallback: fallback}
	if proxy := guarded.Proxy; proxy != nil {
		guarded.SetProxy(func(request *http.Request) (*url.URL, error) {
			proxyURL, err := proxy(request)
			if err != nil {
				return nil, err
			}
			if proxyURL != nil {
				guard.allowProxyHost(proxyURL.Hostname())
			}
			return proxyURL, nil
		})
	}
	guarded.SetDial(guard.dialContext)

	// Redirect hops are new destinations too: validate each one before it is
	// followed (the dial guard covers the direct case, this also covers proxies
	// where the target host is resolved on the proxy side).
	if httpClient := guarded.GetClient(); httpClient != nil {
		checkRedirect := httpClient.CheckRedirect
		httpClient.CheckRedirect = func(request *http.Request, via []*http.Request) error {
			if request == nil || request.URL == nil {
				return errOpenAIImageDownloadURLInvalid
			}
			if _, err := validateOpenAIImageDownloadURL(request.Context(), request.URL.String(), resolve); err != nil {
				return err
			}
			if checkRedirect != nil {
				return checkRedirect(request, via)
			}
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		}
	}
	return guarded
}

// openAIImageDialGuard validates the real dial target. Proxy endpoints are
// recorded when the transport asks for the proxy for a request and are allowed
// through; every other address must resolve to public IPs.
type openAIImageDialGuard struct {
	resolve  openAIImageHostResolver
	fallback func(ctx context.Context, network, address string) (net.Conn, error)
	// proxyHosts holds hosts the transport dials for proxy connections. It is a
	// sync.Map because proxy/dial calls can run concurrently.
	proxyHosts sync.Map
}

func (g *openAIImageDialGuard) allowProxyHost(host string) {
	if normalized := normalizeOpenAIImageDialHost(host); normalized != "" {
		g.proxyHosts.Store(normalized, struct{}{})
	}
}

func (g *openAIImageDialGuard) isProxyHost(host string) bool {
	_, ok := g.proxyHosts.Load(normalizeOpenAIImageDialHost(host))
	return ok
}

func (g *openAIImageDialGuard) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || strings.TrimSpace(port) == "" {
		return nil, errOpenAIImageDownloadDialBlocked
	}
	host = stripIPv6Zone(host)
	if g.isProxyHost(host) {
		return g.fallback(ctx, network, address)
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedOpenAIImageDownloadIP(ip) {
			return nil, errOpenAIImageDownloadDialBlocked
		}
		return g.fallback(ctx, network, address)
	}
	if g.resolve == nil {
		return nil, errOpenAIImageDownloadDialBlocked
	}
	ips, err := g.resolve(ctx, host)
	if err != nil || len(ips) == 0 {
		return nil, errOpenAIImageDownloadDialBlocked
	}
	var lastErr error
	for _, ip := range ips {
		if isBlockedOpenAIImageDownloadIP(ip) {
			lastErr = errOpenAIImageDownloadDialBlocked
			continue
		}
		// Dial the validated IP instead of the hostname: a second resolution
		// could return a different (internal) address.
		conn, err := g.fallback(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errOpenAIImageDownloadDialBlocked
	}
	return nil, lastErr
}

func normalizeOpenAIImageDialHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(stripIPv6Zone(host))), ".")
}
