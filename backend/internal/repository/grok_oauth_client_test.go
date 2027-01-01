//go:build unit

package repository

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

func TestGrokOAuthClientExchangeAndRefreshUseFormFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.NoError(t, r.ParseForm())
		require.Equal(t, "client-id", r.Form.Get("client_id"))

		switch r.Form.Get("grant_type") {
		case "authorization_code":
			require.Equal(t, "auth-code", r.Form.Get("code"))
			require.Equal(t, "http://127.0.0.1:56121/callback", r.Form.Get("redirect_uri"))
			require.Equal(t, "verifier", r.Form.Get("code_verifier"))
			require.Empty(t, r.Form.Get("code_challenge"))
			require.Empty(t, r.Form.Get("code_challenge_method"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "exchange-access",
				"refresh_token": "exchange-refresh",
				"token_type":    "Bearer",
				"expires_in":    3600,
				"scope":         "openid api:access",
			})
		case "refresh_token":
			require.Equal(t, "refresh-token", r.Form.Get("refresh_token"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "refresh-access",
				"refresh_token": "refresh-rotated",
				"token_type":    "Bearer",
				"expires_in":    7200,
			})
		default:
			http.Error(w, "unexpected grant_type", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	// Tests inject a loopback token endpoint; allowlist requires unsafe override.
	t.Setenv(xai.EnvAllowUnsafeURLOverrides, "true")
	t.Setenv(xai.EnvTokenURL, server.URL)

	client := NewGrokOAuthClient()
	exchanged, err := client.ExchangeCode(context.Background(), "auth-code", "verifier", "http://127.0.0.1:56121/callback", "", "client-id")
	require.NoError(t, err)
	require.Equal(t, "exchange-access", exchanged.AccessToken)
	require.Equal(t, "exchange-refresh", exchanged.RefreshToken)
	require.Equal(t, int64(3600), exchanged.ExpiresIn)
	require.Equal(t, "openid api:access", exchanged.Scope)

	refreshed, err := client.RefreshToken(context.Background(), "refresh-token", "", "client-id")
	require.NoError(t, err)
	require.Equal(t, "refresh-access", refreshed.AccessToken)
	require.Equal(t, "refresh-rotated", refreshed.RefreshToken)
	require.Equal(t, int64(7200), refreshed.ExpiresIn)
}

func TestGrokOAuthClientRefreshForbiddenClassifiesOnlyExplicitEntitlement(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantReason string
	}{
		{name: "explicit entitlement", body: `{"error":"access_denied"}`, wantReason: "GROK_OAUTH_ENTITLEMENT_DENIED"},
		{name: "generic forbidden", body: `{"error":"forbidden"}`, wantReason: "GROK_OAUTH_TOKEN_REFRESH_FAILED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			t.Setenv(xai.EnvAllowUnsafeURLOverrides, "true")
			t.Setenv(xai.EnvTokenURL, server.URL)

			client := NewGrokOAuthClient()
			_, err := client.RefreshToken(context.Background(), "refresh-token", "", "client-id")
			require.Error(t, err)
			require.Contains(t, strings.ToUpper(err.Error()), tt.wantReason)
		})
	}
}

func TestGrokOAuthClientStatusErrorRedactsSensitiveResponseBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","access_token":"access-secret","refresh_token":"refresh-secret","code_verifier":"verifier-secret"}`))
	}))
	defer server.Close()
	t.Setenv(xai.EnvAllowUnsafeURLOverrides, "true")
	t.Setenv(xai.EnvTokenURL, server.URL)

	client := NewGrokOAuthClient()
	_, err := client.RefreshToken(context.Background(), "refresh-secret", "", "client-id")
	require.Error(t, err)

	errText := err.Error()
	require.Contains(t, errText, "status 400")
	require.Contains(t, errText, `\"refresh_token\":\"***\"`)
	require.NotContains(t, errText, "access-secret")
	require.NotContains(t, errText, "refresh-secret")
	require.NotContains(t, errText, "verifier-secret")
}

func TestGrokOAuthEntitlementDenialRequiresExplicitEvidence(t *testing.T) {
	t.Parallel()

	require.True(t, grokOAuthHasExplicitEntitlementDenial(`{"error":"access_denied"}`))
	require.True(t, grokOAuthHasExplicitEntitlementDenial(`{"code":"entitlement_denied"}`))
	require.True(t, grokOAuthHasExplicitEntitlementDenial(`{"message":"no active Grok subscription"}`))
	require.False(t, grokOAuthHasExplicitEntitlementDenial(`{"error":"forbidden","message":"request forbidden"}`))
	require.False(t, grokOAuthHasExplicitEntitlementDenial(`<html>403 Forbidden</html>`))
	require.False(t, grokOAuthHasExplicitEntitlementDenial(`{"error":"access_denied","message":"You have run out of credits"}`))
	require.False(t, grokOAuthHasExplicitEntitlementDenial(`{"code":"subscription_required","message":"included free usage exhausted"}`))
}

func TestNewGrokOAuthClient_UnvalidatedTokenURLFallsBackToDefault(t *testing.T) {
	// Without unsafe overrides, a random env TokenURL must not be used (fail-closed).
	t.Setenv(xai.EnvAllowUnsafeURLOverrides, "")
	t.Setenv(xai.EnvTokenURL, "https://evil.example/oauth/token")

	client := NewGrokOAuthClient().(*grokOAuthClient)
	require.Equal(t, xai.DefaultTokenURL, client.tokenURL)
}

func startTLSClientHelloCapture(t *testing.T) (string, <-chan *tls.ClientHelloInfo) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	hellos := make(chan *tls.ClientHelloInfo, 8)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				tlsConn := tls.Server(c, &tls.Config{
					GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
						hellos <- hello
						return nil, errors.New("captured")
					},
				})
				_ = tlsConn.Handshake()
			}(conn)
		}
	}()

	return "https://" + ln.Addr().String(), hellos
}

func captureNextClientHello(t *testing.T, hellos <-chan *tls.ClientHelloInfo) *tls.ClientHelloInfo {
	t.Helper()
	select {
	case h := <-hellos:
		return h
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for TLS ClientHello")
		return nil
	}
}

func TestGrokBrowserClientsUseFirefoxTLSFingerprint(t *testing.T) {
	sharedReqClients = sync.Map{}
	targetURL, hellos := startTLSClientHelloCapture(t)

	refFirefox := req.C().ImpersonateFirefox().SetProxy(nil).SetCookieJar(nil)
	_, _ = refFirefox.GetClient().Get(targetURL)
	wantHello := captureNextClientHello(t, hellos)

	stdlibClient := &http.Client{Transport: &http.Transport{Proxy: nil}}
	_, _ = stdlibClient.Get(targetURL)
	stdlibHello := captureNextClientHello(t, hellos)
	require.NotEqual(t, stdlibHello.CipherSuites, wantHello.CipherSuites)

	socksProxyURL, socksCalls := startTestSOCKS5Proxy(t)
	socks5PlainURL := strings.Replace(socksProxyURL, "socks5h://", "socks5://", 1)

	ssoDirect, ssoUA, err := createGrokSSOHTTPClient("")
	require.NoError(t, err)
	require.Contains(t, ssoUA, "Firefox/")
	_, _ = ssoDirect.Get(targetURL)
	got := captureNextClientHello(t, hellos)
	require.Equal(t, wantHello.CipherSuites, got.CipherSuites)
	require.Equal(t, wantHello.SupportedProtos, got.SupportedProtos)
	require.Equal(t, wantHello.SupportedCurves, got.SupportedCurves)

	pwdDirect, err := createGrokHTTPClient("", true)
	require.NoError(t, err)
	_, _ = pwdDirect.Get(targetURL)
	got = captureNextClientHello(t, hellos)
	require.Equal(t, wantHello.CipherSuites, got.CipherSuites)
	require.Equal(t, wantHello.SupportedProtos, got.SupportedProtos)

	ssoProxied, _, err := createGrokSSOHTTPClient(socks5PlainURL)
	require.NoError(t, err)
	_, _ = ssoProxied.Get(targetURL)
	got = captureNextClientHello(t, hellos)
	require.Equal(t, wantHello.CipherSuites, got.CipherSuites)
	require.Equal(t, int64(1), socksCalls.Load())
}

func TestGrokBrowserClientsRejectInvalidProxyURL(t *testing.T) {
	sharedReqClients = sync.Map{}
	for _, raw := range []string{"://missing-scheme", "http://", "ftp://proxy.local:21"} {
		_, _, err := createGrokSSOHTTPClient(raw)
		require.Error(t, err, "sso proxy %q", raw)
		_, err = createGrokHTTPClient(raw, true)
		require.Error(t, err, "password proxy %q", raw)
	}
}

func TestGrokBrowserClientsIgnoreEnvProxyWhenUnset(t *testing.T) {
	sharedReqClients = sync.Map{}
	var proxyHits atomic.Int64
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxyServer.Close()

	t.Setenv("HTTP_PROXY", proxyServer.URL)
	t.Setenv("HTTPS_PROXY", proxyServer.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	client, _, err := createGrokSSOHTTPClient("")
	require.NoError(t, err)
	resp, err := client.Get(target.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Zero(t, proxyHits.Load())
}

func TestGrokBrowserClientsNoRedirectAndCookieIsolation(t *testing.T) {
	sharedReqClients = sync.Map{}
	var seenCookies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCookies = append(seenCookies, r.Header.Get("Cookie"))
		if r.URL.Path == "/redirect" {
			http.SetCookie(w, &http.Cookie{Name: "sso", Value: "secret-cookie", Path: "/"})
			http.Redirect(w, r, "/done", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client1, _, err := createGrokSSOHTTPClient("")
	require.NoError(t, err)
	resp1, err := client1.Get(server.URL + "/redirect")
	require.NoError(t, err)
	_ = resp1.Body.Close()
	require.Equal(t, http.StatusTemporaryRedirect, resp1.StatusCode)

	client2, _, err := createGrokSSOHTTPClient("")
	require.NoError(t, err)
	resp2, err := client2.Get(server.URL + "/done")
	require.NoError(t, err)
	_ = resp2.Body.Close()
	require.Equal(t, http.StatusOK, resp2.StatusCode)
	require.Equal(t, []string{"", ""}, seenCookies)
}

func TestGrokBrowserClientsApplyDefaultHeadersWithoutOverwriting(t *testing.T) {
	sharedReqClients = sync.Map{}
	var gotHeaders http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, ua, err := createGrokSSOHTTPClient("")
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	req.Header.Set("Accept", "*/*")

	resp, err := client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, "*/*", gotHeaders.Get("Accept"))
	require.Equal(t, ua, gotHeaders.Get("User-Agent"))
	require.NotEmpty(t, gotHeaders.Get("Accept-Language"))
	require.NotEmpty(t, gotHeaders.Get("Sec-Fetch-Mode"))
	require.Empty(t, req.Header.Get("Sec-Fetch-Mode"))
}
