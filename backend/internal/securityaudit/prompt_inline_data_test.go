package securityaudit

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// syntheticInlineImageDataURI builds a deterministic noise image so the
// resulting data URI is large enough to reproduce the issue (#7435): a single
// history message whose base64 image payload would previously be split into
// hundreds of scanner chunks.
func syntheticInlineImageDataURI(t *testing.T, size int) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	state := uint32(0x9e3779b9)
	for index := range img.Pix {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		img.Pix[index] = uint8(state)
	}
	var encoded bytes.Buffer
	require.NoError(t, png.Encode(&encoded, img))
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(encoded.Bytes())
}

func TestSanitizePromptAuditTextStripsInlineImageDataURIs(t *testing.T) {
	payload := strings.Repeat("iVBORw0KGgo", 64) + "/+8="
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{
			name:  "plain data URI inside serialized JSON",
			value: `{"image":"data:image/png;base64,` + payload + `"}`,
			want:  `{"image":"[image data omitted]"}`,
		},
		{
			name:  "JSON escaped slash",
			value: `{"image":"data:image\/png;base64,` + payload + `"}`,
			want:  `{"image":"[image data omitted]"}`,
		},
		{
			name:  "uppercase header and parameters",
			value: "prompt DATA:IMAGE/PNG;CHARSET=UTF-8;BASE64," + payload + " done",
			want:  "prompt [image data omitted] done",
		},
		{
			name:  "svg image type",
			value: "draw data:image/svg+xml;base64," + payload + " please",
			want:  "draw [image data omitted] please",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, sanitizePromptAuditText(tt.value))
		})
	}
}

func TestSanitizePromptAuditTextTruncatesAtRuneBoundary(t *testing.T) {
	require.Equal(t, "中文😀e\u0301"+promptTextTruncatedMarker, truncatePromptAuditText("中文😀e\u0301abc", 5))
	require.Equal(t, "short", truncatePromptAuditText("short", DefaultPromptTextMaxRunes))
	require.Equal(t, "", truncatePromptAuditText("value", 0))

	long := "安全审计" + strings.Repeat("a", DefaultPromptTextMaxRunes)
	got := sanitizePromptAuditText(long)
	require.True(t, utf8.ValidString(got))
	require.True(t, strings.HasSuffix(got, promptTextTruncatedMarker))
	require.Equal(t, DefaultPromptTextMaxRunes+utf8.RuneCountInString(promptTextTruncatedMarker), utf8.RuneCountInString(got))

	oversizedURI := "data:image/png;base64," + strings.Repeat("QUJDRA", DefaultPromptTextMaxRunes)
	require.Equal(t, promptInlineImagePlaceholder, sanitizePromptAuditText(oversizedURI))
}

func TestExtractPromptSnapshotOmitsSerializedInlineImageHistory(t *testing.T) {
	dataURI := syntheticInlineImageDataURI(t, 384)
	require.Greater(t, len(dataURI), 500000)

	history := `{"messages":[{"role":"user","content":[{"type":"input_image","image_url":"` + dataURI + `"}]}]}`
	text := "Previous turn history: " + history + " Please continue."
	body := []byte(`{"input":[{"role":"user","content":[{"type":"input_text","text":` + string(mustJSON(t, text)) + `}]}]}`)

	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "openai_responses", Body: body})
	require.NoError(t, err)

	// The base64 payload must not reach the guard, while the message text and
	// its surrounding context are preserved.
	payloadPrefix := dataURI[:256]
	require.NotContains(t, snapshot.ScanText, payloadPrefix)
	require.NotContains(t, snapshot.ScanText, "data:image/png;base64,")
	require.Contains(t, snapshot.ScanText, promptInlineImagePlaceholder)
	require.Contains(t, snapshot.ScanText, "Previous turn history:")
	require.Contains(t, snapshot.ScanText, "Please continue.")
	require.Less(t, snapshot.PromptLength, DefaultPromptTextMaxRunes)
	require.NotContains(t, snapshot.FullPrompt, payloadPrefix)

	chunks := SplitRunes(snapshot.ScanText, DefaultInputLimit)
	require.Len(t, chunks, 1)

	// A single guard call now fits the shared audit budget instead of dozens
	// of chunks racing the same deadline.
	scanner := &scriptedScanner{}
	evaluator := newGuardEvaluator(scanner, nil, NewAtomicMetrics(), 4, 2)
	decision, err := evaluator.Evaluate(context.Background(), guardConfig(
		ActiveEndpoint{ID: "inline", Enabled: true, TimeoutMS: 100, InputLimit: DefaultInputLimit},
	), snapshot)
	require.NoError(t, err)
	require.Equal(t, DecisionAllow, decision.Kind)
	require.Equal(t, []string{"inline"}, scanner.calls)
}

func TestExtractPromptSnapshotKeepsMessageForInlineImageOnlyText(t *testing.T) {
	text := "data:image/png;base64," + strings.Repeat("QUJDRA", 2000)
	body := []byte(`{"messages":[{"role":"user","content":` + string(mustJSON(t, text)) + `}]}`)

	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "openai_chat_completions", Body: body})
	require.NoError(t, err)
	require.Equal(t, 1, snapshot.MessageCount)
	require.Equal(t, promptInlineImagePlaceholder, snapshot.ScanText)
	require.Equal(t, utf8.RuneCountInString(promptInlineImagePlaceholder), snapshot.PromptLength)
}

// TestExtractPromptSnapshotStillSkipsStructuredInputImage is a regression guard:
// structured image parts were already excluded from extraction and must stay
// excluded (no placeholder, no payload) now that inline text is sanitized.
func TestExtractPromptSnapshotStillSkipsStructuredInputImage(t *testing.T) {
	body := []byte(`{"input":[{"role":"user","content":[
		{"type":"input_text","text":"describe this image"},
		{"type":"input_image","image_url":"data:image/png;base64,STRUCTURED_IMAGE_CANARY"}
	]}]}`)

	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "openai_responses", Body: body})
	require.NoError(t, err)
	require.Equal(t, "describe this image", snapshot.ScanText)
	require.NotContains(t, snapshot.ScanText, promptInlineImagePlaceholder)
	require.NotContains(t, snapshot.ScanText, "STRUCTURED_IMAGE_CANARY")
}

// TestExtractPromptSnapshotKeepsNormalLongTextChunking makes sure the new cap
// and data-URI stripping do not change ordinary long prose: it is still audited
// and still split into multiple chunks when it exceeds the endpoint limit.
func TestExtractPromptSnapshotKeepsNormalLongTextChunking(t *testing.T) {
	text := strings.Repeat("ordinary long text ", 700)
	body := []byte(`{"messages":[{"role":"user","content":` + string(mustJSON(t, text)) + `}]}`)

	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "openai_chat_completions", Body: body})
	require.NoError(t, err)
	require.Equal(t, strings.TrimSpace(text), snapshot.ScanText)
	require.NotContains(t, snapshot.ScanText, promptTextTruncatedMarker)
	require.GreaterOrEqual(t, len(SplitRunes(snapshot.ScanText, DefaultInputLimit)), 3)
}
