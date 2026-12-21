package typesafe

import (
	"bytes"
	"mime/multipart"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const boxRequest = `{"model":"jev-preview","state":"photo","assets":{"photo":{"type":"image","part":"file"}},"questions":{"target":{"type":"box","instructions":"the red square"},"color":{"type":"noul"}}}`

func TestSystemOneInlineImages(t *testing.T) {
	inline := strings.Replace(boxRequest, `"part":"file"`, `"format":"png","data_base64":"AQ=="`, 1)
	model, err := ValidateSystemOneRequest([]byte(inline))
	require.NoError(t, err)
	require.Equal(t, JevPreviewModel, model)
	for _, bad := range []string{
		boxRequest,
		strings.Replace(inline, "png", "gif", 1),
		strings.Replace(inline, "data_base64", "data", 1),
		strings.Replace(inline, "assets", "Assets", 1),
		strings.Replace(inline, "image", "audio", 1),
		`{"model":"jev-latest","state":"x","questions":{"q":{"type":"box"}}}`,
	} {
		_, err := ValidateSystemOneRequest([]byte(bad))
		require.Error(t, err)
	}
}

func TestSystemOneMultipart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		names []string
		valid bool
	}{
		{"valid", []string{"file"}, true},
		{"missing", nil, false},
		{"duplicate", []string{"file", "file"}, false},
		{"unused", []string{"file", "extra"}, false},
		{"wrong name", []string{"another"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			w := multipart.NewWriter(&buf)
			require.NoError(t, w.WriteField("request", boxRequest))
			for _, name := range tc.names {
				p, err := w.CreateFormFile(name, "image.png")
				require.NoError(t, err)
				_, err = p.Write([]byte{0xff, 0, 0x22, 10})
				require.NoError(t, err)
			}
			require.NoError(t, w.Close())
			metadata, model, err := ValidateMultipart(buf.Bytes(), w.Boundary())
			if !tc.valid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, boxRequest, string(metadata))
			require.Equal(t, JevPreviewModel, model)
		})
	}
}
