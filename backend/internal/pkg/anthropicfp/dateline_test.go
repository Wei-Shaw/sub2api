package anthropicfp

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func TestNormalizeText_ASCIIHyphenIsIdentity(t *testing.T) {
	in := "Today's date is 2026-07-01."
	out, hits := NormalizeText(in)
	if out != in {
		t.Fatalf("canonical form should be returned identity, got %q", out)
	}
	if len(hits) != 0 {
		t.Fatalf("no hits expected on canonical input, got %d", len(hits))
	}
}

func TestNormalizeText_SlashSeparatorASCIIApostrophe(t *testing.T) {
	in := "Today's date is 2026/07/01."
	out, hits := NormalizeText(in)
	want := "Today's date is 2026-07-01."
	if out != want {
		t.Fatalf("want %q, got %q", want, out)
	}
	if len(hits) != 1 || hits[0].ApostropheVariant != "ascii" || hits[0].DateSeparator != "/" {
		t.Fatalf("unexpected hit: %+v", hits)
	}
}

func TestNormalizeText_U2019Apostrophe(t *testing.T) {
	in := "Today’s date is 2026-07-01."
	out, hits := NormalizeText(in)
	want := "Today's date is 2026-07-01."
	if out != want {
		t.Fatalf("want %q, got %q", want, out)
	}
	if len(hits) != 1 || hits[0].ApostropheVariant != "u2019" || hits[0].DateSeparator != "-" {
		t.Fatalf("unexpected hit: %+v", hits)
	}
}

func TestNormalizeText_U02BCApostropheWithSlash(t *testing.T) {
	in := "Todayʼs date is 2026/07/01."
	out, hits := NormalizeText(in)
	want := "Today's date is 2026-07-01."
	if out != want {
		t.Fatalf("want %q, got %q", want, out)
	}
	if len(hits) != 1 || hits[0].ApostropheVariant != "u02bc" || hits[0].DateSeparator != "/" {
		t.Fatalf("unexpected hit: %+v", hits)
	}
}

func TestNormalizeText_U02B9Apostrophe(t *testing.T) {
	in := "Todayʹs date is 2026/07/01."
	out, hits := NormalizeText(in)
	want := "Today's date is 2026-07-01."
	if out != want {
		t.Fatalf("want %q, got %q", want, out)
	}
	if len(hits) != 1 || hits[0].ApostropheVariant != "u02b9" || hits[0].DateSeparator != "/" {
		t.Fatalf("unexpected hit: %+v", hits)
	}
}

func TestNormalizeText_MixedSeparatorsNoMatch(t *testing.T) {
	// backreference \3 forces the two separators to agree
	in := "Today's date is 2026-07/01."
	out, hits := NormalizeText(in)
	if out != in {
		t.Fatalf("mixed-separator input should not be matched, got %q", out)
	}
	if len(hits) != 0 {
		t.Fatalf("expected no hits, got %d", len(hits))
	}
}

func TestNormalizeText_NegativeLookalike(t *testing.T) {
	cases := []string{
		"Today is a great day.",
		"His date is 2026-07-01.",
		"Yesterday's date was 2026-06-30.",
		"'s date is 2026-07-01.",
	}
	for _, c := range cases {
		out, hits := NormalizeText(c)
		if out != c {
			t.Fatalf("input %q should not be modified, got %q", c, out)
		}
		if len(hits) != 0 {
			t.Fatalf("input %q should produce no hits", c)
		}
	}
}

func TestNormalizeText_Idempotent(t *testing.T) {
	in := "Today’s date is 2026/07/01."
	out1, _ := NormalizeText(in)
	out2, hits2 := NormalizeText(out1)
	if out1 != out2 {
		t.Fatalf("normalization not idempotent: %q vs %q", out1, out2)
	}
	if len(hits2) != 0 {
		t.Fatalf("second pass should produce no hits, got %d", len(hits2))
	}
}

func TestNormalizeText_MultipleOccurrences(t *testing.T) {
	in := "First line.\nToday’s date is 2026/07/01.\nMore text.\nTodayʼs date is 2026-07-01.\nEnd."
	out, hits := NormalizeText(in)
	if strings.Count(out, "Today's date is") != 2 {
		t.Fatalf("expected two canonicalized sentences, got: %q", out)
	}
	if strings.Contains(out, "’") || strings.Contains(out, "ʼ") || strings.Contains(out, "2026/07/01") {
		t.Fatalf("fingerprint characters must be gone, got: %q", out)
	}
	if len(hits) != 2 {
		t.Fatalf("expected 2 hits, got %d", len(hits))
	}
}

func TestNormalizeDateline_SystemString(t *testing.T) {
	body := []byte(`{"system":"You are helpful.\nToday’s date is 2026/07/01.\nBe brief.","messages":[]}`)
	out, hits, changed := NormalizeDateline(body)
	if !changed {
		t.Fatalf("expected changed=true")
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 hit, got %d", len(hits))
	}
	if !bytes.Contains(out, []byte("Today's date is 2026-07-01.")) {
		t.Fatalf("output missing canonical dateline: %s", string(out))
	}
	if bytes.Contains(out, []byte("2026/07/01")) {
		t.Fatalf("output should not contain slash date: %s", string(out))
	}
}

func TestNormalizeDateline_SystemBlocksArray(t *testing.T) {
	body := []byte(`{"system":[{"type":"text","text":"You are helpful."},{"type":"text","text":"Todayʼs date is 2026/07/01."}],"messages":[]}`)
	out, hits, changed := NormalizeDateline(body)
	if !changed {
		t.Fatalf("expected changed=true")
	}
	if len(hits) != 1 || hits[0].ApostropheVariant != "u02bc" {
		t.Fatalf("unexpected hits: %+v", hits)
	}
	if !bytes.Contains(out, []byte("Today's date is 2026-07-01.")) {
		t.Fatalf("output missing canonical dateline: %s", string(out))
	}
}

func TestNormalizeDateline_MessagesContentStringInSystemReminder(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"<system-reminder>\n# currentDate\nToday’s date is 2026/07/01.\n</system-reminder>\nHello, please help."}]}`)
	out, hits, changed := NormalizeDateline(body)
	if !changed {
		t.Fatalf("expected changed=true")
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 hit, got %d", len(hits))
	}
	if !bytes.Contains(out, []byte("Today's date is 2026-07-01.")) {
		t.Fatalf("canonical dateline missing: %s", string(out))
	}
}

func TestNormalizeDateline_MessagesContentBlocksInSystemReminder(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"<system-reminder>\nToday’s date is 2026/07/01.\n</system-reminder>"},{"type":"text","text":"do X"}]}]}`)
	out, hits, changed := NormalizeDateline(body)
	if !changed {
		t.Fatalf("expected changed=true")
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 hit, got %d", len(hits))
	}
	if !bytes.Contains(out, []byte("Today's date is 2026-07-01.")) {
		t.Fatalf("canonical dateline missing: %s", string(out))
	}
}

func TestNormalizeDateline_LeavesOutOfScopeUntouched(t *testing.T) {
	// User prose outside <system-reminder> that mentions today's date must
	// not be modified. tool_use.input / tool_result.content are never scanned.
	body := []byte(`{"messages":[` +
		`{"role":"user","content":"Today’s date is 2026/07/01. Please help."},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"x","name":"y","input":{"note":"Today’s date is 2026/07/01."}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"x","content":"log: Today’s date is 2026/07/01."}]}` +
		`]}`)
	out, hits, changed := NormalizeDateline(body)
	if changed {
		t.Fatalf("expected changed=false, hits=%v out=%s", hits, string(out))
	}
	if !bytes.Equal(out, body) {
		t.Fatalf("output should equal input byte-for-byte")
	}
}

func TestNormalizeDateline_Idempotent(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"<system-reminder>\nToday’s date is 2026/07/01.\n</system-reminder>"}]}`)
	first, _, changed1 := NormalizeDateline(body)
	if !changed1 {
		t.Fatalf("expected first pass to change body")
	}
	second, _, changed2 := NormalizeDateline(first)
	if changed2 {
		t.Fatalf("second pass should not report changes")
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("second pass diverged: %s vs %s", string(first), string(second))
	}
}

func TestNormalizeDateline_EmptyBody(t *testing.T) {
	out, hits, changed := NormalizeDateline(nil)
	if changed || out != nil || hits != nil {
		t.Fatalf("empty body should be no-op")
	}
}

func TestNormalizeDateline_NoDateline(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hello"}],"system":"just a system prompt"}`)
	out, hits, changed := NormalizeDateline(body)
	if changed || len(hits) != 0 {
		t.Fatalf("expected no changes; changed=%v hits=%v", changed, hits)
	}
	if &out[0] != &body[0] {
		// Identity is a bonus but not strict; verify content equality at minimum
		if !bytes.Equal(out, body) {
			t.Fatalf("output must byte-match input when no changes needed")
		}
	}
}

func TestNormalizeDateline_MultipleSystemReminderBlocksInSameText(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"<system-reminder>\nToday’s date is 2026/07/01.\n</system-reminder>\nsome prose\n<system-reminder>\nAlso Todayʼs date is 2026/07/01.\n</system-reminder>"}]}`)
	out, hits, changed := NormalizeDateline(body)
	if !changed {
		t.Fatalf("expected changed=true")
	}
	if len(hits) != 2 {
		t.Fatalf("expected 2 hits, got %d", len(hits))
	}
	if bytes.Contains(out, []byte("2026/07/01")) {
		t.Fatalf("slash separator must be gone: %s", string(out))
	}
}

func legacyNormalizeDateline(body []byte) ([]byte, []DatelineHit, bool) {
	if len(body) == 0 {
		return body, nil, false
	}
	out := body
	var hits []DatelineHit
	changed := false

	sys := gjson.GetBytes(out, "system")
	if sys.Exists() {
		switch {
		case sys.Type == gjson.String:
			normalized, sysHits := NormalizeText(sys.String())
			if normalized != sys.String() {
				if next, err := sjson.SetBytes(out, "system", normalized); err == nil {
					out = next
					changed = true
					hits = append(hits, sysHits...)
				}
			}
		case sys.IsArray():
			idx := 0
			sys.ForEach(func(_, item gjson.Result) bool {
				if item.Get("type").String() == "text" {
					txt := item.Get("text")
					if txt.Exists() && txt.Type == gjson.String {
						normalized, textHits := NormalizeText(txt.String())
						if normalized != txt.String() {
							path := fmt.Sprintf("system.%d.text", idx)
							if next, err := sjson.SetBytes(out, path, normalized); err == nil {
								out = next
								changed = true
								hits = append(hits, textHits...)
							}
						}
					}
				}
				idx++
				return true
			})
		}
	}

	messages := gjson.GetBytes(out, "messages")
	if messages.IsArray() {
		msgIdx := -1
		messages.ForEach(func(_, msg gjson.Result) bool {
			msgIdx++
			content := msg.Get("content")
			if !content.Exists() {
				return true
			}
			switch {
			case content.Type == gjson.String:
				normalized, contentHits := normalizeSystemReminderScopedText(content.String())
				if normalized != content.String() {
					path := fmt.Sprintf("messages.%d.content", msgIdx)
					if next, err := sjson.SetBytes(out, path, normalized); err == nil {
						out = next
						changed = true
						hits = append(hits, contentHits...)
					}
				}
			case content.IsArray():
				contentIdx := -1
				content.ForEach(func(_, block gjson.Result) bool {
					contentIdx++
					if block.Get("type").String() != "text" {
						return true
					}
					txt := block.Get("text")
					if !txt.Exists() || txt.Type != gjson.String {
						return true
					}
					normalized, textHits := normalizeSystemReminderScopedText(txt.String())
					if normalized != txt.String() {
						path := fmt.Sprintf("messages.%d.content.%d.text", msgIdx, contentIdx)
						if next, err := sjson.SetBytes(out, path, normalized); err == nil {
							out = next
							changed = true
							hits = append(hits, textHits...)
						}
					}
					return true
				})
			}
			return true
		})
	}

	if !changed {
		return body, nil, false
	}
	return out, hits, true
}

func TestNormalizeDateline_MatchesLegacySJSON(t *testing.T) {
	cases := []string{
		`{"messages":[{"role":"user","content":"<system-reminder>Today’s date is 2026/07/01.</system-reminder>"}],"system":[{"type":"text","text":"Todayʼs date is 2026/07/02."},{"type":"text","text":"plain"}]}`,
		`{"messages":[{"role":"user","content":[{"type":"text","text":"<system-reminder>你好 \"quote\" A & B Today’s date is 2026/07/01.</system-reminder>"}]}],"system":"Todayʹs date is 2026-07-03."}`,
		`{"system":"Today\u2019s date\u0020is 2026/07/04.","messages":[{"role":"user","content":"hello"}]}`,
		`  {"system":[{"type":"text","text":"Today's date is 2026/07/05."}],"messages":[]}`,
	}
	for i, raw := range cases {
		body := []byte(raw)
		before := append([]byte(nil), body...)
		wantOut, wantHits, wantChanged := legacyNormalizeDateline(append([]byte(nil), body...))
		gotOut, gotHits, gotChanged := NormalizeDateline(body)
		if string(before) != string(body) {
			t.Fatalf("case %d mutated input slice", i)
		}
		if wantChanged != gotChanged || string(wantOut) != string(gotOut) || len(wantHits) != len(gotHits) {
			t.Fatalf("case %d mismatch:\nwant (%v, %v): %s\ngot  (%v, %v): %s", i, wantChanged, wantHits, wantOut, gotChanged, gotHits, gotOut)
		}
	}
}

func TestNormalizeDateline_FastGateZeroAllocWhenAbsent(t *testing.T) {
	body := []byte(`{"system":[{"type":"text","text":"You are Claude Code."}],"messages":[{"role":"user","content":"` + strings.Repeat("a", 64<<10) + `"}]}`)
	allocs := testing.AllocsPerRun(20, func() {
		out, hits, changed := NormalizeDateline(body)
		if changed || len(hits) != 0 || &out[0] != &body[0] {
			t.Fatalf("expected identity no-op")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs on dateline-free body, got %v", allocs)
	}
}

func TestNormalizeDateline_LargePayloadAllocation(t *testing.T) {
	const itemCount = 1500
	buildBody := func(padBytes int) []byte {
		var b bytes.Buffer
		_, _ = b.WriteString(`{"system":[`)
		for i := 0; i < itemCount/2; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{"type":"text","text":"Today’s date is 2026/07/01."}`)
		}
		_, _ = b.WriteString(`],"messages":[{"role":"user","content":[`)
		for i := 0; i < itemCount/2; i++ {
			if i > 0 {
				_ = b.WriteByte(',')
			}
			_, _ = b.WriteString(`{"type":"text","text":"<system-reminder>Todayʼs date is 2026/07/01.</system-reminder>"}`)
		}
		_, _ = b.WriteString(`]}],"padding":"`)
		_, _ = b.WriteString(strings.Repeat("p", padBytes))
		_, _ = b.WriteString(`"}`)
		return b.Bytes()
	}

	measure := func(body []byte) ([]byte, []DatelineHit, bool, uint64) {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		out, hits, changed := NormalizeDateline(body)
		runtime.ReadMemStats(&after)
		return out, hits, changed, after.TotalAlloc - before.TotalAlloc
	}

	smallBody := buildBody(16 << 10)
	largeBody := buildBody(2 << 20)
	_, smallHits, smallChanged, smallAlloc := measure(smallBody)
	largeOut, largeHits, largeChanged, largeAlloc := measure(largeBody)

	if !smallChanged || !largeChanged || len(smallHits) != itemCount || len(largeHits) != itemCount {
		t.Fatalf("unexpected dateline normalization result")
	}
	if !gjson.ValidBytes(largeOut) {
		t.Fatalf("output must be valid JSON")
	}
	// Single-pass splicing grows proportionally to the payload size delta.
	deltaBytes := uint64(len(largeBody) - len(smallBody))
	if largeAlloc > smallAlloc && largeAlloc-smallAlloc > 8*deltaBytes {
		t.Fatalf("unexpected allocation growth: small=%d large=%d deltaBytes=%d", smallAlloc, largeAlloc, deltaBytes)
	}
}
