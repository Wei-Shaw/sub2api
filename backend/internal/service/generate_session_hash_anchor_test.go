//go:build unit

package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func cachedSessionText(text string) map[string]any {
	return map[string]any{"type": "text", "text": text, "cache_control": map[string]any{"type": "ephemeral"}}
}

func TestGenerateSessionHash_AnthropicAnchor(t *testing.T) {
	svc := &GatewayService{}
	ctx := &SessionContext{ClientIP: "1.1.1.1", UserAgent: "my-app/1.0", APIKeyID: 7}
	otherIP := &SessionContext{ClientIP: "2.2.2.2", UserAgent: "my-app/1.0", APIKeyID: 7}
	hash := func(c *SessionContext, system any, messages ...any) string {
		t.Helper()
		h := svc.GenerateSessionHash(mustParseSessionHashRequest(t, anthropicSessionBody(system, messages, ""), c))
		require.NotEmpty(t, h)
		return h
	}
	marked := func(text string) any { return msg("user", []any{cachedSessionText(text)}) }
	client := &SessionContext{ClientIP: "127.0.0.1", UserAgent: "test-client", APIKeyID: 11}
	const prompt = "You are a helpful assistant."
	order := msg("user", "summarize order 42")
	call, results := msg("assistant", "calling tool"), marked("tool results 1")
	key := hash(client, prompt, order, call, results)
	require.Equal(t, hash(client, prompt, marked("summarize order 42")), key)
	require.Equal(t, key, hash(client, prompt, order, call, results, msg("assistant", "calling tool again"), marked("tool results 2")))
	require.NotEqual(t, key, hash(client, prompt, msg("user", "summarize order 43"), call, results))

	first, a1, q2 := msg("user", "first"), msg("assistant", "a1"), msg("user", "q2")
	a2, q3 := msg("assistant", "a2"), msg("user", "q3")
	for _, tc := range []struct {
		breakpoint string
		second     any
		last       any
	}{
		{"q2", q2, marked("q3")},
		{"pinned", marked("pinned"), q3},
	} {
		round2 := hash(ctx, "Sys", first, a1, marked(tc.breakpoint))
		require.Equal(t, hash(ctx, "Sys", marked("first")), round2, tc.breakpoint)
		require.Equal(t, round2, hash(ctx, "Sys", first, a1, tc.second, a2, tc.last), tc.breakpoint)
		require.NotEqual(t, round2, hash(ctx, "Sys", msg("user", "second"), a1, marked(tc.breakpoint)), tc.breakpoint)
	}
	require.Equal(t, hash(ctx, "Now: 10:00", first, a1, marked("q2")), hash(ctx, "Now: 10:05", first, a1, q2, a2, marked("q3")))
	require.Equal(t, hash(ctx, "Now: 10:00", first, a1, q2), hash(ctx, "Now: 10:05", first, a1, q2, a2, q3))

	system := []any{cachedSessionText(prompt)}
	ctxA := &SessionContext{ClientIP: "10.0.0.1", UserAgent: "test-client", APIKeyID: 1}
	ctxB := &SessionContext{ClientIP: "10.0.0.2", UserAgent: "test-client", APIKeyID: 2}
	require.NotEqual(t, hash(ctxA, system, order, call, results), hash(ctxB, system, order, call, results))
	require.Equal(t, hash(ctxA, system, order), hash(ctxB, system, msg("user", "draft a release note")))

	withModel := func(c *SessionContext, system any, messages ...any) string {
		t.Helper()
		body, err := json.Marshal(map[string]any{"model": "my-model", "system": system, "messages": messages})
		require.NoError(t, err)
		h := svc.GenerateSessionHash(mustParseSessionHashRequest(t, string(body), c))
		require.NotEmpty(t, h)
		return h
	}
	doc := cachedSessionText("<<reference document>>")
	both := msg("user", []any{doc, cachedSessionText("q1")})
	docOnly := msg("user", []any{doc, map[string]any{"type": "text", "text": "q1"}})
	round1 := withModel(ctx, "You are helpful.", both)
	require.Equal(t, round1, withModel(ctx, "You are helpful.", docOnly, a1, marked("q2")))
	require.NotEqual(t, round1, withModel(otherIP, "You are helpful.", docOnly, a1, marked("q2")))
	clock := func(text string) any { return []any{map[string]any{"type": "text", "text": text}} }
	ref := msg("user", []any{doc})
	require.Equal(t, withModel(ctx, clock("Now: 10:00"), ref), withModel(ctx, clock("Now: 10:05"), ref, a1, marked("q2")))

	result := msg("user", []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "ok", "cache_control": map[string]any{"type": "ephemeral"}}})
	require.Equal(t, hash(ctx, []any{cachedSessionText("Now: 10:00")}, result, a1, q2),
		hash(ctx, []any{cachedSessionText("Now: 10:05")}, result, a1, q2, a2, q3))
	image := msg("user", []any{map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "AAAA"}}})
	cat, question := msg("assistant", "a cat"), msg("user", "is it cute?")
	x := withModel(ctx, "Sys", image, cat, question)
	require.Equal(t, x, withModel(ctx, "Sys", image, cat, msg("user", "what brand?")))
	require.Equal(t, x, withModel(ctx, "Sys", image, cat, question, msg("assistant", "yes"), msg("user", "thanks")))
	require.NotEqual(t, x, withModel(ctx, "Sys", image, msg("assistant", "a car"), msg("user", "what brand?")))
}

func TestGenerateSessionHash_ChatCompletionsAnchor(t *testing.T) {
	svc := &GatewayService{}
	ctx := &SessionContext{ClientIP: "1.1.1.1", UserAgent: "my-app/1.0", APIKeyID: 7}
	otherIP := &SessionContext{ClientIP: "2.2.2.2", UserAgent: "my-app/1.0", APIKeyID: 7}
	hash := func(c *SessionContext, messages ...any) string {
		t.Helper()
		body, err := json.Marshal(map[string]any{"model": "my-model", "messages": messages})
		require.NoError(t, err)
		parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), "chat_completions")
		require.NoError(t, err)
		parsed.SessionContext = c
		h := svc.GenerateSessionHash(parsed)
		require.NotEmpty(t, h)
		return h
	}
	client := &SessionContext{ClientIP: "127.0.0.1", UserAgent: "test-client", APIKeyID: 11}
	prompt := msg("system", "You are a helpful assistant.")
	order := msg("user", "summarize order 42")
	round1 := hash(client, prompt, order)
	require.Equal(t, round1, hash(client, prompt, order, msg("assistant", "order 42 shipped"), msg("user", "and order 43?")))
	require.NotEqual(t, round1, hash(client, prompt, msg("user", "draft a release note")))
	require.NotEqual(t, round1, hash(client, prompt, msg("user", "summarize order 43")))
	require.NotEqual(t, round1, hash(client, msg("system", "You are a terse assistant."), order))
	require.NotEqual(t, round1, hash(client, msg("developer", "Answer briefly."), prompt, order))

	system := msg("system", "Sys")
	rollback := &SessionContext{ClientIP: "1.2.3.4", UserAgent: "test", APIKeyID: 1}
	start, reply := msg("user", "msg1"), msg("assistant", "reply1")
	original := hash(rollback, system, start, reply, msg("user", "msg2"))
	require.Equal(t, original, hash(rollback, system, start, reply, msg("user", "different msg2")))
	require.Equal(t, original, hash(rollback, system, start))

	first, other := msg("user", "task X"), msg("user", "task Y")
	cached := msg("system", []any{cachedSessionText("Shared system")})
	key := hash(ctx, cached, first)
	require.Equal(t, key, hash(otherIP, cached, first, msg("assistant", "ok"), msg("user", "more")))
	require.Equal(t, key, hash(otherIP, cached, other))

	image := msg("user", []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}}})
	cat := msg("assistant", "a cat")
	x := hash(ctx, system, image, cat, msg("user", "cute?"))
	require.Equal(t, x, hash(ctx, system, image, cat, msg("user", "brand?")))
	require.NotEqual(t, x, hash(ctx, system, image, msg("assistant", "a car"), msg("user", "brand?")))
	require.Equal(t, hash(ctx, system, image, msg("system", "notice 1")), hash(ctx, system, image, msg("system", "notice 2")))

	call := msg("assistant", nil)
	call["tool_calls"] = []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}}}
	tool := func(result string, task any) string {
		return hash(ctx, system, call, map[string]any{"role": "tool", "tool_call_id": "c1", "content": result}, task)
	}
	require.NotEqual(t, tool("r1", first), tool("r2", other))
	require.Equal(t, tool("r1", first), tool("r1", other))
}
