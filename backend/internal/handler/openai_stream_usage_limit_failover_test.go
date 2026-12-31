//go:build unit

package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func usageLimitOAuthAccounts(count int) []service.Account {
	accounts := preContentAccounts(count)
	for i := range accounts {
		accounts[i].Name = "openai-oauth"
		accounts[i].Type = service.AccountTypeOAuth
		accounts[i].Credentials = map[string]any{"access_token": "test-token", "chatgpt_account_id": "test-account"}
	}
	return accounts
}

func TestOpenAIMessagesUsageLimitFailover(t *testing.T) {
	const (
		streamUsageLimit = `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"usage_limit_reached","message":"The usage limit has been reached"}}}` + "\n\n"
		httpUsageLimit   = `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached"}}`
	)
	streamFailure := func(frame string) func() *http.Response {
		return func() *http.Response {
			return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerCreated + frame)))
		}
	}
	httpFailure := func() *http.Response {
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(httpUsageLimit)),
		}
	}

	for _, tt := range []struct {
		name     string
		accounts int
		failures int
		failure  func() *http.Response
		wantHits []int64
	}{
		{
			// 换号上限沿用常规配置：第五个账号健康时请求必须成功，不能在三个账号后终止。
			name: "stream usage limit switches past the oauth 429 account cap", accounts: 5, failures: 4,
			failure: streamFailure(streamUsageLimit), wantHits: []int64{9201, 9202, 9203, 9204, 9205},
		},
		{
			name: "http usage limit without reset switches immediately", accounts: 2, failures: 1,
			failure: httpFailure, wantHits: []int64{9201, 9202},
		},
		{
			name: "ordinary stream rate limit still retries the same account", accounts: 2, failures: 1,
			failure: streamFailure(preContentRateLimitFailed), wantHits: []int64{9201, 9201},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec, upstream := serveMessagesScenario(t, preContentFailoverScenario{
				accounts:    usageLimitOAuthAccounts(tt.accounts),
				maxSwitches: 10,
				respond: func(call int) (*http.Response, error) {
					if call <= tt.failures {
						return tt.failure(), nil
					}
					return preContentSSEResponse(io.NopCloser(strings.NewReader(preContentHandlerSuccess))), nil
				},
			})

			body := rec.Body.String()
			require.Equal(t, tt.wantHits, upstream.hits, "body: %q", body)
			require.Equal(t, http.StatusOK, rec.Code, "body: %q", body)
			require.Contains(t, body, "answer from second account")
		})
	}
}
