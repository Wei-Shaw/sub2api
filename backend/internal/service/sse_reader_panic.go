package service

import (
	"errors"
	"runtime/debug"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// Sentinel errors delivered through async SSE reader error channels when a
// scanner goroutine panics. They stay plain errors so callers do not book an
// upstream account failure or trigger failover on a local reader panic.
var (
	errGatewaySSEPanic     = errors.New("gateway SSE reader panicked")
	errAntigravitySSEPanic = errors.New("antigravity SSE reader panicked")
)

func logSSEReaderPanic(component, label string, recovered any) {
	logger.LegacyPrintf(component, "%s SSE reader panic: error=%v\n%s", label, recovered, debug.Stack())
}
