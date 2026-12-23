//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stickyRollbackTestCache struct {
	stickyWritebackCache
	refreshCalls  int
	rollbackCalls int
}

func (c *stickyRollbackTestCache) RefreshSessionTTL(ctx context.Context, groupID int64, session string, ttl time.Duration) error {
	c.refreshCalls++
	return c.stickyWritebackCache.RefreshSessionTTL(ctx, groupID, session, ttl)
}

func (c *stickyRollbackTestCache) CompareAndRollbackSessionAccountID(ctx context.Context, _ int64, _ string, expectedAccountID int64, restoreAccountID int64, _ time.Duration) (bool, error) {
	c.rollbackCalls++
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if c.accountID != expectedAccountID {
		return false, nil
	}
	if restoreAccountID <= 0 {
		c.accountID = 0
		return true, nil
	}
	c.accountID = restoreAccountID
	return true, nil
}

func TestGatewayMessagesStickyRollbackOnFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		groupID      = int64(9600)
		primaryID    = int64(9601)
		backupID     = int64(9602)
		concurrentID = int64(9603)
		modelName    = "claude-opus-4-6"
	)

	newAccount := func(id int64, priority int, extra map[string]any) *service.Account {
		rate := 0.1
		merged := map[string]any{"anthropic_passthrough": true}
		for k, v := range extra {
			merged[k] = v
		}
		return &service.Account{
			ID:             id,
			Platform:       service.PlatformAnthropic,
			Type:           service.AccountTypeAPIKey,
			Status:         service.StatusActive,
			Schedulable:    true,
			Concurrency:    5,
			Priority:       priority,
			RateMultiplier: &rate,
			Credentials:    map[string]any{"api_key": "test-key"},
			Extra:          merged,
			AccountGroups:  []service.AccountGroup{{AccountID: id, GroupID: groupID}},
		}
	}

	okResponse := func() *http.Response {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       &stickyWritebackBody{Reader: strings.NewReader(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`), finish: func() {}},
		}
	}
	errResponse := func(status int, body string, onClose func()) *http.Response {
		if onClose == nil {
			onClose = func() {}
		}
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       &stickyWritebackBody{Reader: strings.NewReader(body), finish: onClose},
		}
	}

	runRequest := func(t *testing.T, h *GatewayHandler, group *service.Group) int {
		t.Helper()
		reqBody := `{"model":"claude-opus-4-6","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"sticky rollback test"}]}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(reqBody))
		c.Request.Header.Set("Content-Type", "application/json")
		gid := group.ID
		key := &service.APIKey{ID: 9610, UserID: 9611, GroupID: &gid, Group: group, User: &service.User{ID: 9611, Balance: 100}}
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9611})
		h.Messages(c)
		return rec.Code
	}

	buildHandler := func(t *testing.T, cache *stickyRollbackTestCache, accounts []*service.Account, upstream *stickyWritebackUpstream) (*GatewayHandler, *service.Group) {
		t.Helper()
		group := &service.Group{
			ID:               groupID,
			Hydrated:         true,
			Platform:         service.PlatformAnthropic,
			Status:           service.StatusActive,
			RateMultiplier:   1,
			SubscriptionType: service.SubscriptionTypeStandard,
		}
		cfg := &config.Config{RunMode: config.RunModeSimple}
		cfg.Gateway.Scheduling.LoadBatchEnabled = true
		snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: accounts}, nil, nil, nil, nil)
		concSvc := service.NewConcurrencyService(&fakeConcurrencyCache{})
		gw := service.NewGatewayService(
			nil, &fakeGroupRepo{group: group}, nil, nil, nil, nil, nil, cache, cfg,
			snapshot, concSvc, service.NewBillingService(cfg, nil), nil, nil, nil, upstream,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		)
		billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billingCache.Stop)
		h := &GatewayHandler{
			gatewayService:      gw,
			billingCacheService: billingCache,
			cfg:                 cfg,
			maxAccountSwitches:  2,
			concurrencyHelper:   NewConcurrencyHelper(concSvc, SSEPingFormatClaude, 0),
		}
		return h, group
	}

	t.Run("failover 502 then backup 400 restores original sticky binding", func(t *testing.T) {
		primary := newAccount(primaryID, 0, nil)
		backup := newAccount(backupID, 1, nil)
		cache := &stickyRollbackTestCache{stickyWritebackCache: stickyWritebackCache{accountID: primaryID}}
		primaryFails := true
		upstream := &stickyWritebackUpstream{
			responses: map[int64]func() *http.Response{
				primaryID: func() *http.Response {
					if primaryFails {
						return errResponse(http.StatusBadGateway, `{"type":"error","error":{"type":"upstream_error","message":"temporary 502"}}`, nil)
					}
					return okResponse()
				},
				backupID: func() *http.Response {
					return errResponse(http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"rejected on backup"}}`, nil)
				},
			},
		}
		h, group := buildHandler(t, cache, []*service.Account{primary, backup}, upstream)

		status := runRequest(t, h, group)
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, []int64{primaryID, backupID}, upstream.seen)
		require.Equal(t, primaryID, cache.accountID, "failed backup attempt must restore original sticky binding")

		// Next retry returns directly to recovered primary without getting pinned to backup.
		primaryFails = false
		upstream.seen = nil
		status = runRequest(t, h, group)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, []int64{primaryID}, upstream.seen)
		require.Equal(t, primaryID, cache.accountID)
	})

	t.Run("cleared sticky due to model rate limit then backup 400 deletes tentative binding", func(t *testing.T) {
		resetAt := time.Now().Add(3 * time.Minute).UTC().Format(time.RFC3339)
		primary := newAccount(primaryID, 0, map[string]any{
			"model_rate_limits": map[string]any{
				modelName: map[string]any{
					"rate_limited_at":     time.Now().UTC().Format(time.RFC3339),
					"rate_limit_reset_at": resetAt,
				},
			},
		})
		backup := newAccount(backupID, 1, nil)
		cache := &stickyRollbackTestCache{stickyWritebackCache: stickyWritebackCache{accountID: primaryID}}
		upstream := &stickyWritebackUpstream{
			responses: map[int64]func() *http.Response{
				primaryID: okResponse,
				backupID: func() *http.Response {
					return errResponse(http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"rejected on backup"}}`, nil)
				},
			},
		}
		h, group := buildHandler(t, cache, []*service.Account{primary, backup}, upstream)

		status := runRequest(t, h, group)
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, []int64{backupID}, upstream.seen)
		require.Zero(t, cache.accountID, "failed backup after sticky clear must delete tentative binding")

		// Once primary recovers from model cooldown, next request naturally selects priority-0 primary.
		delete(primary.Extra, "model_rate_limits")
		upstream.seen = nil
		status = runRequest(t, h, group)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, []int64{primaryID}, upstream.seen)
		require.Equal(t, primaryID, cache.accountID)
	})

	t.Run("new session failing on first account deletes tentative binding", func(t *testing.T) {
		primary := newAccount(primaryID, 0, nil)
		cache := &stickyRollbackTestCache{}
		upstream := &stickyWritebackUpstream{
			responses: map[int64]func() *http.Response{
				primaryID: func() *http.Response {
					return errResponse(http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"bad request"}}`, nil)
				},
			},
		}
		h, group := buildHandler(t, cache, []*service.Account{primary}, upstream)

		status := runRequest(t, h, group)
		require.Equal(t, http.StatusBadRequest, status)
		require.Zero(t, cache.accountID)
	})

	t.Run("concurrent rebind during backup forward is preserved on rollback", func(t *testing.T) {
		primary := newAccount(primaryID, 0, nil)
		backup := newAccount(backupID, 1, nil)
		cache := &stickyRollbackTestCache{stickyWritebackCache: stickyWritebackCache{accountID: primaryID}}
		upstream := &stickyWritebackUpstream{
			responses: map[int64]func() *http.Response{
				primaryID: func() *http.Response {
					return errResponse(http.StatusBadGateway, `{"type":"error","error":{"type":"upstream_error","message":"temporary 502"}}`, nil)
				},
				backupID: func() *http.Response {
					return errResponse(http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"rejected on backup"}}`, func() {
						cache.accountID = concurrentID
					})
				},
			},
		}
		h, group := buildHandler(t, cache, []*service.Account{primary, backup}, upstream)

		status := runRequest(t, h, group)
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, concurrentID, cache.accountID, "rollback must not overwrite a concurrent request's rebinding")
	})

	t.Run("existing bound account failing with 400 keeps binding without refreshing TTL", func(t *testing.T) {
		primary := newAccount(primaryID, 0, nil)
		cache := &stickyRollbackTestCache{stickyWritebackCache: stickyWritebackCache{accountID: primaryID}}
		upstream := &stickyWritebackUpstream{
			responses: map[int64]func() *http.Response{
				primaryID: func() *http.Response {
					return errResponse(http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"bad input"}}`, nil)
				},
			},
		}
		h, group := buildHandler(t, cache, []*service.Account{primary}, upstream)

		status := runRequest(t, h, group)
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, primaryID, cache.accountID)
		require.Zero(t, cache.refreshCalls, "selection must not refresh TTL before upstream succeeds")
		require.Zero(t, cache.rollbackCalls, "existing binding must not be rolled back when unchanged")
	})

	t.Run("failover exhausted across backup restores original sticky binding", func(t *testing.T) {
		primary := newAccount(primaryID, 0, nil)
		backup := newAccount(backupID, 1, nil)
		cache := &stickyRollbackTestCache{stickyWritebackCache: stickyWritebackCache{accountID: primaryID}}
		upstream := &stickyWritebackUpstream{
			responses: map[int64]func() *http.Response{
				primaryID: func() *http.Response {
					return errResponse(http.StatusBadGateway, `{"type":"error","error":{"type":"upstream_error","message":"502"}}`, nil)
				},
				backupID: func() *http.Response {
					return errResponse(http.StatusBadGateway, `{"type":"error","error":{"type":"upstream_error","message":"502"}}`, nil)
				},
			},
		}
		h, group := buildHandler(t, cache, []*service.Account{primary, backup}, upstream)

		status := runRequest(t, h, group)
		require.Equal(t, http.StatusBadGateway, status)
		require.Equal(t, primaryID, cache.accountID, "exhausted failover must restore original sticky binding")
	})

	t.Run("transient start lookup error still restores binding seen by scheduler", func(t *testing.T) {
		primary := newAccount(primaryID, 0, nil)
		backup := newAccount(backupID, 1, nil)
		cache := &stickyRollbackTestCache{
			stickyWritebackCache: stickyWritebackCache{
				accountID: primaryID,
				readErr:   context.DeadlineExceeded,
			},
		}
		upstream := &stickyWritebackUpstream{
			responses: map[int64]func() *http.Response{
				primaryID: func() *http.Response {
					return errResponse(http.StatusBadGateway, `{"type":"error","error":{"type":"upstream_error","message":"502"}}`, nil)
				},
				backupID: func() *http.Response {
					return errResponse(http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"backup 400"}}`, nil)
				},
			},
		}
		h, group := buildHandler(t, cache, []*service.Account{primary, backup}, upstream)

		status := runRequest(t, h, group)
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, primaryID, cache.accountID, "scheduler-observed initial binding must be restored even when initial handler lookup errored")
	})

	t.Run("chat completions refreshes TTL on sticky hit and rolls back on backup 400", func(t *testing.T) {
		primary := newAccount(primaryID, 0, nil)
		backup := newAccount(backupID, 1, nil)
		cache := &stickyRollbackTestCache{stickyWritebackCache: stickyWritebackCache{accountID: primaryID}}
		primaryFails := true
		upstream := &stickyWritebackUpstream{
			responses: map[int64]func() *http.Response{
				primaryID: func() *http.Response {
					if primaryFails {
						return errResponse(http.StatusBadGateway, `{"type":"error","error":{"type":"upstream_error","message":"502"}}`, nil)
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       &stickyWritebackBody{Reader: strings.NewReader(compatStreamUsagePartialStream + compatStreamUsageCompletion), finish: func() {}},
					}
				},
				backupID: func() *http.Response {
					return errResponse(http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"backup 400"}}`, nil)
				},
			},
		}
		h, group := buildHandler(t, cache, []*service.Account{primary, backup}, upstream)

		runCC := func() int {
			reqBody := `{"model":"claude-opus-4-6","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"cc sticky rollback test"}]}`
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
			c.Request.Header.Set("Content-Type", "application/json")
			gid := group.ID
			key := &service.APIKey{ID: 9610, UserID: 9611, GroupID: &gid, Group: group, User: &service.User{ID: 9611, Balance: 100}}
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9611})
			h.ChatCompletions(c)
			return rec.Code
		}

		status := runCC()
		require.Equal(t, http.StatusBadRequest, status)
		require.Equal(t, primaryID, cache.accountID, "failed ChatCompletions backup must restore original binding")

		primaryFails = false
		cache.finished = true
		cache.calls = nil
		status = runCC()
		require.Equal(t, http.StatusOK, status)
		require.Len(t, cache.calls, 1, "successful ChatCompletions sticky hit must refresh TTL")
		require.Equal(t, primaryID, cache.calls[0].account)
	})

	t.Run("503 backoff retry returning to primary replaces leftover tentative backup binding", func(t *testing.T) {
		primary := newAccount(primaryID, 0, nil)
		backup := newAccount(backupID, 1, nil)
		cache := &stickyRollbackTestCache{stickyWritebackCache: stickyWritebackCache{accountID: primaryID}}
		primaryAttempts := 0
		upstream := &stickyWritebackUpstream{
			responses: map[int64]func() *http.Response{
				primaryID: func() *http.Response {
					primaryAttempts++
					if primaryAttempts == 1 {
						return errResponse(http.StatusServiceUnavailable, `{"type":"error","error":{"type":"overloaded_error","message":"503"}}`, nil)
					}
					return okResponse()
				},
				backupID: func() *http.Response {
					return errResponse(http.StatusServiceUnavailable, `{"type":"error","error":{"type":"overloaded_error","message":"503"}}`, nil)
				},
			},
		}
		h, group := buildHandler(t, cache, []*service.Account{primary, backup}, upstream)

		status := runRequest(t, h, group)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, []int64{primaryID, backupID, primaryID}, upstream.seen)
		require.Equal(t, primaryID, cache.accountID, "serving primary after 503 backoff retry must replace leftover tentative backup binding")
	})
}
