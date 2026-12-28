package pagination

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestNormalizeSearch(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"empty", "", ""},
		{"trims spaces", "  hello世界 ", "hello世界"},
		{"34 Chinese characters exceed 100 bytes but not 100 characters", strings.Repeat("中", 34), strings.Repeat("中", 34)},
		{"truncates by character", strings.Repeat("中", 101), strings.Repeat("中", 100)},
		{"truncates ASCII", strings.Repeat("a", 150), strings.Repeat("a", 100)},
		{"trims the space left at the cut", strings.Repeat("a", 99) + " b", strings.Repeat("a", 99)},
		{"drops invalid bytes", "ab\xe4\xb8c", "abc"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeSearch(tc.raw, 100)
			require.Equal(t, tc.want, got)
			require.True(t, utf8.ValidString(got))
		})
	}
}
