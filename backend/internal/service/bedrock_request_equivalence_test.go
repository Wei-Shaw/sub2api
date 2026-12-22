package service

import (
	"bytes"
	"fmt"
	"math/rand"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

var legacyBedrockToolUseIDRe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// Reference implementations kept as test oracles to verify byte-for-byte
// equivalence and benchmark allocations.

func legacyRemoveCustomFieldFromTools(body []byte) []byte {
	tools := gjson.GetBytes(body, "tools")
	if !tools.Exists() || !tools.IsArray() {
		return body
	}
	var err error
	for i := range tools.Array() {
		body, err = sjson.DeleteBytes(body, fmt.Sprintf("tools.%d.custom", i))
		if err != nil {
			continue
		}
	}
	return body
}

func legacySanitizeBedrockToolUseIDs(body []byte) []byte {
	messages := gjson.GetBytes(body, "messages")
	if !messages.Exists() || !messages.IsArray() {
		return body
	}
	for mi, msg := range messages.Array() {
		content := msg.Get("content")
		if !content.Exists() || !content.IsArray() {
			continue
		}
		for ci, block := range content.Array() {
			switch block.Get("type").String() {
			case "tool_use":
				body = legacySanitizeIDField(body, block.Get("id").String(), fmt.Sprintf("messages.%d.content.%d.id", mi, ci))
			case "tool_result":
				body = legacySanitizeIDField(body, block.Get("tool_use_id").String(), fmt.Sprintf("messages.%d.content.%d.tool_use_id", mi, ci))
			}
		}
	}
	return body
}

func legacySanitizeIDField(body []byte, id, path string) []byte {
	if id == "" {
		return body
	}
	sanitized := legacyBedrockToolUseIDRe.ReplaceAllString(id, "_")
	if sanitized != id {
		body, _ = sjson.SetBytes(body, path, sanitized)
	}
	return body
}

func legacySanitizeBedrockCacheControl(body []byte, modelID string) []byte {
	isClaude45 := isBedrockClaude45OrNewer(modelID)
	systemArr := gjson.GetBytes(body, "system")
	if systemArr.Exists() && systemArr.IsArray() {
		for i, item := range systemArr.Array() {
			if !item.IsObject() {
				continue
			}
			cc := item.Get("cache_control")
			if !cc.Exists() || !cc.IsObject() {
				continue
			}
			body = legacyDeleteCacheControlUnsupportedFields(body, fmt.Sprintf("system.%d.cache_control", i), cc, isClaude45)
		}
	}
	messages := gjson.GetBytes(body, "messages")
	if !messages.Exists() || !messages.IsArray() {
		return body
	}
	for mi, msg := range messages.Array() {
		if !msg.IsObject() {
			continue
		}
		content := msg.Get("content")
		if !content.Exists() || !content.IsArray() {
			continue
		}
		for ci, block := range content.Array() {
			if !block.IsObject() {
				continue
			}
			cc := block.Get("cache_control")
			if !cc.Exists() || !cc.IsObject() {
				continue
			}
			body = legacyDeleteCacheControlUnsupportedFields(body, fmt.Sprintf("messages.%d.content.%d.cache_control", mi, ci), cc, isClaude45)
		}
	}
	return body
}

func legacyDeleteCacheControlUnsupportedFields(body []byte, basePath string, cc gjson.Result, isClaude45 bool) []byte {
	if cc.Get("scope").Exists() {
		body, _ = sjson.DeleteBytes(body, basePath+".scope")
	}
	ttl := cc.Get("ttl")
	if ttl.Exists() {
		shouldRemove := true
		if isClaude45 {
			v := ttl.String()
			if v == "5m" || v == "1h" {
				shouldRemove = false
			}
		}
		if shouldRemove {
			body, _ = sjson.DeleteBytes(body, basePath+".ttl")
		}
	}
	return body
}

func TestSanitizeBedrockToolUseIDMatchesLegacyRegex(t *testing.T) {
	rng := rand.New(rand.NewSource(99))
	fixed := []string{
		"",
		"toolu_01AbCd-99",
		"toolu.01:ab@cd/ef\ngh\tij",
		"toolu_你好🙂_end",
		string([]byte{'a', 0xff, 0xfe, 'b', 0xe2, 0x28, 0xa1, 0xf0, 0x9f, 0x98, '-'}),
	}
	for _, s := range fixed {
		want := legacyBedrockToolUseIDRe.ReplaceAllString(s, "_")
		got := sanitizeBedrockToolUseID(s)
		require.Equal(t, want, got)
	}
	for i := 0; i < 1000; i++ {
		buf := make([]byte, rng.Intn(40))
		for j := range buf {
			buf[j] = byte(rng.Intn(256))
		}
		s := string(buf)
		want := legacyBedrockToolUseIDRe.ReplaceAllString(s, "_")
		got := sanitizeBedrockToolUseID(s)
		require.Equal(t, want, got, "case %d bytes=%x", i, buf)
	}
}

func bedrockEquivalenceEdgeCases() map[string]string {
	return map[string]string{
		"empty":                  ``,
		"empty_object":           `{}`,
		"leading_whitespace":     " \n\t {\"tools\":[{\"name\":\"t\",\"custom\":{\"defer_loading\":true}}],\"system\":[{\"type\":\"text\",\"text\":\"s\",\"cache_control\":{\"type\":\"ephemeral\",\"scope\":\"global\"}}],\"messages\":[{\"role\":\"assistant\",\"content\":[{\"type\":\"tool_use\",\"id\":\"a.b\",\"name\":\"t\",\"input\":{}}]}]} \n ",
		"tools_empty_array":      `{"tools":[]}`,
		"tools_non_array":        `{"tools":{"custom":1}}`,
		"tools_null":             `{"tools":null}`,
		"tools_primitives":       `{"tools":[null,123,"str",[],true,{}]}`,
		"tool_sole_custom":       `{"tools":[{"custom":{"defer_loading":true}}]}`,
		"tool_first_middle_last": `{"tools":[{"custom":1,"name":"a"},{"name":"b","custom":null,"description":"d"},{"name":"c","custom":[1,{"custom":2}]}]}`,
		"tool_whitespace_commas": "{\n  \"tools\" : [\n    { \"custom\" : { \"a\" : 1 } , \"name\" : \"x\" } ,\n    { \"name\" : \"y\" , \"custom\" : false }\n  ]\n}",
		"tool_escaped_custom":    `{"tools":[{"name":"a","c\u0075stom":{"defer_loading":true}}]}`,
		"tool_duplicate_custom":  `{"tools":[{"name":"a","custom":1,"custom":2}]}`,
		"custom_only_in_message": `{"tools":[{"name":"a"},{"name":"b"}],"messages":[{"role":"user","content":"mention \"custom\" here"}]}`,
		"messages_before_system": `{"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral","scope":"global","ttl":"10m"}}]}],"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral","scope":"global","ttl":"5m"}}]}`,
		"cc_sole_fields":         `{"system":[{"type":"text","cache_control":{"scope":"global"}},{"type":"text","cache_control":{"scope":"global","ttl":"5m"}}]}`,
		"cc_escaped_keys":        `{"system":[{"type":"text","cache\u005fcontrol":{"type":"ephemeral","\u0073cope":"global","\u0074tl":"10m"}}],"messages":[{"role":"user","content":[{"type":"text","cache_control":{"type":"ephemeral","ttl":"5\u006d"}}]}]}`,
		"cc_non_string_ttl":      `{"system":[{"type":"text","cache_control":{"type":"ephemeral","ttl":5}},{"type":"text","cache_control":{"type":"ephemeral","ttl":null}}]}`,
		"ids_clean_and_dirty":    `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"clean_01-AZ","name":"a","input":{}},{"type":"tool_use","id":"dirty.01:ab@cd/ef gh","name":"b","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"dirty.01:ab@cd/ef gh","content":"ok"},{"type":"text","id":"must.not.change","text":"hi"}]}]}`,
		"ids_utf8_multibyte":     `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_你好🙂.end","name":"a","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_你好🙂.end","content":"ok"}]}]}`,
		"ids_escaped_values":     `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu\u005fclean","name":"a","input":{}},{"type":"tool_use","id":"toolu\u002edirty","name":"b","input":{}},{"type":"tool_use","\u0069d":"escaped.key","name":"c","input":{}}]}]}`,
		"ids_non_string_types":   `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"","name":"a"},{"type":"tool_use","id":null,"name":"b"},{"type":"tool_use","id":123,"name":"c"},{"type":"tool_use","id":1.5,"name":"d"},{"type":"tool_use","id":{"nested":"a.b"},"name":"e"}]}]}`,
		"ids_duplicate_key":      `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"first.dirty","id":"second.dirty","name":"a"}]}]}`,
		"invalid_truncated_tool": `{"tools":[{"name":"a","custom":{"x":1}`,
		"invalid_truncated_msg":  `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"a.b"`,
		"invalid_open_array":     `{"messages":[`,
	}
}

func TestBedrockArrayRewritesMatchLegacyEdgeCases(t *testing.T) {
	models := []string{
		"us.anthropic.claude-opus-4-6-v1",
		"anthropic.claude-3-5-sonnet-20241022-v2:0",
	}
	for name, raw := range bedrockEquivalenceEdgeCases() {
		t.Run(name, func(t *testing.T) {
			body := []byte(raw)
			before := append([]byte(nil), body...)

			wantTools := legacyRemoveCustomFieldFromTools(append([]byte(nil), body...))
			gotTools := removeCustomFieldFromTools(body)
			require.Equal(t, string(wantTools), string(gotTools), "removeCustomFieldFromTools")
			require.Equal(t, string(before), string(body), "removeCustomFieldFromTools mutated input")

			wantIDs := legacySanitizeBedrockToolUseIDs(append([]byte(nil), body...))
			gotIDs := sanitizeBedrockToolUseIDs(body)
			require.Equal(t, string(wantIDs), string(gotIDs), "sanitizeBedrockToolUseIDs")
			require.Equal(t, string(before), string(body), "sanitizeBedrockToolUseIDs mutated input")

			for _, model := range models {
				wantCC := legacySanitizeBedrockCacheControl(append([]byte(nil), body...), model)
				gotCC := sanitizeBedrockCacheControl(body, model)
				require.Equal(t, string(wantCC), string(gotCC), "sanitizeBedrockCacheControl model=%s", model)
				require.Equal(t, string(before), string(body), "sanitizeBedrockCacheControl mutated input")
			}
		})
	}
}

func randomBedrockBody(rng *rand.Rand) []byte {
	ws := func() string {
		switch rng.Intn(4) {
		case 0:
			return ""
		case 1:
			return " "
		case 2:
			return "\n  "
		default:
			return "\t"
		}
	}
	randomCC := func() string {
		switch rng.Intn(8) {
		case 0:
			return `,"cache_control":{"type":"ephemeral"}`
		case 1:
			return `,"cache_control":{"type":"ephemeral","scope":"global"}`
		case 2:
			return `,"cache_control":{"type":"ephemeral","ttl":"5m"}`
		case 3:
			return `,"cache_control":{"type":"ephemeral","ttl":"1h","scope":"global"}`
		case 4:
			return `,"cache_control":{"scope":"global","ttl":"10m","type":"ephemeral"}`
		case 5:
			return `,"cache\u005fcontrol":{"\u0073cope":"global","\u0074tl":"30m"}`
		case 6:
			return `,"cache_control":"not-an-object"`
		default:
			return ""
		}
	}
	randomTool := func(i int) string {
		switch rng.Intn(6) {
		case 0:
			return fmt.Sprintf(`{%s"name":"t%d","custom":{"defer_loading":true}%s}`, ws(), i, ws())
		case 1:
			return fmt.Sprintf(`{%s"custom":1,"name":"t%d","input_examples":[{"x":1}]%s}`, ws(), i, ws())
		case 2:
			return fmt.Sprintf(`{"c\u0075stom":{"nested":[1,2]},"name":"t%d"}`, i)
		case 3:
			return `{"custom":true}`
		case 4:
			return `"primitive_tool"`
		default:
			return fmt.Sprintf(`{"name":"t%d","allowed_callers":["code_execution_20250825"]}`, i)
		}
	}
	randomID := func() string {
		switch rng.Intn(7) {
		case 0:
			return `"toolu_01Clean-ID"`
		case 1:
			return `"toolu.01:dirty@id"`
		case 2:
			return `"id_中文_🙂.1"`
		case 3:
			return `"toolu\u002eescaped"`
		case 4:
			return `""`
		case 5:
			return `1.5`
		default:
			return `null`
		}
	}

	buildTools := func() string {
		n := rng.Intn(6)
		parts := make([]string, 0, n)
		for i := 0; i < n; i++ {
			parts = append(parts, randomTool(i))
		}
		return `"tools":[` + strings.Join(parts, ","+ws()) + `]`
	}
	buildSystem := func() string {
		if rng.Intn(4) == 0 {
			return `"system":"plain system"`
		}
		n := rng.Intn(5)
		parts := make([]string, 0, n)
		for i := 0; i < n; i++ {
			if rng.Intn(5) == 0 {
				parts = append(parts, `123`)
				continue
			}
			parts = append(parts, fmt.Sprintf(`{"type":"text","text":"sys_%d"%s}`, i, randomCC()))
		}
		return `"system":[` + strings.Join(parts, ",") + `]`
	}
	buildMessages := func() string {
		m := rng.Intn(5)
		msgs := make([]string, 0, m)
		for i := 0; i < m; i++ {
			if rng.Intn(5) == 0 {
				msgs = append(msgs, `{"role":"user","content":"plain"}`)
				continue
			}
			c := rng.Intn(4) + 1
			blocks := make([]string, 0, c)
			for j := 0; j < c; j++ {
				switch rng.Intn(4) {
				case 0:
					blocks = append(blocks, fmt.Sprintf(`{"type":"tool_use","id":%s,"name":"fn","input":{}}%s`, randomID(), ws()))
				case 1:
					blocks = append(blocks, fmt.Sprintf(`{"type":"tool_result","tool_use_id":%s,"content":"ok"}`, randomID()))
				default:
					blocks = append(blocks, fmt.Sprintf(`{"type":"text","text":"m%d_%d"%s}`, i, j, randomCC()))
				}
			}
			msgs = append(msgs, `{"role":"assistant","content":[`+strings.Join(blocks, ",")+`]}`)
		}
		return `"messages":[` + strings.Join(msgs, ",") + `]`
	}

	sections := []string{`"model":"claude-opus-4-6"`, `"max_tokens":1024`, buildTools(), buildSystem(), buildMessages()}
	rng.Shuffle(len(sections), func(i, j int) {
		sections[i], sections[j] = sections[j], sections[i]
	})
	return []byte(ws() + "{" + ws() + strings.Join(sections, ","+ws()) + ws() + "}" + ws())
}

func TestBedrockArrayRewritesMatchLegacyRandomized(t *testing.T) {
	rng := rand.New(rand.NewSource(20261218))
	models := []string{
		"us.anthropic.claude-opus-4-6-v1",
		"anthropic.claude-3-5-sonnet-20241022-v2:0",
	}
	for i := 0; i < 3000; i++ {
		body := randomBedrockBody(rng)
		before := append([]byte(nil), body...)

		wantTools := legacyRemoveCustomFieldFromTools(append([]byte(nil), body...))
		gotTools := removeCustomFieldFromTools(body)
		require.Equal(t, string(wantTools), string(gotTools), "case %d removeCustomFieldFromTools body=%s", i, body)
		require.Equal(t, string(before), string(body), "case %d input mutated", i)

		wantIDs := legacySanitizeBedrockToolUseIDs(append([]byte(nil), body...))
		gotIDs := sanitizeBedrockToolUseIDs(body)
		require.Equal(t, string(wantIDs), string(gotIDs), "case %d sanitizeBedrockToolUseIDs body=%s", i, body)
		require.Equal(t, string(before), string(body), "case %d input mutated", i)

		model := models[i%len(models)]
		wantCC := legacySanitizeBedrockCacheControl(append([]byte(nil), body...), model)
		gotCC := sanitizeBedrockCacheControl(body, model)
		require.Equal(t, string(wantCC), string(gotCC), "case %d sanitizeBedrockCacheControl body=%s", i, body)
		require.Equal(t, string(before), string(body), "case %d input mutated", i)
	}
}

func measureTotalAllocBytes(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	if after.TotalAlloc < before.TotalAlloc {
		return 0
	}
	return after.TotalAlloc - before.TotalAlloc
}

// Large payloads with many array items should scale linearly with body size.
func TestBedrockArrayRewritesLargePayloadAllocation(t *testing.T) {
	const itemCount = 4000
	padding := strings.Repeat("p", 1<<20) // 1 MiB padding

	t.Run("removeCustomFieldFromTools_empty_tools_zero_copy", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"tools":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{}`)
		}
		_, _ = b.WriteString(`],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		start := time.Now()
		allocated := measureTotalAllocBytes(func() {
			out = removeCustomFieldFromTools(body)
		})
		elapsed := time.Since(start)

		require.Equal(t, len(body), len(out))
		require.Less(t, allocated, uint64(64<<10), "no-op tools scan must not copy the 1 MiB body")
		require.Less(t, elapsed, 250*time.Millisecond)
	})

	t.Run("removeCustomFieldFromTools_all_tools_with_custom", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"tools":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = fmt.Fprintf(&b, `{"name":"t%d","custom":{"defer_loading":true}}`, i)
		}
		_, _ = b.WriteString(`],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		start := time.Now()
		allocated := measureTotalAllocBytes(func() {
			out = removeCustomFieldFromTools(body)
		})
		elapsed := time.Since(start)

		require.True(t, gjson.ValidBytes(out))
		require.False(t, gjson.GetBytes(out, "tools.0.custom").Exists())
		require.False(t, gjson.GetBytes(out, fmt.Sprintf("tools.%d.custom", itemCount-1)).Exists())
		// Legacy allocated > itemCount * len(body) (~4.8 GiB). Single-pass stays O(N) (< 16 MiB).
		require.Less(t, allocated, uint64(16*len(body)), "expected linear O(N) allocation, got %d bytes for %d-byte body", allocated, len(body))
		require.Less(t, elapsed, time.Second)
	})

	t.Run("sanitizeBedrockCacheControl_many_blocks", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"system":[`)
		for i := 0; i < itemCount/2; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{"type":"text","text":"s","cache_control":{"type":"ephemeral","scope":"global","ttl":"10m"}}`)
		}
		_, _ = b.WriteString(`],"messages":[{"role":"user","content":[`)
		for i := 0; i < itemCount/2; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{"type":"text","text":"m","cache_control":{"type":"ephemeral","scope":"global","ttl":"10m"}}`)
		}
		_, _ = b.WriteString(`]}],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		start := time.Now()
		allocated := measureTotalAllocBytes(func() {
			out = sanitizeBedrockCacheControl(body, "us.anthropic.claude-opus-4-6-v1")
		})
		elapsed := time.Since(start)

		require.True(t, gjson.ValidBytes(out))
		require.False(t, bytes.Contains(out, []byte(`"scope"`)))
		require.False(t, bytes.Contains(out, []byte(`"10m"`)))
		// Legacy did 2 * itemCount = 8000 whole-body copies (~12 GiB). Single-pass stays O(N).
		require.Less(t, allocated, uint64(16*len(body)), "expected linear O(N) allocation, got %d bytes for %d-byte body", allocated, len(body))
		require.Less(t, elapsed, time.Second)
	})

	t.Run("sanitizeBedrockToolUseIDs_many_dirty_ids", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"messages":[{"role":"assistant","content":[`)
		for i := 0; i < itemCount; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = fmt.Fprintf(&b, `{"type":"tool_use","id":"call.%d:dirty","name":"fn","input":{}}`, i)
		}
		_, _ = b.WriteString(`]}],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		start := time.Now()
		allocated := measureTotalAllocBytes(func() {
			out = sanitizeBedrockToolUseIDs(body)
		})
		elapsed := time.Since(start)

		require.True(t, gjson.ValidBytes(out))
		require.Equal(t, "call_0_dirty", gjson.GetBytes(out, "messages.0.content.0.id").String())
		require.Equal(t, fmt.Sprintf("call_%d_dirty", itemCount-1), gjson.GetBytes(out, fmt.Sprintf("messages.0.content.%d.id", itemCount-1)).String())
		// Legacy allocated > itemCount * len(body) (~4.8 GiB). Single-pass stays O(N).
		require.Less(t, allocated, uint64(16*len(body)), "expected linear O(N) allocation, got %d bytes for %d-byte body", allocated, len(body))
		require.Less(t, elapsed, time.Second)
	})

	t.Run("PrepareBedrockRequestBodyWithTokens_combined_large_payload", func(t *testing.T) {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"model":"claude-opus-4-6","stream":true,"max_tokens":1024,"tools":[`)
		for i := 0; i < 1500; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = fmt.Fprintf(&b, `{"name":"t%d","custom":{"defer_loading":true}}`, i)
		}
		_, _ = b.WriteString(`],"system":[`)
		for i := 0; i < 1500; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{"type":"text","text":"s","cache_control":{"type":"ephemeral","scope":"global","ttl":"10m"}}`)
		}
		_, _ = b.WriteString(`],"messages":[{"role":"assistant","content":[`)
		for i := 0; i < 1500; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = fmt.Fprintf(&b, `{"type":"tool_use","id":"id.%d@bad","name":"t0","input":{}}`, i)
		}
		_, _ = b.WriteString(`]}],"padding":"`)
		_, _ = b.WriteString(padding)
		_, _ = b.WriteString(`"}`)
		body := b.Bytes()

		var out []byte
		var err error
		start := time.Now()
		allocated := measureTotalAllocBytes(func() {
			out, err = PrepareBedrockRequestBodyWithTokens(body, "us.anthropic.claude-opus-4-6-v1", []string{"context-1m-2025-08-07"}, true)
		})
		elapsed := time.Since(start)

		require.NoError(t, err)
		require.True(t, gjson.ValidBytes(out))
		require.False(t, gjson.GetBytes(out, "tools.0.custom").Exists())
		require.False(t, gjson.GetBytes(out, "system.0.cache_control.scope").Exists())
		require.Equal(t, "id_1499_bad", gjson.GetBytes(out, "messages.0.content.1499.id").String())
		require.Less(t, allocated, uint64(24*len(body)), "expected linear O(N) total allocation across full Bedrock pipeline, got %d bytes for %d-byte body", allocated, len(body))
		require.Less(t, elapsed, time.Second)
	})
}

func BenchmarkBedrockArrayRewrites(b *testing.B) {
	const count = 500
	padding := strings.Repeat("x", 128<<10)

	var buf bytes.Buffer
	_, _ = buf.WriteString(`{"tools":[`)
	for i := 0; i < count; i++ {
		if i > 0 {
			_ = buf.WriteByte(',')
		}
		_, _ = fmt.Fprintf(&buf, `{"name":"t%d","custom":{"defer_loading":true}}`, i)
	}
	_, _ = buf.WriteString(`],"system":[`)
	for i := 0; i < count; i++ {
		if i > 0 {
			_ = buf.WriteByte(',')
		}
		_, _ = buf.WriteString(`{"type":"text","text":"s","cache_control":{"type":"ephemeral","scope":"global","ttl":"10m"}}`)
	}
	_, _ = buf.WriteString(`],"messages":[{"role":"assistant","content":[`)
	for i := 0; i < count; i++ {
		if i > 0 {
			_ = buf.WriteByte(',')
		}
		_, _ = fmt.Fprintf(&buf, `{"type":"tool_use","id":"id.%d:bad","name":"t0","input":{}}`, i)
	}
	_, _ = buf.WriteString(`]}],"padding":"`)
	_, _ = buf.WriteString(padding)
	_, _ = buf.WriteString(`"}`)
	body := buf.Bytes()
	model := "us.anthropic.claude-opus-4-6-v1"

	b.Run("removeCustomFieldFromTools/legacy", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = legacyRemoveCustomFieldFromTools(body)
		}
	})
	b.Run("removeCustomFieldFromTools/optimized", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = removeCustomFieldFromTools(body)
		}
	})
	b.Run("sanitizeBedrockCacheControl/legacy", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = legacySanitizeBedrockCacheControl(body, model)
		}
	})
	b.Run("sanitizeBedrockCacheControl/optimized", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = sanitizeBedrockCacheControl(body, model)
		}
	})
	b.Run("sanitizeBedrockToolUseIDs/legacy", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = legacySanitizeBedrockToolUseIDs(body)
		}
	})
	b.Run("sanitizeBedrockToolUseIDs/optimized", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = sanitizeBedrockToolUseIDs(body)
		}
	})
}
