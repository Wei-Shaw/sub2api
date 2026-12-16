//go:build integration

package claudewire

// 独立差分包:repository 包的 integration 测试集含预存编译错误(测试桩与
// admin_service 签名不匹配),放这里避免被连坐;经导出的
// repository.WrapClaudeAlignedDialTLS 复用生产 aligned transport。

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/repository"
)

// TestClaudeGatewayWireDiffAgainstMITM 是端到端双向差分:生产同源的 mimic
// /v1/messages 头经 claudeAlignedConn + ClaudeCodeBunProfile(Bun TLS 栈,
// SNI=api.anthropic.com)打到 WSL MITM(capture_claude2.py),MITM 录得线缆
// 头序与官方基线逐位比。
//
// 运行前提:WSL 内 MITM 常驻(nohup capture_claude2.py --bind 0.0.0.0),并设
//   CLAUDE_DIFF_TARGET=<WSL-IP>:443
//   CLAUDE_DIFF_OUT=<MITM 录制 JSON 路径>
func TestClaudeGatewayWireDiffAgainstMITM(t *testing.T) {
	target := os.Getenv("CLAUDE_DIFF_TARGET")
	out := os.Getenv("CLAUDE_DIFF_OUT")
	if target == "" || out == "" {
		t.Skip("skip: CLAUDE_DIFF_TARGET/CLAUDE_DIFF_OUT not set")
	}

	// 生产同源的头集(applyClaudeCodeMimicHeaders + 计算后的最终 beta),
	// 按 Go canonical 键输入(乱序进入 aligned conn,由重写器上链)。
	req, err := http.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages?beta=true", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", claude.DefaultUserAgent())
	req.Header.Set("X-Claude-Code-Session-Id", "0f79bfda-a25b-449b-8127-de4c04ba085b")
	req.Header.Set("X-Stainless-Arch", "x64")
	req.Header.Set("X-Stainless-Lang", "js")
	req.Header.Set("X-Stainless-OS", "Linux")
	req.Header.Set("X-Stainless-Package-Version", "0.128.0")
	req.Header.Set("X-Stainless-Retry-Count", "0")
	req.Header.Set("X-Stainless-Runtime", "node")
	req.Header.Set("X-Stainless-Runtime-Version", "v26.12.1")
	req.Header.Set("X-Stainless-Timeout", "600")
	req.Header.Set("anthropic-beta", "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14,context-management-2025-06-27,prompt-caching-scope-2026-01-05,per-turn-control-2026-07-01,mid-conversation-tool-changes-2026-07-01,thinking-token-count-2026-05-13,advanced-tool-use-2025-11-20,mid-conversation-system-clear-at-2026-08-21,effort-2025-11-24,thinking-binding-controls-2026-08-01,thinking-display-updates-2026-08-18,extended-cache-ttl-2025-04-11,cache-diagnosis-2026-04-07")
	req.Header.Set("anthropic-dangerous-direct-browser-access", "true")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("x-app", "cli")
	req.Header.Set("x-claude-1p-request-class", "main")
	req.Header.Set("x-claude-code-prompt-id", "11111111-2222-3333-4444-555555555555")
	req.Header.Set("x-claude-code-request-class", "main")
	req.Header.Set("x-claude-code-sandy-plover", "[]")
	req.Header.Set("x-client-request-id", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")
	req.Header.Set("Accept-Encoding", "gzip, deflate, br, zstd")

	// Bun 画像 + aligned 头序;TCP 重定向到 WSL MITM,SNI 保持 api.anthropic.com。
	// 信任抓包 CA(/opt/claude-capture/pki/ca.crt 的 Windows 侧副本)。
	profile := tlsfingerprint.ClaudeCodeBunProfile()
	caPEM, err := os.ReadFile(os.Getenv("CLAUDE_DIFF_CA"))
	if err != nil {
		t.Fatalf("read CA (set CLAUDE_DIFF_CA): %v", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("parse CA PEM failed")
	}
	baseDialer := func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, target)
	}
	dialer := tlsfingerprint.NewDialerWithRoots(profile, baseDialer, roots)
	aligned := repository.WrapClaudeAlignedDialTLS(dialer.DialTLSContext)

	conn, err := aligned(context.Background(), "tcp", "api.anthropic.com:443")
	if err != nil {
		t.Fatalf("aligned dial to MITM: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// 写请求头块(Go canonical 乱序)+ body;重写器负责上链顺序。
	var sb strings.Builder
	sb.WriteString("POST /v1/messages?beta=true HTTP/1.1\r\n")
	for name, vals := range req.Header {
		for _, v := range vals {
			sb.WriteString(name + ": " + v + "\r\n")
		}
	}
	// 真实 transport 尾段(生产 Go transport 也会写这三个)
	sb.WriteString("Host: api.anthropic.com\r\nConnection: keep-alive\r\nContent-Length: 2\r\n")
	sb.WriteString("\r\n")
	if _, err := conn.Write([]byte(sb.String())); err != nil {
		t.Fatalf("write head: %v", err)
	}
	if _, err := conn.Write([]byte("{}")); err != nil {
		t.Fatalf("write body: %v", err)
	}
	br := bufio.NewReader(conn)
	if _, err := br.ReadString('\n'); err != nil && err != io.EOF {
		t.Fatalf("read response: %v", err)
	}
	time.Sleep(500 * time.Millisecond)

	var recorded [][]string
	// MITM 每 2s flush;轮询等 /v1/messages 落盘。
	for attempt := 0; attempt < 10; attempt++ {
		raw, err := os.ReadFile(out)
		if err == nil {
			var doc struct {
				Connections []struct {
					Requests []struct {
						Path        string     `json:"path"`
						HeaderLines [][]string `json:"header_lines"`
					} `json:"requests"`
				} `json:"connections"`
			}
			if json.Unmarshal(raw, &doc) == nil {
				for _, c := range doc.Connections {
					for _, r := range c.Requests {
						if strings.HasPrefix(r.Path, "/v1/messages") {
							recorded = r.HeaderLines
						}
					}
				}
			}
			if recorded != nil {
				break
			}
		}
		time.Sleep(1 * time.Second)
	}
	if recorded == nil {
		t.Fatal("MITM recorded no /v1/messages request")
	}

	// 官方基线头序(与 pkg/claudecode 测试同源;Host/MITM 补写)
	// 2.1.346 OAuth(Bearer) 线缆序：Authorization 紧跟 Accept。
	officialOrder := []string{
		"Accept", "Authorization", "Content-Type", "User-Agent", "X-Claude-Code-Session-Id",
		"X-Stainless-Arch", "X-Stainless-Lang", "X-Stainless-OS",
		"X-Stainless-Package-Version", "X-Stainless-Retry-Count",
		"X-Stainless-Runtime", "X-Stainless-Runtime-Version", "X-Stainless-Timeout",
		"anthropic-beta", "anthropic-dangerous-direct-browser-access", "anthropic-version",
		"x-app", "x-claude-1p-request-class", "x-claude-code-prompt-id",
		"x-claude-code-request-class", "x-claude-code-sandy-plover", "x-client-request-id",
		"Connection", "Host", "Accept-Encoding", "Content-Length",
	}
	var recordedNames []string
	for _, hl := range recorded {
		recordedNames = append(recordedNames, hl[0])
	}
	if len(recordedNames) != len(officialOrder) {
		t.Fatalf("recorded header count %d != official %d\nrecorded: %v", len(recordedNames), len(officialOrder), recordedNames)
	}
	for i, want := range officialOrder {
		got := recordedNames[i]
		if got == want {
			continue
		}
		t.Fatalf("wire diff at position %d: got %q want %q\nfull recorded order: %v", i, got, want, recordedNames)
	}
}
