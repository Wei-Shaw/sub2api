//go:build unit

package admin

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUpdateSettingsFrontendURLAllowlistValidationAndNormalization(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{})

	rec := doUpdateSettings(t, h, map[string]any{
		"frontend_url": "https://main.example.com",
		"frontend_url_allowlist": []string{
			" https://mirror.example.com/ ",
			"https://mirror.example.com",
			"https://sub.example.com:8443/app/",
		},
	}, nil)

	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `["https://mirror.example.com","https://sub.example.com:8443/app"]`, repo.values[service.SettingKeyFrontendURLAllowlist])
	require.Contains(t, rec.Body.String(), `"frontend_url_allowlist":["https://mirror.example.com","https://sub.example.com:8443/app"]`)

	// Verify GetSettings returns the saved allowlist
	getRec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(getRec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil)
	h.GetSettings(c)
	require.Equal(t, http.StatusOK, getRec.Code)
	require.Contains(t, getRec.Body.String(), `"frontend_url_allowlist":["https://mirror.example.com","https://sub.example.com:8443/app"]`)
}

func TestUpdateSettingsFrontendURLAllowlistRejectsInvalidEntries(t *testing.T) {
	invalidEntries := []struct {
		name  string
		value string
	}{
		{name: "invalid scheme", value: "ftp://mirror.example.com"},
		{name: "relative url", value: "/mirror"},
		{name: "empty entry", value: ""},
		{name: "whitespace entry", value: "   "},
		{name: "userinfo", value: "https://user:pass@mirror.example.com"},
		{name: "query string", value: "https://mirror.example.com?foo=bar"},
		{name: "empty query", value: "https://mirror.example.com?"},
		{name: "fragment", value: "https://mirror.example.com#frag"},
		{name: "empty fragment", value: "https://mirror.example.com#"},
		{name: "wildcard host", value: "https://*.example.com"},
	}

	for _, tc := range invalidEntries {
		t.Run(tc.name, func(t *testing.T) {
			h, repo := newStepUpSwitchTestHandler(t, map[string]string{
				service.SettingKeyFrontendURLAllowlist: `["https://existing.example.com"]`,
			})

			rec := doUpdateSettings(t, h, map[string]any{
				"frontend_url_allowlist": []string{tc.value},
			}, nil)

			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.JSONEq(t, `["https://existing.example.com"]`, repo.values[service.SettingKeyFrontendURLAllowlist])
		})
	}
}

func TestUpdateSettingsFrontendURLAllowlistPartialPayloadAndAudit(t *testing.T) {
	t.Run("omitted field preserves stored DB allowlist and explicit empty array clears it", func(t *testing.T) {
		h, repo := newStepUpSwitchTestHandler(t, map[string]string{
			service.SettingKeyFrontendURLAllowlist: `["https://mirror.example.com"]`,
		})

		var logs bytes.Buffer
		prevLogger := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
		t.Cleanup(func() { slog.SetDefault(prevLogger) })

		preserved := doUpdateSettings(t, h, map[string]any{"site_name": "Updated Site"}, nil)
		require.Equal(t, http.StatusOK, preserved.Code)
		require.JSONEq(t, `["https://mirror.example.com"]`, repo.values[service.SettingKeyFrontendURLAllowlist])
		require.Contains(t, preserved.Body.String(), `"frontend_url_allowlist":["https://mirror.example.com"]`)
		require.NotContains(t, logs.String(), `"frontend_url_allowlist"`)

		logs.Reset()
		cleared := doUpdateSettings(t, h, map[string]any{"frontend_url_allowlist": []string{}}, nil)
		require.Equal(t, http.StatusOK, cleared.Code)
		require.JSONEq(t, `[]`, repo.values[service.SettingKeyFrontendURLAllowlist])
		require.Contains(t, cleared.Body.String(), `"frontend_url_allowlist":[]`)
		require.Contains(t, logs.String(), `"frontend_url_allowlist"`)
	})

	t.Run("omitted field does not freeze config fallback into DB", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		repo := &settingHandlerRepoStub{values: map[string]string{}}
		cfg := &config.Config{
			Default: config.DefaultConfig{UserConcurrency: 5},
			Server: config.ServerConfig{
				FrontendURLAllowlist: []string{"https://cfg.example.com"},
			},
		}
		svc := service.NewSettingService(repo, cfg)
		h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)

		rec := doUpdateSettings(t, h, map[string]any{"site_name": "Another Site"}, nil)
		require.Equal(t, http.StatusOK, rec.Code)
		_, storedInDB := repo.values[service.SettingKeyFrontendURLAllowlist]
		require.False(t, storedInDB, "omitting frontend_url_allowlist should leave DB unset so config fallback stays active")

		var resp struct {
			Data struct {
				FrontendURLAllowlist []string `json:"frontend_url_allowlist"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, []string{"https://cfg.example.com"}, resp.Data.FrontendURLAllowlist)
	})
}
