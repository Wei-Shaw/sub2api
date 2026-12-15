package service

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"golang.org/x/net/http/httpguts"
)

// 账号级客户端身份伪装（仅对 Anthropic / OpenAI / 多协议平台的 api_key 账号生效；
// OAuth / SetupToken / ServiceAccount / Bedrock 账号保持既有身份收口，完全 no-op）。
const (
	credKeyClientIdentityPreset    = "client_identity_preset"
	credKeyClientIdentityVersion   = "client_identity_version"
	credKeyClientIdentityUserAgent = "client_identity_user_agent"

	maxClientIdentityVersionLength   = 64
	maxClientIdentityUserAgentLength = 512

	actualOutboundUserAgentContextKey = "gateway_actual_outbound_user_agent"
)

// ClientIdentityPreset 定义账号级客户端身份伪装预设。
type ClientIdentityPreset string

const (
	ClientIdentityPresetNone       ClientIdentityPreset = ""
	ClientIdentityPresetClaudeCode ClientIdentityPreset = "claude_code"
	ClientIdentityPresetCodexCLI   ClientIdentityPreset = "codex_cli"
	ClientIdentityPresetCustom     ClientIdentityPreset = "custom"
)

// ClientIdentityProtocol 标识当前出站请求的协议族，用于决定注入哪一套配套头。
type ClientIdentityProtocol string

const (
	ClientIdentityProtocolAnthropic ClientIdentityProtocol = "anthropic"
	ClientIdentityProtocolOpenAI    ClientIdentityProtocol = "openai"
)

// ClientIdentityConfig 描述账号上生效的客户端身份伪装配置。
type ClientIdentityConfig struct {
	Preset    ClientIdentityPreset
	Version   string
	UserAgent string
}

// Enabled 返回账号是否启用了有效的客户端身份伪装配置。
func (c ClientIdentityConfig) Enabled() bool {
	return c.Preset != ClientIdentityPresetNone
}

// ClientIdentityApplyOptions 控制身份伪装头在不同出站场景下的注入细节。
type ClientIdentityApplyOptions struct {
	Protocol ClientIdentityProtocol
	IsStream bool
}

// claudeClientIdentityVersionPattern 允许形如 2.1.321 或 2.1.321-beta.1 的合法 semver，
// 拒绝任意字节/空白/控制字符，防止拼入 User-Agent 后产生畸形请求头。
// 与内置下限校验不同，API Key 账号面对的第三方中转可能有任意版本要求，故只校验格式合法性。
var claudeClientIdentityVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)

// NormalizeClientIdentityClaudeVersion 校验并归一化用于身份伪装的 Claude Code 版本号。
func NormalizeClientIdentityClaudeVersion(version string) string {
	version = strings.TrimSpace(version)
	if version == "" || len(version) > maxClientIdentityVersionLength || !claudeClientIdentityVersionPattern.MatchString(version) {
		return ""
	}
	return version
}

// IsClientIdentitySpoofEligible 报告账号是否支持配置账号级客户端身份伪装。
// 仅开放 Anthropic / OpenAI / 多协议平台的 api_key 账号，不影响 OAuth 既有身份收口。
func (a *Account) IsClientIdentitySpoofEligible() bool {
	if a == nil {
		return false
	}
	switch {
	case a.Platform == PlatformAnthropic, a.Platform == PlatformOpenAI, IsMultiProtocolAPIKeyProvider(a.Platform):
		return a.Type == AccountTypeAPIKey
	default:
		return false
	}
}

// GetClientIdentityConfig 解析账号上生效的客户端身份伪装配置。
// 不符合资格、未配置或存量脏数据时返回零值（Enabled() == false）。
func (a *Account) GetClientIdentityConfig() ClientIdentityConfig {
	if !a.IsClientIdentitySpoofEligible() || a.Credentials == nil {
		return ClientIdentityConfig{}
	}
	preset := ClientIdentityPreset(strings.ToLower(strings.TrimSpace(a.GetCredential(credKeyClientIdentityPreset))))
	switch preset {
	case ClientIdentityPresetClaudeCode:
		return ClientIdentityConfig{
			Preset:  preset,
			Version: NormalizeClientIdentityClaudeVersion(a.GetCredential(credKeyClientIdentityVersion)),
		}
	case ClientIdentityPresetCodexCLI:
		return ClientIdentityConfig{
			Preset:  preset,
			Version: NormalizeCodexClientVersion(a.GetCredential(credKeyClientIdentityVersion)),
		}
	case ClientIdentityPresetCustom:
		ua := strings.TrimSpace(a.GetCredential(credKeyClientIdentityUserAgent))
		if ua == "" || len(ua) > maxClientIdentityUserAgentLength || !httpguts.ValidHeaderFieldValue(ua) {
			return ClientIdentityConfig{}
		}
		return ClientIdentityConfig{
			Preset:    preset,
			UserAgent: ua,
		}
	default:
		return ClientIdentityConfig{}
	}
}

// HasClientIdentitySpoof 报告账号是否启用了有效的客户端身份伪装。
func (a *Account) HasClientIdentitySpoof() bool {
	return a.GetClientIdentityConfig().Enabled()
}

// buildClaudeCodeIdentityUserAgent 按可选版本号生成规范 Claude Code User-Agent。
// 版本为空时自动跟随项目当前生效版本（后台配置 / 自动同步 / 内置常量）。
func buildClaudeCodeIdentityUserAgent(version string) string {
	if v := NormalizeClientIdentityClaudeVersion(version); v != "" {
		return "claude-cli/" + v + " (external, cli)"
	}
	return claude.DefaultUserAgent()
}

// resolveCodexIdentityForClientSpoof 按可选版本号生成自洽的 Codex CLI 出站身份三元组。
// 版本为空时复用全局 Codex 规范身份（openai_codex_user_agent + 后台/自动同步版本号 + 编译期兜底）；
// 版本显式指定时使用指定版本构建同源的 userAgent / originator / version。
func resolveCodexIdentityForClientSpoof(version string) codexOutboundIdentity {
	if v := NormalizeCodexClientVersion(version); v != "" {
		return codexOutboundIdentity{
			userAgent:  buildCodexCLIUserAgent(v),
			originator: openai.CodexDefaultOriginator,
			version:    v,
		}
	}
	return resolveCodexOutboundIdentity("")
}

// claudeStainlessResidualHeaders 列出非 Claude 预设时应清理的 Anthropic SDK 专属头，
// 防止出现“UA 是 codex_cli_rs、x-stainless 却是 js/python”的矛盾身份。
var claudeStainlessResidualHeaders = []string{
	"x-stainless-lang",
	"x-stainless-package-version",
	"x-stainless-os",
	"x-stainless-arch",
	"x-stainless-runtime",
	"x-stainless-runtime-version",
	"x-stainless-retry-count",
	"x-stainless-timeout",
	"x-stainless-helper-method",
	"x-app",
	"anthropic-dangerous-direct-browser-access",
}

// ApplyClientIdentity 将账号配置的客户端身份伪装应用到出站请求头。
// 返回值表示是否实际应用了伪装规则。
//
// 优先级约定：
//
//	入站透传 < 历史 credentials.user_agent < 全局 force_codex_cli 兜底
//	< 账号级客户端身份伪装（本方法）< 账号级 header_overrides（最终微调）
//
// 对 OAuth / 未配置的 api_key 账号为纯 no-op。
func (a *Account) ApplyClientIdentity(h http.Header, opts ClientIdentityApplyOptions) bool {
	if h == nil {
		return false
	}
	cfg := a.GetClientIdentityConfig()
	if !cfg.Enabled() {
		return false
	}

	useWireCasing := opts.Protocol == ClientIdentityProtocolAnthropic
	setHeader := func(name, value string) {
		if useWireCasing {
			setHeaderCaseInsensitiveWire(h, name, value)
		} else {
			setHeaderCaseInsensitiveCanonical(h, name, value)
		}
	}

	switch cfg.Preset {
	case ClientIdentityPresetClaudeCode:
		ua := buildClaudeCodeIdentityUserAgent(cfg.Version)
		// 清理可能由客户端透传的 Codex 专属头，避免异构身份并存。
		deleteHeaderCaseInsensitive(h, "originator")
		deleteHeaderCaseInsensitive(h, "version")

		if opts.Protocol == ClientIdentityProtocolAnthropic {
			for key, value := range claude.DefaultHeaders() {
				if value == "" {
					continue
				}
				if strings.EqualFold(key, "User-Agent") {
					value = ua
				}
				setHeader(key, value)
			}
			setHeader("Accept", "application/json")
			if getHeaderCaseInsensitive(h, "anthropic-version") == "" {
				setHeader("anthropic-version", "2023-06-01")
			}
			if opts.IsStream {
				setHeader("x-stainless-helper-method", "stream")
			} else {
				deleteHeaderCaseInsensitive(h, "x-stainless-helper-method")
			}
		} else {
			setHeader("User-Agent", ua)
		}
		return true

	case ClientIdentityPresetCodexCLI:
		identity := resolveCodexIdentityForClientSpoof(cfg.Version)
		// 清理可能由客户端透传的 Anthropic SDK 专属头，防止异构头冲突。
		for _, name := range claudeStainlessResidualHeaders {
			deleteHeaderCaseInsensitive(h, name)
		}

		setHeader("User-Agent", identity.userAgent)
		if opts.Protocol == ClientIdentityProtocolOpenAI {
			setHeader("Originator", identity.originator)
			setHeader("Version", identity.version)
		}
		return true

	case ClientIdentityPresetCustom:
		setHeader("User-Agent", cfg.UserAgent)
		return true
	}

	return false
}

// NormalizeClientIdentityCredentials 校验并原地规范化 credentials 中的客户端身份伪装字段。
// 供账号创建/更新/复制/批量更新的保存路径调用；未携带相关字段时为 no-op。
// 注意：保留显式传入的空串（用于批量更新 JSONB 合并语义清空旧值）。
func NormalizeClientIdentityCredentials(credentials map[string]any) error {
	if credentials == nil {
		return nil
	}

	_, hasPreset := credentials[credKeyClientIdentityPreset]
	_, hasVersion := credentials[credKeyClientIdentityVersion]
	_, hasUA := credentials[credKeyClientIdentityUserAgent]
	if !hasPreset && !hasVersion && !hasUA {
		return nil
	}

	presetStr, err := parseOptionalCredentialString(credentials, credKeyClientIdentityPreset, "INVALID_CLIENT_IDENTITY")
	if err != nil {
		return err
	}
	versionStr, err := parseOptionalCredentialString(credentials, credKeyClientIdentityVersion, "INVALID_CLIENT_IDENTITY")
	if err != nil {
		return err
	}
	uaStr, err := parseOptionalCredentialString(credentials, credKeyClientIdentityUserAgent, "INVALID_CLIENT_IDENTITY")
	if err != nil {
		return err
	}

	preset := ClientIdentityPreset(strings.ToLower(strings.TrimSpace(presetStr)))
	version := strings.TrimSpace(versionStr)
	ua := strings.TrimSpace(uaStr)

	switch preset {
	case ClientIdentityPresetNone:
		// 显式关闭（或仅携带孤儿字段）：把相关键全部规整为空串，确保批量更新
		// JSONB 顶层合并即使只传 client_identity_preset="" 也能彻底清空存量值。
		if hasPreset || hasVersion || hasUA {
			credentials[credKeyClientIdentityPreset] = ""
			credentials[credKeyClientIdentityVersion] = ""
			credentials[credKeyClientIdentityUserAgent] = ""
		}
		return nil

	case ClientIdentityPresetClaudeCode:
		if version != "" && NormalizeClientIdentityClaudeVersion(version) == "" {
			return infraerrors.New(http.StatusBadRequest, "INVALID_CLIENT_IDENTITY",
				"client_identity_version must be a valid semver version (e.g. 2.1.321)")
		}
		credentials[credKeyClientIdentityPreset] = string(preset)
		credentials[credKeyClientIdentityVersion] = version
		// 显式清空无关子键，防止批量更新从 custom 切换过来时在 JSONB 中残留旧 UA。
		credentials[credKeyClientIdentityUserAgent] = ""
		return nil

	case ClientIdentityPresetCodexCLI:
		if version != "" && NormalizeCodexClientVersion(version) == "" {
			return infraerrors.New(http.StatusBadRequest, "INVALID_CLIENT_IDENTITY",
				"client_identity_version must be a valid Codex version (e.g. 0.146.0)")
		}
		credentials[credKeyClientIdentityPreset] = string(preset)
		credentials[credKeyClientIdentityVersion] = version
		credentials[credKeyClientIdentityUserAgent] = ""
		return nil

	case ClientIdentityPresetCustom:
		if ua == "" {
			return infraerrors.New(http.StatusBadRequest, "INVALID_CLIENT_IDENTITY",
				"client_identity_user_agent is required when client_identity_preset is custom")
		}
		if len(ua) > maxClientIdentityUserAgentLength {
			return infraerrors.Newf(http.StatusBadRequest, "INVALID_CLIENT_IDENTITY",
				"client_identity_user_agent exceeds %d characters", maxClientIdentityUserAgentLength)
		}
		if !httpguts.ValidHeaderFieldValue(ua) {
			return infraerrors.New(http.StatusBadRequest, "INVALID_CLIENT_IDENTITY",
				"client_identity_user_agent contains invalid header characters")
		}
		credentials[credKeyClientIdentityPreset] = string(preset)
		credentials[credKeyClientIdentityUserAgent] = ua
		// 显式清空无关子键，防止批量更新从预设切换过来时在 JSONB 中残留旧版本号。
		credentials[credKeyClientIdentityVersion] = ""
		return nil

	default:
		return infraerrors.Newf(http.StatusBadRequest, "INVALID_CLIENT_IDENTITY",
			"unsupported client_identity_preset %q (allowed: claude_code, codex_cli, custom)", presetStr)
	}
}

func parseOptionalCredentialString(credentials map[string]any, key, errCode string) (string, error) {
	raw, ok := credentials[key]
	if !ok || raw == nil {
		return "", nil
	}
	str, ok := raw.(string)
	if !ok {
		return "", infraerrors.Newf(http.StatusBadRequest, errCode, "%s must be a string", key)
	}
	return str, nil
}

func deleteHeaderCaseInsensitive(h http.Header, name string) {
	if h == nil || name == "" {
		return
	}
	for existing := range h {
		if strings.EqualFold(existing, name) {
			delete(h, existing)
		}
	}
}

func setHeaderCaseInsensitiveWire(h http.Header, name, value string) {
	if h == nil || name == "" {
		return
	}
	deleteHeaderCaseInsensitive(h, name)
	h[resolveWireCasing(name)] = []string{value}
}

func setHeaderCaseInsensitiveCanonical(h http.Header, name, value string) {
	if h == nil || name == "" {
		return
	}
	deleteHeaderCaseInsensitive(h, name)
	h.Set(name, value)
}

func getHeaderCaseInsensitive(h http.Header, name string) string {
	if h == nil || name == "" {
		return ""
	}
	if v := strings.TrimSpace(h.Get(name)); v != "" {
		return v
	}
	for existing, values := range h {
		if !strings.EqualFold(existing, name) {
			continue
		}
		for _, v := range values {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// SetActualOutboundUserAgent 记录本次请求最终发往上游的 User-Agent。
// 每次发送尝试均覆写（含空串），避免账号 failover 切换后残留前一次尝试的 UA。
func SetActualOutboundUserAgent(c *gin.Context, userAgent string) {
	if c == nil {
		return
	}
	c.Set(actualOutboundUserAgentContextKey, truncateOutboundUserAgent(userAgent))
}

// GetActualOutboundUserAgent 读取本次请求最终发往上游的 User-Agent。
func GetActualOutboundUserAgent(c *gin.Context) string {
	if c == nil {
		return ""
	}
	if raw, ok := c.Get(actualOutboundUserAgentContextKey); ok {
		if ua, ok := raw.(string); ok {
			return strings.TrimSpace(ua)
		}
	}
	return ""
}

// RecordOutboundUserAgentFromHeader 从最终构造完成的出站请求头提取 User-Agent 并写入 gin.Context。
// 必须在所有身份伪装、OpenCode 规范化与 header_overrides 之后调用，确保记录的是上游真实收到的值。
func RecordOutboundUserAgentFromHeader(c *gin.Context, h http.Header) string {
	ua := truncateOutboundUserAgent(getHeaderCaseInsensitive(h, "User-Agent"))
	SetActualOutboundUserAgent(c, ua)
	return ua
}

// ClientIdentityHandshakeKey 返回用于 OpenAI WS 连接池兼容性分桶的身份签名。
// 未启用账号级伪装时返回空串，保持既有连接池复用行为不变；
// 启用或变更伪装配置后，签名随之变化，确保不会复用携带旧握手 UA/originator/version 的连接。
func (a *Account) ClientIdentityHandshakeKey(h http.Header) string {
	cfg := a.GetClientIdentityConfig()
	if !cfg.Enabled() {
		return ""
	}
	return string(cfg.Preset) + "\x00" +
		getHeaderCaseInsensitive(h, "User-Agent") + "\x00" +
		getHeaderCaseInsensitive(h, "Originator") + "\x00" +
		getHeaderCaseInsensitive(h, "Version")
}

func truncateOutboundUserAgent(ua string) string {
	ua = strings.TrimSpace(ua)
	if len(ua) <= maxClientIdentityUserAgentLength {
		return ua
	}
	// 按 UTF-8 rune 边界安全截断，防止截断在多字节字符中间导致数据库编码错误。
	lastValid := 0
	for i := range ua {
		if i > maxClientIdentityUserAgentLength {
			break
		}
		lastValid = i
	}
	return ua[:lastValid]
}
