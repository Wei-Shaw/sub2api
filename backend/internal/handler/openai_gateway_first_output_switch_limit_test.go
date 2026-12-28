//go:build unit

package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type firstOutputSwitchUpstream struct {
	service.HTTPUpstream
	mu        sync.Mutex
	accounts  []int64
	recoverAt int
}

func (u *firstOutputSwitchUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.accounts = append(u.accounts, accountID)
	attempt := len(u.accounts)
	recoverAt := u.recoverAt
	u.mu.Unlock()

	header := http.Header{"Content-Type": []string{"text/event-stream"}}
	if recoverAt > 0 && attempt == recoverAt {
		body := "event: response.created\n" +
			`data: {"type":"response.created","response":{"id":"resp_ok","status":"in_progress"}}` + "\n\n" +
			"event: response.output_text.delta\n" +
			`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"ok"}` + "\n\n" +
			"event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_ok","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}` + "\n\n"
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     header,
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	}

	reader, writer := io.Pipe()
	go func() {
		defer func() { _ = writer.Close() }()
		_, _ = io.WriteString(writer, "event: response.created\n"+
			`data: {"type":"response.created","response":{"id":"resp_stalled","status":"in_progress"}}`+"\n\n")
		<-req.Context().Done()
	}()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     header,
		Body:       reader,
	}, nil
}

func (u *firstOutputSwitchUpstream) callIDs() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.accounts...)
}

func newFirstOutputSwitchLimitHandler(t *testing.T, maxSwitches int, upstream service.HTTPUpstream) *OpenAIGatewayHandler {
	t.Helper()
	gin.SetMode(gin.TestMode)

	repo := &openAIWSFailoverHandlerAccountRepoStub{}
	for i := 1; i <= 4; i++ {
		repo.accounts = append(repo.accounts, service.Account{
			ID:          int64(i),
			Name:        fmt.Sprintf("first-output-account-%d", i),
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Priority:    i,
			Credentials: map[string]any{"api_key": "test-key", "base_url": "https://upstream.example"},
			Extra:       map[string]any{"openai_responses_supported": true},
		})
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.MaxAccountSwitches = 4
	cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 1
	cfg.Gateway.OpenAIFirstOutputTimeoutMaxSwitches = maxSwitches

	logs := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 8)}
	cache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(cache.Stop)
	svc := service.NewOpenAIGatewayService(
		repo, logs, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, cache, upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)
	return NewOpenAIGatewayHandler(
		svc,
		service.NewConcurrencyService(nil),
		cache,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil, nil, nil, nil, cfg,
	)
}

func newFirstOutputSwitchLimitContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	groupID := int64(4244)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.1","input":"hello","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		ID:      444,
		GroupID: &groupID,
		Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive},
		User:    &service.User{ID: 444, Status: service.StatusActive},
	})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 444})
	return c, rec
}

func TestOpenAIFirstOutputSwitchLimitDefaultSwitchesOnce(t *testing.T) {
	upstream := &firstOutputSwitchUpstream{recoverAt: 3}
	h := newFirstOutputSwitchLimitHandler(t, 0, upstream)
	c, rec := newFirstOutputSwitchLimitContext(t)

	h.Responses(c)

	require.Equal(t, []int64{1, 2}, upstream.callIDs(), "zero-value config must keep the default one-switch budget")
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Equal(t, "upstream_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
	require.Equal(t, "Upstream service temporarily unavailable", gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
}

func TestOpenAIFirstOutputSwitchLimitTwoSwitchesRecoversOnThirdAccount(t *testing.T) {
	upstream := &firstOutputSwitchUpstream{recoverAt: 3}
	h := newFirstOutputSwitchLimitHandler(t, 2, upstream)
	c, rec := newFirstOutputSwitchLimitContext(t)

	h.Responses(c)

	require.Equal(t, []int64{1, 2, 3}, upstream.callIDs())
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "resp_ok", gjson.GetBytes(rec.Body.Bytes(), "response.id").String())
	require.Contains(t, rec.Body.String(), "response.completed")
	require.NotContains(t, rec.Body.String(), "response.failed")
}

func TestOpenAIFirstOutputSwitchLimitTwoSwitchesExhaustsAfterThirdTimeout(t *testing.T) {
	upstream := &firstOutputSwitchUpstream{}
	h := newFirstOutputSwitchLimitHandler(t, 2, upstream)
	c, rec := newFirstOutputSwitchLimitContext(t)

	h.Responses(c)

	require.Equal(t, []int64{1, 2, 3}, upstream.callIDs(), "two switches allow at most three attempts")
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Equal(t, "upstream_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
	require.Equal(t, "Upstream service temporarily unavailable", gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
}
