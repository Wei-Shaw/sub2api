//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type frontendURLSettingRepoStub struct {
	SettingRepository
	values map[string]string
}

func (s *frontendURLSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	val, ok := s.values[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return val, nil
}

func TestResolveFrontendBaseURL(t *testing.T) {
	defaultURL := "https://main.example.com/"
	allowed := []string{
		"https://mirror.example.com/",
		"http://local.example.com:80",
		"https://port.example.com:8443/",
		"https://subpath.example.com/portal/",
		"https://[::1]:443/v6/",
		"https://[::1]:8443",
		"https://explicit-https.example.com:443",
	}

	tests := []struct {
		name       string
		origin     string
		defaultURL string
		allowed    []string
		want       string
	}{
		{
			name:       "exact allowlist match",
			origin:     "https://mirror.example.com",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://mirror.example.com",
		},
		{
			name:       "case insensitive origin returns configured item not raw origin",
			origin:     "HTTPS://MIRROR.EXAMPLE.COM",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://mirror.example.com",
		},
		{
			name:       "https default port 443 normalized on origin",
			origin:     "https://mirror.example.com:443",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://mirror.example.com",
		},
		{
			name:       "https default port 443 normalized on allowlist entry",
			origin:     "https://explicit-https.example.com",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://explicit-https.example.com:443",
		},
		{
			name:       "http default port 80 normalized",
			origin:     "http://local.example.com",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "http://local.example.com:80",
		},
		{
			name:       "non-default port match",
			origin:     "https://port.example.com:8443",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://port.example.com:8443",
		},
		{
			name:       "subpath allowlist entry matched by origin",
			origin:     "https://subpath.example.com",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://subpath.example.com/portal",
		},
		{
			name:       "ipv6 default port normalized",
			origin:     "https://[::1]",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://[::1]:443/v6",
		},
		{
			name:       "ipv6 non-default port match",
			origin:     "https://[::1]:8443",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://[::1]:8443",
		},
		{
			name:       "non-allowlisted origin falls back",
			origin:     "https://evil.example.com",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "suffix spoofing rejected",
			origin:     "https://evil-mirror.example.com",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "subdomain spoofing rejected",
			origin:     "https://sub.mirror.example.com",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "prefix spoofing rejected",
			origin:     "https://mirror.example.com.evil.com",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "scheme mismatch rejected",
			origin:     "http://mirror.example.com",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "port mismatch rejected",
			origin:     "https://mirror.example.com:8443",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "https with port 80 is not default port",
			origin:     "https://mirror.example.com:80",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "missing origin falls back",
			origin:     "",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "null origin falls back",
			origin:     "null",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "malformed origin falls back",
			origin:     "not-a-url",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "origin with slash path rejected",
			origin:     "https://mirror.example.com/",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "origin with non-empty path rejected",
			origin:     "https://mirror.example.com/path",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "origin with userinfo rejected",
			origin:     "https://user:pass@mirror.example.com",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "origin with query rejected",
			origin:     "https://mirror.example.com?a=1",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "origin with fragment rejected",
			origin:     "https://mirror.example.com#frag",
			defaultURL: defaultURL,
			allowed:    allowed,
			want:       "https://main.example.com",
		},
		{
			name:       "empty allowlist falls back",
			origin:     "https://mirror.example.com",
			defaultURL: defaultURL,
			allowed:    nil,
			want:       "https://main.example.com",
		},
		{
			name:       "invalid allowlist entry ignored safely",
			origin:     "https://bad.example.com",
			defaultURL: defaultURL,
			allowed:    []string{"https://user:pass@bad.example.com", "https://bad.example.com?q=1"},
			want:       "https://main.example.com",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveFrontendBaseURL(tc.origin, tc.defaultURL, tc.allowed)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestSettingService_FrontendURLAllowlistAndResolution(t *testing.T) {
	ctx := context.Background()

	t.Run("falls back to config when DB key is unset", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Server.FrontendURL = "https://main.example.com"
		cfg.Server.FrontendURLAllowlist = []string{"https://cfg-mirror.example.com/"}
		repo := &frontendURLSettingRepoStub{values: map[string]string{}}
		svc := NewSettingService(repo, cfg)

		require.Equal(t, []string{"https://cfg-mirror.example.com"}, svc.GetFrontendURLAllowlist(ctx))
		require.Equal(t, "https://cfg-mirror.example.com", svc.ResolvePasswordResetFrontendURL(ctx, "https://cfg-mirror.example.com"))
		require.Equal(t, "https://main.example.com", svc.ResolvePasswordResetFrontendURL(ctx, "https://other.example.com"))

		parsed := svc.parseSettings(map[string]string{})
		require.Equal(t, []string{"https://cfg-mirror.example.com"}, parsed.FrontendURLAllowlist)
	})

	t.Run("DB value overrides config fallback including explicit empty array", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Server.FrontendURL = "https://main.example.com"
		cfg.Server.FrontendURLAllowlist = []string{"https://cfg-mirror.example.com"}

		repo := &frontendURLSettingRepoStub{values: map[string]string{
			SettingKeyFrontendURLAllowlist: `["https://db-mirror.example.com/","https://db-mirror.example.com"]`,
		}}
		svc := NewSettingService(repo, cfg)

		require.Equal(t, []string{"https://db-mirror.example.com"}, svc.GetFrontendURLAllowlist(ctx))
		require.Equal(t, "https://db-mirror.example.com", svc.ResolvePasswordResetFrontendURL(ctx, "https://db-mirror.example.com"))
		require.Equal(t, "https://main.example.com", svc.ResolvePasswordResetFrontendURL(ctx, "https://cfg-mirror.example.com"))

		repo.values[SettingKeyFrontendURLAllowlist] = `[]`
		require.Empty(t, svc.GetFrontendURLAllowlist(ctx))
		require.Equal(t, "https://main.example.com", svc.ResolvePasswordResetFrontendURL(ctx, "https://cfg-mirror.example.com"))
	})

	t.Run("malformed persisted JSON fails closed", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Server.FrontendURL = "https://main.example.com"
		cfg.Server.FrontendURLAllowlist = []string{"https://cfg-mirror.example.com"}
		repo := &frontendURLSettingRepoStub{values: map[string]string{
			SettingKeyFrontendURLAllowlist: `{"not":"an array"}`,
		}}
		svc := NewSettingService(repo, cfg)

		require.Empty(t, svc.GetFrontendURLAllowlist(ctx))
		require.Equal(t, "https://main.example.com", svc.ResolvePasswordResetFrontendURL(ctx, "https://cfg-mirror.example.com"))
		parsed := svc.parseSettings(repo.values)
		require.Empty(t, parsed.FrontendURLAllowlist)
	})

	t.Run("UpdateSettings normalizes and rejects invalid allowlist", func(t *testing.T) {
		repo := &settingUpdateRepoStub{}
		svc := NewSettingService(repo, &config.Config{})

		err := svc.UpdateSettings(ctx, &SystemSettings{
			FrontendURL:          "https://main.example.com",
			FrontendURLAllowlist: []string{" https://a.example.com/ ", "https://a.example.com", "https://b.example.com/app/"},
		})
		require.NoError(t, err)
		require.JSONEq(t, `["https://a.example.com","https://b.example.com/app"]`, repo.updates[SettingKeyFrontendURLAllowlist])

		err = svc.UpdateSettings(ctx, &SystemSettings{
			FrontendURLAllowlist: []string{"https://user:pass@evil.example.com"},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "userinfo")
	})
}
