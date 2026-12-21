package typesafe

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
)

const ImagesHeader = "TypeSafe-Danger-Zone-Images"

// ValidateMultipart returns the JSON metadata for routing and audit. Keep
// the original body for forwarding so binary parts are never re-encoded.
func ValidateMultipart(body []byte, boundary string) ([]byte, string, error) {
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	first, err := reader.NextRawPart()
	if err != nil || first.FormName() != "request" {
		return nil, "", errors.New("first multipart part must be request")
	}
	metadata, err := io.ReadAll(first)
	if err != nil {
		return nil, "", errors.New("invalid multipart request")
	}
	parts := map[string]bool{}
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", errors.New("invalid multipart image")
		}
		name := part.FormName()
		if name == "" || name == "request" || parts[name] {
			return nil, "", errors.New("image parts require unique names")
		}
		n, err := io.Copy(io.Discard, part)
		if err != nil || n == 0 {
			return nil, "", errors.New("invalid multipart image")
		}
		parts[name] = true
	}
	model, err := validateSystemOneRequest(metadata, parts)
	return metadata, model, err
}

func validateAssets(raw json.RawMessage, parts map[string]bool) error {
	if len(raw) == 0 && len(parts) == 0 {
		return nil
	}
	var assets map[string]json.RawMessage
	if json.Unmarshal(raw, &assets) != nil || len(assets) == 0 {
		return errors.New("assets must be a non-empty object")
	}
	if err := checkSystemOneObjectKeys(raw, "assets", nil); err != nil {
		return err
	}
	for name, value := range assets {
		var image struct {
			Type   string `json:"type"`
			Format string `json:"format"`
			Data   string `json:"data_base64"`
			Part   string `json:"part"`
		}
		if name == "" || json.Unmarshal(value, &image) != nil || image.Type != "image" {
			return errors.New("expected a named image asset")
		}
		if err := checkSystemOneObjectKeys(value, "image asset", []string{"type", "format", "data_base64", "part"}); err != nil {
			return err
		}
		if image.Part != "" {
			if !parts[image.Part] {
				return errors.New("missing or reused image part")
			}
			delete(parts, image.Part)
			continue
		}
		if image.Data == "" || (image.Format != "png" && image.Format != "jpg" && image.Format != "jpeg") {
			return errors.New("inline image requires data_base64 and png, jpg or jpeg format")
		}
	}
	if len(parts) != 0 {
		return errors.New("unreferenced multipart image")
	}
	return nil
}
