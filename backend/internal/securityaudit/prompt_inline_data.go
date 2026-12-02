package securityaudit

import "regexp"

const (
	// DefaultPromptTextMaxRunes bounds a single extracted text segment before
	// it is joined into the prompt guard payload. One serialized history
	// message can otherwise expand into hundreds of scanner chunks and consume
	// the shared audit deadline.
	DefaultPromptTextMaxRunes = 65536

	// promptInlineImagePlaceholder replaces a stripped base64 image data URI so
	// the surrounding text (and the audit context) survives.
	promptInlineImagePlaceholder = "[image data omitted]"
	promptTextTruncatedMarker    = "\n[truncated]"
)

// inlineImageDataURIPattern matches base64 image data URIs embedded in plain
// text, including the JSON-escaped form where "/" is written as "\/". The
// payload is optional so a malformed header cannot leave the following base64
// blob behind.
var inlineImageDataURIPattern = regexp.MustCompile(
	`(?i)data:image(?:/|\\/)[a-z0-9][a-z0-9.+-]*(?:;[a-z0-9._+-]+=[a-z0-9._+-]*)*;base64,[ \t\r\n]*(?:[a-z0-9+/=_-]|\\/)*`,
)

// sanitizePromptAuditText prepares one extracted text segment for the prompt
// guard. Inline base64 image payloads are replaced by a placeholder (structured
// input_image parts are already skipped during extraction), then the text is
// capped so a single client-controlled field cannot balloon into unbounded
// scanner chunks. The message itself is never dropped.
func sanitizePromptAuditText(value string) string {
	if value == "" {
		return value
	}
	if inlineImageDataURIPattern.MatchString(value) {
		value = inlineImageDataURIPattern.ReplaceAllString(value, promptInlineImagePlaceholder)
	}
	return truncatePromptAuditText(value, DefaultPromptTextMaxRunes)
}

// truncatePromptAuditText keeps at most limit runes and appends a marker. The
// cut always happens on a rune boundary so the result stays valid UTF-8.
func truncatePromptAuditText(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	count := 0
	for index := range value {
		if count == limit {
			return value[:index] + promptTextTruncatedMarker
		}
		count++
	}
	return value
}
