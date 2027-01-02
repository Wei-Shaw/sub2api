//go:build unit

package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// xAI 对超出上下文窗口的请求回 400，原因只写在顶层 error 字符串里。
const grokInputTooLargeBody = `{"code":"invalid-argument","error":"Failed to start sampling: [input_too_large] The prompt is too long for this model’s context window (612345 tokens > 500000 tokens)"}`

const grokInputTooLargeNoCountsBody = `{"code":"invalid-argument","error":"Failed to start sampling: [input_too_large] The prompt is too long for this model’s context window"}`

const grokGenericInvalidArgumentBody = `{"code":"invalid-argument","error":"Failed to start sampling: invalid tool schema"}`

func TestDetectGrokContextLengthExceeded(t *testing.T) {
	got, ok := detectGrokContextLengthExceeded(http.StatusBadRequest, []byte(grokInputTooLargeBody))
	require.True(t, ok)
	require.Equal(t, "The prompt is too long for this model's context window (612345 tokens > 500000 tokens)", got.Message)
	require.Equal(t, int64(500000), got.Window)

	got, ok = detectGrokContextLengthExceeded(http.StatusBadRequest, []byte(grokInputTooLargeNoCountsBody))
	require.True(t, ok)
	require.Equal(t, "The prompt is too long for this model's context window", got.Message)
	require.Zero(t, got.Window)

	nested := `{"error":{"code":"invalid_argument","message":"[input_too_large] prompt exceeds window (12 tokens > 10 tokens)"}}`
	got, ok = detectGrokContextLengthExceeded(http.StatusBadRequest, []byte(nested))
	require.True(t, ok)
	require.Equal(t, int64(10), got.Window)

	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "generic invalid argument", status: http.StatusBadRequest, body: grokGenericInvalidArgumentBody},
		{name: "context words without the explicit tag", status: http.StatusBadRequest, body: `{"code":"invalid-argument","error":"The prompt is too long for this model’s context window"}`},
		{name: "tag on a non-400", status: http.StatusInternalServerError, body: grokInputTooLargeBody},
		{name: "empty body", status: http.StatusBadRequest, body: ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := detectGrokContextLengthExceeded(tc.status, []byte(tc.body))
			require.False(t, ok)
		})
	}
}

func TestGrokInputTooLargeDoesNotFailoverOrCoolDown(t *testing.T) {
	repo := &grokQuotaAccountRepo{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{ID: 8241, Platform: PlatformGrok, Type: AccountTypeOAuth}

	require.False(t, svc.shouldFailoverGrokUpstreamError(http.StatusBadRequest, []byte(grokInputTooLargeBody)))
	svc.handleGrokAccountUpstreamError(context.Background(), account, http.StatusBadRequest, nil, []byte(grokInputTooLargeBody))
	require.Zero(t, repo.tempUnschedCalls)
	require.Zero(t, repo.rateLimitedCalls)
	require.Zero(t, repo.updateCalls)
}

func TestGrokResponsesInputTooLargeKeepsContextLengthExceeded(t *testing.T) {
	for _, tc := range []struct {
		name           string
		body           string
		upstreamWindow string
		wantMessage    string
		wantWindow     string
	}{
		{
			name:           "upstream window header wins",
			body:           grokInputTooLargeBody,
			upstreamWindow: "2000000",
			wantMessage:    "The prompt is too long for this model's context window (612345 tokens > 500000 tokens)",
			wantWindow:     "2000000",
		},
		{
			name:        "window from the stated limit",
			body:        grokInputTooLargeBody,
			wantMessage: "The prompt is too long for this model's context window (612345 tokens > 500000 tokens)",
			wantWindow:  "500000",
		},
		{
			name:           "invalid upstream header falls back to the stated limit",
			body:           grokInputTooLargeBody,
			upstreamWindow: "0",
			wantMessage:    "The prompt is too long for this model's context window (612345 tokens > 500000 tokens)",
			wantWindow:     "500000",
		},
		{
			name:        "no window anywhere keeps only the code",
			body:        grokInputTooLargeNoCountsBody,
			wantMessage: "The prompt is too long for this model's context window",
			wantWindow:  "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &grokQuotaAccountRepo{}
			svc := &OpenAIGatewayService{accountRepo: repo}
			account := &Account{ID: 8242, Platform: PlatformGrok, Type: AccountTypeOAuth}
			c, rec := newOpenAIUpstreamErrorTestContext(t)
			resp := newOpenAIUpstreamErrorResponse(http.StatusBadRequest, tc.body)
			if tc.upstreamWindow != "" {
				resp.Header.Set("x-grok-context-window", tc.upstreamWindow)
			}

			_, err := svc.handleErrorResponse(context.Background(), resp, c, account, nil, "grok-4.6")

			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
			body := rec.Body.Bytes()
			require.Equal(t, "invalid_request_error", gjson.GetBytes(body, "error.type").String())
			require.Equal(t, "context_length_exceeded", gjson.GetBytes(body, "error.code").String())
			require.Equal(t, tc.wantMessage, gjson.GetBytes(body, "error.message").String())
			require.Equal(t, tc.wantWindow, rec.Header().Get("x-grok-context-window"))
			require.Zero(t, repo.tempUnschedCalls)
			require.Zero(t, repo.rateLimitedCalls)
		})
	}
}

func TestGrokResponsesGenericInvalidArgumentKeepsShape(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{accountRepo: &grokQuotaAccountRepo{}}
	account := &Account{ID: 8243, Platform: PlatformGrok, Type: AccountTypeOAuth}
	c, rec := newOpenAIUpstreamErrorTestContext(t)
	resp := newOpenAIUpstreamErrorResponse(http.StatusBadRequest, grokGenericInvalidArgumentBody)
	resp.Header.Set("x-grok-context-window", "500000")

	_, err := svc.handleErrorResponse(context.Background(), resp, c, account, nil, "grok-4.6")
	require.Error(t, err)

	// 与没有这条识别时一样：通用写法、不补上下文窗口头。
	want := httptest.NewRecorder()
	wantCtx, _ := gin.CreateTestContext(want)
	writeOpenAIUpstreamClientError(wantCtx, http.StatusBadRequest, []byte(grokGenericInvalidArgumentBody), "")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.JSONEq(t, want.Body.String(), rec.Body.String())
	require.NotEqual(t, "context_length_exceeded", gjson.Get(rec.Body.String(), "error.code").String())
	require.Empty(t, rec.Header().Get("x-grok-context-window"))
}

func TestOpenAIAccountInputTooLargeTagIsNotRemapped(t *testing.T) {
	svc := &OpenAIGatewayService{}
	c, rec := newOpenAIUpstreamErrorTestContext(t)
	resp := newOpenAIUpstreamErrorResponse(http.StatusBadRequest, grokInputTooLargeBody)

	_, err := svc.handleErrorResponse(context.Background(), resp, c, newOpenAIUpstreamErrorTestAccount(), nil, "gpt-5")
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.NotEqual(t, "context_length_exceeded", gjson.Get(rec.Body.String(), "error.code").String())
	require.Empty(t, rec.Header().Get("x-grok-context-window"))
}

func TestGrokMessagesAndChatKeepUpstreamContextError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name           string
		body           string
		wantMessage    string
		wantCode       string // /v1/messages only
		wantOpsMessage string
	}{
		{
			name:           "with token counts",
			body:           grokInputTooLargeBody,
			wantMessage:    "The prompt is too long for this model's context window (612345 tokens > 500000 tokens)",
			wantOpsMessage: "Upstream error: 400",
		},
		{
			name:           "without token counts",
			body:           grokInputTooLargeNoCountsBody,
			wantMessage:    "The prompt is too long for this model's context window",
			wantOpsMessage: "Upstream error: 400",
		},
		{
			name:           "text in error.message",
			body:           `{"error":{"message":"xAI: Failed to start sampling: [input_too_large] The prompt is too long for this model’s context window (612,345 tokens > 500,000 tokens)"}}`,
			wantMessage:    "xAI: Failed to start sampling: [input_too_large] The prompt is too long for this model’s context window (612,345 tokens > 500,000 tokens)",
			wantOpsMessage: "xAI: Failed to start sampling: [input_too_large] The prompt is too long for this model’s context window (612,345 tokens > 500,000 tokens)",
		},
		{
			name:           "recognized error.code",
			body:           `{"error":{"code":"invalid_argument","error":"Failed to start sampling: [input_too_large] The prompt is too long for this model’s context window (612345 tokens > 500000 tokens)"}}`,
			wantMessage:    "The prompt is too long for this model's context window (612345 tokens > 500000 tokens)",
			wantCode:       "invalid_argument",
			wantOpsMessage: "Upstream error: 400",
		},
		{
			name:           "other invalid argument",
			body:           grokGenericInvalidArgumentBody,
			wantMessage:    "Upstream error: 400",
			wantOpsMessage: "Upstream error: 400",
		},
	} {
		for _, path := range []string{"/v1/messages", "/v1/chat/completions"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s%s/stream=%t", tc.name, path, stream), func(t *testing.T) {
					account := healthyGrokOAuthGatewayTestAccount(8244, "access-token")
					repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
						accountsByID: map[int64]*Account{account.ID: account},
					}}
					svc := &OpenAIGatewayService{
						httpUpstream:      &httpUpstreamRecorder{resp: newOpenAIUpstreamErrorResponse(http.StatusBadRequest, tc.body)},
						grokTokenProvider: NewGrokTokenProvider(repo, nil),
						accountRepo:       repo,
					}
					request := fmt.Sprintf(`{"model":"grok-4.6","max_tokens":32,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`, stream)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(request))
					c.Set("api_key", &APIKey{ID: 8245})

					forward := svc.ForwardAsAnthropic
					wantBody := `{"type":"error","error":{"type":"invalid_request_error","message":%q}}`
					if tc.wantCode != "" {
						wantBody = `{"type":"error","error":{"type":"invalid_request_error","message":%q,"code":"` + tc.wantCode + `"}}`
					}
					if path == "/v1/chat/completions" {
						forward = svc.ForwardAsChatCompletions
						wantBody = `{"error":{"type":"invalid_request_error","message":%q}}`
					}
					_, err := forward(context.Background(), c, account, []byte(request), "", "")

					require.EqualError(t, err, "upstream error: 400 "+tc.wantOpsMessage)
					require.Equal(t, http.StatusBadRequest, rec.Code)
					require.JSONEq(t, fmt.Sprintf(wantBody, tc.wantMessage), rec.Body.String())
					require.Equal(t, tc.wantOpsMessage, c.GetString(OpsUpstreamErrorMessageKey))
					raw, _ := c.Get(OpsUpstreamErrorsKey)
					events, _ := raw.([]*OpsUpstreamErrorEvent)
					require.NotEmpty(t, events)
					require.Equal(t, tc.wantOpsMessage, events[len(events)-1].Message)
				})
			}
		}
	}
}
