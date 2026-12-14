//go:build unit

package service

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 诊断规则的行为（2026-12-11 主人：「所有错误都要管理员一眼看懂」）。
//
// 每条用例都用**线上真实出现过的报错原文**，断言的是「责任方 + 分类键」——
// 至于文案本身由人写，不该被测试锁死。
func TestDiagnoseOpsError_CoversRealIncidents(t *testing.T) {
	cases := []struct {
		name      string
		detail    *OpsErrorLogDetail
		wantKey   string
		wantOwner string
	}{
		{
			name: "上游嫌请求体缺字段（探针缺 model）",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "upstream_error", StatusCode: 400,
				Message: `upstream HTTP 400: {"error":{"message":"请求参数不正确，请检查请求体后重试。原因：请求中存在目标接口不支持的字段、缺少必填字段"}}`,
			}},
			wantKey: "upstream_bad_request", wantOwner: opsOwnerUpstream,
		},
		{
			name: "客户端没把请求体发完",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "invalid_request_error", StatusCode: 400, Message: "Failed to read request body",
			}},
			wantKey: "client_body_read_failed", wantOwner: opsOwnerClient,
		},
		{
			name: "客户余额不足",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "api_error", StatusCode: 403, Owner: "client", Message: "Insufficient account balance",
			}},
			wantKey: "insufficient_balance", wantOwner: opsOwnerClient,
		},
		{
			name: "我们自己取消（重启容器时在飞的探针）",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "probe_failed", Message: `do request: Post "https://api.a6api.vip/v1/responses": context canceled`,
			}},
			wantKey: "self_canceled", wantOwner: opsOwnerPlatform,
		},
		{
			name: "探针超时",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "probe_failed", Message: `do request: Post "https://a6api666.top/v1/responses": http2: timeout awaiting response headers`,
			}},
			wantKey: "upstream_timeout", wantOwner: opsOwnerUpstream,
		},
		{
			name: "上游池子熔断",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "upstream_error", StatusCode: 503,
				Message: `upstream HTTP 503: {"error":{"message":"订阅路由候选被熔断保护拦截"}}`,
			}},
			wantKey: "upstream_pool_empty", wantOwner: opsOwnerUpstream,
		},
		{
			name: "没有任何账号能提供这个模型",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "api_error", StatusCode: 503,
				Message: "No available accounts: no available accounts supporting model: gpt-6.2-sol",
			}},
			wantKey: "no_available_account", wantOwner: opsOwnerPlatform,
		},
		{
			name: "所有账号都试过且失败",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "api_error", StatusCode: 502, Message: "All available accounts exhausted",
			}},
			wantKey: "accounts_exhausted", wantOwner: opsOwnerPlatform,
		},
		{
			name: "上游封了我们的 key",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "upstream_error", StatusCode: 502, Message: "Upstream access forbidden, please contact administrator",
			}},
			wantKey: "upstream_forbidden", wantOwner: opsOwnerUpstream,
		},
		{
			name: "探针收到 200 但正文为空",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "probe_failed", StatusCode: 200, Message: "reply-mode: upstream returned 2xx with empty text",
			}},
			wantKey: "probe_empty_text", wantOwner: opsOwnerUpstream,
		},
		{
			name: "复合分组路由解析失败",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "api_error", StatusCode: 500, Message: "Failed to resolve composite model route",
			}},
			wantKey: "composite_route_failed", wantOwner: opsOwnerPlatform,
		},
		{
			// 4xx 但没命中任何具体规则 → 归到「请求被拒绝」，责任方是客户。这是有意义的一档，
			// 不该掉进「未分类」。
			name: "未知的 4xx",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "api_error", StatusCode: 418, Message: "something brand new from upstream",
			}},
			wantKey: "request_rejected", wantOwner: opsOwnerClient,
		},
		{
			// 没有状态码、原文也没命中 → 诚实地返回「未分类」，并请管理员把原文发回来补规则。
			name: "认不出来就诚实说认不出来",
			detail: &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{
				Type: "internal_error", Message: "totally unknown failure mode",
			}},
			wantKey: "unclassified", wantOwner: opsOwnerUnknown,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := DiagnoseOpsError(c.detail)
			require.Equal(t, c.wantKey, got.Key)
			require.Equal(t, c.wantOwner, got.Owner)
			require.NotEmpty(t, got.Title)
			require.NotEmpty(t, got.Cause)
			require.NotEmpty(t, got.Action)
		})
	}
}

// 把诊断结果按「详情页会怎么显示」打印出来 —— 给主人看的样例，不是断言。
//
// 用 go test -run TestDiagnoseOpsError_PrintExample -v 查看。
func TestDiagnoseOpsError_PrintExample(t *testing.T) {
	samples := []*OpsErrorLogDetail{
		// 全部取自生产库真实记录（2026-11-11 ~ 12-11）
		{OpsErrorLog: OpsErrorLog{
			Type: "probe_failed", Model: "gpt-6.2-astra", Platform: "openai",
			Message: `do request: Post "https://api.a6api.vip/v1/responses": context canceled`,
		}},
		{OpsErrorLog: OpsErrorLog{
			Type: "upstream_error", StatusCode: 400, Platform: "openai", Model: "gpt-5.6-luna",
			Message: `upstream HTTP 400: {"error":{"message":"请求参数不正确，请检查请求体后重试。原因：请求中存在目标接口不支持的字段、缺少必填字段，或 JSON 格式不完整。"}}`,
		}},
		{OpsErrorLog: OpsErrorLog{
			Type: "invalid_request_error", StatusCode: 400,
			Message: "Failed to read request body",
		}},
		{OpsErrorLog: OpsErrorLog{
			Type: "api_error", StatusCode: 403, Owner: "client", Message: "Insufficient account balance",
		}},
		{OpsErrorLog: OpsErrorLog{
			Type: "probe_failed", StatusCode: 0, Model: "gpt-6-sol",
			Message: `do request: Post "https://a6api666.top/v1/responses": http2: timeout awaiting response headers`,
		}},
		{OpsErrorLog: OpsErrorLog{
			Type: "upstream_error", StatusCode: 503,
			Message: `upstream HTTP 503: {"error":{"message":"订阅路由候选被熔断保护拦截。原因：您订阅的..."}}`,
		}},
		{OpsErrorLog: OpsErrorLog{
			Type: "api_error", StatusCode: 503, Model: "gpt-6.2-sol",
			Message: "No available accounts: no available accounts supporting model: gpt-6.2-sol",
		}},
		{OpsErrorLog: OpsErrorLog{
			Type: "api_error", StatusCode: 502, Message: "All available accounts exhausted",
		}},
		{OpsErrorLog: OpsErrorLog{
			Type: "upstream_error", StatusCode: 502, Message: "Upstream access forbidden, please contact administrator",
		}},
	}

	for i, s := range samples {
		d := DiagnoseOpsError(s)
		fmt.Printf("\n=== 样例 %d：%s / %s / HTTP %d ===\n", i+1, s.Model, s.Type, s.StatusCode)
		fmt.Printf("【责任方】%s\n【分类】%s\n【原因】%s\n【怎么办】%s\n【严重度】%s\n",
			d.Owner, d.Title, d.Cause, d.Action, d.Severity)
	}
}

// 「模型没有账号可服务」要被飞书主动告警（2026-12-11 待办）。
//
// 这条规则的价值：它只在客户来调时才留下一条错误 —— 没人调就永远静默。
// 等客户投诉才发现太晚，所以做成一出现就报（30 分钟冷却）。
func TestOpsFeishuIsModelUnavailable(t *testing.T) {
	cases := []struct {
		msg  string
		want bool
	}{
		{"No available accounts: no available accounts supporting model: gpt-6.2-sol", true},
		{"All available accounts exhausted", true},
		{"Service temporarily unavailable", false},
		{"upstream HTTP 400: 请求参数不正确", false},
		{"", false},
	}
	for _, c := range cases {
		entry := &OpsInsertErrorLogInput{ErrorMessage: c.msg}
		require.Equal(t, c.want, opsFeishuIsModelUnavailable(entry), c.msg)
	}
	require.False(t, opsFeishuIsModelUnavailable(nil))
}

// 冷却期内只报一次，冷却过后再报；模型名要去重。
func TestRecordModelUnavailable_Cooldown(t *testing.T) {
	n := &opsFeishuNotifier{}
	now := time.Now()

	entries := []*OpsInsertErrorLogInput{
		{Model: "gpt-6.2-sol", CreatedAt: now},
		{Model: "gpt-6.2-sol", CreatedAt: now},
		{Model: "gpt-5.6-luna", CreatedAt: now},
	}
	text := n.recordModelUnavailableLocked(entries, now)
	require.Contains(t, text, "gpt-6.2-sol")
	require.Contains(t, text, "gpt-5.6-luna")
	require.Equal(t, 1, strings.Count(text, "gpt-6.2-sol"), "同一个模型只出现一次")

	// 冷却期内再来一批 → 不发
	require.Empty(t, n.recordModelUnavailableLocked(entries, now.Add(time.Minute)))

	// 冷却过后 → 再发
	require.NotEmpty(t, n.recordModelUnavailableLocked(entries, now.Add(31*time.Minute)))
}
