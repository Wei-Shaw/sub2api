package sessiontrace

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/klauspost/compress/zstd"
)

// Cipher is implemented by the application's secret encryptor.
type Cipher interface {
	Encrypt(string) (string, error)
	Decrypt(string) (string, error)
}

type Recorder struct {
	watchMu   sync.Mutex
	watchers  atomic.Int32
	subs      map[*Subscription]struct{}
	db        *sql.DB
	options   config.SessionRecordingConfig
	cipher    Cipher
	inUse     atomic.Int64
	stored    atomic.Int64
	dropped   atomic.Int64
	mu        sync.RWMutex
	closed    bool
	active    map[string]*capture
	queue     chan *capture
	days      chan time.Time
	scheduled sync.Map
	cancel    context.CancelFunc
	done      chan struct{}
}

func NewRecorder(db *sql.DB, cfg config.SessionRecordingConfig, cipher Cipher) *Recorder {
	ctx, cancel := context.WithCancel(context.Background())
	r := &Recorder{db: db, options: cfg, cipher: cipher, active: map[string]*capture{},
		days: make(chan time.Time, 200), queue: make(chan *capture, 64), cancel: cancel, done: make(chan struct{})}
	go r.run(ctx)
	return r
}

func (r *Recorder) Shutdown(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		r.closeSubscriptions()
		r.cancel()
		close(r.queue)
	}
	r.mu.Unlock()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Recorder) register(t *capture) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || len(r.active) >= maxActive {
		r.dropped.Add(1)
		r.notify(change{})
		return false
	}
	r.active[t.id] = t
	r.notify(change{id: t.id})
	return true
}

func (r *Recorder) submit(t *capture) {
	r.mu.RLock()
	if !r.closed {
		select {
		case r.queue <- t:
			r.mu.RUnlock()
			return
		default:
		}
	}
	r.mu.RUnlock()
	r.dropped.Add(1)
	r.release(t)
	r.notify(change{id: t.id, removed: true})
}

func (r *Recorder) release(t *capture) {
	r.mu.Lock()
	delete(r.active, t.id)
	r.mu.Unlock()
	r.inUse.Add(-t.bytes)
}

func (r *Recorder) run(parent context.Context) {
	defer close(r.done)
	var wg sync.WaitGroup
	if r.options.Enabled {
		for range 2 {
			wg.Go(func() {
				encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedFastest))
				if err == nil {
					defer func() { _ = encoder.Close() }()
				}
				for t := range r.queue {
					r.process(t, encoder)
				}
			})
		}
	}
	// Expire previously captured rows even after the operator disables capture.
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	r.maintain(parent)
	for {
		select {
		case day := <-r.days:
			ctx, cancel := context.WithTimeout(parent, 30*time.Second)
			if err := r.rollup(ctx, day); err != nil && parent.Err() == nil {
				slog.Warn("gateway model usage aggregation failed", "day", day.Format(time.DateOnly))
			}
			cancel()
			r.scheduled.Delete(day.Format(time.DateOnly))
		case <-ticker.C:
			r.maintain(parent)
		case <-parent.Done():
			wg.Wait()
			return
		}
	}
}

func (r *Recorder) process(t *capture, enc *zstd.Encoder) {
	update := change{id: t.id, removed: true}
	defer func() {
		r.release(t)
		r.notify(update)
	}()
	// A malformed diagnostic payload must never terminate the gateway. Avoid
	// logging errors that may contain a header, a SQL argument or user input.
	defer func() {
		if recover() != nil {
			r.dropped.Add(1)
			slog.Warn("gateway session recording skipped")
		}
	}()
	d := t.snapshot(true)
	if d.Summary.Model == "" && d.Summary.Route == "" && !d.Summary.Failed {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := r.save(ctx, &d, enc); err != nil {
		if r.dropped.Add(1)%100 == 1 {
			slog.Warn("gateway session recording persistence failed")
		}
	} else {
		update.removed = false
		if r.watchers.Load() > 0 {
			row := trafficRow(d.Summary)
			update.saved = &row
		}
	}
}

func (r *Recorder) maintain(parent context.Context) {
	if r.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	if _, err := r.db.ExecContext(ctx, `DELETE FROM gateway_session_views WHERE viewed_at <= now()-interval '1 hour'`); err != nil {
		return
	}
	for {
		res, err := r.db.ExecContext(ctx, `DELETE FROM gateway_session_recordings WHERE id IN
			(SELECT id FROM gateway_session_recordings WHERE expires_at <= now() ORDER BY expires_at LIMIT 2000 FOR UPDATE SKIP LOCKED)`)
		if err != nil {
			return
		}
		n, _ := res.RowsAffected()
		if n > 0 {
			r.notify(change{})
		}
		if n < 2000 {
			break
		}
	}
	if r.options.Enabled && r.options.MaxStorageMB > 0 {
		var n int64
		if r.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(payload_size),0) FROM gateway_session_recordings`).Scan(&n) == nil {
			r.stored.Store(n)
		}
	}
}

func (r *Recorder) save(ctx context.Context, d *Detail, enc *zstd.Encoder) error {
	s := d.Summary
	var payload *string
	limit := int64(r.options.MaxStorageMB) << 20
	if d.Packets != nil && enc != nil && r.cipher != nil && (limit == 0 || r.stored.Load() < limit) {
		if raw, err := json.Marshal(d.Packets); err == nil && len(raw) <= 64<<20 {
			compressed := enc.EncodeAll(raw, nil)
			if sealed, sealErr := r.cipher.Encrypt(string(compressed)); sealErr == nil && (limit == 0 || r.stored.Load()+int64(len(sealed)) <= limit) {
				payload = &sealed
			}
		}
	}
	size := 0
	if payload != nil {
		size = len(*payload)
	}
	s.NoBody = payload == nil
	d.Summary.NoBody = s.NoBody
	meta, err := json.Marshal(s)
	if err != nil {
		return err
	}
	var expires *time.Time
	if days := r.options.RetentionDays; days > 0 {
		at := s.Started.AddDate(0, 0, days)
		expires = &at
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO gateway_session_recordings
		(id,session_id,user_id,api_key_id,group_id,client,agent,started_at,expires_at,summary,payload,payload_size)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11,$12)`,
		s.ID, s.Session, s.UserID, s.KeyID, s.GroupID, s.Client, s.Agent, s.Started, expires, string(meta), payload, size)
	if err == nil {
		r.stored.Add(int64(size))
	}
	return err
}

func (r *Recorder) open(payload *string) (*Packets, error) {
	if payload == nil {
		return nil, nil
	}
	if r.cipher == nil {
		return nil, errors.New("session recording decryption unavailable")
	}
	compressed, err := r.cipher.Decrypt(*payload)
	if err != nil {
		return nil, err
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(64<<20))
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	raw, err := dec.DecodeAll([]byte(compressed), nil)
	if err != nil {
		return nil, err
	}
	var packets Packets
	if err := json.Unmarshal(raw, &packets); err != nil {
		return nil, err
	}
	return &packets, nil
}
