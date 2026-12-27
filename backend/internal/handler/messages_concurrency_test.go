//go:build unit

package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type deniedSlots struct {
	concurrencyCacheMock
	full                                         bool
	userWait, accountWait, userDone, accountDone int
}

func (d *deniedSlots) IncrementWaitCount(context.Context, int64, int) (bool, error) {
	d.userWait++
	return !d.full, nil
}

func (d *deniedSlots) IncrementAccountWaitCount(context.Context, int64, int) (bool, error) {
	d.accountWait++
	return !d.full, nil
}

func (d *deniedSlots) DecrementWaitCount(context.Context, int64) error {
	d.userDone++
	return nil
}

func (d *deniedSlots) DecrementAccountWaitCount(context.Context, int64) error {
	d.accountDone++
	return nil
}

func serveSlotDenial(t *testing.T, path string, stream, account, full bool) *httptest.ResponseRecorder {
	t.Helper()
	cache := &deniedSlots{full: full}
	cache.acquireUserSlotFn = func(context.Context, int64, int, string) (bool, error) { return account, nil }
	slots := service.NewConcurrencyService(cache)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Concurrency.PingInterval = 17 // Exactly one ping before the 30s deadline.
	cfg.Gateway.Scheduling.FallbackWaitTimeout = 30 * time.Second
	cfg.Gateway.Scheduling.FallbackMaxWaiting = 10
	repo := &preContentFailoverAccountRepo{&grokCredentialHandlerRepo{accounts: preContentAccounts(1)}}
	upstream := &preContentFailoverUpstream{}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	defer billing.Stop()
	gateway := service.NewOpenAIGatewayService(
		repo, nil, nil, nil, nil, nil, nil, cfg, nil, slots,
		service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, slots, billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	groupID := int64(9101)
	key := &service.APIKey{
		ID: 9102, GroupID: &groupID,
		User:  &service.User{ID: 9103, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true},
	}
	c.Set(string(middleware.ContextKeyAPIKey), key)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID, Concurrency: 1})
	body := fmt.Sprintf(`{"model":"gpt-5.4","max_tokens":32,"messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
	if path == "/v1/responses" {
		body = fmt.Sprintf(`{"model":"gpt-5.4","input":"hi","stream":%t}`, stream)
	}
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	// Advance only the request clock, not the services' background workers.
	synctest.Test(t, func(t *testing.T) {
		switch path {
		case "/v1/messages":
			h.Messages(c)
		case "/v1/chat/completions":
			h.ChatCompletions(c)
		case "/v1/responses":
			h.Responses(c)
		}
	})
	t.Logf("HTTP %d %s: %q", rec.Code, rec.Result().Header.Get("Content-Type"), rec.Body.String())
	require.Zero(t, upstream.calls())
	require.Zero(t, cache.releaseAccountCalled)
	waited := 1
	if full {
		waited = 0
	}
	if account {
		require.Equal(t, int32(1), cache.releaseUserCalled)
		require.Equal(t, []int{0, 1, 0, waited}, []int{cache.userWait, cache.accountWait, cache.userDone, cache.accountDone})
	} else {
		require.Zero(t, cache.releaseUserCalled)
		require.Equal(t, []int{1, 0, waited, 0}, []int{cache.userWait, cache.accountWait, cache.userDone, cache.accountDone})
	}
	if stream && !full {
		se, ok := service.GetOpsStreamError(c)
		require.True(t, ok)
		require.Equal(t, http.StatusTooManyRequests, se.IntendedStatus)
		require.Equal(t, "rate_limit_error", se.ErrType)
	}
	return rec
}

func TestMessagesConcurrency(t *testing.T) {
	for _, slot := range []string{"account", "user"} {
		for _, tc := range []struct {
			name         string
			stream, full bool
		}{{"stream_timeout", true, false}, {"queue_full", true, true}, {"nonstream_timeout", false, false}} {
			t.Run(slot+"/"+tc.name, func(t *testing.T) {
				rec := serveSlotDenial(t, "/v1/messages", tc.stream, slot == "account", tc.full)
				data := rec.Body.String()
				ct := rec.Result().Header.Get("Content-Type")
				if tc.stream && !tc.full {
					require.Equal(t, http.StatusOK, rec.Code)
					require.Contains(t, ct, "text/event-stream")
					prefix := string(SSEPingFormatComment) + "event: error\ndata: "
					require.True(t, strings.HasPrefix(data, prefix) && strings.HasSuffix(data, "\n\n"), "%q", data)
					data = strings.TrimSuffix(strings.TrimPrefix(data, prefix), "\n\n")
				} else {
					require.Equal(t, http.StatusTooManyRequests, rec.Code)
					require.Contains(t, ct, "application/json")
				}
				code, msg := gatewayConcurrencyLimitCode, "Concurrency limit exceeded for "+slot+", please retry later"
				if tc.full {
					code, msg = gatewayQueueFullCode, "Too many pending requests, please retry later"
				}
				require.JSONEq(t, fmt.Sprintf(`{"type":"error","error":{"type":"rate_limit_error","code":%q,"message":%q}}`, code, msg), data)
			})
		}
	}
}
