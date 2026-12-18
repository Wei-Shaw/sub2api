package claudecode

import "fmt"

// 官方 Claude Code CLI 2.1.332 启动探测面（基线 conn0/1/2/4 逐字）。
// CLI 启动时向 api.anthropic.com 发 7 个探测请求，分两栈：
//   - Bun fetch 栈（ALPN http/1.1）：HEAD /api/hello（无认证）
//   - Node undici 栈（无 ALPN 扩展）：其余 6 个
//
// 头部形态逐字来自基线：
//   - undici 栈 UA 两形态：claude-code/<ver>（settings/penguin/policy/bootstrap）、
//     claude-cli/<ver> (external, <entrypoint>)（directory/metrics）
//   - Accept: application/json, text/plain, */*
//   - Accept-Encoding: gzip, compress, deflate, br（undici 栈独有 compress、无 zstd）
//   - Cache-Control: no-cache + Pragma: no-cache（settings/policy_limits 带）
//   - 认证：基线抓包为 x-api-key（API-key 环境）；OAuth 会话应为 authorization
//     Bearer（由调用方选择 authScheme）

// ProbeRequest 描述一个启动探测请求。
type ProbeRequest struct {
	Method        string
	Path          string
	Query         string // 不含 '?'；空表示无查询参数
	UAKind        string // "bun" | "sdk"（claude-code/<ver>）| "cli"（claude-cli/<ver> (external, ...)）
	EntrypointTag string // UAKind=cli 时的 entrypoint 尾段
	NoCache       bool   // 带 Cache-Control/Pragma: no-cache
	Auth          bool   // 带认证头
	// ClientCapabilities 是 anthropic-client-capabilities 头的值;
	// 仅 policy_limits 探测携带(官方 rev7 重抓确证:computer_use_apps_v1)。
	ClientCapabilities string
}

// StartupProbes 返回 2.1.332 启动探测请求序列（7 个，基线顺序）。
func StartupProbes(version, entrypoint string) []ProbeRequest {
	return []ProbeRequest{
		{Method: "HEAD", Path: "/api/hello", UAKind: "bun"},
		{Method: "GET", Path: "/api/claude_code/settings", UAKind: "sdk", NoCache: true, Auth: true},
		{Method: "GET", Path: "/api/claude_code_penguin_mode", UAKind: "sdk", Auth: true},
		{Method: "GET", Path: "/api/claude_code/policy_limits", UAKind: "sdk", NoCache: true, Auth: true, ClientCapabilities: "computer_use_apps_v1"},
		{Method: "GET", Path: "/api/claude_cli/bootstrap", Query: "entrypoint=" + entrypoint, UAKind: "sdk", Auth: true},
		{Method: "GET", Path: "/api/directory/server-urls", UAKind: "cli", EntrypointTag: entrypoint},
		{Method: "GET", Path: "/api/claude_code/organizations/metrics_enabled", UAKind: "cli", EntrypointTag: entrypoint, Auth: true},
	}
}

// TelemetrySDKUserAgentPrefix 是 claude-code/<version> UA 模板前缀（探测面 undici 栈）。
const TelemetrySDKUserAgentPrefix = "claude-code/"

// ProbeUserAgent 返回探测请求的官方 UA。
func ProbeUserAgent(req ProbeRequest, version, entrypoint string) string {
	switch req.UAKind {
	case "bun":
		return TelemetryBunUserAgent
	case "sdk":
		return TelemetrySDKUserAgentPrefix + version
	default: // cli
		return fmt.Sprintf("claude-cli/%s (external, %s)", version, entrypoint)
	}
}

// ProbeAcceptEncoding 是 undici 探测栈的 Accept-Encoding（含 compress、无 zstd；
// 与 Bun 栈的 "gzip, deflate, br, zstd" 不同，基线逐字）。
const ProbeAcceptEncoding = "gzip, compress, deflate, br"

// ProbeAccept 是 undici 探测栈的 Accept。
const ProbeAccept = "application/json, text/plain, */*"

// ProbeNoCacheValue 是 Cache-Control/Pragma 的值（基线 8 字符，"no-cache"）。
const ProbeNoCacheValue = "no-cache"
