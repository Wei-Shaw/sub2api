package service

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"
)

const (
	// Minimum raw image size (16 KiB) worth offloading to /files. Smaller icons
	// remain inline to avoid paying an extra upload round-trip for negligible savings.
	defaultResponsesImageFileOffloadMinBytes = 16 * 1024
	// Safety cap on a single decoded inline image (50 MiB).
	defaultResponsesImageFileOffloadMaxBytes = 50 * 1024 * 1024
	// Maximum concurrent /files uploads per request.
	defaultResponsesImageFileOffloadUploadConcurrency = 4
	// Maximum entries retained in the process-wide LRU file_id cache.
	defaultResponsesImageFileOffloadMaxCacheEntries = 4096
	// Local expiry safety buffer subtracted from upstream expires_at so cached
	// IDs are refreshed proactively before upstream purges them.
	defaultResponsesImageFileOffloadSafetyMargin = time.Hour
	// Fallback local TTL when upstream omits expires_at or rejects expires_after.
	defaultResponsesImageFileOffloadFallbackTTL = 24 * time.Hour
	// Per-upload timeout so a slow /files endpoint fails open instead of stalling a turn.
	defaultResponsesImageFileOffloadUploadTimeout = 30 * time.Second
	// Total cold-upload time budget per request so a large uncached batch or slow
	// /files endpoint fails open cleanly without stalling the turn indefinitely.
	defaultResponsesImageFileOffloadTotalUploadTimeout = 45 * time.Second
	// Maximum bytes read from a /files response body.
	maxResponsesImageFileUploadResponseBytes = 256 * 1024
	// Maximum bytes peeked from a 400/404 Responses error body to detect stale file_ids.
	maxResponsesImageFileErrorPeekBytes = 64 * 1024

	responsesImageFilePurposeUserData = "user_data"
	responsesImageFilePurposeVision   = "vision"
)

var (
	// Overridable in tests.
	responsesImageFileOffloadMinBytes           = defaultResponsesImageFileOffloadMinBytes
	responsesImageFileOffloadTotalUploadTimeout = defaultResponsesImageFileOffloadTotalUploadTimeout
	responsesImageFileOffloadNow                = time.Now

	errResponsesImageUploadRateLimited = errors.New("upstream /files rate limited")
)

type cachedResponsesImageFile struct {
	key       string
	fileID    string
	expiresAt time.Time
}

type openAIResponsesImageFileCache struct {
	mu         sync.Mutex
	maxEntries int
	entries    map[string]*list.Element
	lru        *list.List
	sf         singleflight.Group
}

func newOpenAIResponsesImageFileCache(maxEntries int) *openAIResponsesImageFileCache {
	if maxEntries <= 0 {
		maxEntries = defaultResponsesImageFileOffloadMaxCacheEntries
	}
	return &openAIResponsesImageFileCache{
		maxEntries: maxEntries,
		entries:    make(map[string]*list.Element),
		lru:        list.New(),
	}
}

func (c *openAIResponsesImageFileCache) get(key string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[key]
	if !ok {
		return "", false
	}
	item, ok := elem.Value.(*cachedResponsesImageFile)
	if !ok || !item.expiresAt.After(now) {
		c.lru.Remove(elem)
		delete(c.entries, key)
		return "", false
	}
	c.lru.MoveToFront(elem)
	return item.fileID, true
}

func (c *openAIResponsesImageFileCache) set(key, fileID string, expiresAt time.Time, now time.Time) {
	if key == "" || fileID == "" || !expiresAt.After(now) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		if item, ok := elem.Value.(*cachedResponsesImageFile); ok {
			item.fileID = fileID
			item.expiresAt = expiresAt
			c.lru.MoveToFront(elem)
			return
		}
		c.lru.Remove(elem)
		delete(c.entries, key)
	}
	elem := c.lru.PushFront(&cachedResponsesImageFile{
		key:       key,
		fileID:    fileID,
		expiresAt: expiresAt,
	})
	c.entries[key] = elem
	c.evictLocked(now)
}

func (c *openAIResponsesImageFileCache) delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		c.lru.Remove(elem)
		delete(c.entries, key)
	}
}

func (c *openAIResponsesImageFileCache) evictLocked(now time.Time) {
	// First prune expired entries from the tail.
	for elem := c.lru.Back(); elem != nil && len(c.entries) > c.maxEntries; {
		prev := elem.Prev()
		item, ok := elem.Value.(*cachedResponsesImageFile)
		if !ok || !item.expiresAt.After(now) {
			c.lru.Remove(elem)
			if ok {
				delete(c.entries, item.key)
			}
		}
		elem = prev
	}
	// If still over capacity, evict least-recently-used entries.
	for len(c.entries) > c.maxEntries {
		elem := c.lru.Back()
		if elem == nil {
			break
		}
		c.lru.Remove(elem)
		if item, ok := elem.Value.(*cachedResponsesImageFile); ok {
			delete(c.entries, item.key)
		}
	}
}

func (s *OpenAIGatewayService) getOpenAIResponsesImageFileCache() *openAIResponsesImageFileCache {
	if s == nil {
		return nil
	}
	s.openaiImageFileOffloadOnce.Do(func() {
		if s.openaiImageFileOffloadCache == nil {
			s.openaiImageFileOffloadCache = newOpenAIResponsesImageFileCache(defaultResponsesImageFileOffloadMaxCacheEntries)
		}
	})
	return s.openaiImageFileOffloadCache
}

type parsedInlineImage struct {
	mimeType   string
	ext        string
	b64Payload string
	approxSize int
	sha256     [32]byte
}

func canonicalInlineImageMIME(rawMIME string) (mimeType, ext string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(rawMIME)) {
	case "image/png":
		return "image/png", ".png", true
	case "image/jpeg", "image/jpg":
		return "image/jpeg", ".jpg", true
	case "image/webp":
		return "image/webp", ".webp", true
	case "image/gif":
		return "image/gif", ".gif", true
	default:
		return "", "", false
	}
}

func stripASCIIWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			_ = b.WriteByte(s[i])
		}
	}
	return b.String()
}

// hashNormalizedBase64Image computes a canonical SHA-256 digest and exact decoded
// byte length from a base64 payload without allocating a decoded image buffer.
// On cache hits this avoids decoding tens of megabytes of PNG/JPEG bytes per turn.
func hashNormalizedBase64Image(mimeType, payload string) (digest [32]byte, decodedLen int, ok bool) {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" {
		return digest, 0, false
	}
	normalized := trimmed
	if strings.ContainsAny(trimmed, " \t\r\n") {
		normalized = stripASCIIWhitespace(trimmed)
	}
	unpadded := strings.TrimRight(normalized, "=")
	unpaddedLen := len(unpadded)
	if unpaddedLen == 0 || unpaddedLen%4 == 1 {
		return digest, 0, false
	}

	h := sha256.New()
	_, _ = io.WriteString(h, mimeType)
	_, _ = h.Write([]byte{0})
	_, _ = io.WriteString(h, unpadded)

	rem := unpaddedLen % 4
	decodedLen = (unpaddedLen / 4) * 3
	if rem > 1 {
		decodedLen += rem - 1
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, decodedLen, true
}

func (img *parsedInlineImage) decodeRaw(minBytes, maxBytes int) ([]byte, error) {
	if img == nil {
		return nil, errors.New("nil inline image")
	}
	decoded, err := base64.StdEncoding.DecodeString(img.b64Payload)
	if err != nil {
		cleaned := strings.TrimSpace(img.b64Payload)
		if strings.ContainsAny(cleaned, " \t\r\n") {
			cleaned = stripASCIIWhitespace(cleaned)
		}
		decoded, err = base64.StdEncoding.DecodeString(cleaned)
		if err != nil {
			decoded, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(cleaned, "="))
			if err != nil {
				return nil, fmt.Errorf("decode inline base64 image: %w", err)
			}
		}
	}
	if len(decoded) < minBytes || len(decoded) > maxBytes {
		return nil, fmt.Errorf("decoded inline image size %d outside [%d, %d]", len(decoded), minBytes, maxBytes)
	}
	return decoded, nil
}

// parseInlineImageDataURI inspects a data:image/<type>;base64,<data> URI and
// hashes its canonicalized base64 payload without decoding the raw image bytes.
// Decoding is deferred until an actual /files upload on cache miss.
func parseInlineImageDataURI(uri string, minBytes, maxBytes int) (*parsedInlineImage, bool) {
	trimmed := strings.TrimSpace(uri)
	if len(trimmed) < len("data:image/png;base64,") {
		return nil, false
	}
	if !strings.EqualFold(trimmed[:5], "data:") {
		return nil, false
	}
	commaIdx := strings.IndexByte(trimmed, ',')
	if commaIdx <= 5 {
		return nil, false
	}
	meta := trimmed[5:commaIdx]
	payload := strings.TrimSpace(trimmed[commaIdx+1:])

	parts := strings.Split(meta, ";")
	if len(parts) < 2 {
		return nil, false
	}
	hasBase64 := false
	for _, p := range parts[1:] {
		if strings.EqualFold(strings.TrimSpace(p), "base64") {
			hasBase64 = true
			break
		}
	}
	if !hasBase64 {
		return nil, false
	}
	mimeType, ext, ok := canonicalInlineImageMIME(parts[0])
	if !ok {
		return nil, false
	}

	digest, decodedLen, ok := hashNormalizedBase64Image(mimeType, payload)
	if !ok || decodedLen < minBytes || decodedLen > maxBytes {
		return nil, false
	}
	return &parsedInlineImage{
		mimeType:   mimeType,
		ext:        ext,
		b64Payload: payload,
		approxSize: decodedLen,
		sha256:     digest,
	}, true
}

// isResponsesImageFileOffloadRequest reports whether req targets an OpenAI-compatible
// Responses endpoint that may support /files image offloading. ChatGPT Codex OAuth
// endpoints and sub-paths like /responses/compact are excluded.
func isResponsesImageFileOffloadRequest(req *http.Request) bool {
	if req == nil || req.URL == nil || req.Method != http.MethodPost {
		return false
	}
	if req.GetBody == nil || strings.TrimSpace(req.Header.Get("Content-Encoding")) != "" {
		return false
	}
	if isCodexResponsesUpstreamRequest(req) {
		return false
	}
	path := strings.TrimSuffix(req.URL.Path, "/")
	return strings.HasSuffix(path, "/responses")
}

// deriveResponsesFilesEndpointURL maps .../responses -> .../files (preserving any
// version prefix such as /v1 or /api/paas/v4, and dropping query/fragment).
func deriveResponsesFilesEndpointURL(reqURL *url.URL) (string, bool) {
	if reqURL == nil {
		return "", false
	}
	trimmed := strings.TrimSuffix(reqURL.Path, "/")
	if !strings.HasSuffix(trimmed, "/responses") {
		return "", false
	}
	u := *reqURL
	u.Path = strings.TrimSuffix(trimmed, "/responses") + "/files"
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), true
}

func responsesImageFileCacheKey(accountID int64, filesURL, authHeader string, imgHash [32]byte) string {
	authHash := sha256.Sum256([]byte(strings.TrimSpace(authHeader)))
	h := sha256.New()
	_, _ = h.Write([]byte(strconv.FormatInt(accountID, 10)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(filesURL))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(authHash[:])
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(imgHash[:])
	return hex.EncodeToString(h.Sum(nil))
}

type responsesImageFileUploadRef struct {
	cacheKey string
	fileID   string
}

type responsesImageFileOffloadResult struct {
	originalBody []byte
	usedEntries  []responsesImageFileUploadRef
}

type inlineImageRef struct {
	part     map[string]any
	cacheKey string
}

// collectResponsesInlineImageRefs finds all input_image parts carrying inline base64
// data URIs in a decoded Responses API request body (top-level input items, message
// content arrays, and tool output arrays).
func collectResponsesInlineImageRefs(
	requestBody map[string]any,
	accountID int64,
	filesURL string,
	authHeader string,
	minBytes int,
	maxBytes int,
	maxImages int,
) ([]inlineImageRef, map[string]*parsedInlineImage) {
	input, ok := requestBody["input"]
	if !ok {
		return nil, nil
	}
	items, ok := input.([]any)
	if !ok {
		return nil, nil
	}

	var refs []inlineImageRef
	unique := make(map[string]*parsedInlineImage)

	inspectPart := func(part map[string]any) {
		if part == nil {
			return
		}
		if strings.TrimSpace(stringValue(part["type"])) != "input_image" {
			return
		}
		if strings.TrimSpace(stringValue(part["file_id"])) != "" {
			return
		}
		imageURL, ok := part["image_url"].(string)
		if !ok || !strings.Contains(imageURL, ";base64,") {
			return
		}
		parsed, ok := parseInlineImageDataURI(imageURL, minBytes, maxBytes)
		if !ok {
			return
		}
		key := responsesImageFileCacheKey(accountID, filesURL, authHeader, parsed.sha256)
		if _, exists := unique[key]; !exists {
			if maxImages > 0 && len(unique) >= maxImages {
				return
			}
			unique[key] = parsed
		}
		refs = append(refs, inlineImageRef{
			part:     part,
			cacheKey: key,
		})
	}

	inspectSlice := func(raw any) {
		slice, ok := raw.([]any)
		if !ok {
			return
		}
		for _, elem := range slice {
			if m, ok := elem.(map[string]any); ok {
				inspectPart(m)
			}
		}
	}

	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		inspectPart(item)
		if content, exists := item["content"]; exists {
			inspectSlice(content)
		}
		if output, exists := item["output"]; exists {
			inspectSlice(output)
		}
	}

	return refs, unique
}

func buildResponsesImageUploadMultipart(img *parsedInlineImage, raw []byte, purpose string, ttlSeconds int) ([]byte, string, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("purpose", purpose); err != nil {
		return nil, "", err
	}
	if ttlSeconds > 0 {
		if err := writer.WriteField("expires_after[anchor]", "created_at"); err != nil {
			return nil, "", err
		}
		if err := writer.WriteField("expires_after[seconds]", strconv.Itoa(ttlSeconds)); err != nil {
			return nil, "", err
		}
	}
	filename := hex.EncodeToString(img.sha256[:8]) + img.ext
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, filename))
	h.Set("Content-Type", img.mimeType)
	partWriter, err := writer.CreatePart(h)
	if err != nil {
		return nil, "", err
	}
	if _, err := partWriter.Write(raw); err != nil {
		return nil, "", err
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), writer.FormDataContentType(), nil
}

type filesUploadHTTPResult struct {
	fileID    string
	expiresAt time.Time
	status    int
	errBody   string
}

func (s *OpenAIGatewayService) postImageToFilesAPI(
	ctx context.Context,
	baseReq *http.Request,
	filesURL string,
	proxyURL string,
	account *Account,
	img *parsedInlineImage,
	raw []byte,
	purpose string,
	ttlSeconds int,
) (*filesUploadHTTPResult, error) {
	payload, contentType, err := buildResponsesImageUploadMultipart(img, raw, purpose, ttlSeconds)
	if err != nil {
		return nil, err
	}
	uploadCtx, cancel := context.WithTimeout(ctx, defaultResponsesImageFileOffloadUploadTimeout)
	defer cancel()

	uploadReq, err := http.NewRequestWithContext(uploadCtx, http.MethodPost, filesURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	uploadReq.ContentLength = int64(len(payload))
	uploadReq.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payload)), nil
	}
	uploadReq.Header.Set("Content-Type", contentType)
	uploadReq.Header.Set("Accept", "application/json")
	for _, hdr := range []string{"Authorization", "OpenAI-Organization", "OpenAI-Project", "User-Agent", "X-Api-Key"} {
		if v := strings.TrimSpace(baseReq.Header.Get(hdr)); v != "" {
			uploadReq.Header.Set(hdr, v)
		}
	}

	resp, err := s.httpUpstream.Do(uploadReq, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
	}()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxResponsesImageFileUploadResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &filesUploadHTTPResult{
			status:  resp.StatusCode,
			errBody: strings.TrimSpace(string(respBytes)),
		}, nil
	}

	var parsed struct {
		ID        string `json:"id"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, fmt.Errorf("decode /files response: %w", err)
	}
	fileID := strings.TrimSpace(parsed.ID)
	if fileID == "" {
		return nil, errors.New("empty file id in /files response")
	}

	now := responsesImageFileOffloadNow()
	expiresAt := computeResponsesImageCacheExpiry(now, parsed.ExpiresAt, ttlSeconds)
	return &filesUploadHTTPResult{
		fileID:    fileID,
		expiresAt: expiresAt,
		status:    resp.StatusCode,
	}, nil
}

func computeResponsesImageCacheExpiry(now time.Time, upstreamExpiresAt int64, requestedTTLSeconds int) time.Time {
	var remaining time.Duration
	switch {
	case upstreamExpiresAt > 0:
		remaining = time.Unix(upstreamExpiresAt, 0).Sub(now)
	case requestedTTLSeconds > 0:
		remaining = time.Duration(requestedTTLSeconds) * time.Second
	default:
		return now.Add(defaultResponsesImageFileOffloadFallbackTTL)
	}
	margin := remaining / 10
	if margin > defaultResponsesImageFileOffloadSafetyMargin {
		margin = defaultResponsesImageFileOffloadSafetyMargin
	}
	effective := remaining - margin
	if effective < 5*time.Minute {
		effective = 5 * time.Minute
	}
	return now.Add(effective)
}

// uploadResponsesImageFile uploads an image to the upstream /files endpoint with
// graceful compatibility fallbacks for providers that reject expires_after or
// require purpose=vision instead of purpose=user_data.
func (s *OpenAIGatewayService) uploadResponsesImageFile(
	ctx context.Context,
	baseReq *http.Request,
	filesURL string,
	proxyURL string,
	account *Account,
	img *parsedInlineImage,
) (string, time.Time, error) {
	raw, err := img.decodeRaw(responsesImageFileOffloadMinBytes, defaultResponsesImageFileOffloadMaxBytes)
	if err != nil {
		return "", time.Time{}, err
	}

	purpose := responsesImageFilePurposeUserData
	ttlSeconds := account.GetResponsesImageFileOffloadTTLSeconds()

	for attempt := 0; attempt < 3; attempt++ {
		res, err := s.postImageToFilesAPI(ctx, baseReq, filesURL, proxyURL, account, img, raw, purpose, ttlSeconds)
		if err != nil {
			return "", time.Time{}, err
		}
		if res.fileID != "" {
			return res.fileID, res.expiresAt, nil
		}
		if res.status == http.StatusTooManyRequests {
			return "", time.Time{}, fmt.Errorf("%w: HTTP 429: %s", errResponsesImageUploadRateLimited, truncateStringForLog(res.errBody, 200))
		}
		if res.status != http.StatusBadRequest {
			return "", time.Time{}, fmt.Errorf("upstream /files returned HTTP %d: %s", res.status, truncateStringForLog(res.errBody, 200))
		}
		lowerErr := strings.ToLower(res.errBody)
		if ttlSeconds > 0 && strings.Contains(lowerErr, "expires_after") {
			ttlSeconds = 0
			continue
		}
		if purpose == responsesImageFilePurposeUserData &&
			(strings.Contains(lowerErr, "purpose") || strings.Contains(lowerErr, "user_data")) {
			purpose = responsesImageFilePurposeVision
			continue
		}
		return "", time.Time{}, fmt.Errorf("upstream /files returned HTTP 400: %s", truncateStringForLog(res.errBody, 200))
	}
	return "", time.Time{}, errors.New("upstream /files upload exhausted compatibility retries")
}

func truncateStringForLog(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

func replaceRequestBodyBytes(req *http.Request, body []byte) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	req.ContentLength = int64(len(body))
	req.Header.Del("Content-Length")
}

// applyResponsesImageFileOffload rewrites inline base64 input_image parts in req
// to upstream /files file_id references when enabled on the account. It is
// strictly fail-open: images whose upload fails remain inline as data URIs.
func (s *OpenAIGatewayService) applyResponsesImageFileOffload(
	req *http.Request,
	proxyURL string,
	account *Account,
	forceReupload bool,
) (*responsesImageFileOffloadResult, error) {
	if s == nil || s.httpUpstream == nil || !account.IsResponsesImageFileOffloadEnabled() || !isResponsesImageFileOffloadRequest(req) {
		return nil, nil
	}
	filesURL, ok := deriveResponsesFilesEndpointURL(req.URL)
	if !ok {
		return nil, nil
	}

	bodyReader, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	origBody, err := io.ReadAll(bodyReader)
	_ = bodyReader.Close()
	if err != nil {
		return nil, err
	}
	// Zero-allocation fast path for text-only turns.
	if len(origBody) == 0 || !bytes.Contains(origBody, []byte("data:image/")) || !bytes.Contains(origBody, []byte(";base64,")) {
		return nil, nil
	}

	var requestBody map[string]any
	if err := decodeOpenAIJSONUseNumber(origBody, &requestBody); err != nil {
		return nil, nil
	}

	authHeader := req.Header.Get("Authorization")
	if authHeader == "" {
		authHeader = req.Header.Get("X-Api-Key")
	}
	maxImages := account.GetResponsesImageFileOffloadMaxImages()
	refs, uniqueImages := collectResponsesInlineImageRefs(
		requestBody,
		account.ID,
		filesURL,
		authHeader,
		responsesImageFileOffloadMinBytes,
		defaultResponsesImageFileOffloadMaxBytes,
		maxImages,
	)
	if len(refs) == 0 {
		return nil, nil
	}

	cache := s.getOpenAIResponsesImageFileCache()
	now := responsesImageFileOffloadNow()

	resolved := make(map[string]string, len(uniqueImages))
	var toUpload []string
	cacheHits := 0

	for key := range uniqueImages {
		if !forceReupload {
			if fileID, hit := cache.get(key, now); hit {
				resolved[key] = fileID
				cacheHits++
				continue
			}
		}
		toUpload = append(toUpload, key)
	}

	uploadedCount := 0
	if len(toUpload) > 0 {
		type uploadOutcome struct {
			key    string
			fileID string
		}
		batchCtx, batchCancel := context.WithTimeout(req.Context(), responsesImageFileOffloadTotalUploadTimeout)
		defer batchCancel()

		var (
			wg             sync.WaitGroup
			mu             sync.Mutex
			sem            = make(chan struct{}, defaultResponsesImageFileOffloadUploadConcurrency)
			outcomes       = make([]uploadOutcome, 0, len(toUpload))
			rateLimited    atomic.Bool
			budgetExceeded atomic.Bool
		)
		for _, key := range toUpload {
			if rateLimited.Load() || batchCtx.Err() != nil {
				break
			}
			img := uniqueImages[key]
			wg.Add(1)
			go func(cacheKey string, parsedImg *parsedInlineImage) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-batchCtx.Done():
					return
				}
				if rateLimited.Load() || batchCtx.Err() != nil {
					return
				}

				sfKey := cacheKey
				if forceReupload {
					sfKey = "reupload:" + cacheKey
				}
				val, uploadErr, _ := cache.sf.Do(sfKey, func() (any, error) {
					if !forceReupload {
						if cachedID, hit := cache.get(cacheKey, responsesImageFileOffloadNow()); hit {
							return cachedID, nil
						}
					}
					fid, expiresAt, err := s.uploadResponsesImageFile(batchCtx, req, filesURL, proxyURL, account, parsedImg)
					if err != nil {
						return "", err
					}
					cache.set(cacheKey, fid, expiresAt, responsesImageFileOffloadNow())
					return fid, nil
				})
				if uploadErr != nil {
					if errors.Is(uploadErr, errResponsesImageUploadRateLimited) {
						if rateLimited.CompareAndSwap(false, true) {
							batchCancel()
							logger.FromContext(req.Context()).Warn(
								"responses image file offload hit upstream /files 429; aborting remaining uploads for this request",
								zap.String("component", "service.openai_responses_image_file_offload"),
								zap.Int64("account_id", account.ID),
								zap.String("files_url", filesURL),
								zap.Error(uploadErr),
							)
						}
						return
					}
					if errors.Is(uploadErr, context.DeadlineExceeded) && batchCtx.Err() != nil && req.Context().Err() == nil {
						if budgetExceeded.CompareAndSwap(false, true) {
							logger.FromContext(req.Context()).Warn(
								"responses image file offload reached request upload time budget; keeping remaining images inline",
								zap.String("component", "service.openai_responses_image_file_offload"),
								zap.Int64("account_id", account.ID),
								zap.String("files_url", filesURL),
								zap.Duration("budget", responsesImageFileOffloadTotalUploadTimeout),
							)
						}
						return
					}
					if rateLimited.Load() && errors.Is(uploadErr, context.Canceled) {
						return
					}
					logger.FromContext(req.Context()).Warn(
						"responses image file offload upload failed; keeping image inline",
						zap.String("component", "service.openai_responses_image_file_offload"),
						zap.Int64("account_id", account.ID),
						zap.String("files_url", filesURL),
						zap.Int("image_bytes", parsedImg.approxSize),
						zap.Error(uploadErr),
					)
					return
				}
				if fid, ok := val.(string); ok && fid != "" {
					mu.Lock()
					outcomes = append(outcomes, uploadOutcome{key: cacheKey, fileID: fid})
					mu.Unlock()
				}
			}(key, img)
		}
		wg.Wait()
		for _, o := range outcomes {
			resolved[o.key] = o.fileID
			uploadedCount++
		}
	}

	if len(resolved) == 0 {
		return nil, nil
	}

	usedSeen := make(map[string]struct{}, len(resolved))
	usedEntries := make([]responsesImageFileUploadRef, 0, len(resolved))
	rewrittenCount := 0
	for _, ref := range refs {
		fileID, ok := resolved[ref.cacheKey]
		if !ok || fileID == "" {
			continue
		}
		ref.part["file_id"] = fileID
		delete(ref.part, "image_url")
		rewrittenCount++
		if _, seen := usedSeen[ref.cacheKey]; !seen {
			usedSeen[ref.cacheKey] = struct{}{}
			usedEntries = append(usedEntries, responsesImageFileUploadRef{
				cacheKey: ref.cacheKey,
				fileID:   fileID,
			})
		}
	}
	if rewrittenCount == 0 {
		return nil, nil
	}

	rebuilt, err := marshalOpenAIUpstreamJSON(requestBody)
	if err != nil {
		return nil, nil
	}
	replaceRequestBodyBytes(req, rebuilt)

	logger.FromContext(req.Context()).Info(
		"offloaded inline Responses images to upstream /files",
		zap.String("component", "service.openai_responses_image_file_offload"),
		zap.Int64("account_id", account.ID),
		zap.Int("images_rewritten", rewrittenCount),
		zap.Int("images_unique", len(usedEntries)),
		zap.Int("images_uploaded", uploadedCount),
		zap.Int("images_cache_hit", cacheHits),
		zap.Int("bytes_before", len(origBody)),
		zap.Int("bytes_after", len(rebuilt)),
	)

	return &responsesImageFileOffloadResult{
		originalBody: origBody,
		usedEntries:  usedEntries,
	}, nil
}

func isStaleResponsesImageFileStatusCode(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusNotFound
}

func isStaleResponsesImageFileError(errBody []byte, used []responsesImageFileUploadRef) bool {
	if len(errBody) == 0 || len(used) == 0 {
		return false
	}
	bodyStr := string(errBody)
	lower := strings.ToLower(bodyStr)
	for _, ref := range used {
		if ref.fileID != "" && strings.Contains(bodyStr, ref.fileID) {
			return true
		}
	}
	for _, needle := range []string{
		"file_ids do not exist",
		"no such file",
		"file not found",
		"invalid_file_id",
		"invalid file_id",
		"file has expired",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

type restoredReadCloser struct {
	io.Reader
	closer io.Closer
}

func (r *restoredReadCloser) Close() error {
	if r.closer != nil {
		return r.closer.Close()
	}
	return nil
}

// doOpenAIUpstreamWithResponsesImageFileOffload runs the optional Responses inline
// image /files offload + Codex zstd compression right before httpUpstream.Do, and
// transparently retries once if an upstream reports that a cached file_id has
// expired or been purged.
func (s *OpenAIGatewayService) doOpenAIUpstreamWithResponsesImageFileOffload(
	request *http.Request,
	proxyURL string,
	account *Account,
) (*http.Response, error) {
	offloadState, err := s.applyResponsesImageFileOffload(request, proxyURL, account, false)
	if err != nil {
		logger.FromContext(request.Context()).Warn(
			"responses image file offload skipped due to body read error",
			zap.String("component", "service.openai_responses_image_file_offload"),
			zap.Int64("account_id", account.ID),
			zap.Error(err),
		)
	}

	// Compress only what goes over the wire, after every step that reads or
	// rewrites the body (including plugins and image file offload) has run.
	if err := applyCodexRequestCompression(request, account); err != nil {
		return nil, err
	}

	resp, err := s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
	if err != nil || resp == nil || offloadState == nil || !isStaleResponsesImageFileStatusCode(resp.StatusCode) {
		return resp, err
	}

	peeked, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponsesImageFileErrorPeekBytes))
	if readErr != nil || !isStaleResponsesImageFileError(peeked, offloadState.usedEntries) {
		resp.Body = &restoredReadCloser{
			Reader: io.MultiReader(bytes.NewReader(peeked), resp.Body),
			closer: resp.Body,
		}
		return resp, nil
	}

	// Upstream rejected one or more cached file_ids as missing/expired. Evict
	// them, re-upload once (falling back to inline base64 if re-upload fails),
	// and replay the request.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	_ = resp.Body.Close()

	cache := s.getOpenAIResponsesImageFileCache()
	for _, ref := range offloadState.usedEntries {
		cache.delete(ref.cacheKey)
	}
	logger.FromContext(request.Context()).Warn(
		"upstream rejected cached file_id; evicting cache and retrying once",
		zap.String("component", "service.openai_responses_image_file_offload"),
		zap.Int64("account_id", account.ID),
		zap.Int("status_code", resp.StatusCode),
		zap.Int("evicted_entries", len(offloadState.usedEntries)),
	)

	request.Header.Del("Content-Encoding")
	replaceRequestBodyBytes(request, offloadState.originalBody)
	if _, retryOffloadErr := s.applyResponsesImageFileOffload(request, proxyURL, account, true); retryOffloadErr != nil {
		replaceRequestBodyBytes(request, offloadState.originalBody)
	}
	if err := applyCodexRequestCompression(request, account); err != nil {
		return nil, err
	}
	return s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
}
