//go:build unit

package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	oauth429LimitedAccount = int64(1)
	oauth429HealthyAccount = int64(2)
)

type oauth429Upstream struct {
	service.HTTPUpstream
	mu     sync.Mutex
	hits   map[int64]int
	delays map[string]time.Duration // by prompt
}

func (u *oauth429Upstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	u.hits[accountID]++
	u.mu.Unlock()
	for prompt, delay := range u.delays {
		if strings.Contains(string(body), prompt) {
			time.Sleep(delay)
		}
	}
	if accountID == oauth429HealthyAccount {
		return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerSuccess))), nil
	}
	return &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"rate_limit_error","message":"try again"}}`)),
	}, nil
}

func (u *oauth429Upstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func (u *oauth429Upstream) hitsFor(accountID int64) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[accountID]
}

func newOAuth429Router(t *testing.T, cooldownSetting string, accountIDs ...int64) (*gin.Engine, *oauth429Upstream, *grokCredentialHandlerRepo) {
	t.Helper()
	accounts := make([]service.Account, 0, len(accountIDs))
	for i, id := range accountIDs {
		accounts = append(accounts, service.Account{
			ID: id, Name: "chatgpt", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Priority: i + 1,
			Credentials: map[string]any{"access_token": "token", "chatgpt_account_id": "account"},
		})
	}
	repo := &grokCredentialHandlerRepo{accounts: accounts}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	rateLimits := service.NewRateLimitService(repo, nil, cfg, nil, nil)
	rateLimits.SetSettingService(service.NewSettingService(&staticHandlerSettingRepo{
		values: map[string]string{service.SettingKeyRateLimit429CooldownSettings: cooldownSetting},
	}, cfg))
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	upstream := &oauth429Upstream{hits: map[int64]int{}}
	gateway := service.NewOpenAIGatewayService(
		repo, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), rateLimits, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
	h.maxAccountSwitches = 3

	group := &service.Group{ID: 42, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true}
	apiKey := &service.APIKey{ID: 7, GroupID: &group.ID, Group: group, User: &service.User{ID: 2, Status: service.StatusActive}}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID})
	})
	router.POST("/v1/responses", h.Responses)
	router.POST("/v1/messages", h.Messages)
	router.POST("/v1/chat/completions", h.ChatCompletions)
	return router, upstream, repo
}

// serveOAuth429Request returns the response and how long the client waited for
// it. The client gives up after five minutes.
func serveOAuth429Request(router http.Handler, path, prompt string) (*httptest.ResponseRecorder, time.Duration) {
	body := fmt.Sprintf(`{"model":"gpt-5.4","max_tokens":32,"messages":[{"role":"user","content":%q}],"stream":true}`, prompt)
	if path == "/v1/responses" {
		body = fmt.Sprintf(`{"model":"gpt-5.4","input":%q,"stream":true}`, prompt)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	start := time.Now()
	router.ServeHTTP(rec, req)
	return rec, time.Since(start)
}

func TestOpenAIOAuth429RetryWindowEndsRequest(t *testing.T) {
	const window = 2 * time.Minute
	for _, path := range []string{"/v1/responses", "/v1/messages", "/v1/chat/completions"} {
		for _, cooldown := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s cooldown=%t", path, cooldown), func(t *testing.T) {
				setting := fmt.Sprintf(`{"enabled":%t,"cooldown_seconds":5}`, cooldown)
				router, upstream, _ := newOAuth429Router(t, setting, oauth429LimitedAccount)
				synctest.Test(t, func(t *testing.T) {
					rec, waited := serveOAuth429Request(router, path, "hello")

					require.Equal(t, window, waited)
					require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
					require.Equal(t, 241, upstream.hitsFor(oauth429LimitedAccount))
				})

				router, upstream, _ = newOAuth429Router(t, setting, oauth429LimitedAccount, oauth429HealthyAccount)
				synctest.Test(t, func(t *testing.T) {
					rec, waited := serveOAuth429Request(router, path, "hello")

					require.Equal(t, window, waited)
					require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
					require.Contains(t, rec.Body.String(), "answer from second account")
					require.Equal(t, 241, upstream.hitsFor(oauth429LimitedAccount))
					require.Equal(t, 1, upstream.hitsFor(oauth429HealthyAccount))
				})
			})
		}
	}
}

func TestOpenAIOAuth429RetryWindowEndsOverlappingRequests(t *testing.T) {
	router, upstream, repo := newOAuth429Router(t, `{"enabled":false,"cooldown_seconds":5}`, oauth429LimitedAccount)
	prompts := []string{"fast 429", "medium 429", "slow 429"}
	upstream.delays = map[string]time.Duration{
		prompts[0]: 200 * time.Millisecond,
		prompts[1]: 500 * time.Millisecond,
		prompts[2]: 900 * time.Millisecond,
	}
	synctest.Test(t, func(t *testing.T) {
		var wg sync.WaitGroup
		waited := make([]time.Duration, len(prompts))
		for i, prompt := range prompts {
			wg.Go(func() {
				_, waited[i] = serveOAuth429Request(router, "/v1/responses", prompt)
			})
		}
		wg.Wait()
		windowEnd := 2*time.Minute + upstream.delays[prompts[0]]
		for i, prompt := range prompts {
			require.GreaterOrEqual(t, waited[i], windowEnd, prompt)
			require.LessOrEqual(t, waited[i], windowEnd+upstream.delays[prompt], prompt)
		}
		require.Empty(t, repo.rateLimitedAccountIDs())

		time.Sleep(10 * time.Second)
		before := upstream.hitsFor(oauth429LimitedAccount)
		_, next := serveOAuth429Request(router, "/v1/responses", "hello")
		require.Equal(t, 2*time.Minute, next, "a later 429 opens a new window")
		require.Equal(t, 241, upstream.hitsFor(oauth429LimitedAccount)-before)
	})
}
