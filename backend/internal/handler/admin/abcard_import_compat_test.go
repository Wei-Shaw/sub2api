package admin

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestABCardImportPayloadCompatible 用 Sub2API 自己的导入校验函数
// (validateDataHeader / validateDataProxy / validateDataAccount / buildProxyKey /
// normalizeProxyStatus) 检查 ABCard 导出的 sub2api_import.json 是否能被
// 「账号管理 → 导入数据」原样接受。
//
// 文件路径来自环境变量 ABCARD_SUB2API_IMPORT；未设置时跳过（保证默认 go test 不受影响）。
func TestABCardImportPayloadCompatible(t *testing.T) {
	path := strings.TrimSpace(os.Getenv("ABCARD_SUB2API_IMPORT"))
	if path == "" {
		t.Skip("ABCARD_SUB2API_IMPORT not set")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	// 与 ImportData handler 完全相同的绑定目标：请求体 {"data": {...}}
	var req DataImportRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatalf("json unmarshal into DataImportRequest: %v", err)
	}

	if err := validateDataHeader(req.Data); err != nil {
		t.Fatalf("validateDataHeader: %v", err)
	}
	if len(req.Data.Accounts) == 0 {
		t.Fatalf("payload has no accounts: %s", path)
	}

	// 1) 代理：逐条过 validateDataProxy，并校验 proxy_key 与 Go 侧 buildProxyKey 一致
	proxyKeys := make(map[string]bool, len(req.Data.Proxies))
	for i, p := range req.Data.Proxies {
		if err := validateDataProxy(p); err != nil {
			t.Errorf("proxy[%d] %q: validateDataProxy: %v", i, p.Name, err)
			continue
		}
		expected := buildProxyKey(p.Protocol, p.Host, p.Port, p.Username, p.Password)
		if p.ProxyKey == "" {
			t.Errorf("proxy[%d] %q: proxy_key is empty (account references rely on it)", i, p.Name)
		} else if p.ProxyKey != expected {
			t.Errorf("proxy[%d] %q: proxy_key %q != buildProxyKey %q", i, p.Name, p.ProxyKey, expected)
		}
		if proxyKeys[p.ProxyKey] {
			t.Errorf("proxy[%d] %q: duplicated proxy_key %q", i, p.Name, p.ProxyKey)
		}
		proxyKeys[p.ProxyKey] = true

		if p.Status != "" {
			switch normalizeProxyStatus(p.Status) {
			case "active", "inactive":
			default:
				t.Errorf("proxy[%d] %q: status %q normalizes to %q", i, p.Name, p.Status, normalizeProxyStatus(p.Status))
			}
		}
	}

	// 2) 账号：逐条过 validateDataAccount；proxy_key 必须能在本批次代理里解析到
	for i, a := range req.Data.Accounts {
		if err := validateDataAccount(a); err != nil {
			t.Errorf("account[%d] %q: validateDataAccount: %v", i, a.Name, err)
			continue
		}
		if strings.ToLower(strings.TrimSpace(a.Platform)) != "openai" {
			t.Errorf("account[%d] %q: platform = %q, want openai", i, a.Name, a.Platform)
		}
		if strings.ToLower(strings.TrimSpace(a.Type)) != "oauth" {
			t.Errorf("account[%d] %q: type = %q, want oauth", i, a.Name, a.Type)
		}
		if tok, _ := a.Credentials["access_token"].(string); strings.TrimSpace(tok) == "" {
			t.Errorf("account[%d] %q: credentials.access_token missing", i, a.Name)
		}
		if email, _ := a.Credentials["email"].(string); strings.TrimSpace(email) == "" {
			t.Errorf("account[%d] %q: credentials.email missing", i, a.Name)
		}
		if a.ProxyKey != nil && *a.ProxyKey != "" {
			if !proxyKeys[*a.ProxyKey] {
				t.Errorf("account[%d] %q: proxy_key not found in payload proxies (import would fail with \"proxy_key not found\")", i, a.Name)
			}
		} else {
			t.Errorf("account[%d] %q: no proxy_key (account would be imported without egress binding)", i, a.Name)
		}
		if by, _ := a.Extra["abc_reviewed_by"].(string); strings.TrimSpace(by) == "" {
			t.Errorf("account[%d] %q: extra.abc_reviewed_by missing (human review gate not recorded)", i, a.Name)
		}
	}
}

// TestABCardImportRejectsBrokenPayload 反向用例：坏数据必须被同一套校验函数拒绝，
// 证明上面的通过结果不是「校验函数没生效」。
func TestABCardImportRejectsBrokenPayload(t *testing.T) {
	payload := DataPayload{
		Type:    dataType,
		Version: dataVersion,
		Proxies: []DataProxy{{ProxyKey: "k", Name: "bad", Protocol: "ftp", Host: "h", Port: 1, Status: "active"}},
		Accounts: []DataAccount{{
			Name:        "a@b.com",
			Platform:    "openai",
			Type:        "oauth",
			Credentials: map[string]any{},
		}},
	}
	if err := validateDataHeader(payload); err != nil {
		t.Fatalf("header should be valid: %v", err)
	}
	if err := validateDataProxy(payload.Proxies[0]); err == nil {
		t.Error("expected invalid protocol to be rejected")
	}
	if err := validateDataAccount(payload.Accounts[0]); err == nil {
		t.Error("expected empty credentials to be rejected")
	}
	badType := payload.Accounts[0]
	badType.Credentials = map[string]any{"access_token": "x"}
	badType.Type = "not-a-type"
	if err := validateDataAccount(badType); err == nil {
		t.Error("expected invalid account type to be rejected")
	}
}

// TestABCardImportDataThroughHandler 走 Sub2API 真实的 importData 逻辑（DB 层用
// stubAdminService 顶替），验证 ABCard 导出文件能被「账号管理 → 导入数据」整条流程吃下去：
// 代理先建好、账号的 proxy_key 能解析到刚建的代理、账号字段原样落到 CreateAccountInput。
func TestABCardImportDataThroughHandler(t *testing.T) {
	path := strings.TrimSpace(os.Getenv("ABCARD_SUB2API_IMPORT"))
	if path == "" {
		t.Skip("ABCARD_SUB2API_IMPORT not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var req DataImportRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatalf("json unmarshal: %v", err)
	}

	stub := newStubAdminService()
	h := &AccountHandler{adminService: stub}
	res, err := h.importData(context.Background(), req)
	if err != nil {
		t.Fatalf("importData returned error: %v", err)
	}
	if res.ProxyFailed != 0 || res.AccountFailed != 0 || len(res.Errors) != 0 {
		t.Fatalf("importData reported failures: %+v", res)
	}
	if res.ProxyCreated != len(req.Data.Proxies) {
		t.Errorf("ProxyCreated = %d, want %d", res.ProxyCreated, len(req.Data.Proxies))
	}
	if res.AccountCreated != len(req.Data.Accounts) {
		t.Errorf("AccountCreated = %d, want %d", res.AccountCreated, len(req.Data.Accounts))
	}
	if len(stub.createdProxies) != len(req.Data.Proxies) {
		t.Errorf("CreateProxy called %d times, want %d", len(stub.createdProxies), len(req.Data.Proxies))
	}
	if len(stub.createdAccounts) != len(req.Data.Accounts) {
		t.Errorf("CreateAccount called %d times, want %d", len(stub.createdAccounts), len(req.Data.Accounts))
	}

	for i, in := range stub.createdProxies {
		if strings.TrimSpace(in.Host) == "" || in.Port <= 0 {
			t.Errorf("created proxy[%d] has bad endpoint: %+v", i, in)
		}
		if strings.TrimSpace(in.Username) == "" {
			t.Errorf("created proxy[%d] lost its session username (per-account egress would collide)", i)
		}
	}
	for i, in := range stub.createdAccounts {
		if in.ProxyID == nil {
			t.Errorf("account[%d] %q created without ProxyID (egress binding lost)", i, in.Name)
		}
		if in.Platform != "openai" || in.Type != "oauth" {
			t.Errorf("account[%d] %q platform/type = %s/%s", i, in.Name, in.Platform, in.Type)
		}
		if tok, _ := in.Credentials["access_token"].(string); strings.TrimSpace(tok) == "" {
			t.Errorf("account[%d] %q lost access_token", i, in.Name)
		}
		if by, _ := in.Extra["abc_reviewed_by"].(string); strings.TrimSpace(by) == "" {
			t.Errorf("account[%d] %q lost extra.abc_reviewed_by", i, in.Name)
		}
	}
}
