//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A nonstreaming request rebuilds an empty terminal output from the output_item.done items and
// renders its custom_tool_call items as tool calls. On xAI an xs_ / as_ item is a search the
// server ran, so it is not a tool call but still counts as a Grok search.
func TestGrokBufferedRebuiltOutputKeepsServerSideSearchOutOfToolCalls(t *testing.T) {
	account := healthyGrokOAuthGatewayTestAccount(4242, "access-token")
	for _, path := range []string{"/v1/messages", "/v1/chat/completions"} {
		t.Run(path+" search only", func(t *testing.T) {
			sse := grokCustomToolCallStream([]string{grokXSearchItemJSON}, `[]`)
			got := forwardGrokCustomToolCallStream(t, path, false, account, sse)

			require.Equal(t, 1, got.searchCount)
			require.NotContains(t, got.body, "tool_use", got.body)
			require.NotContains(t, got.body, "tool_calls", got.body)
			require.NotContains(t, got.body, "x_keyword_search", got.body)
			require.Contains(t, got.body, "found it", got.body)
			if path == "/v1/messages" {
				require.Contains(t, got.body, `"stop_reason":"end_turn"`, got.body)
			} else {
				require.Contains(t, got.body, `"finish_reason":"stop"`, got.body)
			}
		})
		t.Run(path+" search next to a client tool", func(t *testing.T) {
			sse := grokCustomToolCallStream([]string{grokXSearchItemJSON, grokClientToolJSON}, `[]`)
			got := forwardGrokCustomToolCallStream(t, path, false, account, sse)

			require.Equal(t, 1, got.searchCount)
			require.NotContains(t, got.body, "x_keyword_search", got.body)
			require.Contains(t, got.body, "exec", got.body)
			if path == "/v1/messages" {
				require.Contains(t, got.body, `"stop_reason":"tool_use"`, got.body)
			} else {
				require.Contains(t, got.body, `"finish_reason":"tool_calls"`, got.body)
			}
		})
	}
}

// Off xAI the same call_id is an ordinary custom tool call and stays one.
func TestOpenAIBufferedRebuiltOutputKeepsXSCallIDAsToolCall(t *testing.T) {
	account := rawChatCompletionsTestAccount()
	for _, path := range []string{"/v1/messages", "/v1/chat/completions"} {
		t.Run(path, func(t *testing.T) {
			// 辰数口径（2026-12-14 主人定：以我们的口径为准）：非 Grok 账号收到
			// x_keyword_search / x_media_search 这类自定义搜索工具时，**照样算一次搜索**
			// （SearchCount=1），同时这个调用**仍然是一个工具调用**（tool_use / tool_calls），
			// 内容原样透给客户端 —— 见 apicompat 的
			// TestResponsesEventToAnthropicEvents_ServerSideSearchIsNotToolUse 里
			// 「x search call id on a non-xAI upstream」那一行（wantToolUse=1）。
			// 上游的口径是「非 Grok 一律不算搜索」（SearchCount=0），两边不同，这里按我们的。
			sse := grokCustomToolCallStream([]string{grokXSearchItemJSON}, `[]`)
			got := forwardGrokCustomToolCallStream(t, path, false, account, sse)

			require.Equal(t, 1, got.searchCount)
			require.Contains(t, got.body, "x_keyword_search", got.body)
			if path == "/v1/messages" {
				require.Contains(t, got.body, "tool_use", got.body)
			} else {
				require.Contains(t, got.body, "tool_calls", got.body)
			}
		})
	}
}
