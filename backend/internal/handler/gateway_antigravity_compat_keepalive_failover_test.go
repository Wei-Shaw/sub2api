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
	"testing/iotest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type agyCompatKeepaliveUpstream struct {
	mu       sync.Mutex
	accounts []int64
	respond  func(call int, accountID int64) (*http.Response, error)
}

func (u *agyCompatKeepaliveUpstream) Do(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.accounts = append(u.accounts, accountID)
	call := len(u.accounts)
	u.mu.Unlock()
	return u.respond(call, accountID)
}

func (u *agyCompatKeepaliveUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func (u *agyCompatKeepaliveUpstream) accountCalls() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.accounts...)
}

type agyCompatTempUnscheduleRepo struct {
	service.AccountRepository
	mu              sync.Mutex
	tempUnscheduled []int64
}

func (r *agyCompatTempUnscheduleRepo) SetTempUnschedulable(_ context.Context, id int64, _ time.Time, _ string) error {
	r.mu.Lock()
	r.tempUnscheduled = append(r.tempUnscheduled, id)
	r.mu.Unlock()
	return nil
}

func (r *agyCompatTempUnscheduleRepo) tempUnscheduledIDs() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.tempUnscheduled...)
}

type agyCompatKeepaliveNotifyingWriter struct {
	gin.ResponseWriter
	once sync.Once
	ping chan struct{}
}

func (w *agyCompatKeepaliveNotifyingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if strings.Contains(string(p), ": ping\n\n") {
		w.once.Do(func() { close(w.ping) })
	}
	return n, err
}

func newAgyCompatOAuthAccount(id, groupID int64, priority int) *service.Account {
	return &service.Account{
		ID:            id,
		Name:          "antigravity-oauth",
		Platform:      service.PlatformAntigravity,
		Type:          service.AccountTypeOAuth,
		Status:        service.StatusActive,
		Schedulable:   true,
		Concurrency:   2,
		Priority:      priority,
		AccountGroups: []service.AccountGroup{{AccountID: id, GroupID: groupID}},
		Credentials: map[string]any{
			"access_token": "oauth-token",
			"project_id":   "project-9909",
			"model_mapping": map[string]any{
				"gemini-3.1-pro-high": "gemini-3.1-pro-high",
			},
		},
	}
}

func agyCompatSSESuccessResponse(text string) *http.Response {
	body := `data: {"response":{"responseId":"resp_ok","candidates":[{"content":{"parts":[{"text":"` + text + `"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4}}}` + "\n\n"
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func agyCompatPostKeepaliveEmptyResponse(pingCh <-chan struct{}) *http.Response {
	pr, pw := io.Pipe()
	go func() {
		_, _ = io.WriteString(pw, `data: {"response":{"candidates":[{"content":{"parts":[{"thoughtSignature":"sig_only","text":""}]}}]}}`+"\n\n")
		select {
		case <-pingCh:
		case <-time.After(3 * time.Second):
		}
		_ = pw.Close()
	}()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       pr,
	}
}

type agyCompatEndpointSpec struct {
	name          string
	path          string
	body          string
	successMarker string
	errorMarker   string
	invoke        func(h *GatewayHandler, c *gin.Context)
}

func agyCompatEndpointSpecs() []agyCompatEndpointSpec {
	return []agyCompatEndpointSpec{
		{
			name:          "chat_completions",
			path:          "/v1/chat/completions",
			body:          `{"model":"gemini-3.1-pro-high","stream":true,"messages":[{"role":"user","content":"hello"}]}`,
			successMarker: "data: [DONE]",
			errorMarker:   "event: error\n",
			invoke:        func(h *GatewayHandler, c *gin.Context) { h.ChatCompletions(c) },
		},
		{
			name:          "responses",
			path:          "/v1/responses",
			body:          `{"model":"gemini-3.1-pro-high","stream":true,"input":"hello"}`,
			successMarker: "event: response.completed",
			errorMarker:   "event: response.failed\n",
			invoke:        func(h *GatewayHandler, c *gin.Context) { h.Responses(c) },
		},
	}
}

func runAgyCompatKeepaliveScenario(
	t *testing.T,
	spec agyCompatEndpointSpec,
	accounts []*service.Account,
	maxSwitches int,
	respond func(call int, accountID int64, pingCh <-chan struct{}) (*http.Response, error),
) (*httptest.ResponseRecorder, *agyCompatKeepaliveUpstream, *agyCompatTempUnscheduleRepo) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	const groupID = int64(9909)
	group := &service.Group{
		ID:       groupID,
		Hydrated: true,
		Platform: service.PlatformAntigravity,
		Status:   service.StatusActive,
	}

	cfg := &config.Config{
		RunMode: config.RunModeSimple,
		Gateway: config.GatewayConfig{
			StreamKeepaliveInterval:   1,
			StreamDataIntervalTimeout: 30,
		},
	}
	settings := service.NewSettingService(&staticHandlerSettingRepo{}, cfg)
	accountRepo := &agyCompatTempUnscheduleRepo{}
	pingCh := make(chan struct{})
	upstream := &agyCompatKeepaliveUpstream{
		respond: func(call int, accountID int64) (*http.Response, error) {
			return respond(call, accountID, pingCh)
		},
	}
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: accounts}, nil, nil, nil, nil)
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)

	h := &GatewayHandler{
		gatewayService: service.NewGatewayService(
			accountRepo, &fakeGroupRepo{group: group}, &compositePoolUsageLogRepo{}, nil, nil, nil, nil, nil, cfg,
			snapshot, nil, service.NewBillingService(cfg, nil), nil, nil, nil, upstream,
			service.NewDeferredService(nil, nil, 0), nil, nil, nil, nil, settings, nil, nil, nil, nil, nil, nil,
		),
		antigravityGatewayService: service.NewAntigravityGatewayService(
			accountRepo, nil, snapshot, service.NewAntigravityTokenProvider(nil, nil, nil), nil, upstream, settings, nil,
		),
		billingCacheService: billingCache,
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
		maxAccountSwitches:  maxSwitches,
		cfg:                 cfg,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Writer = &agyCompatKeepaliveNotifyingWriter{ResponseWriter: c.Writer, ping: pingCh}
	gid := groupID
	apiKey := &service.APIKey{
		ID: 9910, UserID: 9920, GroupID: &gid, Group: group, Status: service.StatusActive,
		User: &service.User{ID: 9920, Concurrency: 10, Balance: 100},
	}
	req := httptest.NewRequest(http.MethodPost, spec.path, bytes.NewBufferString(spec.body))
	req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, group))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9920, Concurrency: 10})

	spec.invoke(h, c)
	return rec, upstream, accountRepo
}

func TestGatewayAntigravityCompatPostKeepaliveEmptyStream_SameAccountRetrySucceeds(t *testing.T) {
	for _, spec := range agyCompatEndpointSpecs() {
		t.Run(spec.name, func(t *testing.T) {
			accounts := []*service.Account{newAgyCompatOAuthAccount(101, 9909, 1)}
			rec, upstream, accountRepo := runAgyCompatKeepaliveScenario(
				t, spec, accounts, 1,
				func(call int, _ int64, pingCh <-chan struct{}) (*http.Response, error) {
					if call == 1 {
						return agyCompatPostKeepaliveEmptyResponse(pingCh), nil
					}
					return agyCompatSSESuccessResponse("recovered on same account"), nil
				},
			)

			body := rec.Body.String()
			require.Equal(t, []int64{101, 101}, upstream.accountCalls(), "body=%q", body)
			require.Empty(t, accountRepo.tempUnscheduledIDs())
			require.Equal(t, http.StatusOK, rec.Code)
			require.True(t, strings.HasPrefix(body, ": ping\n\n"), "body=%q", body)
			require.Contains(t, body, "recovered on same account")
			require.Contains(t, body, spec.successMarker)
			require.NotContains(t, body, spec.errorMarker)
			require.NotContains(t, body, `"upstream_error"`)
			requireNoBareJSONLine(t, body)
		})
	}
}

func TestGatewayAntigravityCompatPostKeepaliveEmptyStream_FailoverToSecondAccountWithoutTempUnschedule(t *testing.T) {
	for _, spec := range agyCompatEndpointSpecs() {
		t.Run(spec.name, func(t *testing.T) {
			accounts := []*service.Account{
				newAgyCompatOAuthAccount(201, 9909, 1),
				newAgyCompatOAuthAccount(202, 9909, 2),
			}
			rec, upstream, accountRepo := runAgyCompatKeepaliveScenario(
				t, spec, accounts, 2,
				func(call int, accountID int64, pingCh <-chan struct{}) (*http.Response, error) {
					if call == 1 {
						return agyCompatPostKeepaliveEmptyResponse(pingCh), nil
					}
					if accountID == 201 {
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
							Body:       io.NopCloser(strings.NewReader(`data: {"response":{"usageMetadata":{"promptTokenCount":5}}}` + "\n\n")),
						}, nil
					}
					return agyCompatSSESuccessResponse("recovered on second account"), nil
				},
			)

			body := rec.Body.String()
			require.Equal(t, []int64{201, 201, 201, 201, 202}, upstream.accountCalls(), "body=%q", body)
			require.Empty(t, accountRepo.tempUnscheduledIDs(), "empty compat stream must not temp-unschedule account")
			require.Equal(t, http.StatusOK, rec.Code)
			require.True(t, strings.HasPrefix(body, ": ping\n\n"), "body=%q", body)
			require.Contains(t, body, "recovered on second account")
			require.Contains(t, body, spec.successMarker)
			require.NotContains(t, body, spec.errorMarker)
			require.NotContains(t, body, `"upstream_error"`)
			requireNoBareJSONLine(t, body)
		})
	}
}

func TestGatewayAntigravityCompatPostKeepaliveEmptyStream_ExhaustedEmitsSingleSSEError(t *testing.T) {
	for _, spec := range agyCompatEndpointSpecs() {
		t.Run(spec.name, func(t *testing.T) {
			accounts := []*service.Account{newAgyCompatOAuthAccount(301, 9909, 1)}
			rec, upstream, accountRepo := runAgyCompatKeepaliveScenario(
				t, spec, accounts, 1,
				func(call int, _ int64, pingCh <-chan struct{}) (*http.Response, error) {
					if call == 1 {
						return agyCompatPostKeepaliveEmptyResponse(pingCh), nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
					}, nil
				},
			)

			body := rec.Body.String()
			require.Equal(t, []int64{301, 301, 301, 301}, upstream.accountCalls(), "body=%q", body)
			require.Empty(t, accountRepo.tempUnscheduledIDs())
			require.Equal(t, http.StatusOK, rec.Code)
			require.True(t, strings.HasPrefix(body, ": ping\n\n"), "body=%q", body)
			require.Equal(t, 1, strings.Count(body, spec.errorMarker), "expected exactly one terminal SSE error frame: %q", body)
			require.Equal(t, 1, strings.Count(body, "data: "), "expected exactly one SSE data frame: %q", body)
			require.Contains(t, body, "All available accounts exhausted")
			requireNoBareJSONLine(t, body)
		})
	}
}

func TestGatewayAntigravityCompatStreamAfterMeaningfulContent_DoesNotRetryOrFailover(t *testing.T) {
	for _, spec := range agyCompatEndpointSpecs() {
		t.Run(spec.name, func(t *testing.T) {
			accounts := []*service.Account{
				newAgyCompatOAuthAccount(401, 9909, 1),
				newAgyCompatOAuthAccount(402, 9909, 2),
			}
			rec, upstream, _ := runAgyCompatKeepaliveScenario(
				t, spec, accounts, 2,
				func(_ int, _ int64, _ <-chan struct{}) (*http.Response, error) {
					partial := `data: {"response":{"responseId":"resp_partial","candidates":[{"content":{"parts":[{"text":"partial content"}]}}]}}` + "\n\n"
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
						Body:       io.NopCloser(io.MultiReader(strings.NewReader(partial), iotest.ErrReader(io.ErrUnexpectedEOF))),
					}, nil
				},
			)

			body := rec.Body.String()
			require.Equal(t, []int64{401}, upstream.accountCalls(), "stream with meaningful content must not retry or fail over: %q", body)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, body, "partial content")
			require.Contains(t, body, "stream_read_error")
			require.Equal(t, 1, strings.Count(body, "stream_read_error"), "must emit only one error frame: %q", body)
			require.NotContains(t, body, "Upstream request failed")
			requireNoBareJSONLine(t, body)
		})
	}
}

func TestGatewayAntigravityCompatPostKeepaliveEmptyStream_SecondAccountHTTPErrorEmitsSingleSSE(t *testing.T) {
	for _, spec := range agyCompatEndpointSpecs() {
		t.Run(spec.name, func(t *testing.T) {
			accounts := []*service.Account{
				newAgyCompatOAuthAccount(501, 9909, 1),
				newAgyCompatOAuthAccount(502, 9909, 2),
			}
			rec, upstream, _ := runAgyCompatKeepaliveScenario(
				t, spec, accounts, 2,
				func(call int, accountID int64, pingCh <-chan struct{}) (*http.Response, error) {
					if call == 1 {
						return agyCompatPostKeepaliveEmptyResponse(pingCh), nil
					}
					if accountID == 501 {
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
							Body:       io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusBadRequest,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"invalid tool argument"}}`)),
					}, nil
				},
			)

			body := rec.Body.String()
			require.Equal(t, []int64{501, 501, 501, 501, 502}, upstream.accountCalls(), "body=%q", body)
			require.Equal(t, http.StatusOK, rec.Code)
			require.True(t, strings.HasPrefix(body, ": ping\n\n"), "body=%q", body)
			require.Contains(t, body, `"upstream_error"`)
			require.Equal(t, 1, strings.Count(body, "data: "), "expected exactly one SSE error frame: %q", body)
			if spec.name == "responses" {
				require.Equal(t, 1, strings.Count(body, "event: response.failed\n"), "body=%q", body)
			}
			requireNoBareJSONLine(t, body)
		})
	}
}
