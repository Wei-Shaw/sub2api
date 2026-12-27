//go:build unit

package service

import (
	"encoding/json"
	"strings"
	"testing"
)

var (
	benchmarkOpenAIWSLargeRawFieldSink json.RawMessage
	benchmarkOpenAIWSLargePrefixSink   bool
	benchmarkOpenAIWSLargeGrokSink     []byte
)

func BenchmarkOpenAIWSLargeRequestBridgeRawField(b *testing.B) {
	body := []byte(`{"input":"` + strings.Repeat("x", 16<<20) + `","tools":[{"type":"function"}]}`)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		benchmarkOpenAIWSLargeRawFieldSink, _ = openAIWSHTTPBridgeRawField(body, "tools")
	}
}

func BenchmarkOpenAIWSLargeRequestRawItemsPrefixReject(b *testing.B) {
	prefix := []json.RawMessage{json.RawMessage(`"hello"`)}
	items := []json.RawMessage{json.RawMessage(`{"content":"` + strings.Repeat("x", 16<<20) + `"}`)}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		benchmarkOpenAIWSLargePrefixSink = openAIWSRawItemsHasPrefix(items, prefix)
	}
}

func BenchmarkOpenAIWSLargeRequestGrokNullSanitize(b *testing.B) {
	body := []byte(`{"input":[{"role":"user","content":"` + strings.Repeat("x", 16<<20) + `"}]}`)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		var err error
		benchmarkOpenAIWSLargeGrokSink, err = sanitizeGrokReasoningNullContent(body)
		if err != nil {
			b.Fatal(err)
		}
	}
}
