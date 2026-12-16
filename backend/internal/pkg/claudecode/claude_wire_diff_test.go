package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRewriteClaudeRequestHead_ReplicatesBaselineWire 是差分验证的核心判据:
// 官方基线 /v1/messages 的线缆头块(逐行逐值)喂给 RewriteClaudeRequestHead
// 必须字节不变——重写器对官方线缆是 no-op,官方流量经 aligned transport
// 不会变形。
func TestRewriteClaudeRequestHead_ReplicatesBaselineWire(t *testing.T) {
	path := filepath.Join("testdata", "linux-2.1.332-sdkcli-http.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read baseline: %v", err)
	}
	var doc struct {
		Connections []struct {
			Requests []struct {
				Method      string            `json:"method"`
				Path        string            `json:"path"`
				Query       map[string]string `json:"query"`
				HeaderLines [][]string        `json:"header_lines"`
			} `json:"requests"`
		} `json:"connections"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var messagesReq *struct {
		Method      string            `json:"method"`
		Path        string            `json:"path"`
		Query       map[string]string `json:"query"`
		HeaderLines [][]string        `json:"header_lines"`
	}
	for _, conn := range doc.Connections {
		for i, req := range conn.Requests {
			if req.Path == "/v1/messages" {
				r := conn.Requests[i]
				messagesReq = &r
			}
		}
	}
	if messagesReq == nil {
		t.Fatal("baseline has no /v1/messages request")
	}

	// 重建官方线缆头块(官方顺序逐行;Host/Connection/AE/CL 等保持官方值)
	q := "?beta=true"
	var sb strings.Builder
	sb.WriteString(messagesReq.Method + " " + messagesReq.Path + q + " HTTP/1.1\r\n")
	for _, hl := range messagesReq.HeaderLines {
		sb.WriteString(hl[0] + ": " + hl[1] + "\r\n")
	}
	sb.WriteString("\r\n")
	official := []byte(strings.ReplaceAll(sb.String(), "<redacted len=36>", "00000000-0000-0000-0000-000000000000"))

	got := RewriteClaudeRequestHead(official)
	if string(got) != string(official) {
		// 找出第一个差异行,便于定位
		gotLines := strings.Split(string(got), "\r\n")
		wantLines := strings.Split(string(official), "\r\n")
		for i := 0; i < len(wantLines) && i < len(gotLines); i++ {
			if gotLines[i] != wantLines[i] {
				t.Fatalf("official wire round-trip diverged at line %d:\n got: %q\nwant: %q", i, gotLines[i], wantLines[i])
			}
		}
		t.Fatalf("round-trip length mismatch: got %d lines want %d\n--- official ---\n%s\n--- rewritten ---\n%s",
			len(gotLines), len(wantLines), official, got)
	}
}

// 2.1.346 1P OAuth 主请求线缆基线（抓包 requests_1p_live_tools.jsonl #21）：
// 重写器对真实 CLI 头块必须是逐字节 no-op（含 Authorization 槽位与
// Content-Encoding 尾段位置）。
func TestRewriteClaudeRequestHead_Replicates21346OAuthBaselineWire(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "linux-2.1.346-cli-oauth-http.json"))
	if err != nil {
		t.Fatalf("read 346 baseline: %v", err)
	}
	var doc struct {
		Method      string     `json:"method"`
		Path        string     `json:"path"`
		RequestVer  string     `json:"request_version"`
		HeaderLines [][]string `json:"header_lines"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	sb.WriteString(doc.Method + " " + doc.Path + "?beta=true " + doc.RequestVer + "\r\n")
	for _, hl := range doc.HeaderLines {
		sb.WriteString(hl[0] + ": " + hl[1] + "\r\n")
	}
	sb.WriteString("\r\n")
	official := sb.String()

	got := string(RewriteClaudeRequestHead([]byte(official)))
	if got != official {
		gotLines := strings.Split(got, "\r\n")
		wantLines := strings.Split(official, "\r\n")
		for i := 0; i < len(wantLines) && i < len(gotLines); i++ {
			if gotLines[i] != wantLines[i] {
				t.Fatalf("346 wire round-trip diverged at line %d:\n got: %q\nwant: %q", i, gotLines[i], wantLines[i])
			}
		}
		t.Fatalf("346 wire round-trip length mismatch: got %d lines want %d", len(gotLines), len(wantLines))
	}
}
