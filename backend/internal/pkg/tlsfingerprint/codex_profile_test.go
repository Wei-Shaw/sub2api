package tlsfingerprint

import (
	"net"
	"testing"

	utls "github.com/refraction-networking/utls"
)

// 固化 Codex (OpenSSL 3.5) 内置 profile 的抓包基准值，避免后续误改 Cipher/扩展顺序。
func TestCodexProfileValues(t *testing.T) {
	p := CodexProfile()
	if p.Name != CodexProfileName {
		t.Fatalf("profile name = %q, want %q", p.Name, CodexProfileName)
	}

	wantCiphers := []uint16{
		0x1302, 0x1303, 0x1301,
		0xc02c, 0xc030, 0x009f, 0xcca9, 0xcca8, 0xccaa,
		0xc02b, 0xc02f, 0x009e,
		0xc024, 0xc028, 0x006b, 0xc023, 0xc027, 0x0067,
		0xc00a, 0xc014, 0x0039, 0xc009, 0xc013, 0x0033,
		0x009d, 0x009c, 0x003d, 0x003c, 0x0035, 0x002f,
	}
	if len(p.CipherSuites) != len(wantCiphers) {
		t.Fatalf("cipher count = %d, want %d", len(p.CipherSuites), len(wantCiphers))
	}
	for i, c := range wantCiphers {
		if p.CipherSuites[i] != c {
			t.Fatalf("cipher[%d] = %#04x, want %#04x", i, p.CipherSuites[i], c)
		}
	}

	wantCurves := []uint16{0x11ec, 0x001d, 0x0017, 0x001e, 0x0018, 0x0019, 0x0100, 0x0101}
	if len(p.Curves) != len(wantCurves) {
		t.Fatalf("curve count = %d, want %d", len(p.Curves), len(wantCurves))
	}
	for i, c := range wantCurves {
		if p.Curves[i] != c {
			t.Fatalf("curve[%d] = %#04x, want %#04x", i, p.Curves[i], c)
		}
	}

	wantShares := []uint16{0x11ec, 0x001d}
	if len(p.KeyShareGroups) != len(wantShares) {
		t.Fatalf("key share count = %d, want %d", len(p.KeyShareGroups), len(wantShares))
	}
	for i, c := range wantShares {
		if p.KeyShareGroups[i] != c {
			t.Fatalf("key share[%d] = %#04x, want %#04x", i, p.KeyShareGroups[i], c)
		}
	}

	wantExts := []uint16{65281, 0, 11, 10, 35, 22, 23, 13, 43, 45, 51}
	if len(p.Extensions) != len(wantExts) {
		t.Fatalf("ext count = %d, want %d", len(p.Extensions), len(wantExts))
	}
	for i, e := range wantExts {
		if p.Extensions[i] != e {
			t.Fatalf("ext[%d] = %d, want %d", i, p.Extensions[i], e)
		}
	}
	for _, e := range p.Extensions {
		if e == 16 {
			t.Fatal("codex profile must not contain ALPN (ext 16)")
		}
	}

	if len(p.SignatureAlgorithms) != 26 {
		t.Fatalf("sigalg count = %d, want 26", len(p.SignatureAlgorithms))
	}
	if len(p.SupportedVersions) != 2 || p.SupportedVersions[0] != 0x0304 || p.SupportedVersions[1] != 0x0303 {
		t.Fatalf("SupportedVersions = %v, want [0x0304 0x0303]", p.SupportedVersions)
	}
	if len(p.PSKModes) != 1 || p.PSKModes[0] != 1 {
		t.Fatalf("PSKModes = %v, want [1] (psk_dhe_ke)", p.PSKModes)
	}
	if len(p.PointFormats) != 3 {
		t.Fatalf("PointFormats = %v, want 3 entries", p.PointFormats)
	}
	if p.EnableGREASE {
		t.Fatal("codex profile must not use GREASE")
	}
}

// 验证 CodexProfile 能构建合法 ClientHelloSpec，且不携带 ALPN、使用真实的
// X25519MLKEM768 key share（空 Data 由 utls 在手握阶段生成密钥）。
func TestCodexProfileSpecAndHandshakeState(t *testing.T) {
	spec := buildClientHelloSpecFromProfile(CodexProfile())
	if len(spec.CipherSuites) != 30 {
		t.Fatalf("spec cipher count = %d, want 30", len(spec.CipherSuites))
	}

	var ks *utls.KeyShareExtension
	for _, ext := range spec.Extensions {
		if _, ok := ext.(*utls.ALPNExtension); ok {
			t.Fatal("spec must not include ALPNExtension for codex profile")
		}
		if e, ok := ext.(*utls.KeyShareExtension); ok {
			ks = e
		}
	}
	if ks == nil || len(ks.KeyShares) != 2 {
		t.Fatal("spec must include the two Codex key shares")
	}
	if ks.KeyShares[0].Group != utls.X25519MLKEM768 || ks.KeyShares[1].Group != utls.X25519 {
		t.Fatalf("unexpected key share groups: %v", ks.KeyShares)
	}
	if len(ks.KeyShares[0].Data) != 0 {
		t.Fatalf("PQ key share Data must be generated at handshake, got %d bytes", len(ks.KeyShares[0].Data))
	}

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	uconn := utls.UClient(clientConn, &utls.Config{ServerName: "localhost"}, utls.HelloCustom)
	if err := uconn.ApplyPreset(spec); err != nil {
		t.Fatalf("ApplyPreset: %v", err)
	}
	if err := uconn.BuildHandshakeState(); err != nil {
		t.Fatalf("BuildHandshakeState: %v", err)
	}
}
