//go:build unit

package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type forgotPasswordSettingRepoStub struct {
	values map[string]string
}

func (s *forgotPasswordSettingRepoStub) Get(_ context.Context, key string) (*service.Setting, error) {
	val, ok := s.values[key]
	if !ok {
		return nil, service.ErrSettingNotFound
	}
	return &service.Setting{Key: key, Value: val}, nil
}

func (s *forgotPasswordSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	val, ok := s.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return val, nil
}

func (s *forgotPasswordSettingRepoStub) Set(_ context.Context, key, value string) error {
	s.values[key] = value
	return nil
}

func (s *forgotPasswordSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := s.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (s *forgotPasswordSettingRepoStub) SetMultiple(_ context.Context, settings map[string]string) error {
	for k, v := range settings {
		s.values[k] = v
	}
	return nil
}

func (s *forgotPasswordSettingRepoStub) GetAll(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(s.values))
	for k, v := range s.values {
		out[k] = v
	}
	return out, nil
}

func (s *forgotPasswordSettingRepoStub) Delete(_ context.Context, key string) error {
	delete(s.values, key)
	return nil
}

type forgotPasswordEmailCacheStub struct {
	service.EmailCache
}

func (s *forgotPasswordEmailCacheStub) GetVerificationCode(context.Context, string) (*service.VerificationCodeData, error) {
	return nil, nil
}
func (s *forgotPasswordEmailCacheStub) SetVerificationCode(context.Context, string, *service.VerificationCodeData, time.Duration) error {
	return nil
}
func (s *forgotPasswordEmailCacheStub) DeleteVerificationCode(context.Context, string) error {
	return nil
}
func (s *forgotPasswordEmailCacheStub) IncrVerificationCodeAttempts(context.Context, string) (int, error) {
	return 0, nil
}
func (s *forgotPasswordEmailCacheStub) GetNotifyVerifyCode(context.Context, string) (*service.VerificationCodeData, error) {
	return nil, nil
}
func (s *forgotPasswordEmailCacheStub) SetNotifyVerifyCode(context.Context, string, *service.VerificationCodeData, time.Duration) error {
	return nil
}
func (s *forgotPasswordEmailCacheStub) DeleteNotifyVerifyCode(context.Context, string) error {
	return nil
}
func (s *forgotPasswordEmailCacheStub) IncrNotifyVerifyCodeAttempts(context.Context, string) (int, error) {
	return 0, nil
}
func (s *forgotPasswordEmailCacheStub) GetPasswordResetToken(context.Context, string) (*service.PasswordResetTokenData, error) {
	return nil, nil
}
func (s *forgotPasswordEmailCacheStub) SetPasswordResetToken(context.Context, string, *service.PasswordResetTokenData, time.Duration) error {
	return nil
}
func (s *forgotPasswordEmailCacheStub) DeletePasswordResetToken(context.Context, string) error {
	return nil
}
func (s *forgotPasswordEmailCacheStub) ConsumePasswordResetToken(context.Context, string, string) (bool, error) {
	return false, nil
}
func (s *forgotPasswordEmailCacheStub) IsPasswordResetEmailInCooldown(context.Context, string) bool {
	return false
}
func (s *forgotPasswordEmailCacheStub) SetPasswordResetEmailCooldown(context.Context, string, time.Duration) error {
	return nil
}

func startLocalSMTPCaptureServer(t *testing.T) (host string, port int, captured <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	msgCh := make(chan string, 16)
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				r := bufio.NewReader(c)
				w := bufio.NewWriter(c)
				writeLine := func(line string) {
					_, _ = w.WriteString(line + "\r\n")
					_ = w.Flush()
				}
				writeLine("220 localhost ESMTP")
				inData := false
				var dataBuf strings.Builder
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimRight(line, "\r\n")
					if inData {
						if trimmed == "." {
							inData = false
							msgCh <- dataBuf.String()
							dataBuf.Reset()
							writeLine("250 OK")
							continue
						}
						dataBuf.WriteString(line)
						continue
					}
					upper := strings.ToUpper(trimmed)
					switch {
					case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
						writeLine("250-localhost")
						writeLine("250 AUTH PLAIN")
					case strings.HasPrefix(upper, "AUTH"):
						writeLine("235 OK")
					case strings.HasPrefix(upper, "MAIL FROM"):
						writeLine("250 OK")
					case strings.HasPrefix(upper, "RCPT TO"):
						writeLine("250 OK")
					case upper == "DATA":
						inData = true
						writeLine("354 End data with <CR><LF>.<CR><LF>")
					case upper == "QUIT":
						writeLine("221 Bye")
						return
					default:
						writeLine("250 OK")
					}
				}
			}(conn)
		}
	}()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	return tcpAddr.IP.String(), tcpAddr.Port, msgCh
}

func newForgotPasswordTestHandler(t *testing.T, settingValues map[string]string) (*AuthHandler, <-chan string) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	smtpHost, smtpPort, captured := startLocalSMTPCaptureServer(t)
	values := map[string]string{
		service.SettingKeyEmailVerifyEnabled:   "true",
		service.SettingKeyPasswordResetEnabled: "true",
		service.SettingKeySiteName:             "Sub2API",
		service.SettingKeySMTPHost:             smtpHost,
		service.SettingKeySMTPPort:             strconv.Itoa(smtpPort),
		service.SettingKeySMTPUsername:         "smtp-user",
		service.SettingKeySMTPPassword:         "smtp-pass",
		service.SettingKeySMTPFrom:             "noreply@example.com",
		service.SettingKeySMTPUseTLS:           "false",
	}
	for k, v := range settingValues {
		values[k] = v
	}

	settingRepo := &forgotPasswordSettingRepoStub{values: values}
	cfg := &config.Config{}
	settingSvc := service.NewSettingService(settingRepo, cfg)
	emailSvc := service.NewEmailService(settingRepo, &forgotPasswordEmailCacheStub{})
	emailQueue := service.NewEmailQueueService(emailSvc, 1)
	t.Cleanup(func() { emailQueue.Stop() })

	userRepo := &userHandlerRepoStub{
		user: &service.User{
			ID:     42,
			Email:  "user@example.com",
			Role:   service.RoleUser,
			Status: service.StatusActive,
		},
	}

	authSvc := service.NewAuthService(nil, userRepo, nil, nil, cfg, settingSvc, emailSvc, nil, emailQueue, nil, nil, nil, nil)
	h := NewAuthHandler(cfg, authSvc, nil, settingSvc, nil, nil, nil, nil)
	return h, captured
}

func performForgotPasswordRequest(t *testing.T, h *AuthHandler, origin, host, forwardedHost string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{"email": "user@example.com"})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/forgot-password", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if host != "" {
		req.Host = host
	}
	if forwardedHost != "" {
		req.Header.Set("X-Forwarded-Host", forwardedHost)
	}
	c.Request = req

	h.ForgotPassword(c)
	return rec
}

func waitCapturedEmail(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case msg := <-ch:
		return msg
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for password reset email")
		return ""
	}
}

func TestAuthHandlerForgotPassword_MultiDomainAllowlistResolution(t *testing.T) {
	tests := []struct {
		name            string
		settings        map[string]string
		origin          string
		host            string
		forwardedHost   string
		wantResetPrefix string
	}{
		{
			name: "allowlisted origin uses configured allowlist URL",
			settings: map[string]string{
				service.SettingKeyFrontendURL:          "https://main.example.com",
				service.SettingKeyFrontendURLAllowlist: `["https://mirror.example.com","https://alt.example.com/portal"]`,
			},
			origin:          "https://mirror.example.com",
			host:            "evil-host.example.com",
			forwardedHost:   "evil-forwarded.example.com",
			wantResetPrefix: "https://mirror.example.com/reset-password?",
		},
		{
			name: "allowlisted origin with subpath entry uses configured subpath URL",
			settings: map[string]string{
				service.SettingKeyFrontendURL:          "https://main.example.com",
				service.SettingKeyFrontendURLAllowlist: `["https://alt.example.com/portal"]`,
			},
			origin:          "HTTPS://ALT.EXAMPLE.COM:443",
			wantResetPrefix: "https://alt.example.com/portal/reset-password?",
		},
		{
			name: "non-allowlisted origin silently falls back to default frontend_url",
			settings: map[string]string{
				service.SettingKeyFrontendURL:          "https://main.example.com",
				service.SettingKeyFrontendURLAllowlist: `["https://mirror.example.com"]`,
			},
			origin:          "https://evil.example.com",
			host:            "evil-host.example.com",
			forwardedHost:   "evil-forwarded.example.com",
			wantResetPrefix: "https://main.example.com/reset-password?",
		},
		{
			name: "spoofed Host and X-Forwarded-Host without Origin fall back to default frontend_url",
			settings: map[string]string{
				service.SettingKeyFrontendURL:          "https://main.example.com",
				service.SettingKeyFrontendURLAllowlist: `["https://mirror.example.com"]`,
			},
			origin:          "",
			host:            "mirror.example.com",
			forwardedHost:   "mirror.example.com",
			wantResetPrefix: "https://main.example.com/reset-password?",
		},
		{
			name: "empty allowlist falls back to default frontend_url",
			settings: map[string]string{
				service.SettingKeyFrontendURL:          "https://main.example.com",
				service.SettingKeyFrontendURLAllowlist: `[]`,
			},
			origin:          "https://mirror.example.com",
			wantResetPrefix: "https://main.example.com/reset-password?",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, captured := newForgotPasswordTestHandler(t, tc.settings)
			rec := performForgotPasswordRequest(t, h, tc.origin, tc.host, tc.forwardedHost)
			require.Equal(t, http.StatusOK, rec.Code)

			rawEmail := waitCapturedEmail(t, captured)
			require.Contains(t, rawEmail, tc.wantResetPrefix, fmt.Sprintf("email body:\n%s", rawEmail))
			require.NotContains(t, rawEmail, "evil.example.com")
			require.NotContains(t, rawEmail, "evil-host.example.com")
			require.NotContains(t, rawEmail, "evil-forwarded.example.com")
		})
	}
}

func TestAuthHandlerForgotPassword_ReturnsInternalErrorWhenNoFrontendURLConfigured(t *testing.T) {
	h, _ := newForgotPasswordTestHandler(t, map[string]string{
		service.SettingKeyFrontendURL:          "",
		service.SettingKeyFrontendURLAllowlist: `[]`,
	})
	rec := performForgotPasswordRequest(t, h, "https://mirror.example.com", "", "")
	require.Equal(t, http.StatusInternalServerError, rec.Code)
}
