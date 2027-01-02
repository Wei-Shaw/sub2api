package sessiontrace

const maxSessionWatchers = 64

// Changes only carries bounded request metadata. Packet bytes, message text
// and tool data stay on the existing authenticated HTTP endpoints.
type Changes struct {
	Rows     []TrafficRow `json:"rows,omitempty"`
	Removed  []string     `json:"removed,omitempty"`
	Progress []string     `json:"progress,omitempty"`
	Dropped  int64        `json:"dropped"`
	Reset    bool         `json:"reset,omitempty"`
}

type change struct {
	id       string
	saved    *TrafficRow
	progress bool
	removed  bool
}

// Subscription coalesces changes by recording ID. A slow consumer has a
// single wakeup and at most maxActive entries. Overflow requests a resync.
type Subscription struct {
	Ready   <-chan struct{}
	r       *Recorder
	wake    chan struct{}
	pending map[string]change
	reset   bool
}

func (r *Recorder) Subscribe() *Subscription {
	if !r.Enabled() {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return nil
	}
	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	if len(r.subs) >= maxSessionWatchers {
		return nil
	}
	if r.subs == nil {
		r.subs = make(map[*Subscription]struct{})
	}
	wake := make(chan struct{}, 1)
	sub := &Subscription{Ready: wake, wake: wake, r: r}
	r.subs[sub] = struct{}{}
	r.watchers.Add(1)
	return sub
}

func (s *Subscription) Close() {
	r := s.r
	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	if _, ok := r.subs[s]; ok {
		delete(r.subs, s)
		r.watchers.Add(-1)
		close(s.wake)
		s.pending = nil
	}
}

func (r *Recorder) closeSubscriptions() {
	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	for s := range r.subs {
		close(s.wake)
		s.pending = nil
	}
	r.subs = nil
	r.watchers.Store(0)
}

// Never parse traffic or wait on a socket from a gateway goroutine.
func (r *Recorder) notify(c change) {
	if r.watchers.Load() == 0 {
		return
	}
	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	for s := range r.subs {
		if s.reset {
			continue
		}
		prev, known := s.pending[c.id]
		if c.id == "" || (!known && len(s.pending) >= maxActive) {
			s.reset = true
			s.pending = nil
		} else {
			if c.progress && known && !prev.progress {
				continue
			}
			if s.pending == nil {
				s.pending = make(map[string]change)
			}
			s.pending[c.id] = c
		}
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// Take snapshots live rows outside the notification lock. A completed row
// becomes visible only once its database insert has succeeded.
func (s *Subscription) Take() Changes {
	r := s.r
	r.watchMu.Lock()
	// The first wakeup can have been followed by more changes during
	// the burst window. Consume that wakeup together with its rows.
	select {
	case <-s.Ready:
	default:
	}
	pending, reset := s.pending, s.reset
	s.pending = nil
	s.reset = false
	r.watchMu.Unlock()
	out := Changes{Reset: reset, Dropped: r.dropped.Load()}
	for id, c := range pending {
		if c.saved != nil {
			out.Rows = append(out.Rows, *c.saved)
			continue
		}
		if c.removed {
			out.Removed = append(out.Removed, id)
			continue
		}
		r.mu.RLock()
		t := r.active[id]
		r.mu.RUnlock()
		if t == nil {
			// A final update can already be waiting in the next batch.
			continue
		}
		if c.progress {
			out.Progress = append(out.Progress, id)
		} else if summary := t.snapshot(false).Summary; summary.Live {
			out.Rows = append(out.Rows, trafficRow(summary))
		}
	}
	return out
}
