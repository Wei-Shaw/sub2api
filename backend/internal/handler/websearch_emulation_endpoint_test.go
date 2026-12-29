//go:build unit

package handler

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/websearch"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type webSearchRoundTrip func(*http.Request) (*http.Response, error)

func (f webSearchRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const webSearchEndpoint = "web_search_emulation"

func newWebSearchHarness(t *testing.T, accounts []*service.Account, searchFails bool) *compositePoolMessagesHarness {
	t.Helper()
	cfg := &config.Config{RunMode: config.RunModeSimple}
	settings := service.NewSettingService(&staticHandlerSettingRepo{values: map[string]string{
		service.SettingKeyWebSearchEmulationConfig: `{"enabled":true,"providers":[{"type":"tavily","api_key":"k"}]}`,
	}}, cfg)
	t.Cleanup(func() { service.SetWebSearchManager(nil) })
	service.SetWebSearchManager(websearch.NewManagerWithClientForTest(
		[]websearch.ProviderConfig{{Type: websearch.ProviderTypeTavily, APIKey: "k"}},
		&http.Client{Transport: webSearchRoundTrip(func(*http.Request) (*http.Response, error) {
			if searchFails {
				return nil, errors.New("search failed")
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(
				`{"results":[{"title":"Go","url":"https://go.dev/","content":"c"}]}`))}, nil
		})},
	))
	h := newCompositePoolMessagesHarness(t, accounts)
	snapshot := service.NewSchedulerSnapshotService(&platformScopedSchedulerCache{fakeSchedulerCache{accounts: accounts}}, nil, nil, nil, nil)
	billing := service.NewBillingService(cfg, nil)
	h.handler.gatewayService = service.NewGatewayService(nil, &fakeGroupRepo{group: h.group}, h.usageRepo, nil, nil, nil, nil, nil, cfg,
		snapshot, nil, billing, nil, nil, nil, h.gwUpstream, service.NewDeferredService(nil, nil, 0), nil, nil, nil, nil, settings, nil, nil, nil, nil, nil, nil)
	h.handler.openAIGatewayService = service.NewOpenAIGatewayService(nil, h.usageRepo, nil, nil, nil, nil, nil, cfg,
		nil, nil, billing, nil, nil, h.openAIUpstream, service.NewDeferredService(nil, nil, 0), nil, nil, nil, nil, nil, settings, nil)
	h.handler.openAIHandler = &OpenAIGatewayHandler{gatewayService: h.handler.openAIGatewayService}
	return h
}

func webSearchBody(stream bool) string {
	return fmt.Sprintf(
		`{"model":"my-model","max_tokens":64,"stream":%t,"messages":[{"role":"user","content":"go"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`, stream)
}

func TestEmulatedWebSearchRecordsItsOwnEndpoint(t *testing.T) {
	zhipu, zhipuAdaptive := poolKimiAccount(41502, 41011, 0), poolAdaptiveKimiAccount(41503, 41011, 0)
	zhipu.Platform, zhipuAdaptive.Platform = service.PlatformZhipu, service.PlatformZhipu
	for name, account := range map[string]*service.Account{
		"anthropic": poolAnthropicAccount(41501, 41011, 0), "zhipu": zhipu, "zhipu adaptive": zhipuAdaptive,
	} {
		account.Extra = map[string]any{"web_search_emulation": service.WebSearchModeEnabled, "openai_responses_supported": false}
		for _, stream := range []bool{false, true} {
			for _, searchFails := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/stream=%t/fails=%t", name, stream, searchFails), func(t *testing.T) {
					h := newWebSearchHarness(t, []*service.Account{account}, searchFails)
					c, rec := h.newRequest(t, "/v1/messages", webSearchBody(stream), service.PlatformAnthropic, service.PlatformZhipu)
					h.handler.Messages(c)

					require.Empty(t, h.openAIUpstream.snapshot())
					require.Empty(t, h.gwUpstream.snapshot())
					logs := h.usageRepo.snapshot()
					if searchFails {
						require.Empty(t, logs)
						// Operations rows use this value.
						require.Equal(t, webSearchEndpoint, GetUpstreamEndpoint(c, account.Platform))
						return
					}
					require.Contains(t, rec.Body.String(), "https://go.dev/")
					require.Len(t, logs, 1)
					require.NotNil(t, logs[0].UpstreamEndpoint)
					require.Equal(t, webSearchEndpoint, *logs[0].UpstreamEndpoint)
				})
			}
		}
	}
}

func TestEmulatedWebSearchKeepsEndpointOfRecoveredError(t *testing.T) {
	failing, searching := poolAnthropicAccount(41501, 41011, 0), poolAnthropicAccount(41502, 41011, 1)
	failing.Extra = map[string]any{"web_search_emulation": service.WebSearchModeDisabled}
	searching.Extra = map[string]any{"web_search_emulation": service.WebSearchModeEnabled}
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			setupOpsErrorLogTestQueue(t, 2)
			h := newWebSearchHarness(t, []*service.Account{failing, searching}, false)
			h.gwUpstream.respond = func(compositePoolUpstreamCall, int) *http.Response {
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(
					`{"error":{"type":"overloaded_error","message":"overloaded"}}`))}
			}
			c, _ := h.newRequest(t, "/v1/messages", webSearchBody(stream), service.PlatformAnthropic)
			router := gin.New()
			router.Use(OpsErrorLoggerMiddleware(service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)))
			router.POST("/v1/messages", func(rc *gin.Context) {
				rc.Keys = c.Keys
				h.handler.Messages(rc)
			})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, c.Request)

			require.Contains(t, rec.Body.String(), "https://go.dev/")
			calls := h.gwUpstream.snapshot()
			require.NotEmpty(t, calls)
			require.Equal(t, int64(1), OpsErrorLogQueueLength())
			recovered := (<-opsErrorLogQueue).entry
			require.Equal(t, failing.ID, *recovered.AccountID)
			require.Equal(t, calls[0].Path, recovered.UpstreamEndpoint)
			logs := h.usageRepo.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, searching.ID, logs[0].AccountID)
			require.Equal(t, webSearchEndpoint, *logs[0].UpstreamEndpoint)
		})
	}
}
