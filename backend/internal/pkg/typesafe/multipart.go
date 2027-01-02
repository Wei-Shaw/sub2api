package typesafe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"unicode"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
)

const (
	ImagesHeader          = "TypeSafe-Danger-Zone-Images"
	LongContextHeader     = "TypeSafe-Danger-Zone-Long-Context"
	RequestIDHeader       = "X-TypeSafe-Request-Id"
	MaxSystemOneBodyBytes = 32 << 20
	maxImageBytes         = 16 << 20
)

type imagePart struct {
	name, mediaType string
	data            []byte
}

// SystemOneMultipart keeps file bytes out of JSON routing, model rewrites and
// prompt audit. It is immutable across account retries.
type SystemOneMultipart struct {
	images []imagePart
}

// ParseSystemOneMultipart extracts the SDK's first "request" part. Only the
// parsed image parts are forwarded; client MIME headers are never replayed.
func ParseSystemOneMultipart(ctx context.Context, contentType string, raw []byte) ([]byte, *SystemOneMultipart, error) {
	media, params, err := mime.ParseMediaType(contentType)
	boundary := params["boundary"]
	if err != nil || media != "multipart/form-data" || boundary == "" || len(boundary) > 70 ||
		!bytes.HasPrefix(raw, []byte("--"+boundary)) {
		return nil, nil, errors.New("invalid System One multipart boundary")
	}
	if len(raw) > MaxSystemOneBodyBytes {
		return nil, nil, &http.MaxBytesError{Limit: MaxSystemOneBodyBytes}
	}
	// Payloads together are smaller than the encoded body. Share one budgeted
	// allocation, with each returned slice capped at its own end.
	if err := httputil.ReserveRequestBodyMemory(ctx, int64(len(raw))); err != nil {
		return nil, nil, err
	}
	data := bytes.NewBuffer(make([]byte, 0, len(raw)))
	dst := struct{ io.Writer }{data} // avoid Buffer.ReadFrom growing the backing array
	scratch := make([]byte, 32<<10)
	reader := multipart.NewReader(bytes.NewReader(raw), boundary)
	upload := &SystemOneMultipart{}
	seen := make(map[string]bool)
	var doc []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil || len(seen) >= 1000 {
			return nil, nil, errors.New("invalid System One multipart body")
		}
		name := part.FormName()
		if strings.TrimSpace(name) == "" || len(name) > 1024 || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
			seen[name] || len(part.Header.Values("Content-Disposition")) != 1 ||
			len(part.Header.Values("Content-Type")) > 1 || len(part.Header.Values("Content-Transfer-Encoding")) != 0 {
			return nil, nil, errors.New("invalid or duplicate System One multipart part")
		}
		seen[name] = true
		limit := int64(maxImageBytes)
		if doc == nil {
			media, _, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
			if name != "request" || err != nil || media != "application/json" {
				return nil, nil, errors.New("first System One part must be application/json named request")
			}
			limit = MaxSystemOneBodyBytes
		} else if value := part.Header.Get("Content-Type"); value != "" {
			media, _, err := mime.ParseMediaType(value)
			if err != nil || (media != "image/png" && media != "image/jpeg" && media != "image/jpg" && media != "application/octet-stream") {
				return nil, nil, errors.New("invalid System One image part content type")
			}
		}
		start := data.Len()
		n, err := io.CopyBuffer(dst, io.LimitReader(part, limit+1), scratch)
		if err != nil || n == 0 {
			return nil, nil, errors.New("empty or incomplete System One multipart part")
		}
		if n > limit {
			return nil, nil, &http.MaxBytesError{Limit: limit}
		}
		payload := data.Bytes()[start:data.Len():data.Len()]
		if doc == nil {
			doc = payload
			continue
		}
		kind := http.DetectContentType(payload)
		if kind != "image/png" && kind != "image/jpeg" {
			return nil, nil, errors.New("expected a PNG or JPEG image")
		}
		upload.images = append(upload.images, imagePart{name: name, mediaType: kind, data: payload})
	}
	if doc == nil {
		return nil, nil, errors.New("missing System One request part")
	}
	return doc, upload, nil
}

// Apply builds fresh MIME headers around the mapped JSON and the original
// image bytes. GetBody creates a new reader without copying images on retry.
func (m *SystemOneMultipart) Apply(req *http.Request, doc []byte) error {
	var headers bytes.Buffer
	writer := multipart.NewWriter(&headers)
	chunks := make([][]byte, 0, 2*len(m.images)+3)
	add := func(disposition, contentType string, payload []byte) error {
		_, err := writer.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {disposition},
			"Content-Type":        {contentType},
		})
		if err != nil {
			return err
		}
		chunks = append(chunks, headers.Bytes(), payload)
		headers = bytes.Buffer{}
		return nil
	}
	if err := add(`form-data; name="request"`, "application/json", doc); err != nil {
		return err
	}
	for _, file := range m.images {
		if err := add(multipart.FileContentDisposition(file.name, file.name), file.mediaType, file.data); err != nil {
			return err
		}
	}
	if err := writer.Close(); err != nil {
		return err
	}
	chunks = append(chunks, headers.Bytes())
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.ContentLength = 0
	for _, chunk := range chunks {
		req.ContentLength += int64(len(chunk))
	}
	req.GetBody = func() (io.ReadCloser, error) {
		readers := make([]io.Reader, len(chunks))
		for i, chunk := range chunks {
			readers[i] = bytes.NewReader(chunk)
		}
		return io.NopCloser(io.MultiReader(readers...)), nil
	}
	req.Body, _ = req.GetBody()
	return nil
}

// PayloadHash includes the uploaded bytes, but not the random MIME boundary.
func (m *SystemOneMultipart) PayloadHash(doc []byte) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d:", len(doc))
	_, _ = h.Write(doc)
	for _, file := range m.images {
		_, _ = fmt.Fprintf(h, "%d:%s%d:", len(file.name), file.name, len(file.data))
		_, _ = h.Write(file.data)
	}
	return hex.EncodeToString(h.Sum(nil))
}
