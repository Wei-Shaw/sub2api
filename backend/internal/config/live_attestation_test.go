//go:build unit

package config

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/platform/liveattestation"
	"github.com/stretchr/testify/require"
)

func TestLoadLiveAttestationFromEnvironment(t *testing.T) {
	resetViperWithJWTSecret(t)
	t.Setenv("GATEWAY_LIVE_ATTESTATION_REMOTE_URL", "http://127.0.0.1:18443")
	t.Setenv("GATEWAY_LIVE_ATTESTATION_AUTH_TOKEN", "offline-fixture")
	t.Setenv("GATEWAY_LIVE_ATTESTATION_TIMEOUT_SECONDS", "31")
	t.Setenv("GATEWAY_LIVE_ATTESTATION_ALLOW_INSECURE_LOOPBACK", "true")

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, GatewayLiveAttestationConfig{
		RemoteURL:             "http://127.0.0.1:18443",
		AuthToken:             "offline-fixture",
		TimeoutSeconds:        31,
		AllowInsecureLoopback: true,
	}, cfg.Gateway.LiveAttestation)
	require.NotNil(t, cfg.remoteLiveAttestation)
	require.Same(t, cfg.remoteLiveAttestation, cfg.LiveAttestationProvider())
}

func TestLoadLiveAttestationRejectsInvalidRemoteConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		url  string
		env  map[string]string
	}{
		{name: "unsupported scheme", url: "ftp://signer.example.test"},
		{name: "whitespace URL", url: "   "},
		{name: "plaintext without opt-in", url: "http://127.0.0.1:18443"},
		{name: "plaintext on public address", url: "http://signer.example.test", env: map[string]string{"ALLOW_INSECURE_LOOPBACK": "true"}},
		{name: "certificate without key", env: map[string]string{"TLS_CERT_FILE": "client.pem"}},
		{name: "key without certificate", env: map[string]string{"TLS_KEY_FILE": "client.key"}},
		{name: "missing CA file", env: map[string]string{"TLS_CA_FILE": filepath.Join(t.TempDir(), "missing.pem")}},
		{name: "zero timeout", env: map[string]string{"TIMEOUT_SECONDS": "0"}},
		{name: "excessive timeout", env: map[string]string{"TIMEOUT_SECONDS": "121"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetViperWithJWTSecret(t)
			remoteURL := tc.url
			if remoteURL == "" {
				remoteURL = "https://signer.example.test"
			}
			t.Setenv("GATEWAY_LIVE_ATTESTATION_REMOTE_URL", remoteURL)
			for key, value := range tc.env {
				t.Setenv("GATEWAY_LIVE_ATTESTATION_"+key, value)
			}
			cfg, err := Load()
			require.ErrorContains(t, err, "gateway.live_attestation")
			require.Nil(t, cfg)
		})
	}
}

func TestLoadLiveAttestationDoesNotExposeMalformedToken(t *testing.T) {
	resetViperWithJWTSecret(t)
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`gateway:
  live_attestation:
    remote_url: https://signer.example.test
    auth_token: [offline-secret-fixture]
`), 0o600))
	t.Setenv("CONFIG_FILE", path)
	_, err := Load()
	require.ErrorContains(t, err, "gateway.live_attestation.auth_token")
	require.NotContains(t, err.Error(), "offline-secret-fixture")
}

func TestLoadLiveAttestationRejectsWeaklyTypedYAML(t *testing.T) {
	for _, tc := range []struct{ field, value string }{
		{"timeout_seconds", "120.5"},
		{"timeout_seconds", "true"},
		{"allow_insecure_loopback", "1"},
	} {
		t.Run(tc.field+"="+tc.value, func(t *testing.T) {
			resetViperWithJWTSecret(t)
			path := filepath.Join(t.TempDir(), "config.yaml")
			body := "gateway:\n  live_attestation:\n    remote_url: http://127.0.0.1:18443\n    " + tc.field + ": " + tc.value + "\n"
			require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
			t.Setenv("CONFIG_FILE", path)
			_, err := Load()
			require.ErrorContains(t, err, "gateway.live_attestation."+tc.field)
		})
	}
}

func TestLoadLiveAttestationDefaultsToPlatformProvider(t *testing.T) {
	resetViperWithJWTSecret(t)
	t.Setenv("GATEWAY_LIVE_ATTESTATION_REMOTE_URL", "")
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, 15, cfg.Gateway.LiveAttestation.TimeoutSeconds)
	provider := cfg.LiveAttestationProvider()
	require.IsType(t, liveattestation.NewProvider(), provider)
	if runtime.GOOS != "darwin" {
		require.ErrorIs(t, provider.Check(context.Background()), liveattestation.ErrUnsupportedPlatform)
	}
}
