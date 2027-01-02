package middleware

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClaudeCodeVersionOptionalBounds(t *testing.T) {
	const version = "2.1.60"
	require.Empty(t, claudeCodeVersionError(version, "", ""))
	require.Empty(t, claudeCodeVersionError(version, version, version))
	require.Empty(t, claudeCodeVersionError(version, "2.1.9", ""))
	require.Empty(t, claudeCodeVersionError(version, "", "2.1.100"))
	require.Contains(t, claudeCodeVersionError(version, "2.1.61", ""), "below the minimum")
	require.Contains(t, claudeCodeVersionError(version, "", "2.1.59"), "exceeds the maximum")
}
