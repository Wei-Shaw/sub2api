package claudecode

import (
	"fmt"
	"testing"
)

// 期望值逐字来自基线 conn0/1/2/4（linux-2.1.332-sdkcli-http.json），全部字面量。
func TestStartupProbesMatchesBaseline(t *testing.T) {
	probes := StartupProbes("2.1.332", "cli")
	if len(probes) != 7 {
		t.Fatalf("probe count: got %d want 7 (基线 7 请求)", len(probes))
	}
	want := []struct{ method, path string }{
		{"HEAD", "/api/hello"},
		{"GET", "/api/claude_code/settings"},
		{"GET", "/api/claude_code_penguin_mode"},
		{"GET", "/api/claude_code/policy_limits"},
		{"GET", "/api/claude_cli/bootstrap"},
		{"GET", "/api/directory/server-urls"},
		{"GET", "/api/claude_code/organizations/metrics_enabled"},
	}
	for i, w := range want {
		if probes[i].Method != w.method || probes[i].Path != w.path {
			t.Fatalf("probe[%d]: got %s %s want %s %s", i, probes[i].Method, probes[i].Path, w.method, w.path)
		}
	}
	// bootstrap 带 entrypoint 查询参数（网关伪装交互语义 → entrypoint=cli）
	if probes[4].Query != "entrypoint=cli" {
		t.Fatalf("bootstrap query: got %q", probes[4].Query)
	}
	// no-cache 仅 settings 与 policy_limits（基线）
	for i, p := range probes {
		if wantNoCache := i == 1 || i == 3; p.NoCache != wantNoCache {
			t.Fatalf("probe[%d] NoCache: got %v", i, p.NoCache)
		}
	}
	// hello 无认证（基线 conn0 无 auth 头）；其余带认证（directory 除外）
	if probes[0].Auth {
		t.Fatal("hello probe must not carry auth (基线 conn0)")
	}
	if probes[5].Auth {
		t.Fatal("directory probe must not carry auth (基线 conn4)")
	}
}

func TestProbeUserAgentMatchesBaseline(t *testing.T) {
	cases := []struct {
		kind       string
		entrypoint string
		want       string
	}{
		{"bun", "", TelemetryBunUserAgent},
		{"sdk", "", "claude-code/2.1.332"},
		{"cli", "cli", "claude-cli/2.1.332 (external, cli)"},
		{"cli", "sdk-cli", "claude-cli/2.1.332 (external, sdk-cli)"},
	}
	probes := StartupProbes("2.1.332", "cli")
	for i, tc := range cases {
		var req ProbeRequest
		switch tc.kind {
		case "bun":
			req = probes[0]
		case "sdk":
			req = probes[1]
		default:
			req = probes[5]
			req.EntrypointTag = tc.entrypoint
		}
		if got := ProbeUserAgent(req, "2.1.332", tc.entrypoint); got != tc.want {
			t.Fatalf("case %d: got %q want %q", i, got, tc.want)
		}
	}
	_ = fmt.Sprintf
}

func TestProbeHeaderConstantsMatchBaseline(t *testing.T) {
	// undici 探测栈（基线 conn1/2/4）
	if ProbeAccept != "application/json, text/plain, */*" {
		t.Fatalf("ProbeAccept: %q", ProbeAccept)
	}
	if ProbeAcceptEncoding != "gzip, compress, deflate, br" {
		t.Fatalf("ProbeAcceptEncoding: %q（undici 栈含 compress、无 zstd，基线逐字）", ProbeAcceptEncoding)
	}
	if ProbeNoCacheValue != "no-cache" {
		t.Fatalf("ProbeNoCacheValue: %q", ProbeNoCacheValue)
	}
	// Bun 栈（基线 conn0）UA 与遥测一致
	if TelemetryBunUserAgent != "Bun/1.4.6" {
		t.Fatalf("Bun UA: %q", TelemetryBunUserAgent)
	}
}
