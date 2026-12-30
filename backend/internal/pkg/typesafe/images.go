package typesafe

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
)

var errImagesDisabled = errors.New("images and box questions require " + ImagesHeader + ": true")

// An asset may be referenced many times in state/instructions/criteria. Only
// the mapping between asset entries and uploaded parts must be one-to-one.
func validateSystemOneAssets(raw json.RawMessage, upload *SystemOneMultipart, enabled bool) error {
	if len(raw) == 0 && (upload == nil || len(upload.images) == 0) {
		return nil
	}
	if !enabled {
		return errImagesDisabled
	}
	var assets map[string]struct {
		Type   string  `json:"type"`
		Part   *string `json:"part"`
		Format string  `json:"format"`
		Data   string  `json:"data_base64"`
	}
	if json.Unmarshal(raw, &assets) != nil || len(assets) == 0 {
		return errors.New("assets must be a non-empty object")
	}
	unused := make(map[string]bool)
	if upload != nil {
		for _, image := range upload.images {
			unused[image.name] = true
		}
	}
	referenceBytes := 0
	for ref, asset := range assets {
		referenceBytes += len(ref)
		if len(ref) > 1024 {
			return &http.MaxBytesError{Limit: 1024}
		}
		if referenceBytes > 65536 {
			return &http.MaxBytesError{Limit: 65536}
		}
		if strings.TrimSpace(ref) == "" || (asset.Type != "" && asset.Type != "image") {
			return errors.New("invalid System One image asset")
		}
		if asset.Format != "jpg" && asset.Format != "jpeg" && asset.Format != "png" &&
			(asset.Part == nil || asset.Format != "") {
			return errors.New("image format must be png, jpg or jpeg")
		}
		if asset.Part != nil {
			if !unused[*asset.Part] {
				return errors.New("missing or reused System One image part")
			}
			delete(unused, *asset.Part)
			continue
		}
		// Go's base64 decoder otherwise silently skips CR and LF.
		if strings.ContainsAny(asset.Data, "\r\n") {
			return errors.New("invalid System One image data_base64")
		}
		decoder := io.LimitReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(asset.Data)), maxImageBytes+1)
		var prefix [8]byte
		if _, err := io.ReadFull(decoder, prefix[:]); err != nil {
			return errors.New("invalid System One image data_base64")
		}
		if kind := http.DetectContentType(prefix[:]); kind != "image/png" && kind != "image/jpeg" {
			return errors.New("expected a PNG or JPEG image")
		}
		n, err := io.Copy(io.Discard, decoder)
		n += int64(len(prefix))
		if n > maxImageBytes {
			return &http.MaxBytesError{Limit: maxImageBytes}
		}
		if err != nil {
			return errors.New("invalid System One image data_base64")
		}
	}
	if len(unused) != 0 {
		return errors.New("unclaimed System One image part")
	}
	return nil
}

// SystemOneAuditBody omits inline file contents from prompt snapshots and
// text moderation. Keep asset names, extensions and all question/state text.
// The original document is still used for forwarding and billing.
func SystemOneAuditBody(body []byte) []byte {
	var out []byte
	pos := 0
	gjson.GetBytes(body, "assets").ForEach(func(_, asset gjson.Result) bool {
		asset.ForEach(func(key, value gjson.Result) bool {
			if strings.EqualFold(key.String(), "data_base64") && value.Type == gjson.String {
				out = append(out, body[pos:value.Index]...)
				out = append(out, `""`...)
				pos = value.Index + len(value.Raw)
			}
			return true
		})
		return true
	})
	if pos == 0 {
		return body
	}
	return append(out, body[pos:]...)
}
