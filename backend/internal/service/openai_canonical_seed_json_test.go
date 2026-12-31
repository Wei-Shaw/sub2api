package service

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWriteCanonicalSeedJSONMatchesNormalizeCompatSeedJSON(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		raw    string
		wantOK bool
	}{
		{"empty", "", true},
		{"plain_string", `"hello world"`, true},
		{"html_and_unicode_string", `"a<b&c>\u003c\u2028\u2029中文\n\t\"\\"`, true},
		{"numbers", `[0, -0, 1.0, 1e2, -3.5e-2, 42]`, true},
		{"literals", `[true, false, null]`, true},
		{"sorted_object", `{"z": 1, "a": {"d": true, "b": "val"}, "m": [3, 2, 1]}`, true},
		{"escaped_keys", `{"\u0062": 1, "a<b": 2, "a": 3}`, true},
		{"image_content_array", `[{"type":"input_text","text":"describe"},{"type":"input_image","image_url":"data:image/jpeg;base64,AAAA+/=="}]`, true},
		{"duplicate_keys_fallback", `{"a": 1, "a": 2}`, false},
		{"duplicate_key_bad_first_fallback", `{"a": 1.2.3, "a": 2}`, false},
		{"trailing_comma_fallback", `{"a": 1,}`, false},
		{"invalid_number_fallback", `[01]`, false},
		{"overflow_number_fallback", `[1e999]`, false},
		{"truncated_fallback", `{"a": "abc`, false},
		{"trailing_garbage_fallback", `{"a":1} extra`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			ok := writeCanonicalSeedJSON(&buf, tc.raw)
			require.Equal(t, tc.wantOK, ok)
			if ok {
				want := normalizeCompatSeedJSON(json.RawMessage(tc.raw))
				require.Equal(t, want, buf.String())
			}
		})
	}
}

func TestDeriveOpenAIBodySessionHashesMatchesReference(t *testing.T) {
	t.Parallel()

	bodies := [][]byte{
		[]byte(`{}`),
		[]byte(`{"model":"gpt-6.2-astra"}`),
		[]byte(`{"model":"gpt-6.2-astra   "}`),
		[]byte(`{"model":"gpt-6.2-astra","prompt_cache_key":"pk-123"}`),
		[]byte(`{"type":"response.create","response":{"model":"gpt-6.2-astra","prompt_cache_key":"ws-pk-9"}}`),
		[]byte("\xef\xbb\xbf{\"prompt_cache_key\":\"pk-bom\",\"model\":\"gpt-5\"}"),
		[]byte("\xef\xbb\xbf{\"type\":\"response.create\",\"response\":{\"prompt_cache_key\":\"ws-bom\"}}"),
		[]byte(`prefix{"prompt_cache_key":"pk-pref","model":"gpt-5"}`),
		[]byte(`prefix{"type":"response.create","response":{"prompt_cache_key":"ws-pref"}}`),
		[]byte(`{"model":"grok-4","previous_response_id":"resp_abc123","input":"hi"}`),
		[]byte(`{"model":"grok-4","previous_response_id":"msg_not_resp","input":"hi"}`),
		[]byte(`{"model":"gpt-6.2-astra","instructions":"sys prompt   ","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi <tag> & 中文"},{"type":"input_image","image_url":"data:image/jpeg;base64,ABCD1234+/=="}]}]}`),
		[]byte(`{"model":"gpt-6.2-astra","tools":[{"type":"function","name":"f","parameters":{"b":1.0,"a":true}}],"input":[{"type":"input_text","text":"trailing space   "}]}`),
		[]byte(`{"model":"gpt-6.2-astra","input":[{"role":"user","content":{"a":1,"a":2}}]}`),
		[]byte(`{"model":"gpt-6.2-astra","input":[{"role":"user","content":{"broken":1,}}]}`),
		[]byte(`prefix{"model":"gpt-6.2-astra","messages":[{"role":"user","content":"hello"}]}suffix`),
	}

	for _, isGrok := range []bool{false, true} {
		for i, body := range bodies {
			gotCur, gotLegacy := deriveOpenAIBodySessionHashes(body, isGrok)

			// 按参考路径计算对照值
			var explicitID string
			if len(body) > 0 {
				explicitID = strings.TrimSpace(openAIRequestPayloadView(body).Get("prompt_cache_key").String())
			}
			if explicitID == "" && isGrok && len(body) > 0 {
				explicitID = grokPreviousResponseSessionSeed(body)
			}
			seed := explicitID
			if seed == "" && len(body) > 0 {
				seed = deriveOpenAIContentSessionSeed(body)
			}
			if seed != "" && isGrok {
				seed = grokStickyAffinitySeed(seed, body)
			}
			wantCur, wantLegacy := deriveOpenAISessionHashes(seed)

			require.Equalf(t, wantCur, gotCur, "case %d isGrok=%v currentHash mismatch", i, isGrok)
			require.Equalf(t, wantLegacy, gotLegacy, "case %d isGrok=%v legacyHash mismatch", i, isGrok)
		}
	}
}

func TestWriteCanonicalSeedJSONDeepObjectExceedsScanBudget(t *testing.T) {
	t.Parallel()

	// 深层嵌套对象包裹大字符串应及时触发重扫预算上限，避免平方级扫描放大。
	const depth = 128
	var b strings.Builder
	for i := 0; i < depth; i++ {
		_, _ = b.WriteString(`{"a":`)
	}
	_ = b.WriteByte('"')
	_, _ = b.WriteString(strings.Repeat("A", 128<<10))
	_ = b.WriteByte('"')
	for i := 0; i < depth; i++ {
		_ = b.WriteByte('}')
	}

	var out bytes.Buffer
	require.False(t, writeCanonicalSeedJSON(&out, b.String()))

	// 深层嵌套对象包裹大段空白同样触发预算上限。
	var ws strings.Builder
	for i := 0; i < depth; i++ {
		_, _ = ws.WriteString(`{"a":`)
	}
	_ = ws.WriteByte('1')
	_, _ = ws.WriteString(strings.Repeat(" ", 128<<10))
	for i := 0; i < depth; i++ {
		_ = ws.WriteByte('}')
	}
	out.Reset()
	require.False(t, writeCanonicalSeedJSON(&out, ws.String()))
}

func TestDeriveOpenAIBodySessionHashesLargeImageZeroCopy(t *testing.T) {
	img := strings.Repeat("ABCD1234+/ab", (4<<20)/12)
	body := []byte(`{"model":"gpt-6.2-astra","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"analyze"},{"type":"input_image","image_url":"data:image/jpeg;base64,` + img + `"}]}]}`)

	gotCur, gotLegacy := deriveOpenAIBodySessionHashes(body, false)
	wantCur, wantLegacy := deriveOpenAISessionHashes(deriveOpenAIContentSessionSeed(body))
	require.Equal(t, wantCur, gotCur)
	require.Equal(t, wantLegacy, gotLegacy)
	require.NotEmpty(t, gotCur)

	res := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			c, l := deriveOpenAIBodySessionHashes(body, false)
			if c == "" || l == "" {
				b.Fatal("empty hash")
			}
		}
	})
	require.Less(t, res.AllocedBytesPerOp(), int64(16<<10), "流式内容会话哈希在大图输入上应远低于请求体大小")
}
