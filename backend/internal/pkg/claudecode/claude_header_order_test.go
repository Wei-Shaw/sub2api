package claudecode

import (
	"strings"
	"testing"
)

// 期望顺序逐字来自基线 conn5(POST /v1/messages)header_lines 的 name 序列,
// 不引用实现常量,避免"实现与期望同源"。
var officialWireOrder = []string{
	"Accept", "Content-Type", "User-Agent", "X-Claude-Code-Session-Id",
	"X-Stainless-Arch", "X-Stainless-Lang", "X-Stainless-OS",
	"X-Stainless-Package-Version", "X-Stainless-Retry-Count",
	"X-Stainless-Runtime", "X-Stainless-Runtime-Version", "X-Stainless-Timeout",
	"anthropic-beta", "anthropic-dangerous-direct-browser-access", "anthropic-version",
	"x-api-key", "x-app", "x-claude-1p-request-class", "x-claude-code-prompt-id",
	"x-claude-code-request-class", "x-claude-code-sandy-plover", "x-client-request-id",
	"Connection", "Host", "Accept-Encoding", "Content-Length",
}

func TestRewriteClaudeRequestHeadMatchesOfficialOrder(t *testing.T) {
	// 构造一个乱序输入(与官方集合相同但顺序打乱)。
	input := "POST /v1/messages?beta=true HTTP/1.1\r\n" +
		"Host: api.anthropic.com\r\n" +
		"anthropic-version: 2023-06-01\r\n" +
		"x-app: cli\r\n" +
		"User-Agent: claude-cli/2.1.332 (external, cli)\r\n" +
		"Content-Length: 48302\r\n" +
		"X-Stainless-Runtime-Version: v26.12.1\r\n" +
		"Accept: application/json\r\n" +
		"Connection: keep-alive\r\n" +
		"X-Stainless-Arch: x64\r\n" +
		"x-client-request-id: 00000000-0000-0000-0000-000000000000\r\n" +
		"anthropic-beta: claude-code-20250219\r\n" +
		"X-Stainless-Lang: js\r\n" +
		"X-Claude-Code-Session-Id: 11111111-1111-1111-1111-111111111111\r\n" +
		"x-claude-1p-request-class: main\r\n" +
		"X-Stainless-OS: Linux\r\n" +
		"x-claude-code-sandy-plover: []\r\n" +
		"Accept-Encoding: gzip, deflate, br, zstd\r\n" +
		"Content-Type: application/json\r\n" +
		"anthropic-dangerous-direct-browser-access: true\r\n" +
		"X-Stainless-Retry-Count: 0\r\n" +
		"x-claude-code-prompt-id: 22222222-2222-2222-2222-222222222222\r\n" +
		"X-Stainless-Runtime: node\r\n" +
		"x-claude-code-request-class: main\r\n" +
		"X-Stainless-Timeout: 600\r\n" +
		"X-Stainless-Package-Version: 0.128.0\r\n" +
		"x-api-key: test-key\r\n" +
		"\r\n"

	got := string(RewriteClaudeRequestHead([]byte(input)))

	// 输出头名序列必须与官方线缆序完全一致。
	var gotOrder []string
	for _, line := range strings.Split(strings.TrimSuffix(got, "\r\n\r\n"), "\r\n")[1:] {
		name, _, ok := strings.Cut(line, ":")
		if !ok {
			t.Fatalf("unexpected header line: %q", line)
		}
		gotOrder = append(gotOrder, strings.TrimSpace(name))
	}
	if len(gotOrder) != len(officialWireOrder) {
		t.Fatalf("header count: got %d want %d\n%s", len(gotOrder), len(officialWireOrder), got)
	}
	for i := range officialWireOrder {
		if gotOrder[i] != officialWireOrder[i] {
			t.Fatalf("position %d: got %q want %q\nfull head:\n%s", i, gotOrder[i], officialWireOrder[i], got)
		}
	}
}

func TestRewriteClaudeRequestHeadKeepsUnknownsAfterKnowns(t *testing.T) {
	input := "POST /v1/messages HTTP/1.1\r\n" +
		"Host: api.anthropic.com\r\n" +
		"x-custom-extra: keepme\r\n" +
		"User-Agent: claude-cli/2.1.332 (external, cli)\r\n" +
		"Accept: application/json\r\n" +
		"x-another-unknown: v\r\n" +
		"Content-Type: application/json\r\n" +
		"\r\n"

	got := string(RewriteClaudeRequestHead([]byte(input)))
	lines := strings.Split(strings.TrimSuffix(got, "\r\n\r\n"), "\r\n")[1:]

	// 已知头按官方序在前;未知头保持原相对顺序紧随已知头之后
	// (官方基线无未知头,未知槽语义为设计选择:未知头在固定尾段 Connection/Host/
	// Accept-Encoding/Content-Length 之前)。
	want := []string{
		"Accept: application/json", "Content-Type: application/json",
		"User-Agent: claude-cli/2.1.332 (external, cli)", "x-custom-extra: keepme",
		"x-another-unknown: v", "Host: api.anthropic.com",
	}
	for i, w := range want {
		if lines[i] != w {
			t.Fatalf("line %d: got %q want %q\nfull head:\n%s", i, lines[i], w, got)
		}
	}
}

func TestRewriteClaudeRequestHeadPassesThroughChunked(t *testing.T) {
	input := "POST /v1/messages HTTP/1.1\r\nTransfer-Encoding: chunked\r\nAccept: application/json\r\n\r\n"
	if got := RewriteClaudeRequestHead([]byte(input)); string(got) != input {
		t.Fatalf("chunked head must pass through unchanged, got:\n%s", got)
	}
}

func TestRewriteClaudeRequestHeadAuthorizationPosition(t *testing.T) {
	// 2.1.341/2.1.346 实测：OAuth(Bearer) 请求的 Authorization 紧跟 Accept，
	// 位于 Content-Type 之前（与 x-api-key 认证时的旧槽位不同）。
	input := "POST /v1/messages HTTP/1.1\r\n" +
		"Host: api.anthropic.com\r\n" +
		"authorization: Bearer tok\r\n" +
		"Accept: application/json\r\n" +
		"Content-Type: application/json\r\n" +
		"User-Agent: claude-cli/2.1.346 (external, cli)\r\n" +
		"\r\n"
	got := string(RewriteClaudeRequestHead([]byte(input)))
	idx := strings.Index(got, "Authorization: Bearer tok\r\n")
	ctIdx := strings.Index(got, "Content-Type:")
	acceptIdx := strings.Index(got, "Accept:")
	if idx < 0 || ctIdx < 0 || acceptIdx < 0 {
		t.Fatalf("missing expected headers or casing:\n%s", got)
	}
	if !(acceptIdx < idx && idx < ctIdx) {
		t.Fatalf("Authorization must sit between Accept and Content-Type:\n%s", got)
	}
}

// 2.1.346 1P OAuth 主请求（抓包 requests_1p_live_tools.jsonl #21）的线缆序：
// Accept, Authorization, Content-Type, User-Agent, ... , Content-Encoding,
// Connection, Host, Accept-Encoding, Content-Length。
var officialWireOrder21346OAuth = []string{
	"Accept", "Authorization", "Content-Type", "User-Agent",
	"X-Claude-Code-Session-Id", "X-Stainless-Arch", "X-Stainless-Lang",
	"X-Stainless-OS", "X-Stainless-Package-Version", "X-Stainless-Retry-Count",
	"X-Stainless-Runtime", "X-Stainless-Runtime-Version", "X-Stainless-Timeout",
	"anthropic-beta", "anthropic-dangerous-direct-browser-access", "anthropic-version",
	"x-app", "x-claude-1p-request-class", "x-claude-code-prompt-id",
	"x-claude-code-request-class", "x-claude-code-sandy-plover",
	"x-client-request-id", "Content-Encoding", "Connection", "Host",
	"Accept-Encoding", "Content-Length",
}

func TestRewriteClaudeRequestHeadMatches21346OAuthWire(t *testing.T) {
	// 乱序输入(官方集合与官方值逐字)。
	input := "POST /v1/messages?beta=true HTTP/1.1\r\n" +
		"Content-Length: 39656\r\n" +
		"Host: api.anthropic.com\r\n" +
		"x-client-request-id: 3a9c9203-6b35-4d06-9b11-59404d9fc239\r\n" +
		"x-claude-code-sandy-plover: []\r\n" +
		"x-claude-code-request-class: main\r\n" +
		"x-claude-code-prompt-id: 0dd82d1c-16a3-48f7-bc07-f1c3534179c3\r\n" +
		"x-claude-1p-request-class: main\r\n" +
		"x-app: cli\r\n" +
		"anthropic-version: 2023-06-01\r\n" +
		"anthropic-dangerous-direct-browser-access: true\r\n" +
		"anthropic-beta: claude-code-20250219,oauth-2025-04-20\r\n" +
		"X-Stainless-Timeout: 600\r\n" +
		"X-Stainless-Runtime-Version: v26.12.1\r\n" +
		"X-Stainless-Runtime: node\r\n" +
		"X-Stainless-Retry-Count: 0\r\n" +
		"X-Stainless-Package-Version: 0.128.0\r\n" +
		"X-Stainless-OS: Linux\r\n" +
		"X-Stainless-Lang: js\r\n" +
		"X-Stainless-Arch: x64\r\n" +
		"X-Claude-Code-Session-Id: b2e1fddb-dfed-4b9b-8d52-21ba199eaeb0\r\n" +
		"User-Agent: claude-cli/2.1.346 (external, cli)\r\n" +
		"Content-Type: application/json\r\n" +
		"Authorization: Bearer tok\r\n" +
		"Accept: application/json\r\n" +
		"Content-Encoding: gzip\r\n" +
		"Connection: keep-alive\r\n" +
		"Accept-Encoding: gzip, deflate, br, zstd\r\n" +
		"\r\n"

	got := string(RewriteClaudeRequestHead([]byte(input)))
	lines := strings.Split(strings.TrimSuffix(got, "\r\n\r\n"), "\r\n")[1:]
	if len(lines) != len(officialWireOrder21346OAuth) {
		t.Fatalf("header count: got %d want %d\n%s", len(lines), len(officialWireOrder21346OAuth), got)
	}
	for i, want := range officialWireOrder21346OAuth {
		name, _, ok := strings.Cut(lines[i], ":")
		if !ok || name != want {
			t.Fatalf("position %d: got %q want %q\nfull:\n%s", i, lines[i], want, got)
		}
	}
}
