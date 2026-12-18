package claudecode

// 官方 Claude Code CLI 2.1.332 第一方遥测面（基线
// linux-2.1.332-sdkcli-http.json conn3/conn6 + 二进制常量反编译）：
//
//	POST https://api.anthropic.com/api/event_logging/v2/batch
//
// 线缆形态：
//   - 头：Content-Type: application/json、x-api-key、x-service-name: claude-code、
//     User-Agent: Bun/1.4.6（启动 batch）/ claude-code/2.1.332（退出 batch）、
//     Accept: */*（启动）/ application/json, text/plain, */*（退出）、gzip 压缩
//   - 体：{"events":[{event_type:"ClaudeCodeInternalEvent", event_data:{...}}]}
//   - batcher 参数（二进制）：timeout 10s、maxBatchSize 200、batchDelayMs 100、
//     baseBackoff 500ms→max 30s、maxAttempts 8

// TelemetryEvent 是 event_data 的线缆形态（字段名逐字来自基线）。
type TelemetryEvent struct {
	EventID         string `json:"event_id"`
	EventName       string `json:"event_name"`
	ClientTimestamp string `json:"client_timestamp"`
	DeviceID        string `json:"device_id"`
	SessionID       string `json:"session_id"`
	Model           string `json:"model,omitempty"`
	UserType        string `json:"user_type"`
	IsInteractive   bool   `json:"is_interactive"`
	ClientType      string `json:"client_type"`
	Entrypoint      string `json:"entrypoint"`
	// 官方条件字段（rev9 完整重抓确证：仅部分事件携带）：
	// betas = 当前 anthropic-beta 表逗号串；process = base64 进程运行时统计。
	Betas              string       `json:"betas,omitempty"`
	Process            string       `json:"process,omitempty"`
	Env                TelemetryEnv `json:"env"`
	AdditionalMetadata string       `json:"additional_metadata,omitempty"`
}

// TelemetryEnv 是事件 env 块（基线逐字字段集）。
type TelemetryEnv struct {
	Platform        string `json:"platform"`
	PlatformRaw     string `json:"platform_raw"`
	Arch            string `json:"arch"`
	Terminal        string `json:"terminal"`
	Shell           string `json:"shell"`
	PackageManagers string `json:"package_managers"`
	Runtimes        string `json:"runtimes"`
	// 第一方（非 CI）条件字段（rev9/rev4 重抓确证）
	NodeVersion           string `json:"node_version,omitempty"`
	IsRunningWithBun      bool   `json:"is_running_with_bun,omitempty"`
	IsCI                  bool   `json:"is_ci"`
	IsClaubbit            bool   `json:"is_claubbit"`
	IsGitHubAction        bool   `json:"is_github_action"`
	IsClaudeCodeAction    bool   `json:"is_claude_code_action"`
	IsClaudeCodeRemote    bool   `json:"is_claude_code_remote"`
	IsLocalAgentMode      bool   `json:"is_local_agent_mode"`
	IsConductor           bool   `json:"is_conductor"`
	DeploymentEnvironment string `json:"deployment_environment,omitempty"`
	WSLVersion            string `json:"wsl_version,omitempty"`
	LinuxDistroID         string `json:"linux_distro_id,omitempty"`
	LinuxDistroVersion    string `json:"linux_distro_version,omitempty"`
	LinuxKernel           string `json:"linux_kernel,omitempty"`
	Version               string `json:"version"`
	VersionBase           string `json:"version_base"`
	BuildTime             string `json:"build_time"`
	IsClaudeAIAuth        bool   `json:"is_claude_ai_auth"`
}

// TelemetryEventEnvelope 是 events 数组元素的顶层形态。
type TelemetryEventEnvelope struct {
	EventType string         `json:"event_type"`
	EventData TelemetryEvent `json:"event_data"`
}

// TelemetryBatch 是 event_logging batch 请求体。
type TelemetryBatch struct {
	Events []TelemetryEventEnvelope `json:"events"`
}

// 2.1.332 构建元数据（UA / env.version 用）。
const (
	TelemetryBuildTime = "2026-12-11T11:58:12Z"
	// TelemetryServiceName 是 x-service-name 头的值（基线 11 字符 = "claude-code"，
	// 二进制 x-service-name 常量对应）。
	TelemetryServiceName = "claude-code"
	// TelemetryBunUserAgent 是启动 batch 的 UA（遥测走 Bun 原生 fetch）。
	TelemetryBunUserAgent = "Bun/1.4.6"
	// TelemetrySDKUserAgent 是退出 batch 的 UA（claude-code/<version> 模板，无尾段）。
	TelemetrySDKUserAgent = "claude-code/" + CLIBuildVersion
	// TelemetryEndpoint 是第一方遥测 batch 端点。
	TelemetryEndpoint = "/api/event_logging/v2/batch"
)

// SentryEvalClientKey 是 GrowthBook feature-flag eval 端点的固定 clientKey
// （二进制 X$() 逐字；基线 conn3 路径 /api/eval/sdk-zAZezfDKGoZuXXKe）。
// 注意：这不是 Sentry 错误上报——是特性开关评估面（GrowthBook eval），
// CLI 在 eval 失败时自行回退本地 flag，因此该请求 best-effort 即可。
const SentryEvalClientKey = "sdk-zAZezfDKGoZuXXKe"

// SentryEvalEndpointPath 返回 eval 请求路径。
func SentryEvalEndpointPath() string {
	return "/api/eval/" + SentryEvalClientKey
}

// SentryEvalHeaders 返回 eval 请求头（基线 conn3 逐字：UA claude-code/<ver>、
// Accept */*、Content-Type application/json；认证与 Host 由调用方补）。
func SentryEvalHeaders(version string) map[string]string {
	return map[string]string{
		"Content-Type":    "application/json",
		"User-Agent":      TelemetrySDKUserAgentPrefix + version,
		"Accept":          "*/*",
		"Accept-Encoding": "gzip, deflate, br, zstd",
	}
}

// CLIBuildVersion 是 2.1.341 的固定版本（遥测 UA 模板用；伪装版本号本身经
// pkg/claude 的运行期解析，遥测面与主 API 需同版本时由调用方传入）。
const CLIBuildVersion = "2.1.346"

// NewTelemetryEnv 返回交互式 CLI（entrypoint=cli）的 env 块。
// machine 字段取一组稳定形态（x64 Linux 服务器侧部署的典型值）；is_ci=false、
// is_claude_ai_auth=false（OAuth 订阅账号语义）。
func NewTelemetryEnv(version string) TelemetryEnv {
	return TelemetryEnv{
		Platform:        "linux",
		PlatformRaw:     "linux",
		Arch:            "x64",
		Terminal:        "xterm-256color",
		Shell:           "bash",
		PackageManagers: "npm",
		Runtimes:        "node",
		Version:         version,
		VersionBase:     version,
		BuildTime:       TelemetryBuildTime,
	}
}

// NewTelemetryEvent 构造一条 ClaudeCodeInternalEvent 信封。
// clientType/entrypoint/isInteractive 由调用方按会话语义传入
// （网关伪装交互 CLI：client_type=cli、entrypoint=cli、is_interactive=true）。
func NewTelemetryEvent(eventID, eventName, clientTimestamp, deviceID, sessionID, model, clientType, entrypoint string, isInteractive bool, env TelemetryEnv) TelemetryEventEnvelope {
	return TelemetryEventEnvelope{
		EventType: "ClaudeCodeInternalEvent",
		EventData: TelemetryEvent{
			EventID:         eventID,
			EventName:       eventName,
			ClientTimestamp: clientTimestamp,
			DeviceID:        deviceID,
			SessionID:       sessionID,
			Model:           model,
			UserType:        "external",
			IsInteractive:   isInteractive,
			ClientType:      clientType,
			Entrypoint:      entrypoint,
			Env:             env,
		},
	}
}

// TelemetryBatchHeaders 返回 event_logging batch 的请求头（Bun fetch 栈线缆形态，
// 键为官方线缆大小写；authorization/x-api-key 与 Host/Connection 等由调用方补齐）。
func TelemetryBatchHeaders() map[string]string {
	return map[string]string{
		"Content-Type":    "application/json",
		"x-service-name":  TelemetryServiceName,
		"User-Agent":      TelemetryBunUserAgent,
		"Accept":          "*/*",
		"Accept-Encoding": "gzip, deflate, br, zstd",
	}
}

// TelemetryBatchHeadersForExit 返回退出 batch 的请求头（基线 conn6 逐字）：
// UA 换 claude-code/<version>（SDK 栈模板，无尾段），Accept 换
// "application/json, text/plain, */*"，其余与启动 batch 同。
func TelemetryBatchHeadersForExit(version string) map[string]string {
	return map[string]string{
		"Content-Type":    "application/json",
		"x-service-name":  TelemetryServiceName,
		"User-Agent":      TelemetrySDKUserAgentPrefix + version,
		"Accept":          "application/json, text/plain, */*",
		"Accept-Encoding": "gzip, deflate, br, zstd",
	}
}
