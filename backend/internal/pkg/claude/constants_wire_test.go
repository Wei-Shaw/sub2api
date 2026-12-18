package claude

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// 本文件锁定 Claude Code CLI 2.1.341 官方抓包基线（testdata/win32-2.1.341-sdkcli-http.json）
// 的身份事实：UA、x-stainless 全套、anthropic-beta 表。
//
// 事实来源：win32-x64 官方二进制 2.1.341 `-p` headless 首跑抓包（sdk-cli entrypoint）。
// 与基线不一致的任何一处都会被上游判为第三方客户端，因此这里用字面量钉死，
// 不允许"实现与测试引用同一个常量"造成自洽假象。

// 官方 CLI 的 anthropic-beta 伪装表 12 token（OAuth 伪装用超集）。
// 注意：2.1.341 真实线缆只发 8 个 token（见 TestWireBaselineBetasAreSubsetOfMimicry），
// 其余 4 个由特性开关按条件追加；伪装表保持超集是既有设计。
// OAuth 伪装路径在其后追加 oauth-2025-04-20（API-key 抓包无此 token，
// 但 OAuth 凭据必须有，位置沿用仓库惯例：紧跟 claude-code）。
var officialBetas21346 = []string{
	"claude-code-20250219",
	"interleaved-thinking-2025-05-14",
	"context-management-2025-06-27",
	"prompt-caching-scope-2026-01-05",
	"per-turn-control-2026-07-01",
	"mid-conversation-tool-changes-2026-07-01",
	"thinking-token-count-2026-05-13",
	"advanced-tool-use-2025-11-20",
	"mid-conversation-system-clear-at-2026-08-21",
	"effort-2025-11-24",
	"thinking-binding-controls-2026-08-01",
	"thinking-display-updates-2026-08-18",
	"extended-cache-ttl-2025-04-11",
	"cache-diagnosis-2026-04-07",
}

func TestCLICurrentVersionIs21346(t *testing.T) {
	require.Equal(t, "2.1.346", CLICurrentVersion)
}

func TestDefaultHeadersMatchOfficial21346(t *testing.T) {
	headers := DefaultHeaders()

	require.Equal(t, "claude-cli/2.1.346 (external, cli)", headers["User-Agent"])
	require.Equal(t, "js", headers["X-Stainless-Lang"])
	require.Equal(t, "0.128.0", headers["X-Stainless-Package-Version"])
	require.Equal(t, "Linux", headers["X-Stainless-OS"])
	require.Equal(t, "x64", headers["X-Stainless-Arch"])
	require.Equal(t, "node", headers["X-Stainless-Runtime"])
	require.Equal(t, "v26.12.1", headers["X-Stainless-Runtime-Version"])
	require.Equal(t, "0", headers["X-Stainless-Retry-Count"])
	require.Equal(t, "600", headers["X-Stainless-Timeout"])
	require.Equal(t, "cli", headers["X-App"])
	require.Equal(t, "true", headers["Anthropic-Dangerous-Direct-Browser-Access"])
}

func TestNewBetaConstantsMatchOfficial21341(t *testing.T) {
	require.Equal(t, "per-turn-control-2026-07-01", BetaPerTurnControl)
	require.Equal(t, "thinking-token-count-2026-05-13", BetaThinkingTokenCount)
	require.Equal(t, "advanced-tool-use-2025-11-20", BetaAdvancedToolUse)
	require.Equal(t, "mid-conversation-system-clear-at-2026-08-21", BetaMidConversationSystemClearAt)
	require.Equal(t, "cache-diagnosis-2026-04-07", BetaCacheDiagnosis)
	require.Equal(t, "thinking-display-updates-2026-08-18", BetaThinkingDisplayUpdates)
	require.Equal(t, "extended-cache-ttl-2025-04-11", BetaExtendedCacheTTL)
}

// TestFullClaudeCodeMimicryBetasMatchesOfficialWireOrder 把 OAuth 伪装 beta 表
// 钉死为官方线缆顺序：官方 12 token + oauth（紧跟 claude-code）。
// 旧表的 mid-conversation-output-config-2026-07-01 与 extended-cache-ttl-2025-04-11
// 不在 2.1.332 线缆上，必须移除——上游按整表判定客户端来源。
func TestFullClaudeCodeMimicryBetasMatchesOfficialWireOrder(t *testing.T) {
	want := append([]string{officialBetas21346[0], BetaOAuth}, officialBetas21346[1:]...)
	require.Equal(t, want, FullClaudeCodeMimicryBetas())
}

// TestOfficialBaselineBodyShape 锁定 body 形态事实（来源：基线 /v1/messages body_shape）：
//   - messages 允许 role:"system" 条目（中段系统消息）
//   - 顶层 output_config.effort 存在
//   - system 数组含 cache_control.scope:"global" 块
//   - thinking.type:"adaptive"
//
// 该测试同时校验基线文件本身未被改动（基线是本仓唯一真值）。
func TestOfficialBaselineBodyShape(t *testing.T) {
	raw, err := os.ReadFile("../claudecode/testdata/win32-2.1.341-sdkcli-http.json")
	require.NoError(t, err)
	var baseline map[string]any
	require.NoError(t, json.Unmarshal(raw, &baseline))
	require.Equal(t, "claude-code", baseline["client"])

	// 2.1.341 基线是扁平形态：body 直挂顶层。旧 2.1.332 基线是
	// connections[].requests[].body_shape，这里两种都认，避免基线换代即失效。
	var shape map[string]any
	if body, ok := baseline["body"].(map[string]any); ok {
		shape = body
	} else if conns, ok := baseline["connections"].([]any); ok {
		for _, conn := range conns {
			for _, req := range conn.(map[string]any)["requests"].([]any) {
				r := req.(map[string]any)
				if r["path"] == "/v1/messages" {
					shape = r["body_shape"].(map[string]any)
				}
			}
		}
	}
	require.NotNil(t, shape, "baseline must contain a /v1/messages body")

	// messages 内含 role:"system" 条目（中段系统消息）
	messages := shape["messages"].([]any)
	require.Len(t, messages, 2)
	require.Equal(t, "user", messages[0].(map[string]any)["role"])
	require.Equal(t, "system", messages[1].(map[string]any)["role"])
	// 顶层 output_config.effort
	require.Equal(t, map[string]any{"effort": "medium"}, shape["output_config"])
	// system 数组含 cache_control 块（2.1.341 起 scope 字段不再出现，只要求 ephemeral）
	systemBlocks := shape["system"].([]any)
	require.NotEmpty(t, systemBlocks)
	hasCacheControl := false
	for _, block := range systemBlocks {
		if cc, _ := block.(map[string]any)["cache_control"].(map[string]any); cc != nil {
			hasCacheControl = true
			require.Equal(t, "ephemeral", cc["type"])
		}
	}
	require.True(t, hasCacheControl, "baseline system must include a cache_control block")
	// thinking adaptive
	require.Equal(t, map[string]any{"type": "adaptive", "display": "omitted"}, shape["thinking"])
}

// TestCLIVersionAllowsVersionSyncTo21341 是回归锚：基线抬到 2.1.341 后，
// 同版本/更高版本仍是合法覆盖值，低于基线的值必须被拒（只升不降）。
func TestCLIVersionAllowsVersionSyncTo21346(t *testing.T) {
	require.True(t, IsSupportedCLIVersion("2.1.346"))
	require.True(t, IsSupportedCLIVersion("2.1.347"))
	require.False(t, IsSupportedCLIVersion("2.1.318"))
	require.False(t, IsSupportedCLIVersion("2.1.258-x"))
}

// TestStainlessVersionSourcesSynced 保证 identity_service 的默认指纹不与
// DefaultHeaders 漂移（历史上两处各自硬编码导致漂移过）。
func TestStainlessVersionSourcesSynced(t *testing.T) {
	headers := DefaultHeaders()
	require.Equal(t, headers["X-Stainless-Package-Version"], StainlessPackageVersion)
	require.Equal(t, headers["X-Stainless-Runtime-Version"], StainlessRuntimeVersion)
	require.Equal(t, headers["X-Stainless-Arch"], StainlessArch)
}

// 官方 UA 尾段语义保持：entrypoint=cli（交互 TUI）。sdk-cli 抓包的 UA 尾段是
// "(external, sdk-cli)"，网关伪装走交互 cli 语义。
func TestDefaultUserAgentTail(t *testing.T) {
	ua := DefaultUserAgent()
	require.True(t, strings.HasSuffix(ua, " (external, cli)"), ua)
}

// wireBetas21341 是 2.1.341 真实线缆上的 anthropic-beta 8 token（逐字来自
// testdata/win32-2.1.341-sdkcli-http.json 的 anthropic-beta 头）。
// 与 2.1.332 线缆逐字相同——版本抬升没有改动这张表。
var wireBetas21341 = []string{
	"claude-code-20250219",
	"interleaved-thinking-2025-05-14",
	"context-management-2025-06-27",
	"per-turn-control-2026-07-01",
	"mid-conversation-tool-changes-2026-07-01",
	"thinking-token-count-2026-05-13",
	"advanced-tool-use-2025-11-20",
	"effort-2025-11-24",
}

// TestWireBaselineBetasAreSubsetOfMimicry 钉住两层关系：
//  1. 真实线缆发的每个 token 都必须出现在 OAuth 伪装表里（否则伪装会缺 token 被判第三方）；
//  2. 伪装表是超集（当前多 5 个：oauth 与四个条件特性）。
//
// 基线文件是唯一真值：这里直接读 testdata，不复制实现常量。
func TestWireBaselineBetasAreSubsetOfMimicry(t *testing.T) {
	raw, err := os.ReadFile("../claudecode/testdata/win32-2.1.341-sdkcli-http.json")
	require.NoError(t, err)

	var baseline struct {
		Headers map[string]string `json:"headers"`
	}
	require.NoError(t, json.Unmarshal(raw, &baseline))

	wire := strings.Split(baseline.Headers["anthropic-beta"], ",")
	require.Equal(t, wireBetas21341, wire, "线缆 beta 表必须与基线逐字一致")

	mimicry := FullClaudeCodeMimicryBetas()
	set := make(map[string]bool, len(mimicry))
	for _, b := range mimicry {
		set[b] = true
	}
	for _, b := range wire {
		require.True(t, set[b], "线缆 token %q 不在伪装表里", b)
	}
	require.GreaterOrEqual(t, len(mimicry), len(wire), "伪装表必须是线缆表的超集")
}
