package securityaudit

import (
	"bytes"
	"encoding/base64"
	"regexp"
	"strings"
)

const (
	// promptInlineImagePlaceholder replaces a stripped base64 image data URI so
	// the surrounding text (and the audit context) survives.
	promptInlineImagePlaceholder = "[image data omitted]"

	// promptInlineImageMinPayloadChars keeps short payloads in the scan. Only
	// large blobs threaten the shared audit deadline, and a short run of
	// base64-alphabet characters is cheap to scan as ordinary text.
	promptInlineImageMinPayloadChars = 256

	// promptInlineImageSignatureChars is decoded to verify the binary image
	// signature (16 bytes covers PNG, JPEG, GIF and RIFF/WEBP headers).
	promptInlineImageSignatureChars = 24
)

// inlineImageDataURIPattern finds base64 image data URI candidates embedded in
// plain text, including the JSON-escaped form where "/" is written as "\/".
// Only the header is case-insensitive; the payload is limited to the standard
// base64 alphabet so prose with spaces or punctuation is never swallowed.
var inlineImageDataURIPattern = regexp.MustCompile(
	`(?i:data:image(?:/|\\/)[a-z0-9][a-z0-9.+-]*(?:;[a-z0-9._+-]+=[a-z0-9._+-]*)*;base64,)[ \t\r\n]*(?:[A-Za-z0-9+/=]|\\/)+`,
)

const inlineImageBase64Marker = ";base64,"

// sanitizePromptAuditText prepares one extracted text segment for the prompt
// guard. Inline base64 payloads that decode to a real raster image signature
// are replaced by a placeholder (structured input_image parts are already
// skipped during extraction). Anything else, including text that merely looks
// like a data URI, is left in place so it is still audited. The text is never
// truncated: an over-long prompt keeps the existing fail-closed timeout path.
func sanitizePromptAuditText(value string) string {
	if value == "" {
		return value
	}
	return inlineImageDataURIPattern.ReplaceAllStringFunc(value, replaceInlineImageDataURI)
}

func replaceInlineImageDataURI(match string) string {
	index := strings.Index(strings.ToLower(match), inlineImageBase64Marker)
	if index < 0 {
		return match
	}
	payload := strings.TrimLeft(match[index+len(inlineImageBase64Marker):], " \t\r\n")
	payload = strings.ReplaceAll(payload, `\/`, "/")
	if len(payload) < promptInlineImageMinPayloadChars || !base64PayloadHasImageSignature(payload) {
		return match
	}
	return promptInlineImagePlaceholder
}

// base64PayloadHasImageSignature decodes the start of the payload and checks
// for a binary raster image signature. Text-based formats such as SVG are
// deliberately excluded: their decoded content is readable markup and must stay
// in the audit scan.
func base64PayloadHasImageSignature(payload string) bool {
	if len(payload) < promptInlineImageSignatureChars {
		return false
	}
	header, err := base64.StdEncoding.DecodeString(payload[:promptInlineImageSignatureChars])
	if err != nil {
		return false
	}
	switch {
	case bytes.HasPrefix(header, []byte("\x89PNG\r\n\x1a\n")):
		return true
	case bytes.HasPrefix(header, []byte{0xff, 0xd8, 0xff}):
		return true
	case bytes.HasPrefix(header, []byte("GIF87a")), bytes.HasPrefix(header, []byte("GIF89a")):
		return true
	case len(header) >= 12 && bytes.Equal(header[:4], []byte("RIFF")) && bytes.Equal(header[8:12], []byte("WEBP")):
		return true
	default:
		return false
	}
}
