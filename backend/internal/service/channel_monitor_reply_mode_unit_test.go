//go:build unit

package service

import (
	"context"
	"testing"
)

// reply 模式（2026-11-26 主人要求）：
//
//	「现在的渠道探测只需要回复信息就判定渠道健康，就需要设置一个模板可以在每个探测渠道里选这个模板」
//
// 这一组用例钉住两件事：
//  1. 模板校验层接受 reply，**且不要求填 body_override**（它用的是 adapter 默认请求体）；
//  2. 请求模板保存后快照到渠道上，运行时真的会走「不做题」那条分支 ——
//     也就是 checker 里 mode == reply 时跳过 validateChallenge。
func TestValidateBodyModeParams_ReplyNeedsNoBody(t *testing.T) {
	if err := validateBodyModeParams(MonitorBodyOverrideModeReply, nil); err != nil {
		t.Fatalf("reply mode should not require body_override, got %v", err)
	}
	// 老二档不受影响：merge / replace 没填 body 仍然要报错，别把这条护栏改松了。
	if err := validateBodyModeParams(MonitorBodyOverrideModeMerge, nil); err == nil {
		t.Error("merge without body should still be rejected")
	}
	if err := validateBodyModeParams(MonitorBodyOverrideModeReplace, nil); err == nil {
		t.Error("replace without body should still be rejected")
	}
}

// TestChannelMonitorReplyModeSnapshotReachesChecker 把「模板 → 渠道快照 → checker」这条链
// 走一遍：只要渠道上的 body_override_mode 是 reply，checker 就必须走「有回复就算通」的分支。
func TestChannelMonitorReplyModeSnapshotReachesChecker(t *testing.T) {
	// 上游回一句「OK」——数学题肯定答不对，只有 reply 模式才会判成 operational。
	h := &captureHandler{respondText: "OK"}
	endpoint := setupFakeAnthropic(t, h)

	// 渠道快照（模板 apply 之后库里就是这样：mode=reply，body_override 可以是空的）。
	opts := &CheckOptions{BodyOverrideMode: MonitorBodyOverrideModeReply}
	res := runCheckForModel(context.Background(), MonitorProviderAnthropic, endpoint, "sk-fake", "claude-x", opts)
	if res.Status != MonitorStatusOperational {
		t.Fatalf("reply-mode snapshot should be operational on any non-empty text, got status=%s message=%q",
			res.Status, res.Message)
	}
}
