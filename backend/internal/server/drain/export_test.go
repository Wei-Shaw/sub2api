package drain

// ResetForTest clears the package state between tests.
func ResetForTest() {
	draining.Store(false)
	webSocketSessions.Store(0)
}
