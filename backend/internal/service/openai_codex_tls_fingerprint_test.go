package service

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsTLSFingerprintEnabledSupportsOpenAIOAuthLikeAccounts(t *testing.T) {
	enabled := map[string]any{"enable_tls_fingerprint": true}
	tests := []struct {
		name    string
		account *Account
		want    bool
	}{
		{name: "openai oauth enabled", account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: enabled}, want: true},
		{name: "openai setup token enabled", account: &Account{Platform: PlatformOpenAI, Type: AccountTypeSetupToken, Extra: enabled}, want: true},
		{name: "openai api key", account: &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: enabled}, want: false},
		{name: "openai oauth default off", account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, want: false},
		{name: "openai oauth explicit off", account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{"enable_tls_fingerprint": false}}, want: false},
		{name: "anthropic oauth enabled", account: &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth, Extra: enabled}, want: true},
		{name: "anthropic api key", account: &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Extra: enabled}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.account.IsTLSFingerprintEnabled())
		})
	}
}

func TestResolveTLSProfileUsesCodexProfileForOpenAIOAuth(t *testing.T) {
	svc := &TLSFingerprintProfileService{}
	openAI := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{"enable_tls_fingerprint": true},
	}
	profile := svc.ResolveTLSProfile(openAI)
	require.NotNil(t, profile)
	assert.Equal(t, tlsfingerprint.CodexProfileName, profile.Name)

	anthropic := &Account{
		Platform: PlatformAnthropic,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{"enable_tls_fingerprint": true},
	}
	profile = svc.ResolveTLSProfile(anthropic)
	require.NotNil(t, profile)
	assert.NotEqual(t, tlsfingerprint.CodexProfileName, profile.Name)

	assert.Nil(t, svc.ResolveTLSProfile(&Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}))
}

type codexTLSRecordingUpstream struct {
	doCalls        int
	doWithTLSCalls int
	profile        *tlsfingerprint.Profile
}

func (u *codexTLSRecordingUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	u.doCalls++
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
}

func (u *codexTLSRecordingUpstream) DoWithTLS(
	req *http.Request,
	proxyURL string,
	accountID int64,
	accountConcurrency int,
	profile *tlsfingerprint.Profile,
) (*http.Response, error) {
	u.doWithTLSCalls++
	u.profile = profile
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
}

func TestDoOpenAIUpstreamUsesCodexTLSProfileWhenEnabled(t *testing.T) {
	upstream := &codexTLSRecordingUpstream{}
	svc := &OpenAIGatewayService{
		httpUpstream:        upstream,
		tlsFPProfileService: &TLSFingerprintProfileService{},
	}
	account := &Account{
		ID:          42,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Concurrency: 3,
		Extra:       map[string]any{"enable_tls_fingerprint": true},
	}
	req, err := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader("{}"))
	require.NoError(t, err)

	resp, err := svc.doOpenAIUpstream(req, "", account)
	require.NoError(t, err)
	require.NotNil(t, resp)
	_ = resp.Body.Close()

	assert.Equal(t, 0, upstream.doCalls)
	assert.Equal(t, 1, upstream.doWithTLSCalls)
	require.NotNil(t, upstream.profile)
	assert.Equal(t, tlsfingerprint.CodexProfileName, upstream.profile.Name)
}

func TestDoOpenAIUpstreamKeepsPlainTransportWithoutEnabledFingerprint(t *testing.T) {
	tests := []struct {
		name    string
		account *Account
	}{
		{name: "oauth default off", account: &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}},
		{name: "api key enabled is ignored", account: &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: map[string]any{"enable_tls_fingerprint": true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &codexTLSRecordingUpstream{}
			svc := &OpenAIGatewayService{
				httpUpstream:        upstream,
				tlsFPProfileService: &TLSFingerprintProfileService{},
			}
			req, err := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader("{}"))
			require.NoError(t, err)
			resp, err := svc.doOpenAIUpstream(req, "", tt.account)
			require.NoError(t, err)
			_ = resp.Body.Close()
			assert.Equal(t, 1, upstream.doCalls)
			assert.Equal(t, 0, upstream.doWithTLSCalls)
		})
	}
}
