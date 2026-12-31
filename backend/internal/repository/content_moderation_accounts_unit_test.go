//go:build unit

package repository

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestTruncateModerationAccountSearch_KeepsValidUTF8(t *testing.T) {
	// 99 个 ASCII + 多字节汉字：按字节截到 100 会切出半个字符，PG 报 invalid byte sequence。
	raw := strings.Repeat("a", 99) + "账户名称"
	got := truncateModerationAccountSearch(raw)
	require.True(t, utf8.ValidString(got))
	require.Equal(t, strings.Repeat("a", 99)+"账", got)

	require.Equal(t, "ab", truncateModerationAccountSearch("  a\xffb  "))
	require.Equal(t, "账户", truncateModerationAccountSearch("账户"))
}
