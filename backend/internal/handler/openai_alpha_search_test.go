package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 移植自上游 df3c42814。fork 只对「不支持」类 400 换号，所以拒绝响应体
// 用生产上 Zero 1117 的文案；另加一条请求错误 400 不换号的用例。
type alphaSearchUpstream struct {
	service.HTTPUpstream
	successAccount int64
	requestError   bool
	calls          []int64
}

const (
	alphaSearchSuccess      = `{"output":"search result"}`
	alphaSearchRequestError = `{"error":{"type":"invalid_request_error","message":"bad search"}}`
)

func alphaSearchRejection(accountID int64) string {
	return fmt.Sprintf(`{ "error": {"message": "The /v1/alpha/search endpoint is not supported. Use a supported endpoint before retrying. (account %d)"} }`+"\n", accountID)
}

func (u *alphaSearchUpstream) Do(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.calls = append(u.calls, accountID)
	status, contentType, body := http.StatusBadRequest, "application/problem+json", alphaSearchRejection(accountID)
	if u.requestError {
		body = alphaSearchRequestError
	}
	if accountID == u.successAccount {
		status, contentType, body = http.StatusOK, "application/json", alphaSearchSuccess
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestAlphaSearchBadRequestFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name           string
		accountCount   int
		successAccount int64
		maxSwitches    int
		firstType      string
		requestError   bool
		wantCalls      []int64
		wantStatus     int
		wantBody       string
	}{
		{"next account succeeds", 2, 2, 2, service.AccountTypeAPIKey, false, []int64{1, 2}, http.StatusOK, alphaSearchSuccess},
		{"single account", 1, 0, 2, service.AccountTypeAPIKey, false, []int64{1}, http.StatusBadRequest, alphaSearchRejection(1)},
		{"all accounts reject", 2, 0, 3, service.AccountTypeAPIKey, false, []int64{1, 2}, http.StatusBadRequest, alphaSearchRejection(2)},
		{"switch limit", 3, 3, 1, service.AccountTypeAPIKey, false, []int64{1, 2}, http.StatusBadRequest, alphaSearchRejection(2)},
		{"oauth passes through", 2, 2, 2, service.AccountTypeOAuth, false, []int64{1}, http.StatusBadRequest, alphaSearchRejection(1)},
		{"request error passes through", 2, 2, 2, service.AccountTypeAPIKey, true, []int64{1}, http.StatusBadRequest, alphaSearchRequestError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &openAIWSFailoverHandlerAccountRepoStub{}
			for i := 1; i <= tc.accountCount; i++ {
				account := newPinnedCodexAccount(int64(i), service.StatusActive, true, false)
				account.Concurrency = 0
				account.Credentials["pool_mode"] = true
				account.Credentials["pool_mode_retry_status_codes"] = []any{400}
				repo.accounts = append(repo.accounts, account)
			}
			if tc.firstType == service.AccountTypeOAuth {
				repo.accounts[0].Type = tc.firstType
				repo.accounts[0].Credentials = map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-account"}
			}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			upstream := &alphaSearchUpstream{successAccount: tc.successAccount, requestError: tc.requestError}
			usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg,
				nil, nil, service.NewBillingService(cfg, nil), service.NewRateLimitService(repo, nil, cfg, nil, nil), billing, upstream,
				&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
			h.maxAccountSwitches = tc.maxSwitches
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/alpha/search", strings.NewReader(`{"model":"gpt-5.6-sol","commands":{"search_query":[{"q":"news"}]}}`))
			c.Request.Header.Set(service.RouterContractHeader, service.RouterContractV2)
			group := &service.Group{ID: 42, Platform: service.PlatformOpenAI}
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &group.ID, Group: group, User: &service.User{ID: 2}})
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2})

			h.AlphaSearch(c)

			require.Equal(t, tc.wantCalls, upstream.calls)
			require.Equal(t, tc.wantStatus, rec.Code)
			require.Equal(t, tc.wantBody, rec.Body.String())
			require.Empty(t, repo.rateLimitedIDs)
			if tc.wantStatus == http.StatusOK {
				require.Len(t, usage.created, 1)
				require.Equal(t, tc.successAccount, (<-usage.created).AccountID)
				require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
			} else {
				require.Empty(t, usage.created)
				require.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
			}
			// 换号耗尽后透传最后一次上游响应，同时补上 fork 的 Router 结果标记。
			if tc.wantStatus == http.StatusBadRequest && !tc.requestError && tc.firstType == service.AccountTypeAPIKey {
				require.Equal(t, string(service.RouterOutcomeRetryableAbort), rec.Header().Get(service.RouterOutcomeHeader))
			}
		})
	}
}
