// Package claudecode — official Claude Code CLI HTTP/1.1 head rewriting.
//
// 官方 CLI 2.1.332 主 API(/v1/messages、遥测 batch、Sentry eval)走 Bun fetch 栈,
// HTTP/1.1,请求头按固定顺序上链(基线 linux-2.1.332-sdkcli-http.json conn5
// header_lines 逐字):
//
//	Accept, Content-Type, User-Agent, X-Claude-Code-Session-Id,
//	X-Stainless-Arch, X-Stainless-Lang, X-Stainless-OS,
//	X-Stainless-Package-Version, X-Stainless-Retry-Count,
//	X-Stainless-Runtime, X-Stainless-Runtime-Version, X-Stainless-Timeout,
//	anthropic-beta, anthropic-dangerous-direct-browser-access, anthropic-version,
//	x-api-key, x-app, x-claude-1p-request-class,
//	x-claude-code-prompt-id, x-claude-code-request-class,
//	x-claude-code-sandy-plover, x-client-request-id,
//	Content-Encoding, Connection, Host, Accept-Encoding, Content-Length
//
// 2.1.341/2.1.346 实测修正：OAuth(Bearer) 请求的 Authorization 槽并非
// x-api-key 同槽位，而是紧跟 Accept、位于 Content-Type 之前：
//
//	Accept, Authorization, Content-Type, User-Agent, ...（341 基线 / 346 1P 抓包）
//
// x-api-key 认证的请求仍保持旧序（Accept, Content-Type, ... anthropic-version,
// x-api-key, x-app）。此外 346 1P 抓包带 gzip 时 Content-Encoding 位于
// x-client-request-id 之后、Connection 之前。
//
// Go 的 net/http 写 canonical-case 头且 Host/Content-Length 由 transport 放在
// transport 决定的位置,因此 aligned transport 在线缆上重写请求头块。
package claudecode

import (
	"bytes"
	"strconv"
	"strings"
)

// ClaudeHeaderOrder 是官方主 API 请求头顺序(小写形式;不含 Authorization,
// 其槽位由请求是否带 Authorization 动态决定);不在表中的头保持原相对顺序
// 排在已知头之后的未知槽。
var ClaudeHeaderOrder = []string{
	"accept", "content-type", "user-agent", "x-claude-code-session-id",
	"x-stainless-arch", "x-stainless-lang", "x-stainless-os",
	"x-stainless-package-version", "x-stainless-retry-count",
	"x-stainless-runtime", "x-stainless-runtime-version", "x-stainless-timeout",
	"anthropic-beta", "anthropic-dangerous-direct-browser-access", "anthropic-version",
	"x-api-key", "x-app", "x-claude-1p-request-class",
	"x-claude-code-prompt-id", "x-claude-code-request-class",
	"x-claude-code-sandy-plover", "x-client-request-id",
}

// claudeHeaderCase 保持官方线缆大小写:Connection/Host/Accept/Content-* 大写,
// 其余按捕获原样(X-Stainless-* 与 X-Claude-Code-Session-Id/Authorization
// 大写开头,anthropic-*/x-* 全小写)。
var claudeHeaderCase = map[string]string{
	"connection":                  "Connection",
	"host":                        "Host",
	"accept-encoding":             "Accept-Encoding",
	"content-encoding":            "Content-Encoding",
	"content-length":              "Content-Length",
	"accept":                      "Accept",
	"authorization":               "Authorization",
	"content-type":                "Content-Type",
	"user-agent":                  "User-Agent",
	"x-claude-code-session-id":    "X-Claude-Code-Session-Id",
	"x-stainless-arch":            "X-Stainless-Arch",
	"x-stainless-lang":            "X-Stainless-Lang",
	"x-stainless-os":              "X-Stainless-OS",
	"x-stainless-package-version": "X-Stainless-Package-Version",
	"x-stainless-retry-count":     "X-Stainless-Retry-Count",
	"x-stainless-runtime":         "X-Stainless-Runtime",
	"x-stainless-runtime-version": "X-Stainless-Runtime-Version",
	"x-stainless-timeout":         "X-Stainless-Timeout",
	"x-stainless-helper-method":   "x-stainless-helper-method",
	"x-app":                       "x-app",
	"x-claude-1p-request-class":   "x-claude-1p-request-class",
	"x-claude-code-prompt-id":     "x-claude-code-prompt-id",
	"x-claude-code-request-class": "x-claude-code-request-class",
	"x-claude-code-sandy-plover":  "x-claude-code-sandy-plover",
	"x-claude-code-agent-type":    "x-claude-code-agent-type",
	"x-client-request-id":         "x-client-request-id",
}

// claudeHeaderRank 返回头的排序秩;未知头 = len(ClaudeHeaderOrder)(未知槽)。
func claudeHeaderRank(name string) int {
	for i, known := range ClaudeHeaderOrder {
		if known == name {
			return i
		}
	}
	return len(ClaudeHeaderOrder)
}

// RewriteClaudeRequestHead 把一个 HTTP/1.1 请求头块(CRLFCRLF 结尾)重写成官方头序
// 与大小写。未知头排在已知头之后(保持原相对顺序);尾段固定为 Content-Encoding →
// Connection → Host → Accept-Encoding → Content-Length。带 Authorization 时它紧跟
// Accept 排在 Content-Type 之前；带 x-api-key 时保持 x-api-key 槽位。
// 非定长帧(chunked/长度非法)原样返回,由 transport 自行处理。
func RewriteClaudeRequestHead(head []byte) []byte {
	lines := strings.Split(strings.TrimSuffix(string(head), "\r\n\r\n"), "\r\n")
	if len(lines) < 2 {
		return head
	}
	requestLine := lines[0]
	type headerLine struct{ lower, value string }
	headers := make([]headerLine, 0, len(lines)-1)
	chunked := false
	hasAuthorization := false
	for _, line := range lines[1:] {
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return head
		}
		lower := strings.ToLower(strings.TrimSpace(name))
		value = strings.TrimLeft(value, " \t")
		switch lower {
		case "content-length":
			if _, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err != nil {
				return head
			}
		case "transfer-encoding":
			chunked = true
		case "authorization":
			hasAuthorization = true
		}
		headers = append(headers, headerLine{lower: lower, value: value})
	}
	if chunked {
		return head
	}

	// 尾段顺序(346 基线):…已知头/未知头 → Content-Encoding → Connection →
	// Host → Accept-Encoding → Content-Length。
	tailRank := func(lower string) (int, bool) {
		switch lower {
		case "content-encoding":
			return 0, true
		case "connection":
			return 1, true
		case "host":
			return 2, true
		case "accept-encoding":
			return 3, true
		case "content-length":
			return 4, true
		}
		return 0, false
	}
	// 已知头与未知槽的最大秩:不带头认证槽时 = len(ClaudeHeaderOrder)；
	// 带 Authorization 时多占 1 个槽(accept 与 content-type 之间)，未知槽后移 1。
	knownCount := len(ClaudeHeaderOrder)
	unknownRank := knownCount
	if hasAuthorization {
		knownCount++
		unknownRank = knownCount
	}
	tailBase := unknownRank + 1
	rank := func(lower string) int {
		if r, ok := tailRank(lower); ok {
			return tailBase + r
		}
		if hasAuthorization {
			switch lower {
			case "accept":
				return 0
			case "authorization":
				return 1
			}
			r := claudeHeaderRank(lower)
			if r >= len(ClaudeHeaderOrder) {
				return unknownRank
			}
			return r + 1
		}
		return claudeHeaderRank(lower)
	}
	for i := 1; i < len(headers); i++ {
		for j := i; j > 0 && rank(headers[j].lower) < rank(headers[j-1].lower); j-- {
			headers[j], headers[j-1] = headers[j-1], headers[j]
		}
	}

	var out bytes.Buffer
	out.Grow(len(head))
	out.WriteString(requestLine)
	out.WriteString("\r\n")
	for _, header := range headers {
		name := header.lower
		if cased, ok := claudeHeaderCase[name]; ok {
			name = cased
		}
		out.WriteString(name)
		out.WriteString(": ")
		out.WriteString(header.value)
		out.WriteString("\r\n")
	}
	out.WriteString("\r\n")
	return out.Bytes()
}
