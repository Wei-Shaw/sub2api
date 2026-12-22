//go:build unit

package service

import (
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIRequestFilteredGrammar(t *testing.T) {
	for _, body := range []string{
		`{"error":{"code":"request_filtered"}}`,
		`{"error":{"code":"request_rejected","type":"new_api_error","param":"","message":"请求被策略拒绝 (code: request_filtered) (request id: example123)"}}`,
		`{"error":{"code":"request_filtered","type":"invalid_request_error","param":null,"message":"Request filtered"}}`,
		`{"error":{"type":"new_api_error","message":"请求被策略拒绝 (code: request_filtered) (request id: example123)"}}`,
		`{"error":{"type":"new_api_error","message":"请求被策略拒绝 (code: request_filtered)"}}`,
	} {
		require.True(t, isOpenAIRequestFiltered([]byte(body)), body)
	}
	for _, body := range []string{
		`{"error":{"message":"request_filtered"}}`,
		`{"error":{"code":"request_rejected","type":"new_api_error","param":"","message":"请求被策略拒绝 (code: content_filter)"}}`,
		`{"error":{"code":"request_rejected","type":"new_api_error","param":"","message":"请求被策略拒绝 (code: request_filtered) extra"}}`,
		`{"error":{"code":"request_rejected","type":"invalid_request_error","param":"","message":"请求被策略拒绝 (code: request_filtered)"}}`,
		`{"error":{"code":"request_rejected","type":"new_api_error"}}`,
		`{"error":{"type":"invalid_request_error","message":"请求被策略拒绝 (code: request_filtered)"}}`,
		`{"error":{"type":"new_api_error","message":"请求被策略拒绝 (code: request_filtered)."}}`,
		`{"error":{"type":"new_api_error","message":"请求被策略拒绝 (code: request_filtered) (request id: example123) extra"}}`,
		`{"error":{"type":"new_api_error","message":"请求被策略拒绝 (code: request_filtered)","code":"cyber_policy"}}`,
		`{"error":{"code":"request_filtered","code":"content_filter"}}`,
		`{"error":{"code":"request_filtered","type":"content_policy_violation"}}`,
		`{"error":{"code":"request_filtered","message":"content moderation failed"}}`,
		`{"error":{"code":"request_filtered","message":"上下文超长"}}`,
		`{"error":{"type":"new_api_error","message":"内容审核失败 (code: request_filtered)"}}`,
		`{"error":{"code":"request_filtered","param":"input"}}`,
		`{"error":{"code":"request_filtered"},"code":"cyber_policy"}`,
		`{"error":{"code":"request_filtered"}} trailing`,
	} {
		require.False(t, isOpenAIRequestFiltered([]byte(body)), body)
	}
}

func TestOpenAIRequestFilteredReplay(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	body := []byte(`{"model":"example","store":false,"input":[{"role":"user","content":[{"type":"input_text","text":"hello"}]}]}`)
	require.True(t, OpenAIRequestFilteredReplaySafe(c, body))
	for _, raw := range []string{
		`{"input":"hello","previous_response_id":"resp_one"}`,
		`{"input":"hello","model":"gpt-image-1"}`,
		`{"input":"hello","conversation":"conv_one"}`,
		`{"input":"hello","background":true}`,
		`{"input":"hello","instructions":{"encrypted_content":"opaque"}}`,
		`{"input":"hello","client_metadata":{"user":"example"}}`,
		`{"input":"hello","tools":[{"type":"file_search"}]}`,
		`{"input":[{"type":"reasoning","encrypted_content":"opaque"}]}`,
		`{"input":[{"type":"item_reference","id":"msg_one"}]}`,
		`{"input":[{"role":"user","content":[{"type":"input_file","file_id":"file_one"}]}]}`,
		`{"input":[{"role":"assistant","content":"hello","id":"msg_one"}]}`,
		`{"input":"hello","input":[{"type":"function_call_output"}]}`,
	} {
		require.False(t, OpenAIRequestFilteredReplaySafe(c, []byte(raw)), raw)
	}
	MarkResponseCommitted(c)
	require.False(t, OpenAIRequestFilteredReplaySafe(c, body))
}

func TestOpenAIRequestFilteredAuditIndexed(t *testing.T) {
	sink := &OpsSystemLogSink{}
	require.True(t, sink.shouldIndex(&logger.LogEvent{Level: "info", Component: requestFilteredAuditComponent}))
}

// An allowed public alias can map to an upstream model outside the channel.
// This check must run even when the same hydrated pointer reaches both gates.
func TestOpenAIRequestFilteredChannelAdmission(t *testing.T) {
	group := &Group{ID: 10, Platform: PlatformOpenAI}
	cfg := &config.Config{}
	cfg.Gateway.OpenAIRequestFilteredHosts = []string{"b.example"}
	svc := &OpenAIGatewayService{cfg: cfg, channelService: newTestChannelService(makeStandardRepo(Channel{
		ID: 1, Status: StatusActive, GroupIDs: []int64{group.ID}, RestrictModels: true,
		BillingModelSource: BillingModelSourceUpstream,
		ModelPricing:       []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"gpt-4o"}}},
	}, map[int64]string{group.ID: PlatformOpenAI}))}
	for _, target := range []string{"gpt-4o", "o3-mini"} {
		a := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
			GroupIDs: []int64{group.ID}, Credentials: map[string]any{
				"pool_mode": true, "base_url": "https://b.example",
				"model_mapping": map[string]any{"gpt-4.1": target},
			},
		}
		require.Equal(t, target == "gpt-4o", svc.CanForwardOpenAIRequestFilteredRetry(t.Context(), group, a, a, "gpt-4.1", ""), target)
	}
}
