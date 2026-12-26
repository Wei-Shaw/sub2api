package handler

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type transcribeUpstream struct {
	service.HTTPUpstream
	mu     sync.Mutex
	status int
	body   string
	calls  []int64
}

func (u *transcribeUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.calls = append(u.calls, accountID)
	u.mu.Unlock()
	_, _ = io.Copy(io.Discard, req.Body)
	return &http.Response{
		StatusCode: u.status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

func newTranscribeOAuthTestAccount(id int64) service.Account {
	account := newPinnedCodexAccount(id, service.StatusActive, true, false)
	account.Type = service.AccountTypeOAuth
	account.Credentials = map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-account"}
	return account
}

type transcribeHandlerFixture struct {
	handler  *OpenAIGatewayHandler
	repo     *openAIWSFailoverHandlerAccountRepoStub
	upstream *transcribeUpstream
	usage    *openAIWSUsageHandlerUsageLogRepoStub
}

func newTranscribeHandlerFixture(t *testing.T, accounts []service.Account, upstream *transcribeUpstream) *transcribeHandlerFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	repo := &openAIWSFailoverHandlerAccountRepoStub{accounts: accounts}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg,
		nil, nil, service.NewBillingService(cfg, nil), service.NewRateLimitService(repo, nil, cfg, nil, nil), billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
	h.maxAccountSwitches = 3
	return &transcribeHandlerFixture{handler: h, repo: repo, upstream: upstream, usage: usage}
}

func serveTranscribe(t *testing.T, h *OpenAIGatewayHandler, platform string, contentType string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/backend-api/transcribe", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", contentType)
	group := &service.Group{ID: 42, Platform: platform}
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &group.ID, Group: group, User: &service.User{ID: 2}})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2})
	h.Transcribe(c)
	return rec
}

func transcribeMultipart(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", "audio.wav")
	require.NoError(t, err)
	_, err = part.Write([]byte("RIFF\x00\x00\x00\x00WAVEfake"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buf.Bytes(), writer.FormDataContentType()
}

func TestTranscribeSuccessRecordsOneUsageRow(t *testing.T) {
	upstream := &transcribeUpstream{status: http.StatusOK, body: `{"text":"hello"}`}
	f := newTranscribeHandlerFixture(t, []service.Account{newTranscribeOAuthTestAccount(1)}, upstream)
	body, contentType := transcribeMultipart(t)

	rec := serveTranscribe(t, f.handler, service.PlatformOpenAI, contentType, body)

	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"text":"hello"}`, rec.Body.String())
	require.Equal(t, []int64{1}, upstream.calls)
	require.Len(t, f.usage.created, 1)
	usageLog := <-f.usage.created
	require.Equal(t, int64(1), usageLog.AccountID)
	require.Equal(t, service.OpenAITranscribeBillingModel, usageLog.Model)
}

func TestTranscribeUpstream429PassesThroughWithoutFailoverOrAccountMarking(t *testing.T) {
	upstream := &transcribeUpstream{status: http.StatusTooManyRequests, body: `{"detail":"Too many requests"}`}
	f := newTranscribeHandlerFixture(t, []service.Account{newTranscribeOAuthTestAccount(1), newTranscribeOAuthTestAccount(2)}, upstream)
	body, contentType := transcribeMultipart(t)

	rec := serveTranscribe(t, f.handler, service.PlatformOpenAI, contentType, body)

	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.JSONEq(t, `{"detail":"Too many requests"}`, rec.Body.String())
	require.Len(t, upstream.calls, 1, "a transcribe error must not fail over to another account")
	require.Empty(t, f.repo.rateLimitedIDs)
	for _, account := range f.repo.accounts {
		require.Nil(t, account.RateLimitResetAt)
		require.Nil(t, account.TempUnschedulableUntil)
	}
	require.Empty(t, f.usage.created)
}

func TestTranscribeRefusesGroupWithOnlyAPIKeyAccounts(t *testing.T) {
	upstream := &transcribeUpstream{status: http.StatusOK, body: `{"text":"hello"}`}
	f := newTranscribeHandlerFixture(t, []service.Account{newPinnedCodexAccount(1, service.StatusActive, true, false)}, upstream)
	body, contentType := transcribeMultipart(t)

	rec := serveTranscribe(t, f.handler, service.PlatformOpenAI, contentType, body)

	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Contains(t, rec.Body.String(), transcribeNotSupportedMessage)
	require.Empty(t, upstream.calls)
}

func TestTranscribeSkipsAPIKeyAccountsInMixedGroup(t *testing.T) {
	upstream := &transcribeUpstream{status: http.StatusOK, body: `{"text":"hello"}`}
	apiKeyAccount := newPinnedCodexAccount(1, service.StatusActive, true, false)
	f := newTranscribeHandlerFixture(t, []service.Account{apiKeyAccount, newTranscribeOAuthTestAccount(2)}, upstream)
	body, contentType := transcribeMultipart(t)

	rec := serveTranscribe(t, f.handler, service.PlatformOpenAI, contentType, body)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []int64{2}, upstream.calls)
}

func TestTranscribeRejectsNonOpenAIGroupAndNonMultipartBody(t *testing.T) {
	upstream := &transcribeUpstream{status: http.StatusOK, body: `{"text":"hello"}`}
	f := newTranscribeHandlerFixture(t, []service.Account{newTranscribeOAuthTestAccount(1)}, upstream)
	body, contentType := transcribeMultipart(t)

	for _, platform := range []string{service.PlatformGrok, service.PlatformComposite, service.PlatformAnthropic} {
		rec := serveTranscribe(t, f.handler, platform, contentType, body)
		require.Equal(t, http.StatusNotFound, rec.Code, "platform=%s", platform)
		require.Contains(t, rec.Body.String(), "Transcribe is not supported for this platform")
	}

	rec := serveTranscribe(t, f.handler, service.PlatformOpenAI, "application/json", []byte(`{"file":"x"}`))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "multipart/form-data")
	require.Empty(t, upstream.calls)
}
