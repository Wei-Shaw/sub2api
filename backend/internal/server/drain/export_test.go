package drain

// ResetForTest resets global drain state between unit tests.
func ResetForTest() {
	draining.Store(false)
	webSocketSessions.Store(0)
}
