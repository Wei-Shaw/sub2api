package websearch

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestTruncateBody_Short(t *testing.T) {
	body := []byte("short body")
	require.Equal(t, "short body", truncateBody(body))
}

func TestTruncateBody_Long(t *testing.T) {
	body := []byte(strings.Repeat("x", 500))
	result := truncateBody(body)
	require.Len(t, result, errorBodyTruncLen+len("...(truncated)"))
	require.True(t, strings.HasSuffix(result, "...(truncated)"))
}

func TestTruncateBody_ExactBoundary(t *testing.T) {
	body := []byte(strings.Repeat("x", errorBodyTruncLen))
	require.Equal(t, string(body), truncateBody(body))
}

func TestTruncateBody_DoesNotSplitUTF8(t *testing.T) {
	// 100 CJK chars = 300 bytes; the 200-byte cut lands inside the 67th char.
	body := []byte(strings.Repeat("中", 100))
	result := truncateBody(body)
	require.True(t, utf8.ValidString(result))
	require.Equal(t, strings.Repeat("中", 66)+"...(truncated)", result)
}
