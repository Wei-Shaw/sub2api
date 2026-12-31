//go:build unit

package sysutil

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveExecutablePath(t *testing.T) {
	dir := t.TempDir()
	realBin := filepath.Join(dir, "releases", "v1", "sub2api")
	require.NoError(t, os.MkdirAll(filepath.Dir(realBin), 0o755))
	require.NoError(t, os.WriteFile(realBin, []byte("bin"), 0o755))

	t.Run("prefers explicit env path even after rename", func(t *testing.T) {
		got, err := ResolveExecutablePath(realBin, realBin+".backup", "")
		require.NoError(t, err)
		require.Equal(t, filepath.Clean(realBin), got)
	})

	t.Run("strips linux deleted suffix", func(t *testing.T) {
		deletedPath := filepath.Join(dir, "sub2api-new") + " (deleted)"
		got, err := ResolveExecutablePath("", deletedPath, "")
		require.NoError(t, err)
		require.Equal(t, filepath.Join(dir, "sub2api-new"), got)
	})

	t.Run("preserves symlink entrypoint from arg0 while TargetExecutableFile resolves target", func(t *testing.T) {
		linkPath := filepath.Join(dir, "current-sub2api")
		if err := os.Symlink(realBin, linkPath); err != nil {
			t.Skipf("symlink not available: %v", err)
		}
		// Simulate Linux where os.Executable() returns the dereferenced realBin while arg0 is linkPath.
		got, err := ResolveExecutablePath("", realBin, linkPath)
		require.NoError(t, err)
		require.Equal(t, filepath.Clean(linkPath), got)

		targetFile, err := TargetExecutableFile(got)
		require.NoError(t, err)
		expectedTarget, err := filepath.EvalSymlinks(realBin)
		require.NoError(t, err)
		require.Equal(t, expectedTarget, targetFile)
	})

	t.Run("resolves symlink when arg0 is unavailable", func(t *testing.T) {
		linkPath := filepath.Join(dir, "sub2api-only-link")
		if err := os.Symlink(realBin, linkPath); err != nil {
			t.Skipf("symlink not available: %v", err)
		}
		got, err := ResolveExecutablePath("", linkPath, "")
		require.NoError(t, err)
		expected, err := filepath.EvalSymlinks(realBin)
		require.NoError(t, err)
		require.Equal(t, expected, got)
	})

	t.Run("startup cached ExecutablePath is non-empty", func(t *testing.T) {
		got, err := ExecutablePath()
		require.NoError(t, err)
		require.NotEmpty(t, got)
		require.True(t, filepath.IsAbs(got))
	})
}
