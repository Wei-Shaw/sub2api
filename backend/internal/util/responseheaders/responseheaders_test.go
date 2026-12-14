package responseheaders

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

func TestFilterHeadersDisabledUsesDefaultAllowlist(t *testing.T) {
	src := http.Header{}
	src.Add("Content-Type", "application/json")
	src.Add("X-Request-Id", "req-123")
	src.Add("X-Test", "ok")
	src.Add("Connection", "keep-alive")
	src.Add("Content-Length", "123")

	cfg := config.ResponseHeaderConfig{
		Enabled:     false,
		ForceRemove: []string{"x-request-id"},
	}

	filtered := FilterHeaders(src, CompileHeaderFilter(cfg))
	if filtered.Get("Content-Type") != "application/json" {
		t.Fatalf("expected Content-Type passthrough, got %q", filtered.Get("Content-Type"))
	}
	if filtered.Get("X-Request-Id") != "req-123" {
		t.Fatalf("expected X-Request-Id allowed, got %q", filtered.Get("X-Request-Id"))
	}
	if filtered.Get("X-Test") != "" {
		t.Fatalf("expected X-Test removed, got %q", filtered.Get("X-Test"))
	}
	if filtered.Get("Connection") != "" {
		t.Fatalf("expected Connection to be removed, got %q", filtered.Get("Connection"))
	}
	if filtered.Get("Content-Length") != "" {
		t.Fatalf("expected Content-Length to be removed, got %q", filtered.Get("Content-Length"))
	}
}

func TestFilterHeadersAllowsReasoningIncludedByDefault(t *testing.T) {
	src := http.Header{}
	src.Set("X-Reasoning-Included", "1")

	filtered := FilterHeaders(src, CompileHeaderFilter(config.ResponseHeaderConfig{}))
	if got := filtered.Get("X-Reasoning-Included"); got != "1" {
		t.Fatalf("expected X-Reasoning-Included passthrough, got %q", got)
	}
}

func TestFilterHeadersForceRemoveOverridesReasoningIncluded(t *testing.T) {
	src := http.Header{}
	src.Set("X-Reasoning-Included", "1")

	filtered := FilterHeaders(src, CompileHeaderFilter(config.ResponseHeaderConfig{
		Enabled:     true,
		ForceRemove: []string{"x-reasoning-included"},
	}))
	if got := filtered.Get("X-Reasoning-Included"); got != "" {
		t.Fatalf("expected X-Reasoning-Included removal, got %q", got)
	}
}

func TestFilterHeadersEnabledUsesAllowlist(t *testing.T) {
	src := http.Header{}
	src.Add("Content-Type", "application/json")
	src.Add("X-Extra", "ok")
	src.Add("X-Remove", "nope")
	src.Add("X-Blocked", "nope")

	cfg := config.ResponseHeaderConfig{
		Enabled:           true,
		AdditionalAllowed: []string{"x-extra"},
		ForceRemove:       []string{"x-remove"},
	}

	filtered := FilterHeaders(src, CompileHeaderFilter(cfg))
	if filtered.Get("Content-Type") != "application/json" {
		t.Fatalf("expected Content-Type allowed, got %q", filtered.Get("Content-Type"))
	}
	if filtered.Get("X-Extra") != "ok" {
		t.Fatalf("expected X-Extra allowed, got %q", filtered.Get("X-Extra"))
	}
	if filtered.Get("X-Remove") != "" {
		t.Fatalf("expected X-Remove removed, got %q", filtered.Get("X-Remove"))
	}
	if filtered.Get("X-Blocked") != "" {
		t.Fatalf("expected X-Blocked removed, got %q", filtered.Get("X-Blocked"))
	}
}

func TestFilterHeadersPrefixAllowlist(t *testing.T) {
	src := http.Header{}
	src.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.42")
	src.Set("anthropic-ratelimit-unified-status", "allowed")
	src.Set("X-Codex-Primary-Used-Percent", "12")
	src.Set("X-Other", "nope")
	src.Set("Set-Cookie", "session=secret")

	filtered := FilterHeaders(src, CompileHeaderFilter(config.ResponseHeaderConfig{
		Enabled:           true,
		AdditionalAllowed: []string{" Anthropic-Ratelimit-Unified-* ", "x-codex-*"},
	}))
	if got := filtered.Get("Anthropic-Ratelimit-Unified-5h-Utilization"); got != "0.42" {
		t.Fatalf("expected unified utilization passthrough, got %q", got)
	}
	if got := filtered.Get("Anthropic-Ratelimit-Unified-Status"); got != "allowed" {
		t.Fatalf("expected unified status passthrough, got %q", got)
	}
	if got := filtered.Get("X-Codex-Primary-Used-Percent"); got != "12" {
		t.Fatalf("expected x-codex header passthrough, got %q", got)
	}
	if got := filtered.Get("X-Other"); got != "" {
		t.Fatalf("expected X-Other removed, got %q", got)
	}
	if got := filtered.Get("Set-Cookie"); got != "" {
		t.Fatalf("expected Set-Cookie removed, got %q", got)
	}
}

func TestFilterHeadersExactEntryIsNotPrefix(t *testing.T) {
	src := http.Header{}
	src.Set("X-Extra", "ok")
	src.Set("X-Extra-More", "nope")

	filtered := FilterHeaders(src, CompileHeaderFilter(config.ResponseHeaderConfig{
		Enabled:           true,
		AdditionalAllowed: []string{"X-EXTRA"},
	}))
	if got := filtered.Get("X-Extra"); got != "ok" {
		t.Fatalf("expected X-Extra allowed, got %q", got)
	}
	if got := filtered.Get("X-Extra-More"); got != "" {
		t.Fatalf("expected exact rule not to match X-Extra-More, got %q", got)
	}
}

func TestFilterHeadersForceRemoveOverridesPrefixAllow(t *testing.T) {
	src := http.Header{}
	src.Set("X-Codex-Keep", "ok")
	src.Set("X-Codex-Secret", "exact")
	src.Set("X-Codex-Internal-Trace", "prefix")
	src.Set("X-Request-Id", "req-1")

	filtered := FilterHeaders(src, CompileHeaderFilter(config.ResponseHeaderConfig{
		Enabled:           true,
		AdditionalAllowed: []string{"x-codex-*"},
		ForceRemove:       []string{"x-codex-secret", "X-Codex-Internal-*", "x-request-*"},
	}))
	if got := filtered.Get("X-Codex-Keep"); got != "ok" {
		t.Fatalf("expected X-Codex-Keep allowed, got %q", got)
	}
	if got := filtered.Get("X-Codex-Secret"); got != "" {
		t.Fatalf("expected exact force_remove to win over prefix allow, got %q", got)
	}
	if got := filtered.Get("X-Codex-Internal-Trace"); got != "" {
		t.Fatalf("expected prefix force_remove to win over prefix allow, got %q", got)
	}
	if got := filtered.Get("X-Request-Id"); got != "" {
		t.Fatalf("expected prefix force_remove to win over default allowlist, got %q", got)
	}
}

func TestFilterHeadersSkipsUnsafeWildcardRules(t *testing.T) {
	src := http.Header{}
	src.Set("Content-Type", "application/json")
	src.Set("X-Anything", "nope")
	src.Set("Set-Cookie", "session=secret")
	src.Set("Authorization", "Bearer secret")
	src.Set("X-Api-Key", "secret")

	filtered := FilterHeaders(src, CompileHeaderFilter(config.ResponseHeaderConfig{
		Enabled:           true,
		AdditionalAllowed: []string{"*", "x-*", "set-cookie*", "authorization*", "x-api-key*", "x-a*", "x-*-foo"},
	}))
	if got := filtered.Get("Content-Type"); got != "application/json" {
		t.Fatalf("expected default allowlist to remain, got %q", got)
	}
	for _, name := range []string{"X-Anything", "Set-Cookie", "Authorization", "X-Api-Key"} {
		if got := filtered.Get(name); got != "" {
			t.Fatalf("expected %s removed, got %q", name, got)
		}
	}
}

func TestFilterHeadersPrefixAllowSkipsHopByHop(t *testing.T) {
	src := http.Header{}
	src.Set("Content-Type", "application/json")
	src.Set("Content-Length", "123")
	src.Set("Transfer-Encoding", "chunked")
	src.Set("Connection", "keep-alive")

	filtered := FilterHeaders(src, CompileHeaderFilter(config.ResponseHeaderConfig{
		Enabled:           true,
		AdditionalAllowed: []string{"content-*", "transfer-*", "connection*"},
	}))
	if got := filtered.Get("Content-Type"); got != "application/json" {
		t.Fatalf("expected Content-Type allowed, got %q", got)
	}
	for _, name := range []string{"Content-Length", "Transfer-Encoding", "Connection"} {
		if got := filtered.Get(name); got != "" {
			t.Fatalf("expected hop-by-hop %s skipped, got %q", name, got)
		}
	}
}

func TestFilterHeadersDisabledIgnoresPrefixRules(t *testing.T) {
	src := http.Header{}
	src.Set("X-Codex-Primary-Used-Percent", "12")
	src.Set("X-Request-Id", "req-1")

	filtered := FilterHeaders(src, CompileHeaderFilter(config.ResponseHeaderConfig{
		Enabled:           false,
		AdditionalAllowed: []string{"x-codex-*"},
		ForceRemove:       []string{"x-request-*"},
	}))
	if got := filtered.Get("X-Codex-Primary-Used-Percent"); got != "" {
		t.Fatalf("expected prefix allow ignored when disabled, got %q", got)
	}
	if got := filtered.Get("X-Request-Id"); got != "req-1" {
		t.Fatalf("expected prefix force_remove ignored when disabled, got %q", got)
	}
}
