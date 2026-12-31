//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestPreserveAntigravityGeminiCompactionTools_RestoresExactToolsWithModeNone(t *testing.T) {
	cache := newAntigravityCompactionToolsCache(16, 1<<20, 256<<10, 30*time.Minute)

	turn1 := []byte(`{
		"sessionId": "sid-session-1",
		"systemInstruction": {"parts": [{"text": "You are Codex."}]},
		"tools": [{"functionDeclarations": [{"name": "exec_command", "description": "Run shell", "parameters": {"type": "OBJECT"}}]}],
		"contents": [
			{"role": "user", "parts": [{"text": "inspect repo"}]}
		]
	}`)
	got1 := preserveAntigravityGeminiCompactionTools(cache, turn1, "proj-1", 9, "gemini-4-neon-xhigh", "")
	require.Equal(t, string(turn1), string(got1), "normal turn with tools must stay unchanged")

	// Compaction turn on the same session: prior model turn exists, tools omitted.
	compactTurn := []byte(`{
		"sessionId": "sid-session-1",
		"systemInstruction": {"parts": [{"text": "You are Codex."}]},
		"contents": [
			{"role": "user", "parts": [{"text": "inspect repo"}]},
			{"role": "model", "parts": [{"text": "done"}]},
			{"role": "user", "parts": [{"text": "You are performing a CONTEXT CHECKPOINT COMPACTION."}]}
		]
	}`)
	gotCompact := preserveAntigravityGeminiCompactionTools(cache, compactTurn, "proj-1", 9, "gemini-4-neon-xhigh", "")
	require.JSONEq(t, gjson.GetBytes(turn1, "tools").Raw, gjson.GetBytes(gotCompact, "tools").Raw)
	require.Equal(t, "NONE", gjson.GetBytes(gotCompact, "toolConfig.functionCallingConfig.mode").String())
}

func TestPreserveAntigravityGeminiCompactionTools_SkipsSingleTurnAndIsolatesScope(t *testing.T) {
	cache := newAntigravityCompactionToolsCache(16, 1<<20, 256<<10, 30*time.Minute)

	turnWithTools := []byte(`{
		"sessionId": "sid-shared",
		"tools": [{"functionDeclarations": [{"name": "read_file"}]}],
		"contents": [{"role": "user", "parts": [{"text": "hi"}]}]
	}`)
	preserveAntigravityGeminiCompactionTools(cache, turnWithTools, "proj-1", 1, "gemini-4-neon-xhigh", "")

	// Single-turn request without tools on the same session must NOT inject tools.
	singleTurnNoTools := []byte(`{
		"sessionId": "sid-shared",
		"contents": [{"role": "user", "parts": [{"text": "fresh single turn"}]}]
	}`)
	gotSingle := preserveAntigravityGeminiCompactionTools(cache, singleTurnNoTools, "proj-1", 1, "gemini-4-neon-xhigh", "")
	require.False(t, gjson.GetBytes(gotSingle, "tools").Exists())
	require.False(t, gjson.GetBytes(gotSingle, "toolConfig").Exists())

	// Different API key must NOT receive key 1's tools.
	otherKeyMultiTurn := []byte(`{
		"sessionId": "sid-shared",
		"contents": [
			{"role": "user", "parts": [{"text": "hi"}]},
			{"role": "model", "parts": [{"text": "hello"}]},
			{"role": "user", "parts": [{"text": "compact"}]}
		]
	}`)
	gotOtherKey := preserveAntigravityGeminiCompactionTools(cache, otherKeyMultiTurn, "proj-1", 2, "gemini-4-neon-xhigh", "")
	require.False(t, gjson.GetBytes(gotOtherKey, "tools").Exists())
	require.False(t, gjson.GetBytes(gotOtherKey, "toolConfig").Exists())

	// Caller-specified toolConfig must NOT be clobbered.
	explicitToolConfig := []byte(`{
		"sessionId": "sid-shared",
		"toolConfig": {"functionCallingConfig": {"mode": "ANY"}},
		"contents": [
			{"role": "user", "parts": [{"text": "hi"}]},
			{"role": "model", "parts": [{"text": "hello"}]},
			{"role": "user", "parts": [{"text": "compact"}]}
		]
	}`)
	gotExplicit := preserveAntigravityGeminiCompactionTools(cache, explicitToolConfig, "proj-1", 1, "gemini-4-neon-xhigh", "")
	require.False(t, gjson.GetBytes(gotExplicit, "tools").Exists())
	require.Equal(t, "ANY", gjson.GetBytes(gotExplicit, "toolConfig.functionCallingConfig.mode").String())
}

func TestPreserveAntigravityGeminiCompactionTools_FallbackSessionIDWithoutSeed(t *testing.T) {
	defaultAntigravityCompactionToolsCache.Reset()
	defer defaultAntigravityCompactionToolsCache.Reset()

	svc := &AntigravityGatewayService{}

	claudeTurn1 := []byte(`{
		"model": "gemini-4-neon-xhigh",
		"system": "You are Codex.",
		"tools": [{"name": "exec_command", "description": "Run shell", "input_schema": {"type": "object", "properties": {"cmd": {"type": "string"}}}}],
		"messages": [{"role": "user", "content": "start task alpha"}]
	}`)
	wrapped1, err := svc.buildAntigravityCompatGeminiBodyWithContext(context.Background(), claudeTurn1, &antigravity.ClaudeRequest{Stream: true}, "proj-1", "gemini-4-neon-xhigh", 11, "")
	require.NoError(t, err)
	require.True(t, gjson.GetBytes(wrapped1, "request.tools").Exists())

	claudeCompact := []byte(`{
		"model": "gemini-4-neon-xhigh",
		"system": "You are Codex.",
		"messages": [
			{"role": "user", "content": "start task alpha"},
			{"role": "assistant", "content": "completed step 1"},
			{"role": "user", "content": "You are performing a CONTEXT CHECKPOINT COMPACTION."}
		]
	}`)
	wrappedCompact, err := svc.buildAntigravityCompatGeminiBodyWithContext(context.Background(), claudeCompact, &antigravity.ClaudeRequest{Stream: true}, "proj-1", "gemini-4-neon-xhigh", 11, "")
	require.NoError(t, err)
	require.JSONEq(t, gjson.GetBytes(wrapped1, "request.tools").Raw, gjson.GetBytes(wrappedCompact, "request.tools").Raw)
	require.Equal(t, "NONE", gjson.GetBytes(wrappedCompact, "request.toolConfig.functionCallingConfig.mode").String())
}

func TestPreserveAntigravityGeminiCompactionTools_ExplicitSessionSeedSeparatesConcurrentThreads(t *testing.T) {
	defaultAntigravityCompactionToolsCache.Reset()
	defer defaultAntigravityCompactionToolsCache.Reset()

	svc := &AntigravityGatewayService{}

	turnSeedA := []byte(`{
		"model": "gemini-4-neon-xhigh",
		"system": "You are Codex.",
		"tools": [{"name": "tool_a", "description": "Tool A", "input_schema": {"type": "object"}}],
		"messages": [{"role": "user", "content": "shared opening"}]
	}`)
	turnSeedB := []byte(`{
		"model": "gemini-4-neon-xhigh",
		"system": "You are Codex.",
		"tools": [{"name": "tool_b", "description": "Tool B", "input_schema": {"type": "object"}}],
		"messages": [{"role": "user", "content": "shared opening"}]
	}`)
	wrappedA, err := svc.buildAntigravityCompatGeminiBodyWithContext(context.Background(), turnSeedA, &antigravity.ClaudeRequest{Stream: true}, "proj-1", "gemini-4-neon-xhigh", 11, "thread-a")
	require.NoError(t, err)
	_, err = svc.buildAntigravityCompatGeminiBodyWithContext(context.Background(), turnSeedB, &antigravity.ClaudeRequest{Stream: true}, "proj-1", "gemini-4-neon-xhigh", 11, "thread-b")
	require.NoError(t, err)

	compactA := []byte(`{
		"model": "gemini-4-neon-xhigh",
		"system": "You are Codex.",
		"messages": [
			{"role": "user", "content": "shared opening"},
			{"role": "assistant", "content": "step 1"},
			{"role": "user", "content": "compact now"}
		]
	}`)
	wrappedCompactA, err := svc.buildAntigravityCompatGeminiBodyWithContext(context.Background(), compactA, &antigravity.ClaudeRequest{Stream: true}, "proj-1", "gemini-4-neon-xhigh", 11, "thread-a")
	require.NoError(t, err)
	require.JSONEq(t, gjson.GetBytes(wrappedA, "request.tools").Raw, gjson.GetBytes(wrappedCompactA, "request.tools").Raw)
	require.Equal(t, "NONE", gjson.GetBytes(wrappedCompactA, "request.toolConfig.functionCallingConfig.mode").String())
}

func TestAntigravityCompactionToolsCache_LRUBudgetAndTTL(t *testing.T) {
	now := time.Date(2026, 12, 16, 17, 0, 0, 0, time.UTC)
	cache := newAntigravityCompactionToolsCache(2, 20, 12, 5*time.Minute)
	cache.now = func() time.Time { return now }

	k1 := antigravityCompactionToolsKey{projectID: "p", apiKeyID: 1, model: "m", sessionID: "s1"}
	k2 := antigravityCompactionToolsKey{projectID: "p", apiKeyID: 1, model: "m", sessionID: "s2"}
	k3 := antigravityCompactionToolsKey{projectID: "p", apiKeyID: 1, model: "m", sessionID: "s3"}

	cache.Store(k1, []byte("1234567890"))
	cache.Store(k2, []byte("abcdefghij"))

	got1, ok := cache.Load(k1)
	require.True(t, ok)
	require.Equal(t, "1234567890", string(got1))

	cache.Store(k3, []byte("zzzzzzzzzz"))
	_, ok = cache.Load(k2)
	require.False(t, ok)
	_, ok = cache.Load(k1)
	require.True(t, ok)
	_, ok = cache.Load(k3)
	require.True(t, ok)

	now = now.Add(6 * time.Minute)
	_, ok = cache.Load(k1)
	require.False(t, ok)
}
