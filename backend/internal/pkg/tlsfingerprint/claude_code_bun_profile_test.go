package tlsfingerprint

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// claudeCapturedHello mirrors the client_hello block recorded in the official Claude Code
// CLI 2.1.332 wire baseline (backend/internal/pkg/claudecode/testdata/linux-2.1.332-sdkcli-http.json).
type claudeCapturedHello struct {
	CipherSuites        []uint16 `json:"cipher_suites"`
	Extensions          []uint16 `json:"extensions"`
	SupportedGroups     []uint16 `json:"supported_groups"`
	PointFormats        []uint16 `json:"point_formats"`
	SignatureAlgorithms []uint16 `json:"signature_algorithms"`
	SupportedVersions   []uint16 `json:"supported_versions"`
	PSKModes            []uint16 `json:"psk_modes"`
	ALPN                []string `json:"alpn"`
	KeyShares           []struct {
		Group uint16 `json:"group"`
		Size  int    `json:"size"`
	} `json:"key_shares"`
}

func loadClaudeCaptureHello(t *testing.T, index int) claudeCapturedHello {
	t.Helper()
	path := filepath.Join("..", "claudecode", "testdata", "linux-2.1.332-sdkcli-http.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read capture fixture: %v", err)
	}
	var doc struct {
		Connections []struct {
			ClientHello claudeCapturedHello `json:"client_hello"`
		} `json:"connections"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse capture fixture: %v", err)
	}
	if index >= len(doc.Connections) {
		t.Fatalf("capture fixture has no connection %d", index)
	}
	return doc.Connections[index].ClientHello
}

// TestClaudeCodeBunProfileMatchesCapture 校验 Bun fetch 栈画像（主 API / 遥测路径，
// 基线 conn5 = POST /v1/messages 的握手）逐字段复刻官方 ClientHello。
func TestClaudeCodeBunProfileMatchesCapture(t *testing.T) {
	hello := loadClaudeCaptureHello(t, 5)
	profile := ClaudeCodeBunProfile()
	if profile == nil {
		t.Fatal("ClaudeCodeBunProfile returned nil")
	}
	assertClaudeUint16Slice(t, "cipher_suites", profile.CipherSuites, hello.CipherSuites)
	assertClaudeUint16Slice(t, "supported_groups", profile.Curves, hello.SupportedGroups)
	assertClaudeUint16Slice(t, "point_formats", profile.PointFormats, hello.PointFormats)
	assertClaudeUint16Slice(t, "signature_algorithms", profile.SignatureAlgorithms, hello.SignatureAlgorithms)
	assertClaudeUint16Slice(t, "supported_versions", profile.SupportedVersions, hello.SupportedVersions)
	assertClaudeUint16Slice(t, "psk_modes", profile.PSKModes, hello.PSKModes)
	if len(profile.KeyShareGroups) != len(hello.KeyShares) {
		t.Fatalf("key_share_groups: got %v want %d entries", profile.KeyShareGroups, len(hello.KeyShares))
	}
	for i, ks := range hello.KeyShares {
		if profile.KeyShareGroups[i] != ks.Group {
			t.Fatalf("key_share_group[%d]: got 0x%x want 0x%x", i, profile.KeyShareGroups[i], ks.Group)
		}
	}
	if len(hello.ALPN) != 1 || hello.ALPN[0] != "http/1.1" {
		t.Fatalf("unexpected capture alpn: %v", hello.ALPN)
	}
	if got := profile.ALPNProtocols; len(got) != 1 || got[0] != "http/1.1" {
		t.Fatalf("alpn_protocols: got %v want [http/1.1]", got)
	}
}

// TestClaudeCodeBunProfileExtensionOrder 校验扩展顺序（首连形态；复用握手尾部
// 追加 ext 41 pre_shared_key，由 OmitEmptyPsk 机制处理）。
func TestClaudeCodeBunProfileExtensionOrder(t *testing.T) {
	hello := loadClaudeCaptureHello(t, 0) // conn0 = Bun 栈首连（HEAD /api/hello）
	profile := ClaudeCodeBunProfile()
	// 画像扩展列表含 PSK 占位（末位 ext 41）；首连 hello 不含它，逐位比对前缀。
	if len(profile.Extensions) != len(hello.Extensions)+1 {
		t.Fatalf("extension count: profile %d, hello %d (+1 psk slot expected)",
			len(profile.Extensions), len(hello.Extensions))
	}
	for i, want := range hello.Extensions {
		if profile.Extensions[i] != want {
			t.Fatalf("extension[%d]: got 0x%x want 0x%x", i, profile.Extensions[i], want)
		}
	}
	if last := profile.Extensions[len(profile.Extensions)-1]; last != 41 {
		t.Fatalf("last extension must be pre_shared_key (41), got 0x%x", last)
	}
}

// TestClaudeCodeUndiciProfileMatchesCapture 校验 undici 栈画像（启动探测面，
// 基线 conn1 = GET /api/claude_code/settings 的握手）：无 ALPN 扩展、
// 18 套件（多 0xc027）。
func TestClaudeCodeUndiciProfileMatchesCapture(t *testing.T) {
	hello := loadClaudeCaptureHello(t, 1)
	profile := ClaudeCodeUndiciProfile()
	if profile == nil {
		t.Fatal("ClaudeCodeUndiciProfile returned nil")
	}
	assertClaudeUint16Slice(t, "cipher_suites", profile.CipherSuites, hello.CipherSuites)
	assertClaudeUint16Slice(t, "supported_groups", profile.Curves, hello.SupportedGroups)
	assertClaudeUint16Slice(t, "signature_algorithms", profile.SignatureAlgorithms, hello.SignatureAlgorithms)
	// 扩展：首连 hello（无 psk）+ 末位 ext 41。
	if len(profile.Extensions) != len(hello.Extensions)+1 {
		t.Fatalf("extension count: profile %d, hello %d (+1 psk slot expected)",
			len(profile.Extensions), len(hello.Extensions))
	}
	for i, want := range hello.Extensions {
		if profile.Extensions[i] != want {
			t.Fatalf("extension[%d]: got 0x%x want 0x%x", i, profile.Extensions[i], want)
		}
	}
	if last := profile.Extensions[len(profile.Extensions)-1]; last != 41 {
		t.Fatalf("last extension must be pre_shared_key (41), got 0x%x", last)
	}
	// 无 ALPN：画像不得声明 ALPN 协议，ext 列表不得含 0x10。
	if len(profile.ALPNProtocols) != 0 {
		t.Fatalf("undici profile must not declare ALPN protocols, got %v", profile.ALPNProtocols)
	}
	for _, e := range profile.Extensions {
		if e == 16 {
			t.Fatal("undici profile extension list must not contain ALPN (16)")
		}
	}
}

// TestClaudeCodeBunCipherSuitesMatchDefault 锁定事实：Bun 栈 17 套件与既有内置
// 默认（Node 24 Claude 时代抓包）完全一致——套件表未变，变的是 groups/sigalgs/
// 扩展（Node 26）。这保证既有 opt-in 账号的 JA3 套件段不受影响。
func TestClaudeCodeBunCipherSuitesMatchDefault(t *testing.T) {
	if len(claudeBunCipherSuites) != len(defaultCipherSuites) {
		t.Fatalf("bun suites: %d, default: %d", len(claudeBunCipherSuites), len(defaultCipherSuites))
	}
	for i := range claudeBunCipherSuites {
		if claudeBunCipherSuites[i] != defaultCipherSuites[i] {
			t.Fatalf("cipher[%d]: bun 0x%x vs default 0x%x", i, claudeBunCipherSuites[i], defaultCipherSuites[i])
		}
	}
}

func assertClaudeUint16Slice(t *testing.T, field string, got, want []uint16) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s length mismatch: got %d want %d\n got: %v\nwant: %v", field, len(got), len(want), got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s[%d] mismatch: got %d want %d\n got: %v\nwant: %v", field, i, got[i], want[i], got, want)
		}
	}
}
