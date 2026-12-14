//go:build unit

package admin

import (
	"testing"

	"github.com/gin-gonic/gin/binding"
)

// 2026-11-26 线上真事：service 层已经放行 body_override_mode="reply"，
// 但 handler 的 gin binding 标签还写着 \`oneof=off merge replace\`，
// 于是「只要求回复」在保存渠道时被 400 挡下来，报
//
//	Key: 'channelMonitorUpdateRequest.BodyOverrideMode' ... failed on the 'oneof' tag
//
// 这一组用例把四个请求体的绑定标签钉死：三个老值继续能过，新值 reply 也必须能过，
// 拼错的值仍然要被拒（别为了修这个把校验放没了）。
func TestChannelMonitorBodyOverrideModeBindingAcceptsReply(t *testing.T) {
	validate := binding.Validator.ValidateStruct

	cases := []struct {
		name   string
		value  string
		reject bool
	}{
		{name: "off", value: "off"},
		{name: "merge", value: "merge"},
		{name: "replace", value: "replace"},
		{name: "reply（2026-11-26 新增）", value: "reply"},
		{name: "空串（omitempty 放行）", value: ""},
		{name: "拼错的值仍然要拒", value: "replyy", reject: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// create 结构里 Name/Provider/IntervalSeconds 是 required 的，必须填上，
			// 否则失败的是别的字段、测不到 body_override_mode 这条。
			create := channelMonitorCreateRequest{
				Name:             "t",
				Provider:         "openai",
				IntervalSeconds:  900,
				BodyOverrideMode: tc.value,
			}
			if err := validate(create); (err != nil) != tc.reject {
				t.Fatalf("create request binding for %q: err=%v, want reject=%v", tc.value, err, tc.reject)
			}

			// 更新请求里 mode 是 *string：gin 的 omitempty 只认 nil，不认「指向空串」，
			// 所以空串在更新请求上本来就会被 oneof 拒掉（既有行为，前端也不会发空串，
			// 它发的是 'off'）。这里如实钉住，不为了让用例好看去改产品行为。
			v := tc.value
			update := channelMonitorUpdateRequest{BodyOverrideMode: &v}
			wantUpdateReject := tc.reject || tc.value == ""
			if err := validate(update); (err != nil) != wantUpdateReject {
				t.Fatalf("update request binding for %q: err=%v, want reject=%v", tc.value, err, wantUpdateReject)
			}

			tplCreate := channelMonitorTemplateCreateRequest{
				Name:             "t",
				Provider:         "openai",
				BodyOverrideMode: tc.value,
			}
			if err := validate(tplCreate); (err != nil) != tc.reject {
				t.Fatalf("template create binding for %q: err=%v, want reject=%v", tc.value, err, tc.reject)
			}

			tplUpdate := channelMonitorTemplateUpdateRequest{BodyOverrideMode: &v}
			if err := validate(tplUpdate); (err != nil) != wantUpdateReject {
				t.Fatalf("template update binding for %q: err=%v, want reject=%v", tc.value, err, wantUpdateReject)
			}
		})
	}
}
