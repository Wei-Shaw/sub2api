package openaivideo

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

const (
	// DefaultMaxFileBytes bounds a single uploaded MP4 file (32 MiB).
	DefaultMaxFileBytes int64 = 32 << 20
	// DefaultMaxTotalBytes bounds stored plus in-flight upload memory (128 MiB).
	DefaultMaxTotalBytes int64 = 128 << 20
	// DefaultMaxFiles bounds the total number of stored plus pending files.
	DefaultMaxFiles = 1024
	// DefaultMaxOwnerBytes bounds one caller's stored plus in-flight bytes (64 MiB)
	// so a single caller cannot exhaust the shared staging budget.
	DefaultMaxOwnerBytes int64 = 64 << 20
	// DefaultMaxOwnerFiles bounds one caller's stored plus in-flight uploads.
	DefaultMaxOwnerFiles = 64
	// DefaultMaxWorkingBytes bounds shared in-flight memory across concurrent
	// video_read requests for MCP frame reads, decoded frame data URLs,
	// multi-turn replay documents, payload transformations, and SSE turn buffers.
	DefaultMaxWorkingBytes int64 = 128 << 20
	// DefaultMaxActiveReads bounds the number of concurrent in-flight video_read
	// inspection loops per instance so unpooled JSON/HTTP scratch allocations
	// remain strictly bounded.
	DefaultMaxActiveReads = 8
	// DefaultTTL is how long an uploaded MP4 remains readable in memory.
	DefaultTTL = 15 * time.Minute
	// DefaultUploadTimeout bounds the total wall-clock read duration of one
	// upload so slow trickling chunked streams cannot pin staging quota.
	DefaultUploadTimeout = 2 * time.Minute

	filePurpose        = "user_data"
	fileIDPrefix       = "file-"
	fileIDRandomBytes  = 16
	multipartOverhead  = 1 << 20
	maxPurposeBytes    = 64
	maxFilenameBytes   = 255
	defaultFilename    = "video.mp4"
	sweepTimerSlack    = time.Second
	maxMultipartFields = 8
)

var (
	errTooLarge           = errors.New("file too large")
	errContentLenMismatch = errors.New("body exceeds declared Content-Length")
	errUploadTimeout      = errors.New("upload timed out")
)

// OwnerHash identifies the authenticated caller who staged a video file.
// File ownership is isolated per API key (keyHash), while userHash aggregates
// staging quotas across all API keys belonging to the same user.
type OwnerHash struct {
	keyHash  [sha256.Size]byte
	userHash [sha256.Size]byte
}

func (o OwnerHash) matches(other OwnerHash) bool {
	return subtle.ConstantTimeCompare(o.keyHash[:], other.keyHash[:]) == 1 &&
		subtle.ConstantTimeCompare(o.userHash[:], other.userHash[:]) == 1
}

// DeriveOwnerHash derives length-prefixed SHA-256 caller and user hashes from
// the authenticated user ID, API key ID, and API key secret. It fails closed if
// any component is missing.
func DeriveOwnerHash(userID, apiKeyID int64, apiKey string) (OwnerHash, bool) {
	var owner OwnerHash
	if userID <= 0 || apiKeyID <= 0 || strings.TrimSpace(apiKey) == "" {
		return owner, false
	}
	userPart := strconv.FormatInt(userID, 10)
	keyIDPart := strconv.FormatInt(apiKeyID, 10)
	h := sha256.New()
	var n [8]byte
	for _, part := range []string{"sub2api-openai-video-owner-v1", userPart, keyIDPart, apiKey} {
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		_, _ = h.Write(n[:])
		_, _ = h.Write([]byte(part))
	}
	_ = h.Sum(owner.keyHash[:0])

	uh := sha256.New()
	for _, part := range []string{"sub2api-openai-video-user-v1", userPart} {
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		_, _ = uh.Write(n[:])
		_, _ = uh.Write([]byte(part))
	}
	_ = uh.Sum(owner.userHash[:0])
	return owner, true
}

// Store keeps short-lived uploaded MP4 videos in memory only. Bytes never touch
// disk, are addressed by an opaque random ID, and are visible only to the
// caller identity that uploaded them. Global, per-user, and per-caller limits
// count in-flight reservations, stored files, and leased removals.
type Store struct {
	mu             sync.Mutex
	files          map[string]*storedFile
	owners         map[OwnerHash]*ownerUsage
	users          map[[sha256.Size]byte]*ownerUsage
	used           int64 // stored bytes plus in-flight reservations and leased removals
	workingUsed    int64 // shared in-flight frame + replay + transform + response working bytes
	activeReads    int   // active concurrent video_read working leases
	pending        int   // in-flight upload reservations
	retained       int   // unlinked files still held by active request leases
	maxFile        int64
	maxTotal       int64
	maxFiles       int
	maxOwnerBytes  int64
	maxOwnerFiles  int
	maxUserBytes   int64 // 0 means follow maxOwnerBytes
	maxUserFiles   int   // 0 means follow maxOwnerFiles
	maxWorking     int64
	maxActiveReads int
	ttl            time.Duration
	uploadTimeout  time.Duration
	now            func() time.Time
	timer          *time.Timer
	stopped        bool
}

type ownerUsage struct {
	bytes int64
	files int
}

type storedFile struct {
	owner    OwnerHash
	data     []byte
	size     int64 // accounted bytes (buffer capacity)
	filename string
	created  time.Time
	expires  time.Time
	refs     int
	removed  bool
}

// NewStore returns a Store with the default staging limits.
func NewStore() *Store {
	return newStore(DefaultMaxFileBytes, DefaultMaxTotalBytes, DefaultMaxFiles, DefaultTTL)
}

func newStore(maxFile, maxTotal int64, maxFiles int, ttl time.Duration) *Store {
	return &Store{
		files:          make(map[string]*storedFile),
		owners:         make(map[OwnerHash]*ownerUsage),
		users:          make(map[[sha256.Size]byte]*ownerUsage),
		maxFile:        maxFile,
		maxTotal:       maxTotal,
		maxFiles:       maxFiles,
		maxOwnerBytes:  DefaultMaxOwnerBytes,
		maxOwnerFiles:  DefaultMaxOwnerFiles,
		maxWorking:     DefaultMaxWorkingBytes,
		maxActiveReads: DefaultMaxActiveReads,
		ttl:            ttl,
		uploadTimeout:  DefaultUploadTimeout,
		now:            time.Now,
	}
}

type workingLeaseKey struct{}

// WorkingLease tracks shared working memory reserved by one in-flight
// video_read request across all concurrently live buffers: MCP response read
// buffers, decoded frame data URLs, mutable multi-turn replay document state,
// serialized turn/final payloads, outbound JSON transformation buffers, and
// inbound inference SSE response buffers. Overlapping buffers are reserved
// before allocation and released only after each buffer is no longer retained.
type WorkingLease struct {
	store           *Store
	mu              sync.Mutex
	slotHeld        bool
	readHeld        int64
	framesHeld      int64
	docHeld         int64
	turnPayloadHeld int64
	transformHeld   int64
	inferRespHeld   int64
}

// NewWorkingLease creates a per-request working-memory lease backed by s.
func (s *Store) NewWorkingLease() *WorkingLease {
	if s == nil {
		return nil
	}
	return &WorkingLease{store: s}
}

// AcquireWorkingLease reserves one active concurrent video_read execution slot
// and returns a WorkingLease backed by s.
func (s *Store) AcquireWorkingLease() (*WorkingLease, error) {
	if s == nil {
		return nil, NewMemoryLimitError()
	}
	s.mu.Lock()
	limit := s.maxActiveReads
	if limit <= 0 {
		limit = DefaultMaxActiveReads
	}
	if s.activeReads >= limit {
		s.mu.Unlock()
		return nil, NewMemoryLimitError()
	}
	s.activeReads++
	s.mu.Unlock()
	return &WorkingLease{store: s, slotHeld: true}, nil
}

// WorkingUsed returns the current shared working-memory bytes reserved across
// active video_read requests.
func (s *Store) WorkingUsed() int64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workingUsed
}

// WithWorkingLease attaches a shared working-memory lease to ctx.
func WithWorkingLease(ctx context.Context, lease *WorkingLease) context.Context {
	if lease == nil {
		return ctx
	}
	return context.WithValue(ctx, workingLeaseKey{}, lease)
}

// WorkingLeaseFromContext returns the request's WorkingLease, if any.
func WorkingLeaseFromContext(ctx context.Context) *WorkingLease {
	if ctx == nil {
		return nil
	}
	lease, _ := ctx.Value(workingLeaseKey{}).(*WorkingLease)
	return lease
}

// AddReadBytes reserves delta bytes for an in-flight MCP response buffer.
func (l *WorkingLease) AddReadBytes(delta int64) error {
	if l == nil || l.store == nil || delta <= 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.store.reserveWorking(delta) {
		return NewMemoryLimitError()
	}
	l.readHeld += delta
	return nil
}

// ReleaseReadBytes refunds delta bytes from an replaced MCP response buffer
// once its contents have been copied into the new backing array.
func (l *WorkingLease) ReleaseReadBytes(delta int64) {
	if l == nil || l.store == nil || delta <= 0 {
		return
	}
	l.mu.Lock()
	refund := min(delta, l.readHeld)
	l.readHeld -= refund
	l.mu.Unlock()
	if refund > 0 {
		l.store.releaseWorking(refund)
	}
}

// ClearReadBytes refunds the MCP response buffer reservation once the raw MCP
// payload slice is no longer live.
func (l *WorkingLease) ClearReadBytes() {
	if l == nil || l.store == nil {
		return
	}
	l.mu.Lock()
	refund := l.readHeld
	l.readHeld = 0
	l.mu.Unlock()
	if refund > 0 {
		l.store.releaseWorking(refund)
	}
}

// AddFrameBytes reserves delta bytes for decoded frame data-URL strings before
// allocating them (independent of any still-live MCP read buffer).
func (l *WorkingLease) AddFrameBytes(delta int64) error {
	if l == nil || l.store == nil || delta <= 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.store.reserveWorking(delta) {
		return NewMemoryLimitError()
	}
	l.framesHeld += delta
	return nil
}

// ReleaseFrameBytes refunds delta bytes from a frame batch that failed before
// being retained on the turn.
func (l *WorkingLease) ReleaseFrameBytes(delta int64) {
	if l == nil || l.store == nil || delta <= 0 {
		return
	}
	l.mu.Lock()
	refund := min(delta, l.framesHeld)
	l.framesHeld -= refund
	l.mu.Unlock()
	if refund > 0 {
		l.store.releaseWorking(refund)
	}
}

// EnsureFramesRetained ensures at least totalBytes are reserved for retained
// frame slices (covering custom Viewer implementations in tests).
func (l *WorkingLease) EnsureFramesRetained(totalBytes int64) error {
	if l == nil || l.store == nil || totalBytes <= 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	diff := totalBytes - l.framesHeld
	if diff <= 0 {
		return nil
	}
	if !l.store.reserveWorking(diff) {
		return NewMemoryLimitError()
	}
	l.framesHeld = totalBytes
	return nil
}

// SetDocBytes updates the working-memory reservation for the live multi-turn
// JSON document before initial parsing or compaction.
func (l *WorkingLease) SetDocBytes(n int64) error {
	if l == nil || l.store == nil {
		return nil
	}
	if n < 0 {
		n = 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	diff := n - l.docHeld
	if diff > 0 {
		if !l.store.reserveWorking(diff) {
			return NewMemoryLimitError()
		}
		l.docHeld = n
		return nil
	}
	if diff < 0 {
		refund := -diff
		l.docHeld = n
		l.store.releaseWorking(refund)
	}
	return nil
}

// AddDocBytes reserves additional bytes before appending replay items and
// extracted frames into the live multi-turn JSON document.
func (l *WorkingLease) AddDocBytes(delta int64) error {
	if l == nil || l.store == nil || delta <= 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.store.reserveWorking(delta) {
		return NewMemoryLimitError()
	}
	l.docHeld += delta
	return nil
}

// SetTurnPayloadBytes updates the temporary reservation for a serialized turn
// or final response payload while the source JSON document is still live.
func (l *WorkingLease) SetTurnPayloadBytes(n int64) error {
	if l == nil || l.store == nil {
		return nil
	}
	if n < 0 {
		n = 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	diff := n - l.turnPayloadHeld
	if diff > 0 {
		if !l.store.reserveWorking(diff) {
			return NewMemoryLimitError()
		}
		l.turnPayloadHeld = n
		return nil
	}
	if diff < 0 {
		refund := -diff
		l.turnPayloadHeld = n
		l.store.releaseWorking(refund)
	}
	return nil
}

// SetTransformBytes updates the working-memory reservation for outbound turn
// payload transformation and prepared request buffers.
func (l *WorkingLease) SetTransformBytes(n int64) error {
	if l == nil || l.store == nil {
		return nil
	}
	if n < 0 {
		n = 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	diff := n - l.transformHeld
	if diff > 0 {
		if !l.store.reserveWorking(diff) {
			return NewMemoryLimitError()
		}
		l.transformHeld = n
		return nil
	}
	if diff < 0 {
		refund := -diff
		l.transformHeld = n
		l.store.releaseWorking(refund)
	}
	return nil
}

// SetInferResponseBytes updates the working-memory reservation for the active
// upstream inference turn response buffer.
func (l *WorkingLease) SetInferResponseBytes(n int64) error {
	if l == nil || l.store == nil {
		return nil
	}
	if n < 0 {
		n = 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	diff := n - l.inferRespHeld
	if diff > 0 {
		if !l.store.reserveWorking(diff) {
			return NewMemoryLimitError()
		}
		l.inferRespHeld = n
		return nil
	}
	if diff < 0 {
		refund := -diff
		l.inferRespHeld = n
		l.store.releaseWorking(refund)
	}
	return nil
}

// ReleaseAll refunds all remaining working bytes and any active-read slot held
// by this lease.
func (l *WorkingLease) ReleaseAll() {
	if l == nil || l.store == nil {
		return
	}
	l.mu.Lock()
	refund := l.readHeld + l.framesHeld + l.docHeld + l.turnPayloadHeld + l.transformHeld + l.inferRespHeld
	releaseSlot := l.slotHeld
	l.slotHeld = false
	l.readHeld = 0
	l.framesHeld = 0
	l.docHeld = 0
	l.turnPayloadHeld = 0
	l.transformHeld = 0
	l.inferRespHeld = 0
	l.mu.Unlock()
	if refund > 0 || releaseSlot {
		l.store.releaseWorkingAndSlot(refund, releaseSlot)
	}
}

func (s *Store) reserveWorking(n int64) bool {
	if s == nil || n <= 0 {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := s.maxWorking
	if limit <= 0 {
		limit = DefaultMaxWorkingBytes
	}
	if n > limit-s.workingUsed {
		return false
	}
	s.workingUsed += n
	return true
}

func (s *Store) releaseWorking(n int64) {
	s.releaseWorkingAndSlot(n, false)
}

func (s *Store) releaseWorkingAndSlot(n int64, releaseSlot bool) {
	if s == nil || (n <= 0 && !releaseSlot) {
		return
	}
	s.mu.Lock()
	if n > 0 {
		s.workingUsed -= n
		if s.workingUsed < 0 {
			s.workingUsed = 0
		}
	}
	if releaseSlot && s.activeReads > 0 {
		s.activeReads--
	}
	s.mu.Unlock()
}

// ActiveReads returns the number of currently held video_read execution slots.
func (s *Store) ActiveReads() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeReads
}

// Stop halts any background expiry timer owned by the store.
func (s *Store) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stopped = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
}

// SetUploadTimeout overrides the per-upload total wall-clock read deadline.
func (s *Store) SetUploadTimeout(d time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.uploadTimeout = d
	s.mu.Unlock()
}

// Upload handles POST /v1/files (multipart/form-data: file + purpose=user_data).
func (s *Store) Upload(c *gin.Context, owner OwnerHash, hasOwner bool) {
	if s == nil {
		RejectUnread(c)
		writeFileError(c, http.StatusServiceUnavailable, "server_error", "video_storage_full", "", "Temporary video storage is unavailable")
		return
	}
	if !hasOwner {
		RejectUnread(c)
		writeFileError(c, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "", "Authenticated caller identity is required")
		return
	}
	mediaType, params, errMedia := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if errMedia != nil || mediaType != "multipart/form-data" || params["boundary"] == "" || c.Request == nil || c.Request.Body == nil {
		RejectUnread(c)
		writeFileError(c, http.StatusBadRequest, "invalid_request_error", "invalid_multipart", "", "Request must be multipart/form-data with file and purpose fields")
		return
	}
	reserved := s.maxFile
	if cl := c.Request.ContentLength; cl > 0 && cl < reserved {
		reserved = cl
	}
	switch s.reserve(owner, reserved) {
	case reserveOK:
	case reserveOwnerLimit:
		RejectUnread(c)
		writeFileError(c, http.StatusTooManyRequests, "rate_limit_error", "video_storage_quota_exceeded", "", "Too much temporary video storage in use by this caller; delete files or retry later")
		return
	default:
		RejectUnread(c)
		writeFileError(c, http.StatusServiceUnavailable, "server_error", "video_storage_full", "", "Temporary video storage is full; retry later")
		return
	}
	committed := false
	defer func() {
		if !committed {
			s.release(owner, reserved)
		}
	}()

	s.mu.Lock()
	uploadTimeout := s.uploadTimeout
	s.mu.Unlock()
	uploadBody, stopDeadline := newUploadDeadlineReader(c.Writer, c.Request.Body, uploadTimeout)
	body := http.MaxBytesReader(c.Writer, uploadBody, s.maxFile+multipartOverhead)
	mr := multipart.NewReader(body, params["boundary"])
	data, filename, purpose, status, message := readUpload(mr, reserved, s.maxFile)
	stopDeadline()
	if status != 0 {
		// The body may be only partially consumed; never reuse the connection.
		c.Header("Connection", "close")
		code := "invalid_multipart"
		errType := "invalid_request_error"
		switch status {
		case http.StatusRequestEntityTooLarge:
			code = "file_too_large"
		case http.StatusRequestTimeout:
			code = "upload_timeout"
		}
		writeFileError(c, status, errType, code, "", message)
		return
	}
	if purpose != filePurpose {
		writeFileError(c, http.StatusBadRequest, "invalid_request_error", "invalid_purpose", "purpose", "purpose must be user_data")
		return
	}
	if len(data) == 0 {
		writeFileError(c, http.StatusBadRequest, "invalid_request_error", "missing_file", "file", "file is required")
		return
	}
	if errMP4 := ValidateMP4(data); errMP4 != nil {
		writeFileError(c, http.StatusBadRequest, "invalid_request_error", "invalid_file_format", "file", "file must be an MP4 video: "+errMP4.Error())
		return
	}
	// Trim the read buffer to its exact size when the transient copy fits the
	// budget; otherwise keep it and account its full capacity.
	if cap(data) > len(data) && s.reserveExtra(owner, int64(len(data))) {
		exact := make([]byte, len(data))
		copy(exact, data)
		data = exact
		s.releaseExtra(owner, int64(len(data)))
	}

	id, entry, ok := s.commit(owner, data, sanitizeFilename(filename), reserved)
	if !ok {
		writeFileError(c, http.StatusServiceUnavailable, "server_error", "video_storage_full", "", "Temporary video storage is full; retry later")
		return
	}
	committed = true

	doc := ojson.NewDocString(`{}`)
	for _, kv := range []struct {
		k string
		v any
	}{
		{"id", id},
		{"object", "file"},
		{"bytes", int64(len(entry.data))},
		{"created_at", entry.created.Unix()},
		{"expires_at", entry.expires.Unix()},
		{"filename", entry.filename},
		{"purpose", filePurpose},
		{"status", "processed"},
	} {
		if errSet := doc.Set(kv.k, kv.v); errSet != nil {
			writeFileError(c, http.StatusInternalServerError, "server_error", "", "", "Failed to build response")
			return
		}
	}
	if errSet := doc.SetRaw("status_details", "null"); errSet != nil {
		writeFileError(c, http.StatusInternalServerError, "server_error", "", "", "Failed to build response")
		return
	}
	c.Data(http.StatusOK, "application/json", doc.Bytes())
}

// readUpload streams multipart parts into memory without spooling to disk.
// A non-zero status reports a request failure.
func readUpload(mr *multipart.Reader, reserved, maxFile int64) (data []byte, filename, purpose string, status int, message string) {
	var sawFile, sawPurpose bool
	for fields := 0; ; fields++ {
		part, errPart := mr.NextPart()
		if errors.Is(errPart, io.EOF) {
			break
		}
		if errPart != nil {
			return nil, "", "", bodyErrorStatus(errPart), bodyErrorMessage(errPart, maxFile)
		}
		if fields >= maxMultipartFields {
			return nil, "", "", http.StatusBadRequest, "too many multipart fields"
		}
		switch part.FormName() {
		case "file":
			if sawFile {
				return nil, "", "", http.StatusBadRequest, "exactly one file is required"
			}
			sawFile = true
			filename = part.FileName()
			buf, errRead := readPartLimited(part, reserved)
			if errors.Is(errRead, errTooLarge) && reserved < maxFile {
				errRead = errContentLenMismatch
			}
			if errRead != nil {
				return nil, "", "", bodyErrorStatus(errRead), bodyErrorMessage(errRead, maxFile)
			}
			data = buf
		case "purpose":
			if sawPurpose {
				return nil, "", "", http.StatusBadRequest, "purpose must be provided once"
			}
			sawPurpose = true
			raw, errRead := readPartLimited(part, maxPurposeBytes)
			if errors.Is(errRead, errTooLarge) {
				return nil, "", "", http.StatusBadRequest, "purpose must be user_data"
			}
			if errRead != nil {
				return nil, "", "", bodyErrorStatus(errRead), bodyErrorMessage(errRead, maxFile)
			}
			purpose = string(raw)
		default:
			return nil, "", "", http.StatusBadRequest, "unsupported multipart field"
		}
		if errClose := part.Close(); errClose != nil {
			return nil, "", "", bodyErrorStatus(errClose), bodyErrorMessage(errClose, maxFile)
		}
	}
	if !sawFile {
		return nil, "", "", http.StatusBadRequest, "file is required"
	}
	if !sawPurpose {
		return nil, "", "", http.StatusBadRequest, "purpose must be user_data"
	}
	return data, filename, purpose, 0, ""
}

// readPartLimited reads at most limit bytes into a single pre-sized buffer so
// memory never exceeds the reservation made for it.
func readPartLimited(r io.Reader, limit int64) ([]byte, error) {
	buf := make([]byte, 0, limit)
	for {
		if int64(len(buf)) == limit {
			var probe [1]byte
			n, err := io.ReadFull(r, probe[:])
			if n > 0 {
				return nil, errTooLarge
			}
			if errors.Is(err, io.EOF) {
				return buf, nil
			}
			return nil, err
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if errors.Is(err, io.EOF) {
			return buf, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

type uploadDeadlineReader struct {
	body     io.ReadCloser
	deadline time.Time
	timedOut *atomic.Bool
}

func newUploadDeadlineReader(w http.ResponseWriter, body io.ReadCloser, timeout time.Duration) (io.ReadCloser, func()) {
	if timeout <= 0 || body == nil {
		return body, func() {}
	}
	deadline := time.Now().Add(timeout)
	timedOut := &atomic.Bool{}
	done := make(chan struct{})
	exited := make(chan struct{})
	var stopOnce sync.Once
	rc := http.NewResponseController(w)
	go func() {
		defer close(exited)
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-done:
			return
		case <-timer.C:
			timedOut.Store(true)
			_ = rc.SetReadDeadline(time.Unix(1, 0))
		}
		// Re-apply past deadline briefly while Read unwinds so an outer per-read
		// idle wrapper cannot push the socket deadline forward on a race.
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				_ = rc.SetReadDeadline(time.Unix(1, 0))
			}
		}
	}()
	stop := func() {
		stopOnce.Do(func() {
			close(done)
		})
		<-exited
	}
	return &uploadDeadlineReader{
		body:     body,
		deadline: deadline,
		timedOut: timedOut,
	}, stop
}

func (r *uploadDeadlineReader) Read(p []byte) (int, error) {
	if r.timedOut.Load() || !time.Now().Before(r.deadline) {
		r.timedOut.Store(true)
		return 0, errUploadTimeout
	}
	n, err := r.body.Read(p)
	if r.timedOut.Load() || !time.Now().Before(r.deadline) {
		r.timedOut.Store(true)
		return 0, errUploadTimeout
	}
	return n, err
}

func (r *uploadDeadlineReader) Close() error {
	return r.body.Close()
}

func bodyErrorStatus(err error) int {
	if errors.Is(err, errUploadTimeout) {
		return http.StatusRequestTimeout
	}
	var maxErr *http.MaxBytesError
	if errors.Is(err, errTooLarge) || errors.As(err, &maxErr) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

func bodyErrorMessage(err error, maxFile int64) string {
	switch bodyErrorStatus(err) {
	case http.StatusRequestTimeout:
		return "upload timed out before request body completed"
	case http.StatusRequestEntityTooLarge:
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) && maxErr.Limit > 0 && maxErr.Limit < maxFile {
			return "request body exceeds maximum allowed size"
		}
		return "file exceeds the maximum size of " + formatMiB(maxFile)
	default:
		return "malformed multipart request"
	}
}

func formatMiB(n int64) string {
	if n%(1<<20) == 0 {
		return strconv.FormatInt(n>>20, 10) + " MiB"
	}
	return strconv.FormatInt(n, 10) + " bytes"
}

// RejectUnread asks the server to close a connection whose request body was not read.
func RejectUnread(c *gin.Context) {
	if c != nil && c.Request != nil && (c.Request.ContentLength != 0 || len(c.Request.TransferEncoding) > 0) {
		c.Header("Connection", "close")
	}
}

type reserveResult int

const (
	reserveOK reserveResult = iota
	reserveOwnerLimit
	reserveStoreFull
)

func (s *Store) effectiveUserLimitsLocked() (int64, int) {
	maxBytes := s.maxUserBytes
	if maxBytes <= 0 {
		maxBytes = s.maxOwnerBytes
	}
	maxFiles := s.maxUserFiles
	if maxFiles <= 0 {
		maxFiles = s.maxOwnerFiles
	}
	return maxBytes, maxFiles
}

func (s *Store) reserve(owner OwnerHash, n int64) reserveResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(s.now())
	if n <= 0 {
		return reserveStoreFull
	}
	var mine ownerUsage
	if u := s.owners[owner]; u != nil {
		mine = *u
	}
	if mine.files >= s.maxOwnerFiles || n > s.maxOwnerBytes-mine.bytes {
		return reserveOwnerLimit
	}
	var userMine ownerUsage
	if uu := s.users[owner.userHash]; uu != nil {
		userMine = *uu
	}
	maxUserBytes, maxUserFiles := s.effectiveUserLimitsLocked()
	if userMine.files >= maxUserFiles || n > maxUserBytes-userMine.bytes {
		return reserveOwnerLimit
	}
	if n > s.maxTotal-s.used || len(s.files)+s.retained+s.pending >= s.maxFiles {
		return reserveStoreFull
	}
	s.pending++
	s.chargeLocked(owner, n, 1)
	return reserveOK
}

func (s *Store) release(owner OwnerHash, n int64) {
	s.mu.Lock()
	s.pending--
	s.chargeLocked(owner, -n, -1)
	s.mu.Unlock()
}

func (s *Store) reserveExtra(owner OwnerHash, n int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.owners[owner]
	uu := s.users[owner.userHash]
	maxUserBytes, _ := s.effectiveUserLimitsLocked()
	if n <= 0 || n > s.maxTotal-s.used || u == nil || n > s.maxOwnerBytes-u.bytes || uu == nil || n > maxUserBytes-uu.bytes {
		return false
	}
	s.chargeLocked(owner, n, 0)
	return true
}

func (s *Store) releaseExtra(owner OwnerHash, n int64) {
	s.mu.Lock()
	s.chargeLocked(owner, -n, 0)
	s.mu.Unlock()
}

func (s *Store) chargeLocked(owner OwnerHash, bytes int64, files int) {
	s.used += bytes
	u := s.owners[owner]
	if u == nil {
		u = &ownerUsage{}
		s.owners[owner] = u
	}
	u.bytes += bytes
	u.files += files
	if u.bytes == 0 && u.files == 0 {
		delete(s.owners, owner)
	}

	uu := s.users[owner.userHash]
	if uu == nil {
		uu = &ownerUsage{}
		s.users[owner.userHash] = uu
	}
	uu.bytes += bytes
	uu.files += files
	if uu.bytes == 0 && uu.files == 0 {
		delete(s.users, owner.userHash)
	}
}

func (s *Store) commit(owner OwnerHash, data []byte, filename string, reserved int64) (string, *storedFile, bool) {
	id, errID := newFileID()
	if errID != nil {
		return "", nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.sweepLocked(now)
	if len(s.files)+s.retained >= s.maxFiles {
		return "", nil, false
	}
	if _, exists := s.files[id]; exists {
		return "", nil, false
	}
	entry := &storedFile{
		owner:    owner,
		data:     data,
		size:     int64(cap(data)),
		filename: filename,
		created:  now,
		expires:  now.Add(s.ttl),
	}
	s.files[id] = entry
	s.pending--
	s.chargeLocked(owner, entry.size-reserved, 0)
	s.scheduleLocked()
	return id, entry, true
}

// Acquire returns the bytes of a live file owned by the caller together with an
// idempotent release lease. Deleting or expiring a leased file unlinks its ID
// immediately, while owner and global memory quotas are refunded only after the
// last active lease is released.
func (s *Store) Acquire(owner OwnerHash, hasOwner bool, id string) ([]byte, func(), bool) {
	data, _, release, ok := s.AcquireWithFilename(owner, hasOwner, id)
	return data, release, ok
}

// AcquireWithFilename behaves like Acquire and also returns the sanitized
// filename originally supplied during upload.
func (s *Store) AcquireWithFilename(owner OwnerHash, hasOwner bool, id string) ([]byte, string, func(), bool) {
	if s == nil || !hasOwner || !validStoreFileID(id) {
		return nil, "", nil, false
	}
	s.mu.Lock()
	entry := s.files[id]
	if entry == nil || !entry.owner.matches(owner) {
		s.mu.Unlock()
		return nil, "", nil, false
	}
	if !s.now().Before(entry.expires) {
		s.removeLocked(id)
		s.mu.Unlock()
		return nil, "", nil, false
	}
	entry.refs++
	data := entry.data
	filename := entry.filename
	s.mu.Unlock()
	return data, filename, sync.OnceFunc(func() {
		s.releaseLease(entry)
	}), true
}

func (s *Store) releaseLease(entry *storedFile) {
	if s == nil || entry == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry.refs <= 0 {
		return
	}
	entry.refs--
	if entry.refs == 0 && entry.removed {
		s.retained--
		entry.data = nil
		s.chargeLocked(entry.owner, -entry.size, -1)
	}
}

// HasFile reports whether id currently refers to a live, unexpired file owned
// by the authenticated caller.
func (s *Store) HasFile(owner OwnerHash, hasOwner bool, id string) bool {
	if s == nil || !hasOwner || !validStoreFileID(id) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.files[id]
	if entry == nil || !entry.owner.matches(owner) {
		return false
	}
	if !s.now().Before(entry.expires) {
		s.removeLocked(id)
		return false
	}
	return true
}

// Lookup returns the bytes of a live file owned by the caller without holding a
// request lease. Request forwarding paths should use Acquire instead.
func (s *Store) Lookup(owner OwnerHash, hasOwner bool, id string) ([]byte, bool) {
	if s == nil || !hasOwner || !validStoreFileID(id) {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.files[id]
	if entry == nil || !entry.owner.matches(owner) {
		return nil, false
	}
	if !s.now().Before(entry.expires) {
		s.removeLocked(id)
		return nil, false
	}
	return entry.data, true
}

// Delete handles DELETE /v1/files/:file_id. Files owned by another caller are
// reported as not found.
func (s *Store) Delete(c *gin.Context, owner OwnerHash, hasOwner bool) {
	if !hasOwner {
		writeFileError(c, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "", "Authenticated caller identity is required")
		return
	}
	if s == nil {
		writeFileError(c, http.StatusNotFound, "invalid_request_error", "file_not_found", "file_id", "No such File object")
		return
	}
	id := c.Param("file_id")
	deleted := false
	if validStoreFileID(id) {
		s.mu.Lock()
		s.sweepLocked(s.now())
		if entry := s.files[id]; entry != nil && entry.owner.matches(owner) {
			s.removeLocked(id)
			deleted = true
		}
		s.mu.Unlock()
	}
	if !deleted {
		writeFileError(c, http.StatusNotFound, "invalid_request_error", "file_not_found", "file_id", "No such File object")
		return
	}
	doc := ojson.NewDocString(`{"id":"","object":"file","deleted":true}`)
	if errSet := doc.Set("id", id); errSet != nil {
		writeFileError(c, http.StatusInternalServerError, "server_error", "", "", "Failed to build response")
		return
	}
	c.Data(http.StatusOK, "application/json", doc.Bytes())
}

func (s *Store) removeLocked(id string) {
	if entry := s.files[id]; entry != nil {
		delete(s.files, id)
		entry.removed = true
		if entry.refs == 0 {
			entry.data = nil
			s.chargeLocked(entry.owner, -entry.size, -1)
		} else {
			s.retained++
		}
	}
}

func (s *Store) sweepLocked(now time.Time) {
	for id, entry := range s.files {
		if !now.Before(entry.expires) {
			s.removeLocked(id)
		}
	}
}

func (s *Store) scheduleLocked() {
	if s.stopped || s.timer != nil || len(s.files) == 0 {
		return
	}
	var next time.Time
	for _, entry := range s.files {
		if next.IsZero() || entry.expires.Before(next) {
			next = entry.expires
		}
	}
	s.timer = time.AfterFunc(next.Sub(s.now())+sweepTimerSlack, s.onTimer)
}

func (s *Store) onTimer() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.timer = nil
	s.sweepLocked(s.now())
	s.scheduleLocked()
}

func newFileID() (string, error) {
	var b [fileIDRandomBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fileIDPrefix + hex.EncodeToString(b[:]), nil
}

func validStoreFileID(id string) bool {
	if len(id) != len(fileIDPrefix)+2*fileIDRandomBytes || !strings.HasPrefix(id, fileIDPrefix) {
		return false
	}
	for _, ch := range id[len(fileIDPrefix):] {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}

func sanitizeFilename(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return -1
		}
		return r
	}, name)
	for len(name) > maxFilenameBytes {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return defaultFilename
	}
	// Detach from any larger multipart header backing allocation.
	return strings.Clone(name)
}

func writeFileError(c *gin.Context, status int, errType, code, param, message string) {
	doc := ojson.NewDocString(`{"error":{"message":"","type":"","param":null,"code":null}}`)
	_ = doc.Set("error.message", message)
	_ = doc.Set("error.type", errType)
	if param != "" {
		_ = doc.Set("error.param", param)
	}
	if code != "" {
		_ = doc.Set("error.code", code)
	}
	c.Data(status, "application/json", doc.Bytes())
	c.Abort()
}

// MP4 validation walks ISO BMFF boxes. It accepts both faststart (moov before
// mdat) and non-faststart layouts and requires at least one video track.

var mp4Brands = map[string]bool{
	"isom": true, "iso2": true, "iso3": true, "iso4": true, "iso5": true, "iso6": true,
	"iso7": true, "iso8": true, "iso9": true, "mp41": true, "mp42": true, "avc1": true,
	"M4V ": true, "dash": true,
}

type mp4Box struct {
	typ  string
	body []byte
}

func nextBox(b []byte) (mp4Box, int, error) {
	if len(b) < 8 {
		return mp4Box{}, 0, errors.New("truncated box header")
	}
	size := uint64(binary.BigEndian.Uint32(b[0:4]))
	typ := string(b[4:8])
	for i := range 4 {
		if typ[i] < 0x20 || typ[i] > 0x7e {
			return mp4Box{}, 0, errors.New("invalid box type")
		}
	}
	header := uint64(8)
	switch size {
	case 0:
		size = uint64(len(b))
	case 1:
		if len(b) < 16 {
			return mp4Box{}, 0, errors.New("truncated box header")
		}
		size = binary.BigEndian.Uint64(b[8:16])
		header = 16
	}
	if size < header || size > uint64(len(b)) {
		return mp4Box{}, 0, errors.New("invalid or truncated box size")
	}
	return mp4Box{typ: typ, body: b[header:size]}, int(size), nil
}

func childBoxes(b []byte, visit func(mp4Box) error) error {
	for len(b) > 0 {
		box, n, err := nextBox(b)
		if err != nil {
			return err
		}
		if errVisit := visit(box); errVisit != nil {
			return errVisit
		}
		b = b[n:]
	}
	return nil
}

// ValidateMP4 checks that data is a valid ISO BMFF MP4 container carrying a video track.
func ValidateMP4(data []byte) error {
	var boxes []mp4Box
	if err := childBoxes(data, func(box mp4Box) error {
		if len(boxes) >= 4096 {
			return errors.New("too many top-level MP4 boxes")
		}
		boxes = append(boxes, box)
		return nil
	}); err != nil {
		return err
	}
	if len(boxes) == 0 || boxes[0].typ != "ftyp" {
		return errors.New("missing ftyp box")
	}
	ftyp := boxes[0].body
	if len(ftyp) < 8 || (len(ftyp)-8)%4 != 0 {
		return errors.New("invalid ftyp box")
	}
	branded := mp4Brands[string(ftyp[0:4])]
	for i := 8; i+4 <= len(ftyp) && !branded; i += 4 {
		branded = mp4Brands[string(ftyp[i:i+4])]
	}
	if !branded {
		return errors.New("unsupported brand")
	}
	var moov []byte
	moovCount, mdatCount := 0, 0
	for _, box := range boxes[1:] {
		switch box.typ {
		case "ftyp":
			return errors.New("duplicate ftyp box")
		case "moov":
			moovCount++
			moov = box.body
		case "mdat":
			mdatCount++
		}
	}
	if moovCount != 1 {
		return errors.New("expected exactly one moov box")
	}
	if mdatCount == 0 {
		return errors.New("missing mdat box")
	}
	hasVideo := false
	errVideo := childBoxes(moov, func(trak mp4Box) error {
		if trak.typ != "trak" {
			return nil
		}
		return childBoxes(trak.body, func(mdia mp4Box) error {
			if mdia.typ != "mdia" {
				return nil
			}
			return childBoxes(mdia.body, func(hdlr mp4Box) error {
				if hdlr.typ == "hdlr" && len(hdlr.body) >= 12 && string(hdlr.body[8:12]) == "vide" {
					hasVideo = true
				}
				return nil
			})
		})
	})
	if errVideo != nil {
		return errVideo
	}
	if !hasVideo {
		return errors.New("missing video track")
	}
	return nil
}
