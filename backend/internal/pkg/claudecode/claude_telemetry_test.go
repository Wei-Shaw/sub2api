package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 从基线 event_logging batch（conn3 启动 batch 第一个事件）反解的期望值，
// 全部为字面量，不引用实现常量。
func loadBaselineTelemetryEvent(t *testing.T) map[string]any {
	t.Helper()
	path := filepath.Join("testdata", "linux-2.1.332-sdkcli-http.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read baseline: %v", err)
	}
	var doc struct {
		Connections []struct {
			Requests []struct {
				Path      string         `json:"path"`
				BodyShape map[string]any `json:"body_shape"`
			} `json:"requests"`
		} `json:"connections"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse baseline: %v", err)
	}
	for _, conn := range doc.Connections {
		for _, req := range conn.Requests {
			if strings.Contains(req.Path, "event_logging") {
				return req.BodyShape
			}
		}
	}
	t.Fatal("baseline has no event_logging request")
	return nil
}

// TestTelemetryEventEnvelopeMatchesBaseline 逐字段校验信封与基线一致。
func TestTelemetryEventEnvelopeMatchesBaseline(t *testing.T) {
	baseline := loadBaselineTelemetryEvent(t)
	events, ok := baseline["events"].([]any)
	if !ok || len(events) == 0 {
		t.Fatal("baseline events missing")
	}
	first := events[0].(map[string]any)

	// 信封顶层键集
	if _, ok := first["event_type"]; !ok {
		t.Fatal("event_type missing")
	}
	data, ok := first["event_data"].(map[string]any)
	if !ok {
		t.Fatal("event_data missing")
	}

	// 用实现构造同形态事件，比对 JSON 键集（不含值——值是动态的）。
	env := NewTelemetryEnv("2.1.332")
	env.IsClaudeAIAuth = false
	ev := NewTelemetryEvent(
		"a4882ead-d0bb-44f7-813f-294f39ac1d79", "tengu_plugin_agents_md_mode",
		"2026-11-26T04:19:34.649Z",
		"40619d7698351eed8199cabe73099a5a1a059b279ab84cd545b54e05c3505eb6",
		"4a24aef9-0731-4f07-b244-fae9595d6053", "claude-opus-5-5",
		"sdk-cli", "sdk-cli", false, env)
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["event_type"] != "ClaudeCodeInternalEvent" {
		t.Fatalf("event_type: got %v", got["event_type"])
	}
	gotData, ok := got["event_data"].(map[string]any)
	if !ok {
		t.Fatal("event_data not object")
	}
	for key := range data {
		if key == "additional_metadata" {
			continue // 基线保留;实现为可选
		}
		if _, ok := gotData[key]; !ok {
			t.Fatalf("event_data missing key %q (baseline field)", key)
		}
	}
	gotEnv, ok := gotData["env"].(map[string]any)
	if !ok {
		t.Fatal("env not object")
	}
	baselineEnv := data["env"].(map[string]any)
	// 条件字段：随机器/环境缺省（基线抓包是 WSL2 Ubuntu、is_ci=true）。
	conditionalKeys := map[string]bool{
		"deployment_environment": true,
		"wsl_version":            true,
		"linux_distro_id":        true,
		"linux_distro_version":   true,
		"linux_kernel":           true,
	}
	for key := range baselineEnv {
		if conditionalKeys[key] {
			continue
		}
		if _, ok := gotEnv[key]; !ok {
			t.Fatalf("env missing key %q (baseline field)", key)
		}
	}
	// 值域抽查（信封常量）
	if gotData["user_type"] != "external" {
		t.Fatalf("user_type: got %v", gotData["user_type"])
	}
	if gotEnv["version"] != "2.1.332" || gotEnv["build_time"] != TelemetryBuildTime {
		t.Fatalf("env version/build_time mismatch: %v", gotEnv)
	}
}

// TestTelemetryBatchHeadersMatchesBaseline 锁定 batch 头的 Bun 形态（基线 conn3）。
func TestTelemetryBatchHeadersMatchesBaseline(t *testing.T) {
	headers := TelemetryBatchHeaders()
	if headers["User-Agent"] != "Bun/1.4.6" {
		t.Fatalf("UA: got %q", headers["User-Agent"])
	}
	if headers["Content-Type"] != "application/json" {
		t.Fatalf("Content-Type: got %q", headers["Content-Type"])
	}
	if headers["x-service-name"] != "claude-code" {
		t.Fatalf("x-service-name: got %q (baseline 11 chars = claude-code)", headers["x-service-name"])
	}
	if headers["Accept"] != "*/*" {
		t.Fatalf("Accept: got %q", headers["Accept"])
	}
	if headers["Accept-Encoding"] != "gzip, deflate, br, zstd" {
		t.Fatalf("Accept-Encoding: got %q", headers["Accept-Encoding"])
	}
}

// TestCLIBuildVersionMatchesBaseline 锁定遥测 UA 模板的版本号与 2.1.341 一致。
func TestCLIBuildVersionMatchesBaseline(t *testing.T) {
	if CLIBuildVersion != "2.1.346" {
		t.Fatalf("CLIBuildVersion: got %q", CLIBuildVersion)
	}
	if TelemetrySDKUserAgent != "claude-code/2.1.346" {
		t.Fatalf("SDK UA: got %q", TelemetrySDKUserAgent)
	}
	if TelemetryEndpoint != "/api/event_logging/v2/batch" {
		t.Fatalf("endpoint: got %q", TelemetryEndpoint)
	}
}
