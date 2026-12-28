package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// The client's 1h breakpoint on its system prompt survives the message
// breakpoint rewrite; the final request has at most 4 breakpoints and no 5m
// breakpoint before the 1h one.
func TestRewriteMessageCacheControl_KeepsClient1hSystemBreakpoint(t *testing.T) {
	repo := &gatewayTTLSettingRepo{data: map[string]string{
		SettingKeyRewriteMessageCacheControl: "true",
	}}
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{})
	svc := &GatewayService{settingService: NewSettingService(repo, &config.Config{})}
	run := func(ttl string, turns string) gjson.Result {
		body := []byte(fmt.Sprintf(`{"model":"claude-sonnet-5-6","tools":[{"name":"a","input_schema":{}}],"system":[{"type":"text","text":"rules","cache_control":{"type":"ephemeral"%s}}],"messages":[%s]}`, ttl, turns))
		body = rewriteSystemForNonClaudeCodeWithPromptBlocks(body, gjson.GetBytes(body, "system").Value(), "", "")
		body = svc.rewriteMessageCacheControlIfEnabled(context.Background(), body)
		body = applyToolsLastCacheBreakpoint(body)
		return gjson.ParseBytes(enforceCacheControlLimit(body))
	}
	one := `{"role":"user","content":[{"type":"text","text":"anchor"}]}`
	two := one + `,{"role":"user","content":[{"type":"text","text":"question"}]}`
	for _, turns := range []string{one, two} {
		out := run(`,"ttl":"1h"`, turns)
		require.Equal(t, "1h", out.Get("messages.0.content.0.cache_control.ttl").String())
		require.Equal(t, "5m", out.Get("messages.@reverse.0.content.0.cache_control.ttl").String())
		count := 0
		for _, path := range []string{"tools.#.cache_control.ttl", "system.#.cache_control.ttl"} {
			for _, ttl := range out.Get(path).Array() {
				count++
				require.Equal(t, "1h", ttl.String(), path)
			}
		}
		out.Get("messages").ForEach(func(_, message gjson.Result) bool {
			count += len(message.Get("content.#.cache_control.ttl").Array())
			return true
		})
		require.LessOrEqual(t, count, 4)
	}
	// A 5m client breakpoint is still replaced.
	require.False(t, run("", two).Get("messages.0.content.0.cache_control").Exists())
}
