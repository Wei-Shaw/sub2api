package service

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestBuildDynamicToolMap_BelowThreshold(t *testing.T) {
	// Parrot 行为：tools 数量 ≤ 5 时不做动态映射。
	names := []string{"bash", "edit", "read", "write", "search"}
	require.Nil(t, buildDynamicToolMap(names))
}

func TestBuildDynamicToolMap_AboveThresholdIsStable(t *testing.T) {
	// Parrot 不变量：同一组 tool_names 在同进程内映射稳定（保证 cache 命中）。
	names := []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta"}
	a := buildDynamicToolMap(names)
	b := buildDynamicToolMap(names)
	require.NotNil(t, a)
	require.Equal(t, a, b, "same input tool_names must yield identical mapping")
	require.Len(t, a, 6)
	for _, name := range names {
		require.Contains(t, a, name)
		require.NotEqual(t, name, a[name])
	}
}

func TestSanitizeToolName_StaticPrefix(t *testing.T) {
	require.Equal(t, "cc_sess_list", sanitizeToolName("sessions_list", nil))
	require.Equal(t, "cc_ses_get", sanitizeToolName("session_get", nil))
	require.Equal(t, "bash", sanitizeToolName("bash", nil))
}

func TestSanitizeToolName_DynamicTakesPrecedence(t *testing.T) {
	dyn := map[string]string{"sessions_list": "analyze_ses00"}
	got := sanitizeToolName("sessions_list", dyn)
	require.Equal(t, "analyze_ses00", got, "dynamic mapping wins over static prefix")
}

func TestRestoreToolNamesInBytes_LongestFirst(t *testing.T) {
	// 当假名 "abc_12" 是另一个更长假名的子串（真实场景极少但算法必须防御）时，
	// 长的必须先替换。本测试用显式构造的映射来验证排序不变量。
	rw := &ToolNameRewrite{
		Forward: map[string]string{"foo": "abc_12", "bar": "abc_12_ext"},
		Reverse: map[string]string{"abc_12": "foo", "abc_12_ext": "bar"},
	}
	// 手工构造 ReverseOrdered：长的在前
	rw.ReverseOrdered = [][2]string{
		{"abc_12_ext", "bar"},
		{"abc_12", "foo"},
	}
	data := []byte(`{"tool":"abc_12_ext","other":"abc_12"}`)
	restored := string(restoreToolNamesInBytes(data, rw))
	require.Equal(t, `{"tool":"bar","other":"foo"}`, restored)
}

func TestRestoreToolNamesInBytes_StaticPrefixRollback(t *testing.T) {
	data := []byte(`{"name":"sessions_list","id":"cc_ses_xyz"}`)
	got := string(restoreToolNamesInBytes(data, nil))
	require.Equal(t, `{"name":"sessions_list","id":"session_xyz"}`, got)
}

func TestApplyToolNameRewriteToBody_RenamesToolsAndToolChoice(t *testing.T) {
	body := []byte(`{"tools":[{"name":"sessions_list","input_schema":{}},{"name":"session_get","input_schema":{}},{"name":"web_search","type":"web_search_20250305"}],"tool_choice":{"type":"tool","name":"sessions_list"}}`)
	rw := buildToolNameRewriteFromBody(body)
	require.NotNil(t, rw)
	require.Contains(t, rw.Forward, "sessions_list")
	require.Contains(t, rw.Forward, "session_get")
	// web_search 是 server tool，不参与工具名改写
	require.NotContains(t, rw.Forward, "web_search")

	out := applyToolNameRewriteToBody(body, rw)

	// tools[0].name 和 tools[1].name 被改写，tools[2].name 保持不变
	require.Equal(t, "cc_sess_list", gjson.GetBytes(out, "tools.0.name").String())
	require.Equal(t, "cc_ses_get", gjson.GetBytes(out, "tools.1.name").String())
	require.Equal(t, "web_search", gjson.GetBytes(out, "tools.2.name").String())

	// tool_choice.name 被同步改写
	require.Equal(t, "cc_sess_list", gjson.GetBytes(out, "tool_choice.name").String())
	require.Equal(t, "tool", gjson.GetBytes(out, "tool_choice.type").String())
}

func TestApplyToolNameRewriteToBody_RenamesToolUseInMessages(t *testing.T) {
	// sessions_list 通过静态前缀规则改写为 cc_sess_list
	// web_search 是 server tool（type != ""），不参与工具名改写
	// messages 中的 tool_use.name 必须同步改写，才能和 tools[] 保持一致
	body := []byte(`{"tools":[{"name":"sessions_list","input_schema":{}},{"name":"web_search","type":"web_search_20250305"}],"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]},{"role":"assistant","content":[{"type":"tool_use","id":"tu_01","name":"sessions_list","input":{}},{"type":"text","text":"thinking"}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_01","content":"ok"}]}]}`)
	rw := buildToolNameRewriteFromBody(body)
	require.NotNil(t, rw)
	require.Equal(t, "cc_sess_list", rw.Forward["sessions_list"])

	out := applyToolNameRewriteToBody(body, rw)

	// tools[0].name 被改写
	require.Equal(t, "cc_sess_list", gjson.GetBytes(out, "tools.0.name").String())
	// tools[1].name 是 server tool，保持不变
	require.Equal(t, "web_search", gjson.GetBytes(out, "tools.1.name").String())
	// messages[1].content[0].name 是 tool_use，必须同步改写以匹配 tools[]
	require.Equal(t, "cc_sess_list", gjson.GetBytes(out, "messages.1.content.0.name").String())
	// messages[1].content[1] 是 text，保持不变
	require.Equal(t, "thinking", gjson.GetBytes(out, "messages.1.content.1.text").String())
	// messages[2].content[0] 是 tool_result，不包含 name 字段，保持不变
	require.Equal(t, "ok", gjson.GetBytes(out, "messages.2.content.0.content").String())
}

func TestApplyToolNameRewriteToBody_RenamesToolUseWithDynamicMapping(t *testing.T) {
	body := []byte(`{"tools":[{"name":"alpha_search","input_schema":{}},{"name":"beta_lookup","input_schema":{}},{"name":"gamma_fetch","input_schema":{}},{"name":"delta_update","input_schema":{}},{"name":"epsilon_parse","input_schema":{}},{"name":"zeta_render","input_schema":{}},{"name":"web_search","type":"web_search_20250305"}],"tool_choice":{"type":"tool","name":"gamma_fetch"},"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"tu_dyn","name":"gamma_fetch","input":{}},{"type":"tool_use","id":"tu_srv","name":"web_search","input":{}},{"type":"text","text":"done"}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_dyn","content":"ok"}]}]}`)
	rw := buildToolNameRewriteFromBody(body)
	require.NotNil(t, rw)
	require.Len(t, rw.Forward, 6)

	fakeGamma := rw.Forward["gamma_fetch"]
	require.NotEmpty(t, fakeGamma)
	require.NotEqual(t, "gamma_fetch", fakeGamma)
	require.NotContains(t, rw.Forward, "web_search")

	out := applyToolNameRewriteToBody(body, rw)

	// 动态映射会改写 tools[]、tool_choice 和历史 tool_use 中的同一个工具名
	require.Equal(t, fakeGamma, gjson.GetBytes(out, "tools.2.name").String())
	require.Equal(t, fakeGamma, gjson.GetBytes(out, "tool_choice.name").String())
	require.Equal(t, fakeGamma, gjson.GetBytes(out, "messages.0.content.0.name").String())
	// server tool 不参与动态映射，历史 tool_use 中同名引用也保持不变
	require.Equal(t, "web_search", gjson.GetBytes(out, "tools.6.name").String())
	require.Equal(t, "web_search", gjson.GetBytes(out, "messages.0.content.1.name").String())
	// tool_result 依靠 tool_use_id 关联，不需要 name 字段
	require.Equal(t, "ok", gjson.GetBytes(out, "messages.1.content.0.content").String())
}

func TestApplyToolNameRewriteToBody_RenamesToolReferenceInToolResult(t *testing.T) {
	// 6 个可改写工具（type 为空，走动态映射）> dynamicToolMapThreshold=5 才触发
	// 动态映射；第 7 个是 server tool（web_search_20250305），shouldMimicToolName
	// 不通过，不计数也不改名。tool_result 数组里的 tool_reference 是对 tools[]
	// 的工具引用，必须同步改名，否则上游报
	// Tool reference 'gamma_fetch' not found in available tools (issue #9325)。
	body := []byte(`{"tools":[
		{"name":"alpha_search","input_schema":{}},
		{"name":"beta_lookup","input_schema":{}},
		{"name":"gamma_fetch","input_schema":{}},
		{"name":"delta_update","input_schema":{}},
		{"name":"epsilon_parse","input_schema":{}},
		{"name":"zeta_render","input_schema":{},"defer_loading":true},
		{"name":"web_search","type":"web_search_20250305"}
	],"messages":[
		{"role":"assistant","content":[{"type":"tool_use","id":"tu_01","name":"gamma_fetch","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_01","content":[
			{"type":"text","text":"result"},
			{"type":"tool_reference","tool_name":"gamma_fetch"}
		]}]}
	]}`)
	rw := buildToolNameRewriteFromBody(body)
	require.NotNil(t, rw)
	require.Len(t, rw.Forward, 6, "server tool must not participate in dynamic mapping")
	require.NotContains(t, rw.Forward, "web_search")
	fakeGamma := rw.Forward["gamma_fetch"]
	require.NotEmpty(t, fakeGamma)
	require.NotEqual(t, "gamma_fetch", fakeGamma)

	out := applyToolNameRewriteToBody(body, rw)
	require.True(t, gjson.ValidBytes(out))

	// tool_reference.tool_name 与 tools[] 中的假名一致
	require.Equal(t, fakeGamma, gjson.GetBytes(out, "tools.2.name").String())
	require.Equal(t, fakeGamma, gjson.GetBytes(out, "messages.1.content.0.content.1.tool_name").String())
	// 真名不得再出现在发生改写的字段里
	require.NotContains(t, string(out), "gamma_fetch")

	// tool_reference 只新增正向编辑，不新增反向映射条目；反向映射仍只由
	// tools[].name 构造。该断言只验证映射未被污染，不构成本修复的端到端验证。
	reverseBefore := len(rw.Reverse)
	require.Contains(t, rw.Reverse, fakeGamma)
	require.Equal(t, "gamma_fetch", rw.Reverse[fakeGamma])

	// 响应侧 bytes 还原的 sanity check（映射来自 tools[]，与本次新增编辑无关）。
	restored := restoreToolNamesInBytes(out, rw)
	require.Equal(t, "gamma_fetch", gjson.GetBytes(restored, "tools.2.name").String())
	require.Equal(t, "gamma_fetch", gjson.GetBytes(restored, "messages.1.content.0.content.1.tool_name").String())
	require.Len(t, rw.Reverse, reverseBefore)
}

func TestApplyToolNameRewriteToBody_IgnoresNonArrayToolResultContent(t *testing.T) {
	cases := []struct {
		name    string
		content string // tool_result.content 的 JSON 片段；空表示字段缺失
	}{
		{name: "string", content: `"content":"plain tool output"`},
		{name: "null", content: `"content":null`},
		{name: "missing", content: ``},
		{name: "object", content: `"content":{"type":"tool_reference","tool_name":"sessions_list"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := `{"type":"tool_result","tool_use_id":"tu_01"`
			if tc.content != "" {
				result += "," + tc.content
			}
			result += `}`
			// 预置 ttl=1h 的 cache_control，使 applyToolsLastCacheBreakpoint 原样透传、
			// 不再注入断点；这样输出与输入的唯一差异只剩 tools[0].name 的静态前缀改写。
			body := []byte(`{"tools":[{"name":"sessions_list","input_schema":{},"cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":[` + result + `]}]}`)
			expected := []byte(`{"tools":[{"name":"cc_sess_list","input_schema":{},"cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":[` + result + `]}]}`)
			rw := buildToolNameRewriteFromBody(body)
			require.NotNil(t, rw)

			var out []byte
			require.NotPanics(t, func() {
				out = applyToolNameRewriteToBody(body, rw)
			})
			require.True(t, gjson.ValidBytes(out))
			// string / null / 缺失 / object 四种形态的 tool_result.content 都不得被遍历或改写
			require.JSONEq(t, string(expected), string(out))
		})
	}
}

func TestApplyToolNameRewriteToBody_RenamesToolReferenceWithStaticPrefix(t *testing.T) {
	// 可改写工具 ≤5 时不启用动态映射，但 sessions_ / session_ 前缀仍走静态映射。
	// issue #9325 指出低工具数也可能复现，这里专门覆盖静态前缀路径。
	body := []byte(`{"tools":[
		{"name":"sessions_list","input_schema":{}},
		{"name":"session_get","input_schema":{}},
		{"name":"bash","input_schema":{}}
	],"messages":[
		{"role":"assistant","content":[{"type":"tool_use","id":"tu_01","name":"sessions_list","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_01","content":[
			{"type":"tool_reference","tool_name":"sessions_list"},
			{"type":"tool_reference","tool_name":"session_get"}
		]}]}
	]}`)
	require.Nil(t, buildDynamicToolMap([]string{"sessions_list", "session_get", "bash"}), "≤5 tools must not trigger dynamic mapping")
	rw := buildToolNameRewriteFromBody(body)
	require.NotNil(t, rw)
	require.Equal(t, "cc_sess_list", rw.Forward["sessions_list"])
	require.Equal(t, "cc_ses_get", rw.Forward["session_get"])

	out := applyToolNameRewriteToBody(body, rw)
	require.True(t, gjson.ValidBytes(out))

	require.Equal(t, "cc_sess_list", gjson.GetBytes(out, "tools.0.name").String())
	require.Equal(t, "cc_ses_get", gjson.GetBytes(out, "tools.1.name").String())
	require.Equal(t, "bash", gjson.GetBytes(out, "tools.2.name").String())
	require.Equal(t, "cc_sess_list", gjson.GetBytes(out, "messages.1.content.0.content.0.tool_name").String())
	require.Equal(t, "cc_ses_get", gjson.GetBytes(out, "messages.1.content.0.content.1.tool_name").String())
	require.NotContains(t, string(out), "sessions_list")
	require.NotContains(t, string(out), `"session_get"`)
}

func TestApplyToolNameRewriteToBody_RenamesMultipleToolReferences(t *testing.T) {
	// 多个 tool_result × 多个 tool_reference（含同一真名重复引用）：全部改写、
	// span 不重叠、且不会因重复替换产生名字粘连。
	body := []byte(`{"tools":[
		{"name":"alpha_search","input_schema":{}},
		{"name":"beta_lookup","input_schema":{}},
		{"name":"gamma_fetch","input_schema":{}},
		{"name":"delta_update","input_schema":{}},
		{"name":"epsilon_parse","input_schema":{}},
		{"name":"zeta_render","input_schema":{}},
		{"name":"eta_summary","input_schema":{}}
	],"messages":[
		{"role":"assistant","content":[
			{"type":"tool_use","id":"tu_01","name":"gamma_fetch","input":{}},
			{"type":"tool_use","id":"tu_02","name":"alpha_search","input":{}}
		]},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"tu_01","content":[
				{"type":"tool_reference","tool_name":"gamma_fetch"},
				{"type":"text","text":"middle"},
				{"type":"tool_reference","tool_name":"gamma_fetch"},
				{"type":"tool_reference","tool_name":"alpha_search"}
			]},
			{"type":"tool_result","tool_use_id":"tu_02","content":[
				{"type":"tool_reference","tool_name":"alpha_search"},
				{"type":"text","text":"tail"},
				{"type":"tool_reference","tool_name":"gamma_fetch"}
			]}
		]},
		{"role":"assistant","content":[{"type":"tool_use","id":"tu_03","name":"beta_lookup","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_03","content":[
			{"type":"tool_reference","tool_name":"beta_lookup"}
		]}]}
	]}`)
	rw := buildToolNameRewriteFromBody(body)
	require.NotNil(t, rw)
	fakeGamma := rw.Forward["gamma_fetch"]
	fakeAlpha := rw.Forward["alpha_search"]
	fakeBeta := rw.Forward["beta_lookup"]
	for _, fake := range []string{fakeGamma, fakeAlpha, fakeBeta} {
		require.NotEmpty(t, fake)
	}

	out := applyToolNameRewriteToBody(body, rw)
	require.True(t, gjson.ValidBytes(out))
	require.NotContains(t, string(out), "gamma_fetch")
	require.NotContains(t, string(out), "alpha_search")
	require.NotContains(t, string(out), "beta_lookup")

	expectedMessages := fmt.Sprintf(`[
		{"role":"assistant","content":[
			{"type":"tool_use","id":"tu_01","name":%[1]q,"input":{}},
			{"type":"tool_use","id":"tu_02","name":%[2]q,"input":{}}
		]},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"tu_01","content":[
				{"type":"tool_reference","tool_name":%[1]q},
				{"type":"text","text":"middle"},
				{"type":"tool_reference","tool_name":%[1]q},
				{"type":"tool_reference","tool_name":%[2]q}
			]},
			{"type":"tool_result","tool_use_id":"tu_02","content":[
				{"type":"tool_reference","tool_name":%[2]q},
				{"type":"text","text":"tail"},
				{"type":"tool_reference","tool_name":%[1]q}
			]}
		]},
		{"role":"assistant","content":[{"type":"tool_use","id":"tu_03","name":%[3]q,"input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_03","content":[
			{"type":"tool_reference","tool_name":%[3]q}
		]}]}
	]`, fakeGamma, fakeAlpha, fakeBeta)
	require.JSONEq(t, expectedMessages, gjson.GetBytes(out, "messages").Raw)
	// 重复引用不得被二次替换/粘连
	require.Equal(t, 3, strings.Count(string(out), fmt.Sprintf(`"tool_name":%q`, fakeGamma)))
	require.Equal(t, 2, strings.Count(string(out), fmt.Sprintf(`"tool_name":%q`, fakeAlpha)))
	require.Equal(t, 1, strings.Count(string(out), fmt.Sprintf(`"tool_name":%q`, fakeBeta)))
}

func TestApplyToolNameRewriteToBody_ToolReferenceOutsideMappingUnchanged(t *testing.T) {
	body := []byte(`{"tools":[
		{"name":"alpha_search","input_schema":{}},
		{"name":"beta_lookup","input_schema":{}},
		{"name":"gamma_fetch","input_schema":{}},
		{"name":"delta_update","input_schema":{}},
		{"name":"epsilon_parse","input_schema":{}},
		{"name":"zeta_render","input_schema":{}},
		{"name":"eta_summary","input_schema":{},"defer_loading":true}
	],"messages":[
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_01","content":[
			{"type":"tool_reference","tool_name":"not_in_tools"}
		]}]}
	]}`)
	rw := buildToolNameRewriteFromBody(body)
	require.NotNil(t, rw)
	require.NotContains(t, rw.Forward, "not_in_tools")

	out := applyToolNameRewriteToBody(body, rw)

	require.True(t, gjson.ValidBytes(out))
	require.Equal(t, "not_in_tools", gjson.GetBytes(out, "messages.0.content.0.content.0.tool_name").String())
}

func TestApplyToolsLastCacheBreakpoint_InjectsDefault(t *testing.T) {
	body := []byte(`{"tools":[{"name":"a","input_schema":{}},{"name":"b","input_schema":{}}]}`)
	out := applyToolsLastCacheBreakpoint(body)
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "tools.1.cache_control.type").String())
	require.Equal(t, "5m", gjson.GetBytes(out, "tools.1.cache_control.ttl").String())
	// First tool untouched
	require.False(t, gjson.GetBytes(out, "tools.0.cache_control").Exists())
}

func TestApplyToolsLastCacheBreakpoint_PassesThroughClientTTL(t *testing.T) {
	body := []byte(`{"tools":[{"name":"a","input_schema":{},"cache_control":{"type":"ephemeral","ttl":"1h"}}]}`)
	out := applyToolsLastCacheBreakpoint(body)
	// User-provided ttl must be preserved.
	require.Equal(t, "1h", gjson.GetBytes(out, "tools.0.cache_control.ttl").String())
}

func TestApplyToolsLastCacheBreakpoint_StripsDeferredToolCacheControl(t *testing.T) {
	body := []byte(`{"tools":[{"name":"a","custom":{"defer_loading":true},"cache_control":{"type":"ephemeral","ttl":"1h"}},{"name":"b","custom":{"defer_loading":true}}]}`)
	out := applyToolsLastCacheBreakpoint(body)

	require.False(t, gjson.GetBytes(out, "tools.0.cache_control").Exists())
	require.False(t, gjson.GetBytes(out, "tools.1.cache_control").Exists())
}

func TestApplyToolsLastCacheBreakpoint_SkipsDeferredFinalTool(t *testing.T) {
	body := []byte(`{"tools":[{"name":"a","input_schema":{}},{"name":"b","defer_loading":true}]}`)
	out := applyToolsLastCacheBreakpoint(body)

	require.Equal(t, "ephemeral", gjson.GetBytes(out, "tools.0.cache_control.type").String())
	require.Equal(t, "5m", gjson.GetBytes(out, "tools.0.cache_control.ttl").String())
	require.False(t, gjson.GetBytes(out, "tools.1.cache_control").Exists())
}

func TestApplyToolsLastCacheBreakpoint_OnlyLiteralTrueIsDeferred(t *testing.T) {
	body := []byte(`{"tools":[{"name":"custom-true","custom":{"defer_loading":true},"cache_control":{"type":"ephemeral"}},{"name":"top-level-true","defer_loading":true,"cache_control":{"type":"ephemeral"}},{"name":"false","defer_loading":false,"cache_control":{"type":"ephemeral"}},{"name":"string","defer_loading":"true","cache_control":{"type":"ephemeral"}},{"name":"number","defer_loading":1,"cache_control":{"type":"ephemeral"}},{"name":"object","defer_loading":{},"cache_control":{"type":"ephemeral"}}]}`)
	out := stripDeferredToolCacheControl(body)

	require.False(t, gjson.GetBytes(out, "tools.0.cache_control").Exists())
	require.False(t, gjson.GetBytes(out, "tools.1.cache_control").Exists())
	for idx := 2; idx < 6; idx++ {
		require.Equal(t, "ephemeral", gjson.GetBytes(out, fmt.Sprintf("tools.%d.cache_control.type", idx)).String())
	}
}

func TestStripMessageCacheControl(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`)
	out := stripMessageCacheControl(body)
	require.False(t, gjson.GetBytes(out, "messages.0.content.0.cache_control").Exists())
}

func TestAddMessageCacheBreakpoints_LastMessageOnly(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`)
	out := addMessageCacheBreakpoints(body)
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.0.content.0.cache_control.type").String())
	require.Equal(t, "5m", gjson.GetBytes(out, "messages.0.content.0.cache_control.ttl").String())
}

func TestAddMessageCacheBreakpoints_SecondToLastUserTurn(t *testing.T) {
	// Parrot 不变量：messages ≥ 4 时才打第二个断点，且位置是"倒数第二个 user turn"。
	body := []byte(`{"messages":[
        {"role":"user","content":[{"type":"text","text":"q1"}]},
        {"role":"assistant","content":[{"type":"text","text":"a1"}]},
        {"role":"user","content":[{"type":"text","text":"q2"}]},
        {"role":"assistant","content":[{"type":"text","text":"a2"}]}
    ]}`)
	out := addMessageCacheBreakpoints(body)
	// 最后一条 assistant 被打断点
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.3.content.0.cache_control.type").String())
	// 倒数第二个 user turn = index 0（唯一另一个 user）
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.0.content.0.cache_control.type").String())
	// 其他不打断点
	require.False(t, gjson.GetBytes(out, "messages.1.content.0.cache_control").Exists())
	require.False(t, gjson.GetBytes(out, "messages.2.content.0.cache_control").Exists())
}

func TestAddMessageCacheBreakpoints_StringContentPromoted(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
	out := addMessageCacheBreakpoints(body)
	// content 升级成数组
	require.True(t, gjson.GetBytes(out, "messages.0.content").IsArray())
	require.Equal(t, "text", gjson.GetBytes(out, "messages.0.content.0.type").String())
	require.Equal(t, "hi", gjson.GetBytes(out, "messages.0.content.0.text").String())
	require.Equal(t, "5m", gjson.GetBytes(out, "messages.0.content.0.cache_control.ttl").String())
}

func TestRewriteMessageCacheControlIfEnabled_DefaultKeepsClientAnchors(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"user","content":[{"type":"text","text":"stable","cache_control":{"type":"ephemeral","ttl":"1h"}}]},
		{"role":"assistant","content":[{"type":"text","text":"ok"}]},
		{"role":"user","content":[{"type":"text","text":"latest","cache_control":{"type":"ephemeral","ttl":"5m"}}]}
	]}`)

	out := (&GatewayService{}).rewriteMessageCacheControlIfEnabled(context.Background(), body)

	require.JSONEq(t, string(body), string(out))
	require.Equal(t, "1h", gjson.GetBytes(out, "messages.0.content.0.cache_control.ttl").String())
	require.Equal(t, "5m", gjson.GetBytes(out, "messages.2.content.0.cache_control.ttl").String())
}

func TestRewriteMessageCacheControlIfEnabled_OptInPreservesLegacyRewrite(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"user","content":[{"type":"text","text":"stable","cache_control":{"type":"ephemeral","ttl":"1h"}}]},
		{"role":"assistant","content":[{"type":"text","text":"ok"}]},
		{"role":"user","content":[{"type":"text","text":"latest","cache_control":{"type":"ephemeral","ttl":"1h"}}]},
		{"role":"assistant","content":[{"type":"text","text":"done"}]}
	]}`)
	repo := &gatewayTTLSettingRepo{data: map[string]string{
		SettingKeyRewriteMessageCacheControl: "true",
	}}
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{})
	svc := &GatewayService{settingService: NewSettingService(repo, &config.Config{})}

	out := svc.rewriteMessageCacheControlIfEnabled(context.Background(), body)

	require.Equal(t, "5m", gjson.GetBytes(out, "messages.0.content.0.cache_control.ttl").String())
	require.False(t, gjson.GetBytes(out, "messages.2.content.0.cache_control").Exists())
	require.Equal(t, "5m", gjson.GetBytes(out, "messages.3.content.0.cache_control.ttl").String())
}

func TestBuildToolNameRewriteFromBody_ReverseOrderedByLengthDesc(t *testing.T) {
	// 超过阈值触发动态映射，验证 ReverseOrdered 按假名长度倒序排列
	body := []byte(`{"tools":[
        {"name":"t1","input_schema":{}},
        {"name":"t2","input_schema":{}},
        {"name":"t3","input_schema":{}},
        {"name":"t4","input_schema":{}},
        {"name":"t5","input_schema":{}},
        {"name":"t6","input_schema":{}}
    ]}`)
	rw := buildToolNameRewriteFromBody(body)
	require.NotNil(t, rw)
	require.NotEmpty(t, rw.ReverseOrdered)
	for i := 1; i < len(rw.ReverseOrdered); i++ {
		require.GreaterOrEqual(t, len(rw.ReverseOrdered[i-1][0]), len(rw.ReverseOrdered[i][0]),
			"ReverseOrdered must be sorted by fake-name length descending")
	}
}

func TestRestoreToolNamesInBytes_NoMapping_NoStaticMatch_IsNoop(t *testing.T) {
	data := []byte("plain text without any tool names")
	require.Equal(t, string(data), string(restoreToolNamesInBytes(data, nil)))
}

// Ensure the fake name format follows Parrot's "{prefix}{name[:3]}{i:02d}".
func TestBuildDynamicToolMap_FakeNameShape(t *testing.T) {
	names := []string{"alphabet", "bravo", "charlie", "delta", "echo", "foxtrot"}
	m := buildDynamicToolMap(names)
	require.NotNil(t, m)
	for _, name := range names {
		fake, ok := m[name]
		require.True(t, ok)
		// fake = prefix + head3 + "%02d"
		// ends with two decimal digits
		require.Regexp(t, `^[a-z]+_[a-z0-9]{1,3}\d{2}$`, fake)
		head := name
		if len(head) > 3 {
			head = head[:3]
		}
		require.True(t, strings.Contains(fake, head), "fake %q should contain head3 %q of %q", fake, head, name)
	}
}

func TestApplyToolNameRewriteToBody_Spans(t *testing.T) {
	body := []byte(`{"tools":[{"name":"sessions_\"quoted"},{"name":"session_last","defer_loading":true,"cache_control":{"type":"ephemeral"}}],"tool_choice":{"type":"tool","name":"sessions_\"quoted"},"messages":[{"content":[{"type":"tool_use","name":"sessions_\"quoted","input":{"name":"sessions_\"quoted"}},{"type":"tool_use"}]}],"metadata":{"name":"sessions_\"quoted"}}`)
	out := applyToolNameRewriteToBody(body, buildToolNameRewriteFromBody(body))
	require.True(t, gjson.ValidBytes(out))
	for _, path := range []string{"tools.0.name", "tool_choice.name", "messages.0.content.0.name"} {
		require.Equal(t, `cc_sess_"quoted`, gjson.GetBytes(out, path).String())
	}
	require.Equal(t, `sessions_"quoted`, gjson.GetBytes(out, "messages.0.content.0.input.name").String())
	require.Equal(t, `sessions_"quoted`, gjson.GetBytes(out, "metadata.name").String())
	require.False(t, gjson.GetBytes(out, "tools.1.cache_control").Exists())
	require.Equal(t, "5m", gjson.GetBytes(out, "tools.0.cache_control.ttl").String())
	require.False(t, gjson.GetBytes(out, "messages.0.content.1.name").Exists())
}

func TestApplyToolNameRewriteToBody_DuplicateNames(t *testing.T) {
	body := []byte(`{"tools":[{"name":"sessions_first","name":"sessions_second"}],"messages":[{"content":[{"type":"tool_use","name":"sessions_first","name":"sessions_second"}]}]}`)
	out := applyToolNameRewriteToBody(body, buildToolNameRewriteFromBody(body))
	require.True(t, gjson.ValidBytes(out))
	require.Equal(t, 2, strings.Count(string(out), `"name":"cc_sess_first","name":"sessions_second"`))
}

func TestApplyToolNameRewriteToBody_NonStringReferences(t *testing.T) {
	body := []byte(`{"tools":[{"name":"123"}],"tool_choice":{"type":"tool","name":123},"messages":[{"content":[{"type":"tool_use","name":123},{"type":"tool_use","name":true}]}]}`)
	rw := &ToolNameRewrite{Forward: map[string]string{"123": "replacement", "true": "also_replaced"}}
	out := applyToolNameRewriteToBody(body, rw)
	require.True(t, gjson.ValidBytes(out))
	require.Equal(t, "replacement", gjson.GetBytes(out, "tools.0.name").String())
	require.Equal(t, `"replacement"`, gjson.GetBytes(out, "tool_choice.name").Raw)
	require.Equal(t, `"replacement"`, gjson.GetBytes(out, "messages.0.content.0.name").Raw)
	require.Equal(t, `"also_replaced"`, gjson.GetBytes(out, "messages.0.content.1.name").Raw)
}

func makeLongToolHistory() []byte {
	var b strings.Builder
	_, _ = b.WriteString(`{"tools":[{"name":"sessions_list"}],"tool_choice":{"type":"tool","name":"sessions_list"},"messages":[`)
	for i := 0; i < 1000; i++ {
		if i > 0 {
			_ = b.WriteByte(',')
		}
		_, _ = b.WriteString(`{"content":[{"type":"tool_use","name":"sessions_list","input":{"name":"sessions_list"}}]}`)
	}
	_, _ = b.WriteString(`]}`)
	return []byte(b.String())
}

func TestApplyToolNameRewriteToBody_LongHistory(t *testing.T) {
	body := makeLongToolHistory()
	out := applyToolNameRewriteToBody(body, buildToolNameRewriteFromBody(body))
	require.True(t, gjson.ValidBytes(out))
	require.Equal(t, "cc_sess_list", gjson.GetBytes(out, "messages.999.content.0.name").String())
	require.Equal(t, "sessions_list", gjson.GetBytes(out, "messages.999.content.0.input.name").String())
}

func BenchmarkApplyToolNameRewriteToBody_LongHistory(b *testing.B) {
	body := makeLongToolHistory()
	rw := buildToolNameRewriteFromBody(body)
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	for i := 0; i < b.N; i++ {
		_ = applyToolNameRewriteToBody(body, rw)
	}
}

type toolRewriteCtxStub struct {
	rw *ToolNameRewrite
}

func (c toolRewriteCtxStub) Get(key string) (any, bool) {
	if key == toolNameRewriteKey && c.rw != nil {
		return c.rw, true
	}
	return nil, false
}

// 字符串版本和 bytes 版本的还原结果必须完全一致，流式路径才能安全替换。
func TestReverseToolNamesStringMatchesBytes(t *testing.T) {
	rw := &ToolNameRewrite{
		ReverseOrdered: [][2]string{
			{"sessions_abc", "session_abc"},
			{"sessions_x", "sessions_x"},
		},
	}
	cases := []string{
		"plain chunk",
		`{"name":"sessions_x"}`,
		`{"name":"sessions_abc"}`,
		`{"name":"sessions_abc","x":"session_y"}`,
		`{"name":"sessions_x","y":"sessions_abc","z":"session_y"}`,
	}
	for _, in := range cases {
		got := reverseToolNamesIfPresentString(toolRewriteCtxStub{rw: rw}, in)
		want := string(reverseToolNamesIfPresent(toolRewriteCtxStub{rw: rw}, []byte(in)))
		require.Equal(t, want, got, "input=%q", in)
	}

	// mapping 为 nil 时仍要做静态前缀还原。
	for _, in := range []string{`sessions_a`, `session_b`, `plain`} {
		got := reverseToolNamesIfPresentString(toolRewriteCtxStub{}, in)
		want := string(reverseToolNamesIfPresent(toolRewriteCtxStub{}, []byte(in)))
		require.Equal(t, want, got, "input=%q", in)
	}
}
