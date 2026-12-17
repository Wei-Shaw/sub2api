package openaivideo

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

func init() { gin.SetMode(gin.TestMode) }

type testCaller struct {
	userID   int64
	apiKeyID int64
	secret   string
}

var (
	alice = testCaller{userID: 101, apiKeyID: 1, secret: "sk-alice"}
	bob   = testCaller{userID: 202, apiKeyID: 2, secret: "sk-bob"}

	fixtureOnce sync.Once
	fixtures    map[string][]byte
	fixtureErr  error
)

func (tc testCaller) owner() (OwnerHash, bool) {
	return DeriveOwnerHash(tc.userID, tc.apiKeyID, tc.secret)
}

func mp4TestBox(typ string, body ...[]byte) []byte {
	joined := bytes.Join(body, nil)
	out := make([]byte, 8, 8+len(joined))
	out = append(out, joined...)
	binary.BigEndian.PutUint32(out[:4], uint32(len(out)))
	copy(out[4:8], typ)
	return out
}

func mp4Fixtures(t *testing.T) map[string][]byte {
	t.Helper()
	ftyp := mp4TestBox("ftyp", []byte("isom\x00\x00\x02\x00isommp42"))
	track := func(handler string) []byte {
		hdlr := mp4TestBox("hdlr", make([]byte, 8), []byte(handler), make([]byte, 13))
		return mp4TestBox("moov", mp4TestBox("trak", mp4TestBox("mdia", hdlr)))
	}
	mdat := mp4TestBox("mdat", bytes.Repeat([]byte{0xA5}, 4096))
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	return map[string][]byte{
		"faststart":    join(ftyp, track("vide"), mdat),
		"nonfaststart": join(ftyp, mdat, track("vide")),
		"audio":        join(ftyp, track("soun"), mdat),
	}
}

func ffmpegFixtures(t *testing.T) map[string][]byte {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	fixtureOnce.Do(func() {
		dir, err := os.MkdirTemp("", "openaivideo-fixtures-")
		if err != nil {
			fixtureErr = err
			return
		}
		defer func() { _ = os.RemoveAll(dir) }()
		video := []string{"-f", "lavfi", "-i", "testsrc=size=64x48:rate=10:duration=1", "-pix_fmt", "yuv420p", "-c:v", "mpeg4"}
		runs := map[string][]string{
			"faststart":    append(append([]string{}, video...), "-movflags", "+faststart"),
			"nonfaststart": append([]string{}, video...),
			"audio":        {"-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-c:a", "aac"},
		}
		fixtures = map[string][]byte{}
		for name, args := range runs {
			out := filepath.Join(dir, name+".mp4")
			full := append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)
			full = append(full, "-f", "mp4", out)
			if output, errRun := exec.Command("ffmpeg", full...).CombinedOutput(); errRun != nil {
				fixtureErr = fmt.Errorf("ffmpeg %s: %v: %s", name, errRun, output)
				return
			}
			data, errRead := os.ReadFile(out)
			if errRead != nil {
				fixtureErr = errRead
				return
			}
			fixtures[name] = data
		}
	})
	if fixtureErr != nil {
		t.Fatalf("build fixtures: %v", fixtureErr)
	}
	return fixtures
}

func topLevelTypes(t *testing.T, data []byte) []string {
	t.Helper()
	var types []string
	if err := childBoxes(data, func(b mp4Box) error {
		types = append(types, b.typ)
		return nil
	}); err != nil {
		t.Fatalf("parse boxes: %v", err)
	}
	return types
}

func indexOf(list []string, v string) int {
	for i, s := range list {
		if s == v {
			return i
		}
	}
	return -1
}

type formPart struct {
	field, filename string
	data            []byte
}

func multipartBody(t *testing.T, parts ...formPart) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, p := range parts {
		var (
			dst io.Writer
			err error
		)
		if p.filename != "" {
			dst, err = w.CreateFormFile(p.field, p.filename)
		} else {
			dst, err = w.CreateFormField(p.field)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err = dst.Write(p.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, w.FormDataContentType()
}

func ctxForReq(req *http.Request) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	if req == nil {
		req = httptest.NewRequest(http.MethodGet, "/", nil)
	}
	c.Request = req
	return c, rec
}

func doUpload(t *testing.T, s *Store, caller testCaller, parts ...formPart) *httptest.ResponseRecorder {
	t.Helper()
	body, ctype := multipartBody(t, parts...)
	req := httptest.NewRequest(http.MethodPost, "/v1/files", body)
	req.Header.Set("Content-Type", ctype)
	c, rec := ctxForReq(req)
	owner, ok := caller.owner()
	s.Upload(c, owner, ok)
	return rec
}

func doDelete(s *Store, caller testCaller, fileID string) *httptest.ResponseRecorder {
	c, rec := ctxForReq(httptest.NewRequest(http.MethodDelete, "/v1/files/"+fileID, nil))
	c.Params = gin.Params{{Key: "file_id", Value: fileID}}
	owner, ok := caller.owner()
	s.Delete(c, owner, ok)
	return rec
}

func lookup(s *Store, caller testCaller, fileID string) ([]byte, bool) {
	owner, ok := caller.owner()
	return s.Lookup(owner, ok, fileID)
}

func videoParts(data []byte) []formPart {
	return []formPart{
		{field: "purpose", data: []byte("user_data")},
		{field: "file", filename: "clip.mp4", data: data},
	}
}

func uploadOK(t *testing.T, s *Store, caller testCaller, data []byte) string {
	t.Helper()
	rec := doUpload(t, s, caller, videoParts(data)...)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload status %d: %s", rec.Code, rec.Body.String())
	}
	fileID := ojson.GetBytes(rec.Body.Bytes(), "id").String()
	if !validStoreFileID(fileID) {
		t.Fatalf("invalid id %q", fileID)
	}
	return fileID
}

func expectError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d: %s", rec.Code, status, rec.Body.String())
	}
	body := rec.Body.Bytes()
	if !ojson.ValidBytes(body) {
		t.Fatalf("invalid JSON error body: %s", body)
	}
	if got := ojson.GetBytes(body, "error.code").String(); got != code {
		t.Fatalf("error.code = %q, want %q: %s", got, code, body)
	}
	if ojson.GetBytes(body, "error.message").String() == "" || ojson.GetBytes(body, "error.type").String() == "" {
		t.Fatalf("error body missing message/type: %s", body)
	}
}

func usedBytes(s *Store) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeClock) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

func (f *fakeClock) add(d time.Duration) {
	f.mu.Lock()
	f.t = f.t.Add(d)
	f.mu.Unlock()
}

func withClock(s *Store) *fakeClock {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	s.now = clk.now
	return clk
}

func TestFixturesHaveExpectedLayouts(t *testing.T) {
	fx := mp4Fixtures(t)
	fast, slow := topLevelTypes(t, fx["faststart"]), topLevelTypes(t, fx["nonfaststart"])
	if indexOf(fast, "moov") > indexOf(fast, "mdat") {
		t.Fatalf("faststart fixture has moov after mdat: %v", fast)
	}
	if indexOf(slow, "moov") < indexOf(slow, "mdat") {
		t.Fatalf("non-faststart fixture has moov before mdat: %v", slow)
	}
}

func TestFFmpegFixturesValidate(t *testing.T) {
	fx := ffmpegFixtures(t)
	for _, layout := range []string{"faststart", "nonfaststart"} {
		if err := ValidateMP4(fx[layout]); err != nil {
			t.Fatalf("%s: %v", layout, err)
		}
	}
	if err := ValidateMP4(fx["audio"]); err == nil {
		t.Fatal("audio-only ffmpeg output accepted")
	}
	s := NewStore()
	defer s.Stop()
	if got, ok := lookup(s, alice, uploadOK(t, s, alice, fx["nonfaststart"])); !ok || !bytes.Equal(got, fx["nonfaststart"]) {
		t.Fatal("ffmpeg upload round trip failed")
	}
}

func TestUploadLookupDeleteRoundTrip(t *testing.T) {
	fx := mp4Fixtures(t)
	for _, layout := range []string{"faststart", "nonfaststart"} {
		t.Run(layout, func(t *testing.T) {
			s := NewStore()
			clk := withClock(s)
			defer s.Stop()
			data := fx[layout]
			rec := doUpload(t, s, alice, formPart{field: "file", filename: "../../etc/clip.mp4", data: data}, formPart{field: "purpose", data: []byte("user_data")})
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			body := rec.Body.Bytes()
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("content-type %q", ct)
			}
			get := func(path string) ojson.Result { return ojson.GetBytes(body, path) }
			id := get("id").String()
			if !validStoreFileID(id) || get("object").String() != "file" || get("purpose").String() != "user_data" ||
				get("bytes").Int() != int64(len(data)) || get("filename").String() != "clip.mp4" ||
				get("created_at").Int() != clk.now().Unix() || get("expires_at").Int() != clk.now().Add(DefaultTTL).Unix() ||
				get("status").String() != "processed" {
				t.Fatalf("unexpected response: %s", body)
			}
			if strings.Contains(string(body), "/") {
				t.Fatalf("response must not expose paths or URLs: %s", body)
			}
			got, ok := lookup(s, alice, id)
			if !ok || !bytes.Equal(got, data) {
				t.Fatalf("lookup mismatch ok=%v len=%d want %d", ok, len(got), len(data))
			}
			del := doDelete(s, alice, id)
			if del.Code != http.StatusOK || ojson.GetBytes(del.Body.Bytes(), "id").String() != id ||
				ojson.GetBytes(del.Body.Bytes(), "object").String() != "file" || !ojson.GetBytes(del.Body.Bytes(), "deleted").Bool() {
				t.Fatalf("delete response %d: %s", del.Code, del.Body.String())
			}
			if _, ok = lookup(s, alice, id); ok {
				t.Fatal("lookup succeeded after delete")
			}
			expectError(t, doDelete(s, alice, id), http.StatusNotFound, "file_not_found")
			if u := usedBytes(s); u != 0 {
				t.Fatalf("used = %d after delete", u)
			}
		})
	}
}

func TestIdentityFailsClosedAndIsolatesOwners(t *testing.T) {
	fx := mp4Fixtures(t)
	s := NewStore()
	defer s.Stop()
	id := uploadOK(t, s, alice, fx["faststart"])

	for _, invalid := range []testCaller{
		{},
		{userID: alice.userID, apiKeyID: alice.apiKeyID},
		{userID: alice.userID, secret: alice.secret},
		{apiKeyID: alice.apiKeyID, secret: alice.secret},
	} {
		expectError(t, doUpload(t, s, invalid, videoParts(fx["faststart"])...), http.StatusUnauthorized, "invalid_api_key")
		if _, ok := lookup(s, invalid, id); ok {
			t.Fatalf("lookup succeeded for %+v", invalid)
		}
		expectError(t, doDelete(s, invalid, id), http.StatusUnauthorized, "invalid_api_key")
	}

	for _, other := range []testCaller{
		bob,
		{userID: alice.userID, apiKeyID: 99, secret: alice.secret},
		{userID: 999, apiKeyID: alice.apiKeyID, secret: alice.secret},
		{userID: alice.userID, apiKeyID: alice.apiKeyID, secret: "sk-other"},
	} {
		if _, ok := lookup(s, other, id); ok {
			t.Fatalf("lookup leaked to %+v", other)
		}
		expectError(t, doDelete(s, other, id), http.StatusNotFound, "file_not_found")
	}

	if _, ok := lookup(s, alice, id); !ok {
		t.Fatal("owner lost access")
	}
}

func TestUploadRejectsInvalidRequests(t *testing.T) {
	fx := mp4Fixtures(t)
	mp4 := fx["faststart"]
	truncated := mp4[:len(mp4)/2]
	noMoov := append([]byte{}, mp4[:binary.BigEndian.Uint32(mp4[:4])]...)
	noMoov = append(noMoov, 0, 0, 0, 8, 'm', 'd', 'a', 't')
	cases := []struct {
		name   string
		parts  []formPart
		status int
		code   string
	}{
		{"wrong purpose", []formPart{{field: "purpose", data: []byte("assistants")}, {field: "file", filename: "a.mp4", data: mp4}}, http.StatusBadRequest, "invalid_purpose"},
		{"oversized purpose", []formPart{{field: "purpose", data: bytes.Repeat([]byte("x"), 1000)}, {field: "file", filename: "a.mp4", data: mp4}}, http.StatusBadRequest, "invalid_multipart"},
		{"missing purpose", []formPart{{field: "file", filename: "a.mp4", data: mp4}}, http.StatusBadRequest, "invalid_multipart"},
		{"missing file", []formPart{{field: "purpose", data: []byte("user_data")}}, http.StatusBadRequest, "invalid_multipart"},
		{"empty file", videoParts(nil), http.StatusBadRequest, "missing_file"},
		{"duplicate file", append(videoParts(mp4), formPart{field: "file", filename: "b.mp4", data: mp4}), http.StatusBadRequest, "invalid_multipart"},
		{"duplicate purpose", append(videoParts(mp4), formPart{field: "purpose", data: []byte("user_data")}), http.StatusBadRequest, "invalid_multipart"},
		{"extra field", append(videoParts(mp4), formPart{field: "expires_after", data: []byte("1")}), http.StatusBadRequest, "invalid_multipart"},
		{"not mp4", videoParts([]byte("definitely not a video file at all")), http.StatusBadRequest, "invalid_file_format"},
		{"truncated mp4", videoParts(truncated), http.StatusBadRequest, "invalid_file_format"},
		{"audio only mp4", videoParts(fx["audio"]), http.StatusBadRequest, "invalid_file_format"},
		{"missing moov", videoParts(noMoov), http.StatusBadRequest, "invalid_file_format"},
	}
	s := NewStore()
	defer s.Stop()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expectError(t, doUpload(t, s, alice, tc.parts...), tc.status, tc.code)
			if u := usedBytes(s); u != 0 {
				t.Fatalf("reservation leaked: used = %d", u)
			}
		})
	}

	t.Run("not multipart", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/files", strings.NewReader(`{"purpose":"user_data"}`))
		req.Header.Set("Content-Type", "application/json")
		c, rec := ctxForReq(req)
		owner, ok := alice.owner()
		s.Upload(c, owner, ok)
		expectError(t, rec, http.StatusBadRequest, "invalid_multipart")
		if rec.Header().Get("Connection") != "close" {
			t.Fatal("expected Connection: close for unread body")
		}
	})
}

func TestUploadSizeAndQuotaLimits(t *testing.T) {
	fx := mp4Fixtures(t)
	mp4 := fx["faststart"]
	s := newStore(int64(len(mp4)), 1<<30, 16, time.Minute)
	defer s.Stop()
	uploadOK(t, s, alice, mp4)
	padded := append(append([]byte{}, mp4...), 0, 0, 0, 8, 'f', 'r', 'e', 'e')
	rec := doUpload(t, s, alice, videoParts(padded)...)
	expectError(t, rec, http.StatusRequestEntityTooLarge, "file_too_large")
	if rec.Header().Get("Connection") != "close" {
		t.Fatal("expected Connection: close on oversized upload")
	}
	if u := usedBytes(s); u != int64(len(mp4)) {
		t.Fatalf("used = %d, want %d", u, len(mp4))
	}
}

func startStreamingUpload(t *testing.T, s *Store, caller testCaller, data []byte) func() *httptest.ResponseRecorder {
	t.Helper()
	body, ctype := multipartBody(t, videoParts(data)...)
	pr, pw := io.Pipe()
	req := httptest.NewRequest(http.MethodPost, "/v1/files", pr)
	req.ContentLength = -1
	req.Header.Set("Content-Type", ctype)
	c, rec := ctxForReq(req)
	owner, ok := caller.owner()
	done := make(chan struct{})
	go func() {
		s.Upload(c, owner, ok)
		close(done)
	}()
	raw := body.Bytes()
	if _, err := pw.Write(raw[:10]); err != nil {
		t.Fatal(err)
	}
	return func() *httptest.ResponseRecorder {
		if _, err := pw.Write(raw[10:]); err != nil {
			t.Fatal(err)
		}
		if err := pw.Close(); err != nil {
			t.Fatal(err)
		}
		<-done
		return rec
	}
}

func TestOwnerAndGlobalQuotasCountInFlightAndDrain(t *testing.T) {
	mp4 := mp4Fixtures(t)["nonfaststart"]
	s := newStore(1<<20, 2<<20, 2, time.Minute)
	s.maxOwnerBytes = 1<<20 + 512
	s.maxOwnerFiles = 1
	clk := withClock(s)
	defer s.Stop()

	finish := startStreamingUpload(t, s, alice, mp4)
	expectError(t, doUpload(t, s, alice, videoParts(mp4)...), http.StatusTooManyRequests, "video_storage_quota_exceeded")
	bobID := uploadOK(t, s, bob, mp4)
	expectError(t, doUpload(t, s, testCaller{userID: 303, apiKeyID: 3, secret: "sk-carol"}, videoParts(mp4)...), http.StatusServiceUnavailable, "video_storage_full")

	if rec := finish(); rec.Code != http.StatusOK {
		t.Fatalf("streamed upload: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doDelete(s, bob, bobID); rec.Code != http.StatusOK {
		t.Fatalf("delete bob: %d", rec.Code)
	}
	clk.add(time.Minute)
	s.Stop()
	s.onTimer()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used != 0 || s.pending != 0 || len(s.owners) != 0 || len(s.files) != 0 {
		t.Fatalf("not drained: used=%d pending=%d owners=%d files=%d", s.used, s.pending, len(s.owners), len(s.files))
	}
}

func TestParallelOwnersStayWithinQuota(t *testing.T) {
	mp4 := mp4Fixtures(t)["faststart"]
	body, _ := multipartBody(t, videoParts(mp4)...)
	s := newStore(int64(body.Len()), 1<<30, 1024, time.Minute)
	s.maxOwnerFiles = 3
	defer s.Stop()
	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	okCount := map[int64]int{}
	for i := range 24 {
		who := alice
		if i%2 == 1 {
			who = bob
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := doUpload(t, s, who, videoParts(mp4)...)
			if rec.Code != http.StatusOK && rec.Code != http.StatusTooManyRequests {
				t.Errorf("unexpected status %d", rec.Code)
			}
			mu.Lock()
			if rec.Code == http.StatusOK {
				okCount[who.apiKeyID]++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if okCount[alice.apiKeyID] != 3 || okCount[bob.apiKeyID] != 3 {
		t.Fatalf("each owner should store exactly its quota: %v", okCount)
	}
}

func TestSanitizeFilenameAndDetachesLongBackingBuffer(t *testing.T) {
	for _, prefix := range []string{"", "dir/"} {
		want := strings.Repeat("a", maxFilenameBytes-len("界")) + "界"
		input := prefix + want + strings.Repeat("界", 1024)
		got := sanitizeFilename(input)
		if got != want {
			t.Fatalf("sanitized filename = %q, want %q", got, want)
		}
		if reflect.ValueOf(got).Pointer() == reflect.ValueOf(input[len(prefix):]).Pointer() {
			t.Errorf("sanitized filename retained original storage for prefix %q", prefix)
		}
	}
	cases := map[string]string{
		"clip.mp4":         "clip.mp4",
		"../../etc/passwd": "passwd",
		`C:\Users\x\v.mp4`: "v.mp4",
		"a\x00b\nc.mp4":    "abc.mp4",
		"":                 defaultFilename,
		"..":               defaultFilename,
		"dir/":             defaultFilename,
	}
	for in, want := range cases {
		if got := sanitizeFilename(in); got != want {
			t.Errorf("sanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUploadDoesNotTouchDiskAndRejectsHostileMP4(t *testing.T) {
	fx := mp4Fixtures(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	s := NewStore()
	defer s.Stop()
	uploadOK(t, s, alice, fx["nonfaststart"])
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("upload wrote %d temp entries", len(entries))
	}

	ftyp := []byte{0, 0, 0, 16, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 2, 0}
	huge := append(append([]byte{}, ftyp...), 0, 0, 0, 1, 'm', 'd', 'a', 't', 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff)
	tiny := append(append([]byte{}, ftyp...), 0, 0, 0, 4, 'm', 'o', 'o', 'v')
	badBrand := []byte{0, 0, 0, 16, 'f', 't', 'y', 'p', 'q', 't', ' ', ' ', 0, 0, 0, 0}
	random := make([]byte, 4096)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"empty":           nil,
		"huge largesize":  huge,
		"undersized box":  tiny,
		"quicktime brand": badBrand,
		"random":          random,
		"ftyp only":       ftyp,
	} {
		if err := ValidateMP4(data); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestAcquireLeaseRetainsQuotaUntilReleased(t *testing.T) {
	mp4 := mp4Fixtures(t)["faststart"]
	body, _ := multipartBody(t, videoParts(mp4)...)
	budget := int64(body.Len())
	s := newStore(budget, budget+64, 1, time.Minute)
	s.maxOwnerBytes = budget + 64
	s.maxOwnerFiles = 1
	defer s.Stop()

	id := uploadOK(t, s, alice, mp4)
	owner, ownerOK := alice.owner()
	if !s.HasFile(owner, ownerOK, id) {
		t.Fatal("HasFile() = false before delete")
	}

	data, release, ok := s.Acquire(owner, ownerOK, id)
	if !ok || len(data) != len(mp4) {
		t.Fatalf("Acquire() ok=%v len=%d, want %d", ok, len(data), len(mp4))
	}

	// Deleting an in-flight file unlinks the ID immediately, but must not refund
	// owner/global quota while the request lease still retains the backing slice.
	if rec := doDelete(s, alice, id); rec.Code != http.StatusOK {
		t.Fatalf("delete leased file: %d %s", rec.Code, rec.Body.String())
	}
	if s.HasFile(owner, true, id) {
		t.Fatal("HasFile() = true after delete")
	}
	if _, _, ok := s.Acquire(owner, true, id); ok {
		t.Fatal("Acquire() succeeded after delete")
	}
	expectError(t, doDelete(s, alice, id), http.StatusNotFound, "file_not_found")
	expectError(t, doUpload(t, s, alice, videoParts(mp4)...), http.StatusTooManyRequests, "video_storage_quota_exceeded")
	expectError(t, doUpload(t, s, bob, videoParts(mp4)...), http.StatusServiceUnavailable, "video_storage_full")

	// Releasing the lease (idempotently) refunds quota and allows new uploads.
	release()
	release()

	newID := uploadOK(t, s, alice, mp4)
	if rec := doDelete(s, alice, newID); rec.Code != http.StatusOK {
		t.Fatalf("delete replacement: %d", rec.Code)
	}
}

func TestUploadTotalTimeoutReleasesReservationOnTricklingStream(t *testing.T) {
	mp4 := mp4Fixtures(t)["faststart"]
	s := newStore(1<<20, 1<<20, 2, time.Minute)
	s.uploadTimeout = 80 * time.Millisecond
	defer s.Stop()

	gin.SetMode(gin.TestMode)
	router := gin.New()
	owner, ownerOK := alice.owner()
	router.POST("/v1/files", func(c *gin.Context) {
		s.Upload(c, owner, ownerOK)
	})
	srv := httptest.NewServer(router)
	defer srv.Close()

	pr, pw := io.Pipe()
	boundary := "trickleboundary12345"
	go func() {
		defer func() { _ = pw.Close() }()
		header := "--" + boundary + "\r\n" +
			"Content-Disposition: form-data; name=\"purpose\"\r\n\r\nuser_data\r\n" +
			"--" + boundary + "\r\n" +
			"Content-Disposition: form-data; name=\"file\"; filename=\"clip.mp4\"\r\n" +
			"Content-Type: video/mp4\r\n\r\n"
		_, _ = pw.Write([]byte(header))
		for range 30 {
			time.Sleep(15 * time.Millisecond)
			if _, err := pw.Write([]byte("0123456789abcdef")); err != nil {
				return
			}
		}
	}()

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/files", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)

	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{}}
	resp, err := client.Do(req)
	if err == nil {
		bodyBytes, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusRequestTimeout {
			t.Fatalf("trickling upload status = %d, want 408 (%s)", resp.StatusCode, string(bodyBytes))
		}
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		used, pending := s.used, s.pending
		s.mu.Unlock()
		if used == 0 && pending == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.mu.Lock()
	used, pending := s.used, s.pending
	s.mu.Unlock()
	if used != 0 || pending != 0 {
		t.Fatalf("reservation leaked after upload timeout: used=%d pending=%d", used, pending)
	}
	_ = uploadOK(t, s, alice, mp4)
}

func TestAggregateUserQuotaAcrossMultipleAPIKeys(t *testing.T) {
	mp4 := mp4Fixtures(t)["faststart"]
	body, _ := multipartBody(t, videoParts(mp4)...)
	budget := int64(body.Len())

	// Global pool has room for 2 files, while per-owner/per-user limit is 1 file.
	s := newStore(budget, 2*budget+128, 4, time.Minute)
	s.maxOwnerBytes = budget + 64
	s.maxOwnerFiles = 1
	defer s.Stop()

	aliceKey1 := testCaller{userID: 101, apiKeyID: 1, secret: "sk-alice-1"}
	aliceKey2 := testCaller{userID: 101, apiKeyID: 2, secret: "sk-alice-2"}

	id1 := uploadOK(t, s, aliceKey1, mp4)

	// Per-key ownership isolation: aliceKey2 cannot read or delete aliceKey1's file.
	if _, ok := lookup(s, aliceKey2, id1); ok {
		t.Fatal("second API key of same user read first key's file")
	}
	expectError(t, doDelete(s, aliceKey2, id1), http.StatusNotFound, "file_not_found")

	// Aggregate user quota: aliceKey2 cannot bypass Alice's 1-file/bytes cap, while Bob still can stage.
	expectError(t, doUpload(t, s, aliceKey2, videoParts(mp4)...), http.StatusTooManyRequests, "video_storage_quota_exceeded")
	bobID := uploadOK(t, s, bob, mp4)

	// Even if aliceKey1 deletes id1 while an active lease holds it, aliceKey2 remains blocked until lease release.
	owner1, ok1 := aliceKey1.owner()
	_, releaseLease, ok := s.Acquire(owner1, ok1, id1)
	if !ok {
		t.Fatal("Acquire() failed")
	}
	if rec := doDelete(s, aliceKey1, id1); rec.Code != http.StatusOK {
		t.Fatalf("delete id1: %d", rec.Code)
	}
	expectError(t, doUpload(t, s, aliceKey2, videoParts(mp4)...), http.StatusTooManyRequests, "video_storage_quota_exceeded")

	releaseLease()
	id2 := uploadOK(t, s, aliceKey2, mp4)
	_ = doDelete(s, aliceKey2, id2)
	_ = doDelete(s, bob, bobID)
}

func TestSharedWorkingLeaseBoundsConcurrentFrameAndReplayMemory(t *testing.T) {
	s := NewStore()
	s.maxWorking = 1024
	defer s.Stop()

	l1 := s.NewWorkingLease()
	l2 := s.NewWorkingLease()
	if err := l1.AddReadBytes(600); err != nil {
		t.Fatalf("l1.AddReadBytes: %v", err)
	}
	// Overlapping frame allocation while read buffer (600) is still live: 600 + 500 > 1024 -> fails!
	if err := l1.AddFrameBytes(500); err == nil {
		t.Fatal("expected overlapping AddFrameBytes(500) with 600 readHeld to fail against 1024 maxWorking")
	}
	if err := l1.AddFrameBytes(400); err != nil {
		t.Fatalf("l1.AddFrameBytes(400): %v", err)
	}
	if got := s.WorkingUsed(); got != 1000 {
		t.Fatalf("overlapping WorkingUsed = %d, want 1000", got)
	}
	l1.ClearReadBytes() // drops 600 read buffer -> workingUsed == 400
	if err := l1.SetDocBytes(200); err != nil {
		t.Fatalf("l1.SetDocBytes: %v", err)
	}
	if err := l1.AddDocBytes(100); err != nil {
		t.Fatalf("l1.AddDocBytes: %v", err)
	}
	// 400 (frames) + 300 (doc) = 700 held; reserving 400 on l2 must fail with MemoryLimitError (503).
	err := l2.AddReadBytes(400)
	if _, ok := errors.AsType[MemoryLimitError](err); !ok {
		t.Fatalf("l2.AddReadBytes error = %#v, want MemoryLimitError", err)
	}
	l1.ReleaseAll()
	if err := l2.AddReadBytes(400); err != nil {
		t.Fatalf("l2.AddReadBytes after release: %v", err)
	}
	l2.ReleaseAll()
	if used := s.WorkingUsed(); used != 0 {
		t.Fatalf("workingUsed = %d, want 0", used)
	}

	// AcquireWorkingLease bounds concurrent active video_read inspection loops.
	s.maxActiveReads = 2
	slot1, err := s.AcquireWorkingLease()
	if err != nil {
		t.Fatalf("AcquireWorkingLease 1: %v", err)
	}
	slot2, err := s.AcquireWorkingLease()
	if err != nil {
		t.Fatalf("AcquireWorkingLease 2: %v", err)
	}
	if _, err := s.AcquireWorkingLease(); err == nil {
		t.Fatal("expected 3rd AcquireWorkingLease to fail when maxActiveReads == 2")
	}
	slot1.ReleaseAll()
	slot3, err := s.AcquireWorkingLease()
	if err != nil {
		t.Fatalf("AcquireWorkingLease after ReleaseAll: %v", err)
	}
	slot2.ReleaseAll()
	slot3.ReleaseAll()

	// Rejected multipart field returns immediately without draining a stalled remaining body.
	stalledStore := newStore(1<<20, 2<<20, 2, time.Minute)
	stalledStore.SetUploadTimeout(5 * time.Second)
	defer stalledStore.Stop()

	pr, pw := io.Pipe()
	stopPipe := make(chan struct{})
	defer close(stopPipe)
	boundary := "earlyrejectboundary"
	go func() {
		defer func() { _ = pw.Close() }()
		_, _ = pw.Write([]byte("--" + boundary + "\r\nContent-Disposition: form-data; name=\"unexpected\"\r\n\r\nstalled-tail"))
		<-stopPipe
	}()
	stalledReq := httptest.NewRequest(http.MethodPost, "/v1/files", pr)
	stalledReq.ContentLength = -1
	stalledReq.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	stalledCtx, stalledRec := ctxForReq(stalledReq)
	owner, ok := alice.owner()
	start := time.Now()
	stalledStore.Upload(stalledCtx, owner, ok)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("rejected multipart part drained body for %v, want immediate return", elapsed)
	}
	expectError(t, stalledRec, http.StatusBadRequest, "invalid_multipart")
	if stalledRec.Header().Get("Connection") != "close" {
		t.Fatalf("Connection header = %q, want close", stalledRec.Header().Get("Connection"))
	}
}
