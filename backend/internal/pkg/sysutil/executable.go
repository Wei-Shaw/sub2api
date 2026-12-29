package sysutil

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ExecutablePathEnv preserves the canonical on-disk binary entrypoint path across
// worker spawns and atomic binary renames (on Linux, /proc/self/exe follows a
// renamed inode to "*.backup" or " (deleted)" once an in-place update swaps the file).
const ExecutablePathEnv = "SUB2API_EXECUTABLE_PATH"

const linuxDeletedSuffix = " (deleted)"

var (
	initialExePath string
	initialExeErr  error
)

func init() {
	var osExe string
	if p, err := os.Executable(); err == nil {
		osExe = p
	}
	var arg0 string
	if len(os.Args) > 0 {
		arg0 = os.Args[0]
	}
	initialExePath, initialExeErr = ResolveExecutablePath(os.Getenv(ExecutablePathEnv), osExe, arg0)
}

// ExecutablePath returns the canonical launch path of the service binary captured
// at process startup before any in-place binary replacement occurs. If the process
// was launched via a symlink (e.g. /opt/sub2api/current/sub2api -> releases/v1/sub2api),
// the symlink path itself is preserved so atomic symlink flips are picked up on reload.
func ExecutablePath() (string, error) {
	if initialExePath != "" {
		return initialExePath, nil
	}
	if initialExeErr != nil {
		return "", initialExeErr
	}
	return "", fmt.Errorf("executable path unavailable")
}

// TargetExecutableFile resolves any symlink on ExecutablePath() to the underlying
// regular file path so in-place binary updates (UpdateService) write temp files and
// backups into the real writable target directory rather than overwriting a symlink.
func TargetExecutableFile(path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		var err error
		trimmed, err = ExecutablePath()
		if err != nil {
			return "", err
		}
	}
	if resolved, err := filepath.EvalSymlinks(trimmed); err == nil && resolved != "" {
		trimmed = strings.TrimSuffix(resolved, linuxDeletedSuffix)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

// ResolveExecutablePath normalizes the binary entrypoint path from environment,
// argv[0] (preserving symlink entrypoints when they point to osExecPath), or os.Executable().
func ResolveExecutablePath(envPath, osExecPath, arg0 string) (string, error) {
	if trimmed := strings.TrimSpace(envPath); trimmed != "" {
		abs, err := filepath.Abs(trimmed)
		if err == nil {
			return filepath.Clean(abs), nil
		}
	}

	rawOSExe := strings.TrimSuffix(strings.TrimSpace(osExecPath), linuxDeletedSuffix)
	var evalOSExe string
	if rawOSExe != "" {
		if resolved, err := filepath.EvalSymlinks(rawOSExe); err == nil && resolved != "" {
			evalOSExe = filepath.Clean(strings.TrimSuffix(resolved, linuxDeletedSuffix))
		}
	}

	// If launched through a symlink in arg0 (common on Linux where /proc/self/exe
	// already dereferenced the symlink, or on macOS/BSD), preserve the symlink path
	// when it resolves to the same target file as osExecPath.
	if trimmedArg0 := strings.TrimSpace(arg0); trimmedArg0 != "" {
		if lookedUp, err := lookupPathPreservingSymlink(trimmedArg0); err == nil {
			if evalArg0, evalErr := filepath.EvalSymlinks(lookedUp); evalErr == nil {
				cleanEvalArg0 := filepath.Clean(evalArg0)
				if evalOSExe == "" || cleanEvalArg0 == evalOSExe {
					return lookedUp, nil
				}
			}
		}
	}

	if evalOSExe != "" {
		if abs, err := filepath.Abs(evalOSExe); err == nil {
			return filepath.Clean(abs), nil
		}
	}
	if rawOSExe != "" {
		if abs, err := filepath.Abs(rawOSExe); err == nil {
			return filepath.Clean(abs), nil
		}
	}

	return "", fmt.Errorf("failed to resolve executable path")
}

func lookupPathPreservingSymlink(arg0 string) (string, error) {
	if strings.ContainsRune(arg0, filepath.Separator) || (filepath.Separator != '/' && strings.ContainsRune(arg0, '/')) {
		abs, err := filepath.Abs(arg0)
		if err != nil {
			return "", err
		}
		return filepath.Clean(abs), nil
	}
	lookedUp, err := exec.LookPath(arg0)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(lookedUp)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}
