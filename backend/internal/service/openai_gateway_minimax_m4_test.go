package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestMiniMaxM4ResponsesStreamRecordsMaxAndBillsTokens(t *testing.T) {
	const body = `{"model":"MiniMax-M4","input":"hello","stream":true,"reasoning":{"effort":"max"}}`
	const completed = `{"type":"response.completed","response":{"id":"resp_m4","model":"MiniMax-M4","status":"completed","output":[],"usage":{"input_tokens":1200,"input_tokens_details":{"cached_tokens":800},"output_tokens":300}}}`
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: " + completed + "\n\n")),
	}}
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.cfg.Default.RateMultiplier = 1
	svc.httpUpstream = upstream
	account := &Account{
		ID:       1,
		Platform: PlatformMiniMax,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"account_mode": AccountModePayG,
			"api_protocol": APIProtocolResponses,
			"api_key":      "test-key",
		},
	}

	ctx := context.Background()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	result, err := svc.Forward(ctx, c, account, []byte(body))
	require.NoError(t, err)
	require.Equal(t, "/v1/responses", upstream.lastReq.URL.Path)
	require.Equal(t, "max", gjson.GetBytes(upstream.lastBody, "reasoning.effort").String())

	err = svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
		Result:  result,
		Account: account,
		User:    &User{ID: 21},
		APIKey:  &APIKey{ID: 22, Group: &Group{Platform: PlatformMiniMax, RateMultiplier: 1}},
	})
	require.NoError(t, err)
	log := usageRepo.lastLog
	require.NotNil(t, log)
	require.NotNil(t, billingRepo.lastCmd)
	require.NotNil(t, log.ReasoningEffort)
	assert.Equal(t, "max", *log.ReasoningEffort)
	assert.Equal(t, 400, log.InputTokens)
	assert.Equal(t, 300, log.OutputTokens)
	assert.Equal(t, 800, log.CacheReadTokens)
	assert.InDelta(t, 0.00032, log.InputCost, 1e-12)
	assert.InDelta(t, 0.00093, log.OutputCost, 1e-12)
	assert.InDelta(t, 0.00004, log.CacheReadCost, 1e-12)
	assert.InDelta(t, 0.00129, log.ActualCost, 1e-12)
	assert.InDelta(t, 0.00129, billingRepo.lastCmd.BalanceCost, 1e-12)
}
