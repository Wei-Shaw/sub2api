// Package sysutil provides system-level utilities for process management.
package sysutil

import (
	"log"
	"sync"
)

var (
	reloadMu   sync.RWMutex
	reloadHook func() error
)

// SetSupervisorReloadFunc registers a zero-downtime reload callback provided by
// the in-process blue-green supervisor worker runtime.
func SetSupervisorReloadFunc(fn func() error) {
	reloadMu.Lock()
	reloadHook = fn
	reloadMu.Unlock()
}

// HasSupervisorReload reports whether the current process can trigger a
// zero-downtime supervisor reload without exiting PID 1 / MainPID.
func HasSupervisorReload() bool {
	reloadMu.RLock()
	ok := reloadHook != nil
	reloadMu.RUnlock()
	return ok
}

// RestartService triggers a zero-downtime blue-green worker switch when running
// under the built-in supervisor (Linux, macOS, FreeBSD, Docker, systemd), or
// falls back to a graceful process exit on unsupervised Linux deployments.
func RestartService() error {
	reloadMu.RLock()
	fn := reloadHook
	reloadMu.RUnlock()

	if fn != nil {
		log.Println("Initiating zero-downtime blue-green worker reload via supervisor...")
		return fn()
	}

	return fallbackRestartService()
}

// RestartServiceAsync is a fire-and-forget version of RestartService.
func RestartServiceAsync() {
	if err := RestartService(); err != nil {
		log.Printf("Service restart failed: %v", err)
		log.Println("Please restart the service manually (e.g. sudo systemctl restart sub2api)")
	}
}
