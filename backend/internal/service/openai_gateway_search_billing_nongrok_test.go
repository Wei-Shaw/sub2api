//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestForwardResponses_NonGrokAccountSurfacesSearchCountForBilling
//
// 2026-11-19 主人要求「计费按管理员设置去收」。修前 openai_gateway_forward.go 在
// 带出搜索次数时多了一个 account.IsGrok() 判断 —— 客户实际在用的 A6 OpenAI 渠道
// 不是 Grok，搜索次数被丢掉 → 搜索费记 0，而上游（A6）按每次搜索照收。
// 本用例锁住：非 Grok 账号的原生 search 调用也必须带出次数（价格仍由分组配置决定）。
func TestForwardResponses_NonGrokAccountSurfacesSearchCountForBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"gpt-6.2-astra","input":"search something","tools":[{"type":"web_search"}],"stream":false}`)
	c := adaptiveProtocolTestContext("/v1/responses", body)

	account := ollamaUpstreamTestAccount(PlatformOpenAI, 9911)
	account.Extra[openai_compat.ExtraKeyResponsesMode] = string(openai_compat.ResponsesSupportModeForceResponses)
	require.False(t, account.IsGrok(), "本用例必须走非 Grok 账号，否则测不到这次修复")

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(
			`{"id":"resp_search","object":"response","model":"gpt-6.2-astra","status":"completed","output":[{"type":"web_search_call","id":"ws1","call_id":"c1","status":"completed"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":10,"output_tokens":5}}`,
		)),
	}}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}

	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.SearchCount,
		"非 Grok 账号的原生 search 调用也必须带出次数，否则搜索费漏收")
}
