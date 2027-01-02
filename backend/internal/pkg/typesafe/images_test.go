package typesafe

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/stretchr/testify/require"
)

const (
	imageDoc = `{"model":"public","state":"A","questions":{"q":{"type":"box","instructions":"find A"}},"assets":{"A":{"type":"image","part":"asset-0"}}}`
	pngBytes = "\x89PNG\r\n\x1a\n\x00\xff\"\n"
)

func encodeImageParts(t *testing.T, fields ...string) (string, []byte) {
	t.Helper()
	var raw bytes.Buffer
	w := multipart.NewWriter(&raw)
	for i := 0; i < len(fields); i += 2 {
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", multipart.FileContentDisposition(fields[i], "demo"))
		header.Set("Content-Type", "application/octet-stream")
		if fields[i] == "request" {
			header.Set("Content-Type", "application/json; charset=utf-8")
		}
		part, err := w.CreatePart(header)
		require.NoError(t, err)
		_, err = io.WriteString(part, fields[i+1])
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return w.FormDataContentType(), raw.Bytes()
}

func TestSystemOneMultipartValidatesAndReplaysFiles(t *testing.T) {
	h := make(http.Header)
	h.Set(ImagesHeader, "true")
	parse := func(data string) *SystemOneMultipart {
		ct, raw := encodeImageParts(t, "request", imageDoc, "asset-0", data)
		doc, upload, err := ParseSystemOneMultipart(t.Context(), ct, raw)
		require.NoError(t, err)
		require.Equal(t, imageDoc, string(doc))
		model, err := ValidateSystemOneInput(doc, h, upload)
		require.NoError(t, err)
		require.Equal(t, "public", model)
		return upload
	}
	upload := parse(pngBytes)
	doc := []byte(imageDoc)
	require.Equal(t, upload.PayloadHash(doc), parse(pngBytes).PayloadHash(doc))
	require.NotEqual(t, upload.PayloadHash(doc), parse(pngBytes+"different").PayloadHash(doc))
	for _, target := range []string{"first", "second"} {
		mapped := []byte(strings.Replace(imageDoc, "public", target, 1))
		req, err := NewSystemOneRequest(t.Context(), "https://example.invalid", "upstream", mapped)
		require.NoError(t, err)
		require.NoError(t, upload.Apply(req, mapped))
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.EqualValues(t, len(body), req.ContentLength)
		retry, err := req.GetBody()
		require.NoError(t, err)
		replay, err := io.ReadAll(retry)
		require.NoError(t, err)
		require.Equal(t, body, replay)
		out, images, err := ParseSystemOneMultipart(t.Context(), req.Header.Get("Content-Type"), body)
		require.NoError(t, err)
		require.Equal(t, mapped, out)
		require.Equal(t, upload.images, images.images)
	}
}

func TestSystemOneMultipartInvalidParts(t *testing.T) {
	for name, parts := range map[string][]string{
		"wrong order": {"asset-0", pngBytes, "request", imageDoc},
		"double JSON": {"request", imageDoc, "request", imageDoc},
		"duplicate":   {"request", imageDoc, "asset-0", pngBytes, "asset-0", pngBytes},
		"empty":       {"request", imageDoc, "asset-0", ""},
		"non-image":   {"request", imageDoc, "asset-0", "hello"},
		"missing":     {"request", imageDoc},
		"unused":      {"request", imageDoc, "asset-0", pngBytes, "asset-1", pngBytes},
		"reused":      {"request", strings.Replace(imageDoc, `"assets":{`, `"assets":{"B":{"part":"asset-0"},`, 1), "asset-0", pngBytes},
	} {
		t.Run(name, func(t *testing.T) {
			ct, raw := encodeImageParts(t, parts...)
			doc, upload, err := ParseSystemOneMultipart(t.Context(), ct, raw)
			if err == nil {
				h := make(http.Header)
				h.Set(ImagesHeader, "true")
				_, err = ValidateSystemOneInput(doc, h, upload)
			}
			require.Error(t, err)
		})
	}
	ct, raw := encodeImageParts(t, "request", imageDoc, "asset-0", pngBytes)
	for _, broken := range [][]byte{raw[:len(raw)-8], append([]byte("{}\r\n"), raw...)} {
		_, _, err := ParseSystemOneMultipart(t.Context(), ct, broken)
		require.Error(t, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := ParseSystemOneMultipart(ctx, ct, raw)
	require.ErrorIs(t, err, context.Canceled)
	ctx, release := httputil.WithRequestBodyMemoryBudget(t.Context(), httputil.NewBodyMemoryBudget(int64(len(raw)-1)))
	defer release()
	_, _, err = ParseSystemOneMultipart(ctx, ct, raw)
	require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
}

func TestSystemOneImageLimits(t *testing.T) {
	ct, raw := encodeImageParts(t, "request", imageDoc, "asset-0", strings.Repeat("x", maxImageBytes+1))
	_, _, err := ParseSystemOneMultipart(t.Context(), ct, raw)
	var tooLarge *http.MaxBytesError
	require.ErrorAs(t, err, &tooLarge)
	require.EqualValues(t, maxImageBytes, tooLarge.Limit)
}

func TestSystemOneInlineImagesAndBoxOptIn(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte(pngBytes))
	doc := `{"model":"jev-latest","state":{"screen":"A","data_base64":"keep"},"questions":{"q":{"type":"noul","instructions":"A and B"}},"assets":{"A":{"format":"png","data_base64":"` + encoded + `","note":"keep"},"B":{"format":"png","data_base64":"` + encoded + `"}}}`
	box := strings.Replace(doc, `"noul"`, `"box"`, 1)
	h := make(http.Header)
	for _, input := range []string{doc, box} {
		h.Del(ImagesHeader)
		_, err := ValidateSystemOneInput([]byte(input), h, nil)
		require.ErrorIs(t, err, errImagesDisabled)
		h.Set(ImagesHeader, "false")
		_, err = ValidateSystemOneInput([]byte(input), h, nil)
		require.ErrorIs(t, err, errImagesDisabled)
		h.Add(ImagesHeader, "true")
		_, err = ValidateSystemOneInput([]byte(input), h, nil)
		require.ErrorContains(t, err, "duplicate")
		h.Set(ImagesHeader, "true")
		_, err = ValidateSystemOneInput([]byte(input), h, nil)
		require.NoError(t, err)
	}
	for _, invalid := range []string{
		imageDoc,
		`{"model":"jev-latest","state":"A","questions":{"target":{"type":"box","instructions":"find A"}}}`,
		strings.ReplaceAll(doc, encoded, "data:image/png;base64,"+encoded),
		strings.ReplaceAll(doc, encoded, encoded+`\n`),
		strings.ReplaceAll(doc, `"png"`, `"bmp"`),
	} {
		_, err := ValidateSystemOneInput([]byte(invalid), h, nil)
		require.Error(t, err)
	}
	input := []byte(doc)
	require.JSONEq(t, strings.ReplaceAll(doc, encoded, ""), string(SystemOneAuditBody(input)))
	require.Equal(t, doc, string(input))
}
