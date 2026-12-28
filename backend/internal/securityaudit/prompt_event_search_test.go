package securityaudit

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildEventWhereEscapesLikeWildcards(t *testing.T) {
	_, args := buildEventWhere(EventFilter{Keyword: `a_b%\`}, 1)
	require.Equal(t, []any{`%a\_b\%\\%`}, args)
}
