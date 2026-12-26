//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type interactionsHandlerUpstream struct {
	service.HTTPUpstream
	mu         sync.Mutex
	accountIDs []int64
	respBody   string
}

func (u *interactionsHandlerUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	if req.Body != nil {
		_, _ = io.ReadAll(req.Body)
	}
	u.mu.Lock()
	u.accountIDs = append(u.accountIDs, accountID)
	body := u.respBody
	u.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func (u *interactionsHandlerUpstream) calledAccounts() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.accountIDs...)
}

func TestGeminiV1BetaInteractions_SkipsCodeAssistOAuthAndBills8K(t *testing.T) {
	env := newCachedBillingEnv(t, 500, 901, 902)
	env.group.AllowImageGeneration = true
	// Account 901 has higher priority (smaller Priority value) but is Code Assist OAuth (with project_id).
	env.accounts[901].Type = service.AccountTypeOAuth
	env.accounts[901].Priority = 0
	env.accounts[901].Credentials = map[string]any{"project_id": "code-assist-proj"}

	// Account 902 is a standard Gemini API Key account.
	env.accounts[902].Type = service.AccountTypeAPIKey
	env.accounts[902].Priority = 1
	env.accounts[902].Credentials = map[string]any{
		"api_key":  "gemini-key-902",
		"base_url": "https://generativelanguage.googleapis.com",
	}

	upstream := &interactionsHandlerUpstream{
		respBody: `{
			"id": "v1_int_sticky_902",
			"object": "interaction",
			"model": "gemini-nano-banana-3",
			"status": "completed",
			"outputs": [
				{"type": "image", "mime_type": "image/svg+xml", "data": "PHN2Zz48L3N2Zz4="},
				{"type": "image", "mime_type": "image/png", "data": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="}
			],
			"usage": {"total_input_tokens": 40, "total_output_tokens": 2500}
		}`,
	}
	env.h.geminiCompatService = service.NewGeminiMessagesCompatService(
		&cachedBillingAccountRepo{accounts: env.accounts},
		nil, nil, nil, nil, nil, upstream, nil, &config.Config{},
	)

	rec := env.serve(
		http.MethodPost,
		"/v1beta/interactions",
		`{"model":"models/gemini-nano-banana-3","input":"logo","response_format":{"type":"image","image_size":"8K"}}`,
		nil,
		env.h.GeminiV1BetaInteractions,
	)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{902}, upstream.calledAccounts(), "Code Assist OAuth account must be skipped without upstream call")

	totals := env.waitForUsage(t, 1)
	require.InDelta(t, 0.3402, totals[0], 1e-6, "SVG+PNG preview at 8K should bill 1 image at Nano Banana 3 8K default rate")
	logEntry := env.usage.first()
	require.Equal(t, 1, logEntry.ImageCount)
	require.NotNil(t, logEntry.ImageSize)
	require.Equal(t, service.ImageBillingSize8K, *logEntry.ImageSize)
}

func TestGeminiV1BetaInteractions_OnlyIncompatibleAccountsReturns400(t *testing.T) {
	env := newCachedBillingEnv(t, 500, 901)
	env.group.AllowImageGeneration = true
	env.accounts[901].Type = service.AccountTypeOAuth
	env.accounts[901].Credentials = map[string]any{"project_id": "code-assist-only"}

	upstream := &interactionsHandlerUpstream{respBody: `{}`}
	env.h.geminiCompatService = service.NewGeminiMessagesCompatService(
		&cachedBillingAccountRepo{accounts: env.accounts},
		nil, nil, nil, nil, nil, upstream, nil, &config.Config{},
	)

	rec := env.serve(
		http.MethodPost,
		"/v1beta/interactions",
		`{"model":"gemini-2.5-flash","input":"hello"}`,
		nil,
		env.h.GeminiV1BetaInteractions,
	)

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "No compatible Gemini accounts available for Interactions API")
	require.Empty(t, upstream.calledAccounts())
}

type geminiReservationProbe struct {
	cachedBillingReservationCache
	amount float64
}

func (c *geminiReservationProbe) ReserveInflightBalance(_ context.Context, _ int64, _ string, amount, _ float64, _ time.Duration) (bool, float64, error) {
	c.amount = amount
	return false, 0, nil // Stop at admission, before selecting an account.
}

func TestGeminiHandlersReserveRequestedChannelPrice(t *testing.T) {
	env := newCachedBillingEnv(t, 500, 901)
	env.group.AllowImageGeneration = true
	price := 2.0
	env.group.ModelPricing = []service.ChannelModelPricing{{
		Models: []string{"priced-alias"}, BillingMode: service.BillingModePerRequest, PerRequestPrice: &price,
	}}
	channels := service.NewChannelService(&poolAttemptFakeChannelRepo{
		channels: []service.Channel{{
			ID: 1, Status: service.StatusActive, GroupIDs: []int64{env.group.ID},
			BillingModelSource: service.BillingModelSourceRequested,
			ModelMapping:       map[string]map[string]string{service.PlatformGemini: {"priced-alias": "gemini-nano-banana-3"}},
		}},
		platforms: map[int64]string{env.group.ID: service.PlatformGemini},
	}, nil, nil, nil, nil)
	cfg := &config.Config{}
	cfg.Billing.InflightReservation.Enabled = true
	cache := &geminiReservationProbe{cachedBillingReservationCache: cachedBillingReservationCache{balance: 500}}
	bcs := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(bcs.Stop)
	billing := service.NewBillingService(cfg, nil)
	env.h.billingCacheService = bcs
	env.h.gatewayService = service.NewGatewayService(nil, &fakeGroupRepo{group: env.group}, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		billing, nil, bcs, nil, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, channels, service.NewModelPricingResolver(channels, billing), nil, nil, nil)
	for _, action := range []string{"interactions", "generateContent", "countTokens"} {
		t.Run(action, func(t *testing.T) {
			cache.amount = 0
			const body = `{"model":"priced-alias","input":"hello","candidateCount":3}`
			if action == "interactions" {
				env.serve(http.MethodPost, "/v1beta/interactions", body, nil, env.h.GeminiV1BetaInteractions)
			} else {
				path := "priced-alias:" + action
				env.serve(http.MethodPost, "/v1beta/models/"+path, body, gin.Params{{Key: "modelAction", Value: path}}, env.h.GeminiV1BetaModels)
			}
			want := 3 * price
			if action == "countTokens" {
				want = price
			}
			require.InDelta(t, want, cache.amount, 1e-12)
		})
	}
}
