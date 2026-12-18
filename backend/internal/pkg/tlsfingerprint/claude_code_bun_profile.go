package tlsfingerprint

// 官方 Claude Code CLI 2.1.332（linux-x64，Bun 1.4.6 内嵌）TLS 画像。
// 基线：backend/internal/pkg/claudecode/testdata/linux-2.1.332-sdkcli-http.json（2026-11-26 抓包）。
//
// 同一进程并存两个 HTTP 栈，TLS ClientHello 不同：
//   - Bun fetch 栈：主 API（POST /v1/messages）、第一方遥测
//     （POST /api/event_logging/v2/batch）、Sentry（POST /api/eval/*）、启动
//     HEAD /api/hello——ALPN 显式 ["http/1.1"]，17 套件。
//   - Node undici 栈：启动探测面（GET /api/claude_code/settings、
//     /api/claude_cli/bootstrap、/api/claude_code/policy_limits、
//     /api/claude_code_penguin_mode、/api/directory/server-urls、
//     organizations/metrics_enabled）——不发送 ALPN 扩展，18 套件
//     （多一个 0xc027）。
//
// 会话复用：Bun 栈在同栈内复用（基线 conn3/5/6 reused=True，复用握手尾部追加
// ext 41 pre_shared_key），与 Gemini CLI 画像相同的 OmitEmptyPsk 语义。

// IsClaudeAlignedProfileName reports whether the profile carries the official main-API
// (Bun fetch stack) header order rewrite. Only the Bun profile does: the undici probe stack
// writes headers in a different order (baseline conn1: Accept, x-api-key, User-Agent,
// Cache-Control, Pragma, Accept-Encoding, Host, Connection) and is not rewritten.
func IsClaudeAlignedProfileName(name string) bool {
	return name == ClaudeCodeBunProfile().Name
}

// ClaudeCodeBunProfile 返回主 API / 遥测路径（Bun fetch 栈）的 TLS 画像。
func ClaudeCodeBunProfile() *Profile {
	return &Profile{
		Name:                "Claude Code 2.1.332 (Bun 1.4.6 fetch)",
		CipherSuites:        claudeBunCipherSuites,
		Curves:              claudeBunSupportedGroups,
		PointFormats:        claudeBunPointFormats,
		SignatureAlgorithms: claudeBunSignatureAlgorithms,
		SupportedVersions:   claudeBunSupportedVersions,
		KeyShareGroups:      claudeBunKeyShareGroups,
		PSKModes:            claudeBunPSKModes,
		ALPNProtocols:       []string{"http/1.1"},
		Extensions:          claudeBunExtensionOrder,
		EnableGREASE:        false,
	}
}

// ClaudeCodeUndiciProfile 返回启动探测面（Node undici 栈）的 TLS 画像。
// undici 的 ClientHello 不带 ALPN 扩展（ALPN 由 HTTP 层决定，连接层不声明）。
func ClaudeCodeUndiciProfile() *Profile {
	return &Profile{
		Name:                "Claude Code 2.1.332 (Node undici)",
		CipherSuites:        claudeUndiciCipherSuites,
		Curves:              claudeBunSupportedGroups,
		PointFormats:        claudeBunPointFormats,
		SignatureAlgorithms: claudeBunSignatureAlgorithms,
		SupportedVersions:   claudeBunSupportedVersions,
		KeyShareGroups:      claudeBunKeyShareGroups,
		PSKModes:            claudeBunPSKModes,
		ALPNProtocols:       nil, // 无 ALPN 扩展（ext 列表不含 0x10）
		Extensions:          claudeUndiciExtensionOrder,
		EnableGREASE:        false,
	}
}

// claudeBunCipherSuites 是 Bun 栈 verbatim 套件表（17 个）。
var claudeBunCipherSuites = []uint16{
	0x1301, 0x1302, 0x1303, // TLS 1.3: AES_128, AES_256, CHACHA20
	0xc02b, 0xc02f, 0xc02c, 0xc030, // ECDHE ECDSA/RSA AES-GCM 128/256
	0xcca9, 0xcca8, // ECDHE ECDSA/RSA ChaCha20
	0xc009, 0xc013, 0xc00a, 0xc014, // ECDHE ECDSA/RSA AES-CBC 128/256
	0x009c, 0x009d, // RSA AES-GCM 128/256
	0x002f, 0x0035, // RSA AES-CBC 128/256
}

// claudeUndiciCipherSuites 是 undici 栈 verbatim 套件表（18 个；
// 比 Bun 栈多 0xc027 ECDHE-RSA-AES128-SHA）。
var claudeUndiciCipherSuites = []uint16{
	0x1301, 0x1302, 0x1303,
	0xc02f, 0xc02b, 0xc030, 0xc02c,
	0xc027, // ECDHE-RSA-AES128-SHA（undici 独有）
	0xcca9, 0xcca8,
	0xc009, 0xc013, 0xc00a, 0xc014,
	0x009c, 0x009d,
	0x002f, 0x0035,
}

// claudeBunSupportedGroups 是 verbatim supported_groups（两栈一致）：
// X25519MLKEM768 混合组第一，其后 X25519 / secp256r1 / secp384r1
// （无 secp521r1、无 ffdhe）。
var claudeBunSupportedGroups = []uint16{
	0x11ec, // X25519MLKEM768
	0x001d, // X25519
	0x0017, // secp256r1
	0x0018, // secp384r1
}

var claudeBunPointFormats = []uint16{0}

// claudeBunSignatureAlgorithms 是 verbatim signature_algorithms（两栈一致，
// Node 26 在 rsa_pkcs1_sha512 之后插入 ed25519 与 ecdsa_secp521r1_sha512）。
var claudeBunSignatureAlgorithms = []uint16{
	0x0403, 0x0804, 0x0401, // ecdsa_secp256r1_sha256, rsa_pss_rsae_sha256, rsa_pkcs1_sha256
	0x0503, 0x0805, 0x0501, // ecdsa_secp384r1_sha384, rsa_pss_rsae_sha384, rsa_pkcs1_sha384
	0x0806, 0x0601, // rsa_pss_rsae_sha512, rsa_pkcs1_sha512
	0x0807, // ed25519（Node 26 新增）
	0x0603, // ecdsa_secp521r1_sha512（Node 26 新增）
	0x0201, // rsa_pkcs1_sha1
}

var claudeBunSupportedVersions = []uint16{0x0304, 0x0303}

var claudeBunKeyShareGroups = []uint16{0x11ec, 0x001d}

var claudeBunPSKModes = []uint16{1}

// claudeBunExtensionOrder 是 Bun 栈 verbatim 扩展顺序；复用握手尾部追加 ext 41
// （pre_shared_key）。与 Gemini 画像相同：PSK 槽必备（utls 会话复用需要），
// OmitEmptyPsk 使首握手省略它、复用握手发送它，与官方首连/复用形态一致。
var claudeBunExtensionOrder = []uint16{
	0x0000, // server_name
	0x0017, // extended_master_secret
	0xff01, // renegotiation_info
	0x000a, // supported_groups
	0x000b, // ec_point_formats
	0x0023, // session_ticket (empty)
	0x0010, // alpn ["http/1.1"]
	0x0005, // status_request (OCSP)
	0x000d, // signature_algorithms
	0x0012, // signed_certificate_timestamp
	0x0033, // key_share
	0x002d, // psk_key_exchange_modes
	0x002b, // supported_versions
	0x0029, // pre_shared_key（无缓存会话时省略；复用握手时最后一位）
}

// claudeUndiciExtensionOrder 是 undici 栈 verbatim 扩展顺序（无 ALPN /
// status_request / sct；复用握手同样尾部追加 ext 41）。
var claudeUndiciExtensionOrder = []uint16{
	0x0000, // server_name
	0x0017, // extended_master_secret
	0xff01, // renegotiation_info
	0x000a, // supported_groups
	0x000b, // ec_point_formats
	0x0023, // session_ticket (empty)
	0x000d, // signature_algorithms
	0x0033, // key_share
	0x002d, // psk_key_exchange_modes
	0x002b, // supported_versions
	0x0029, // pre_shared_key
}
