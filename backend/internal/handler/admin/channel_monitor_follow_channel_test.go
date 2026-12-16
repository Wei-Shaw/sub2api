//go:build unit

package admin

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 「跟随渠道」的条目在保存时**必须被丢弃**（2026-12-10 线上问题）。
//
// 事故形态：主人把某个模型的「跟随渠道」关掉（建了专属探针），再切回跟随 —— 每次都像没生效。
// 根因是前端发的 `{model, follow_channel:true, api_key:""}` 里那个 follow_channel 后端根本没接，
// 于是三个空字段被照收，插了一行「空配置 + 加密空串 key」的垃圾行；
// 前端下次拿不到 follow_channel（响应里没有这个字段），只能按「有行 = 专属探针」判断，
// 于是永远显示成「不跟随」。修法：follow_channel=true 的条目直接跳过，不落行。
func TestModelProbesFromRequest_DropsFollowChannelEntries(t *testing.T) {
	reqs := []channelMonitorModelProbeRequest{
		{Model: "gpt-5.5", FollowChannel: true},
		{Model: "gpt-5.6-luna", FollowChannel: false, Provider: "openai",
			Endpoint: "https://api.a6api.vip", APIKey: "sk-x"},
	}

	probes := modelProbesFromRequest(reqs)

	require.Len(t, probes, 1, "follow_channel=true 的模型不该产生专属行")
	require.Equal(t, "gpt-5.6-luna", probes[0].Model)
	require.Equal(t, "https://api.a6api.vip", probes[0].Endpoint)
}

// 全部都是「跟随渠道」时，结果必须是**空切片**（不是 nil）。
//
// 区别很重要：handler 用 nil 表示「这次不动探针」，空切片表示「整体替换成空」——
// 前者会让用户切回跟随之后旧行还留着，正是这次事故的形态。
func TestModelProbesFromRequest_AllFollowReturnsEmptySlice(t *testing.T) {
	probes := modelProbesFromRequest([]channelMonitorModelProbeRequest{
		{Model: "gpt-5.5", FollowChannel: true},
	})

	require.NotNil(t, probes, "必须是空切片，nil 会被当成「不动探针」")
	require.Empty(t, probes)
}
