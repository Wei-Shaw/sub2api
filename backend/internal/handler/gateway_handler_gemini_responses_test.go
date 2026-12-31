//go:build unit

package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type geminiResponsesHandlerUpstreamStub struct {
	mu      sync.Mutex
	urls    []string
	bodies  [][]byte
	respond func(call int, req *http.Request, body []byte) *http.Response
}

func (u *geminiResponsesHandlerUpstreamStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	u.mu.Lock()
	idx := len(u.bodies)
	u.urls = append(u.urls, req.URL.String())
	u.bodies = append(u.bodies, body)
	u.mu.Unlock()
	return u.respond(idx, req, body), nil
}

func (u *geminiResponsesHandlerUpstreamStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func TestGatewayHandlerResponses_RoutesGeminiGroupNativelyWithPreviousResponseID(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		groupID   = int64(9501)
		accountID = int64(9511)
	)
	group := &service.Group{
		ID:       groupID,
		Hydrated: true,
		Platform: service.PlatformGemini,
		Status:   service.StatusActive,
	}
	account := &service.Account{
		ID:            accountID,
		Name:          "gemini-165",
		Platform:      service.PlatformGemini,
		Type:          service.AccountTypeAPIKey,
		Status:        service.StatusActive,
		Schedulable:   true,
		Concurrency:   2,
		AccountGroups: []service.AccountGroup{{AccountID: accountID, GroupID: groupID}},
		Credentials: map[string]any{
			"api_key":  "google-key",
			"base_url": "https://generativelanguage.googleapis.com",
		},
	}

	upstream := &geminiResponsesHandlerUpstreamStub{
		respond: func(call int, _ *http.Request, _ []byte) *http.Response {
			reply := "Remembered 777."
			if call == 1 {
				reply = "The number was 777."
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"role":"model","parts":[{"text":"` + reply + `"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":5}}`)),
			}
		},
	}

	cfg := &config.Config{
		RunMode: config.RunModeSimple,
		Security: config.SecurityConfig{
			URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true},
		},
	}
	schedulerCache := &groupScopedSchedulerCache{fakeSchedulerCache: &fakeSchedulerCache{accounts: []*service.Account{account}}}
	groupRepo := &groupMapRepo{fakeGroupRepo: &fakeGroupRepo{}, groups: map[int64]*service.Group{groupID: group}}
	snapshot := service.NewSchedulerSnapshotService(schedulerCache, nil, nil, nil, nil)
	gatewayService := service.NewGatewayService(
		nil, groupRepo, nil, nil, nil, nil, nil, nil, nil,
		snapshot,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	geminiCompat := service.NewGeminiMessagesCompatService(nil, groupRepo, nil, snapshot, nil, nil, upstream, nil, cfg)
	billingCacheService := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheService.Stop)

	h := &GatewayHandler{
		gatewayService:           gatewayService,
		geminiCompatService:      geminiCompat,
		billingCacheService:      billingCacheService,
		concurrencyHelper:        NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
		maxAccountSwitches:       1,
		maxAccountSwitchesGemini: 2,
		cfg:                      cfg,
	}

	gid := groupID
	apiKey := &service.APIKey{
		ID: 9520, UserID: 9530, GroupID: &gid, Group: group, Status: service.StatusActive,
		User: &service.User{ID: 9530, Concurrency: 10, Balance: 100},
	}

	postResponses := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx := context.WithValue(context.Background(), ctxkey.Group, group)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		c.Request = req
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9530, Concurrency: 10})
		h.Responses(c)
		return rec
	}

	rec1 := postResponses(`{"model":"gemini-4-hydrogen","input":"Remember number 777","store":true}`)
	require.Equal(t, http.StatusOK, rec1.Code, rec1.Body.String())
	resp1ID := gjson.Get(rec1.Body.String(), "id").String()
	require.NotEmpty(t, resp1ID)

	rec2 := postResponses(`{"model":"gemini-4-hydrogen","previous_response_id":"` + resp1ID + `","input":"What was the number?"}`)
	require.Equal(t, http.StatusOK, rec2.Code, rec2.Body.String())
	require.Equal(t, "The number was 777.", gjson.Get(rec2.Body.String(), "output.0.content.0.text").String())

	require.Len(t, upstream.urls, 2)
	require.Contains(t, upstream.urls[0], "/v1beta/models/gemini-4-hydrogen:generateContent")
	require.Contains(t, upstream.urls[1], "/v1beta/models/gemini-4-hydrogen:generateContent")
	require.Len(t, gjson.GetBytes(upstream.bodies[1], "contents").Array(), 3)
	require.Equal(t, "Remember number 777", gjson.GetBytes(upstream.bodies[1], "contents.0.parts.0.text").String())
	require.Equal(t, "Remembered 777.", gjson.GetBytes(upstream.bodies[1], "contents.1.parts.0.text").String())
	require.Equal(t, "What was the number?", gjson.GetBytes(upstream.bodies[1], "contents.2.parts.0.text").String())
}
