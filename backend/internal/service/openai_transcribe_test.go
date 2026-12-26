package service

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newTranscribeMultipartBody(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", "audio.ogg")
	require.NoError(t, err)
	_, err = part.Write([]byte("OggS\x00fake-opus-audio"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buf.Bytes(), writer.FormDataContentType()
}

func newTranscribeTestContext(t *testing.T, body []byte, contentType string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/backend-api/transcribe", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", contentType)
	return c, recorder
}

func newTranscribeOAuthAccount(id int64) *Account {
	return &Account{
		ID:          id,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{
			"access_token":       "oauth-token",
			"chatgpt_account_id": "chatgpt-account",
		},
	}
}

// transcribeNoSideEffectRepo 只嵌入 nil 接口：任何标记账号的仓储调用
// （SetRateLimited / SetTempUnschedulable / SetError ...）都会直接 panic。
type transcribeNoSideEffectRepo struct {
	AccountRepository
}

func TestForwardTranscribeOAuthForwardsMultipartWithChatGPTHeaders(t *testing.T) {
	body, contentType := newTranscribeMultipartBody(t)
	c, recorder := newTranscribeTestContext(t, body, contentType)

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type": []string{"application/json"},
			"X-Request-Id": []string{"req_transcribe_ok"},
		},
		Body: io.NopCloser(strings.NewReader(`{"text":"hello world"}`)),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := newTranscribeOAuthAccount(42)
	proxyID := int64(7)
	account.ProxyID = &proxyID
	account.Proxy = &Proxy{ID: proxyID, Protocol: "http", Host: "proxy.example", Port: 8080}

	result, err := svc.ForwardTranscribe(context.Background(), c, account, body, contentType)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, OpenAITranscribeBillingModel, result.Model)
	require.Equal(t, "req_transcribe_ok", result.RequestID)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.JSONEq(t, `{"text":"hello world"}`, recorder.Body.String())

	req := upstream.lastReq
	require.Equal(t, chatgptTranscribeURL, req.URL.String())
	require.Equal(t, "chatgpt.com", req.Host)
	require.Equal(t, "Bearer oauth-token", req.Header.Get("Authorization"))
	require.Equal(t, "chatgpt-account", req.Header.Get("chatgpt-account-id"))
	require.Equal(t, contentType, req.Header.Get("Content-Type"))
	require.Equal(t, "application/json", req.Header.Get("Accept"))
	require.NotEmpty(t, req.Header.Get("Originator"))
	require.NotEmpty(t, req.Header.Get("Version"))
	require.NotEmpty(t, req.Header.Get("User-Agent"))
	require.Empty(t, req.Header.Get("OpenAI-Beta"))
	require.Equal(t, body, upstream.lastBody, "multipart body must be forwarded unchanged")
	require.Equal(t, "http://proxy.example:8080", upstream.lastProxyURL)
}

func TestForwardTranscribeUpstreamErrorsPassThroughWithoutAccountSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"rate limited", http.StatusTooManyRequests, `{"detail":"Too many requests"}`},
		{"unauthorized", http.StatusUnauthorized, `{"detail":"Unauthorized"}`},
		{"server error", http.StatusInternalServerError, `{"detail":"boom"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, contentType := newTranscribeMultipartBody(t)
			c, recorder := newTranscribeTestContext(t, body, contentType)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: tc.status,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}}
			repo := &transcribeNoSideEffectRepo{}
			cfg := &config.Config{}
			svc := &OpenAIGatewayService{
				cfg:              cfg,
				httpUpstream:     upstream,
				accountRepo:      repo,
				rateLimitService: NewRateLimitService(repo, nil, cfg, nil, nil),
			}
			account := newTranscribeOAuthAccount(43)

			result, err := svc.ForwardTranscribe(context.Background(), c, account, body, contentType)

			require.NoError(t, err, "upstream errors must not become failover errors")
			require.Nil(t, result, "a failed transcription is not billed")
			require.Equal(t, tc.status, recorder.Code)
			require.JSONEq(t, tc.body, recorder.Body.String())
			require.Nil(t, account.RateLimitResetAt)
			require.Nil(t, account.TempUnschedulableUntil)
			require.Len(t, upstream.requests, 1)
		})
	}
}

func TestForwardTranscribeRejectsUnsupportedAccounts(t *testing.T) {
	body, contentType := newTranscribeMultipartBody(t)
	for _, account := range []*Account{
		{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk-test"}},
		{ID: 2, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "token"}},
	} {
		c, recorder := newTranscribeTestContext(t, body, contentType)
		upstream := &httpUpstreamRecorder{}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

		result, err := svc.ForwardTranscribe(context.Background(), c, account, body, contentType)

		require.Error(t, err)
		require.Nil(t, result)
		require.Empty(t, upstream.requests)
		require.False(t, c.Writer.Written())
		require.Equal(t, http.StatusOK, recorder.Code)
	}
}

func TestOpenAITranscribeCapabilityRequiresDirectOpenAIOAuth(t *testing.T) {
	oauth := newTranscribeOAuthAccount(1)
	require.True(t, oauth.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityTranscribe))

	apiKey := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk-test"}}
	require.False(t, apiKey.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityTranscribe))

	pat := newTranscribeOAuthAccount(2)
	pat.Credentials["auth_mode"] = "personal_access_token"
	pat.Credentials["access_token"] = "at-test-token"
	require.True(t, pat.IsOpenAIPersonalAccessToken())
	require.False(t, pat.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityTranscribe))

	grok := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth}
	require.False(t, grok.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityTranscribe))
}

func newTranscribeUsageResult() *OpenAIForwardResult {
	return &OpenAIForwardResult{
		RequestID:        "req_transcribe_usage",
		Model:            OpenAITranscribeBillingModel,
		UpstreamEndpoint: chatgptTranscribeEndpoint,
		Duration:         time.Second,
	}
}

func TestOpenAIGatewayServiceRecordUsage_TranscribeChannelPerRequestPriceIsFlatPerCall(t *testing.T) {
	groupID := int64(329)
	price := 0.003
	cache := newEmptyChannelCache()
	cache.pricingByGroupModel[channelModelKey{groupID: groupID, model: OpenAITranscribeBillingModel}] = &ChannelModelPricing{
		BillingMode:     BillingModePerRequest,
		PerRequestPrice: &price,
	}
	cache.channelByGroupID[groupID] = &Channel{ID: groupID, Status: StatusActive}
	cache.groupPlatform[groupID] = ""
	cache.loadedAt = time.Now()
	channelService := &ChannelService{}
	channelService.cache.Store(cache)

	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.resolver = NewModelPricingResolver(channelService, NewBillingService(&config.Config{}, nil))

	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result:  newTranscribeUsageResult(),
		APIKey:  &APIKey{ID: 10329, GroupID: i64p(groupID), Group: &Group{ID: groupID, RateMultiplier: 2}},
		User:    &User{ID: 20329},
		Account: newTranscribeOAuthAccount(30329),
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.Equal(t, OpenAITranscribeBillingModel, usageRepo.lastLog.Model)
	require.Equal(t, int64(30329), usageRepo.lastLog.AccountID)
	require.Zero(t, usageRepo.lastLog.InputTokens)
	require.Zero(t, usageRepo.lastLog.OutputTokens)
	require.InDelta(t, 0.003, usageRepo.lastLog.TotalCost, 1e-12)
	require.InDelta(t, 0.006, usageRepo.lastLog.ActualCost, 1e-12)
	require.NotNil(t, usageRepo.lastLog.BillingMode)
	require.Equal(t, string(BillingModePerRequest), *usageRepo.lastLog.BillingMode)
}

func TestOpenAIGatewayServiceRecordUsage_TranscribeWithoutPriceRecordsZeroCostRow(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)

	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result:  newTranscribeUsageResult(),
		APIKey:  &APIKey{ID: 10330, Group: &Group{RateMultiplier: 1}},
		User:    &User{ID: 20330},
		Account: newTranscribeOAuthAccount(30330),
	})

	require.NoError(t, err)
	require.Equal(t, 1, usageRepo.calls)
	require.NotNil(t, usageRepo.lastLog)
	require.Equal(t, OpenAITranscribeBillingModel, usageRepo.lastLog.Model)
	require.Zero(t, usageRepo.lastLog.TotalCost)
	require.Zero(t, usageRepo.lastLog.ActualCost)
}
