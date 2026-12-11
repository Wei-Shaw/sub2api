package service

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"

	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

func staticOpenAIImageResolver(ips ...string) openAIImageHostResolver {
	return func(context.Context, string) ([]net.IP, error) {
		out := make([]net.IP, 0, len(ips))
		for _, raw := range ips {
			ip := net.ParseIP(raw)
			if ip == nil {
				return nil, errors.New("test resolver received an invalid ip")
			}
			out = append(out, ip)
		}
		return out, nil
	}
}

func failingOpenAIImageResolver(err error) openAIImageHostResolver {
	return func(context.Context, string) ([]net.IP, error) {
		return nil, err
	}
}

func TestValidateOpenAIImageDownloadURLRejectsBlockedDestinations(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name    string
		rawURL  string
		resolve openAIImageHostResolver
		wantErr error
	}{
		{name: "ipv4 loopback literal", rawURL: "http://127.0.0.1/x.png", wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "ipv4 private literal", rawURL: "http://10.0.0.1/x.png", wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "cloud metadata literal", rawURL: "http://169.254.169.254/latest/meta-data", wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "unspecified literal", rawURL: "http://0.0.0.0/x.png", wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "multicast literal", rawURL: "http://239.255.255.250/x.png", wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "ipv6 loopback literal", rawURL: "http://[::1]/x.png", wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "ipv6 link-local literal", rawURL: "http://[fe80::1]/x.png", wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "ipv6 multicast literal", rawURL: "http://[ff05::1]/x.png", wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "ipv4-mapped loopback literal", rawURL: "http://[::ffff:127.0.0.1]/x.png", wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "localhost name", rawURL: "http://localhost/x.png", wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "metadata hostname", rawURL: "http://metadata.google.internal/x.png", wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "file scheme", rawURL: "file:///etc/passwd", wantErr: errOpenAIImageDownloadURLScheme},
		{name: "gopher scheme", rawURL: "gopher://127.0.0.1:6379/_INFO", wantErr: errOpenAIImageDownloadURLScheme},
		{name: "domain resolving private", rawURL: "http://intranet.example.test/a.png", resolve: staticOpenAIImageResolver("10.1.2.3"), wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "domain resolving to metadata", rawURL: "http://rebind.example.test/a.png", resolve: staticOpenAIImageResolver("169.254.169.254"), wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "mixed public and private", rawURL: "http://mixed.example.test/a.png", resolve: staticOpenAIImageResolver("203.0.113.10", "10.1.2.3"), wantErr: errOpenAIImageDownloadHostBlocked},
		{name: "resolution failure", rawURL: "http://unresolvable.example.test/a.png", resolve: failingOpenAIImageResolver(errors.New("lookup failed")), wantErr: errOpenAIImageDownloadHostUnverified},
		{name: "empty resolution", rawURL: "http://empty.example.test/a.png", resolve: staticOpenAIImageResolver(), wantErr: errOpenAIImageDownloadHostUnverified},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := validateOpenAIImageDownloadURL(ctx, tt.rawURL, tt.resolve)
			require.Error(t, err)
			require.ErrorIs(t, err, tt.wantErr)
			for _, leak := range []string{"10.1.2.3", "169.254", "127.0.0.1", "fe80", "ff05", "239.255", "::1"} {
				require.NotContains(t, err.Error(), leak, "error must not echo the internal destination")
			}
		})
	}
}

func TestValidateOpenAIImageDownloadURLAllowsPublicImageURLs(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name    string
		rawURL  string
		resolve openAIImageHostResolver
	}{
		{name: "public png url", rawURL: "https://files.example.test/image.png?sig=1", resolve: staticOpenAIImageResolver("203.0.113.10")},
		{name: "download endpoint", rawURL: "https://chatgpt.com/backend-api/conversation/abc/attachment/def/download", resolve: staticOpenAIImageResolver("198.51.100.7")},
		{name: "public ipv6", rawURL: "https://images.example.test/a.webp", resolve: staticOpenAIImageResolver("2001:db8::1")},
		{name: "plain http image", rawURL: "http://images.example.test/a.jpg", resolve: staticOpenAIImageResolver("203.0.113.11")},
		{name: "public ip literal", rawURL: "https://203.0.113.12/a.png"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := validateOpenAIImageDownloadURL(ctx, tt.rawURL, tt.resolve)
			require.NoError(t, err)
			require.NotNil(t, parsed)
			require.NotEmpty(t, parsed.Hostname())
		})
	}
}

func TestOpenAIImageDialGuardBlocksPrivateResolution(t *testing.T) {
	dialCalls := 0
	guard := &openAIImageDialGuard{
		resolve: staticOpenAIImageResolver("10.9.8.7"),
		fallback: func(context.Context, string, string) (net.Conn, error) {
			dialCalls++
			return nil, errors.New("unexpected dial")
		},
	}
	conn, err := guard.dialContext(context.Background(), "tcp", "rebind.example.test:443")
	require.Nil(t, conn)
	require.ErrorIs(t, err, errOpenAIImageDownloadDialBlocked)
	require.Zero(t, dialCalls)
	require.NotContains(t, err.Error(), "10.9.8.7")
}

func TestOpenAIImageDialGuardPinsValidatedPublicIP(t *testing.T) {
	dialed := ""
	guard := &openAIImageDialGuard{
		resolve: staticOpenAIImageResolver("203.0.113.7"),
		fallback: func(_ context.Context, _, address string) (net.Conn, error) {
			dialed = address
			client, server := net.Pipe()
			_ = server.Close()
			return client, nil
		},
	}
	conn, err := guard.dialContext(context.Background(), "tcp", "images.example.test:443")
	require.NoError(t, err)
	require.NotNil(t, conn)
	require.NoError(t, conn.Close())
	require.Equal(t, "203.0.113.7:443", dialed)
}

func TestOpenAIImageDialGuardAllowsConfiguredProxyHost(t *testing.T) {
	resolveCalls := 0
	dialed := ""
	guard := &openAIImageDialGuard{
		resolve: func(context.Context, string) ([]net.IP, error) {
			resolveCalls++
			return nil, errors.New("unexpected resolve")
		},
		fallback: func(_ context.Context, _, address string) (net.Conn, error) {
			dialed = address
			client, server := net.Pipe()
			_ = server.Close()
			return client, nil
		},
	}
	guard.allowProxyHost("127.0.0.1")
	conn, err := guard.dialContext(context.Background(), "tcp", "127.0.0.1:7890")
	require.NoError(t, err)
	require.NotNil(t, conn)
	require.NoError(t, conn.Close())
	require.Equal(t, "127.0.0.1:7890", dialed)
	require.Zero(t, resolveCalls)
}

func TestOpenAIImageDialGuardRejectsBlockedLiterals(t *testing.T) {
	for _, address := range []string{
		"127.0.0.1:80",
		"10.1.2.3:80",
		"100.100.100.200:80",
		"169.254.169.254:80",
		"[::1]:443",
		"[fe80::1%eth0]:443",
		"[ff05::1]:443",
		"[::ffff:192.168.0.1]:443",
	} {
		guard := &openAIImageDialGuard{
			resolve: staticOpenAIImageResolver("203.0.113.10"),
			fallback: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("unexpected dial")
			},
		}
		conn, err := guard.dialContext(context.Background(), "tcp", address)
		require.Nil(t, conn, address)
		require.ErrorIs(t, err, errOpenAIImageDownloadDialBlocked, address)
	}
}

func TestNewOpenAIImageDownloadClientValidatesRedirectHops(t *testing.T) {
	guarded := newOpenAIImageDownloadClient(req.C(), staticOpenAIImageResolver("203.0.113.10"))
	require.NotNil(t, guarded)
	httpClient := guarded.GetClient()
	require.NotNil(t, httpClient)
	require.NotNil(t, httpClient.CheckRedirect)

	blocked, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data", nil)
	require.NoError(t, err)
	require.ErrorIs(t, httpClient.CheckRedirect(blocked, nil), errOpenAIImageDownloadHostBlocked)

	followed, err := http.NewRequest(http.MethodGet, "https://files.example.test/a.png", nil)
	require.NoError(t, err)
	require.NoError(t, httpClient.CheckRedirect(followed, nil))
}

func TestNewOpenAIImageDownloadClientRequiresBaseClient(t *testing.T) {
	require.Nil(t, newOpenAIImageDownloadClient(nil, staticOpenAIImageResolver("203.0.113.10")))
}

func TestDownloadOpenAIImageBytesRejectsBlockedDestinations(t *testing.T) {
	for _, rawURL := range []string{
		"http://127.0.0.1/x.png",
		"http://10.0.0.1/x.png",
		"http://169.254.169.254/latest/meta-data",
		"file:///etc/passwd",
		"http://[::1]/x.png",
	} {
		data, err := downloadOpenAIImageBytes(context.Background(), nil, nil, rawURL, 1024)
		require.Nil(t, data, rawURL)
		require.Error(t, err, rawURL)
	}
}

func TestResolveOpenAIImageBytesRejectsPrivateDownloadURL(t *testing.T) {
	data, err := resolveOpenAIImageBytes(context.Background(), nil, nil, "", openAIImagePointerInfo{
		DownloadURL: "http://169.254.169.254/latest/meta-data",
	}, openAIUpstreamErrorBodyReadLimit)
	require.Nil(t, data)
	require.Error(t, err)
}

func TestIsLikelyOpenAIImageDownloadURLStillAcceptsImageURLs(t *testing.T) {
	for _, rawURL := range []string{
		"https://files.example.test/image.png?sig=1",
		"https://chatgpt.com/backend-api/files/file_123/download",
		"data:image/png;base64,QUJD",
	} {
		require.True(t, isLikelyOpenAIImageDownloadURL(rawURL), rawURL)
	}
}
