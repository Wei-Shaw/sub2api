package service

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

const antigravityPostTerminalDrainGrace = 2 * time.Second

const antigravityCompatTerminalSentHookKey = "antigravity_compat_terminal_sent_hook"

// antigravityUpstreamDrainGuard decouples upstream cancellation from client
// disconnect only AFTER the terminal SSE event has been reached, allowing Go's
// HTTP transport to read the trailing EOF / HTTP/2 END_STREAM frame and reuse
// the pooled connection instead of sending RST_STREAM or tearing down TCP.
// Client disconnects prior to the terminal event still cancel upstream immediately.
type antigravityUpstreamDrainGuard struct {
	upstreamCtx  context.Context
	cancel       context.CancelFunc
	terminalSent atomic.Bool
	done         chan struct{}
	closeOnce    sync.Once
}

func newAntigravityUpstreamDrainGuard(parent context.Context, grace time.Duration) *antigravityUpstreamDrainGuard {
	if parent == nil {
		parent = context.Background()
	}
	if grace <= 0 {
		grace = antigravityPostTerminalDrainGrace
	}
	upstreamCtx, cancel := context.WithCancel(context.WithoutCancel(parent))
	g := &antigravityUpstreamDrainGuard{
		upstreamCtx: upstreamCtx,
		cancel:      cancel,
		done:        make(chan struct{}),
	}
	go func() {
		select {
		case <-g.done:
			return
		case <-parent.Done():
			if !g.terminalSent.Load() {
				g.cancel()
				return
			}
			timer := time.NewTimer(grace)
			defer timer.Stop()
			select {
			case <-g.done:
			case <-timer.C:
				g.cancel()
			}
		}
	}()
	return g
}

func (g *antigravityUpstreamDrainGuard) UpstreamContext() context.Context {
	if g == nil {
		return context.Background()
	}
	return g.upstreamCtx
}

func (g *antigravityUpstreamDrainGuard) MarkTerminalSent() {
	if g == nil {
		return
	}
	g.terminalSent.Store(true)
}

func (g *antigravityUpstreamDrainGuard) Close() {
	if g == nil {
		return
	}
	g.closeOnce.Do(func() {
		close(g.done)
		g.cancel()
	})
}
