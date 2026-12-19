package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Explicit text-only requests and countTokens must not require an image.
func geminiNativeNeedsImage(original, mapped, action string, body []byte) bool {
	if action == "countTokens" {
		return false
	}
	if geminiRequestAsksForImageOutput(body) {
		return true
	}
	for _, configKey := range []string{"generationConfig", "generation_config"} {
		config := gjson.GetBytes(body, configKey)
		for _, key := range []string{"responseModalities", "response_modalities"} {
			if modes := config.Get(key); modes.IsArray() && len(modes.Array()) > 0 {
				return false
			}
		}
	}
	for _, model := range []string{original, mapped} {
		name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), "models/")
		name = strings.TrimPrefix(name, "gemini-")
		if isGeminiImageOutputModel(model) || name == "nano-banana" || strings.HasPrefix(name, "nano-banana-") {
			return true
		}
	}
	return false
}

// Use the existing public-IP-only transport with a separate redirect policy.
// Provider credentials and client headers are never copied.
func newGeminiNativeImageClient() *http.Client {
	client := newImageDownloadHTTPClient(nil)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 3 || !allowedGeminiNativeImageURL(req.URL) {
			return http.ErrUseLastResponse
		}
		req.Header.Del("Referer")
		return nil
	}
	return client
}

var geminiNativeImageClient = newGeminiNativeImageClient()
var geminiNativeMarkdownImage = regexp.MustCompile(`!\[[^\]\n]*\]\((https://[^\s)]+|data:image/[^\s)]+)\)`)

func allowedGeminiNativeImageURL(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.User == nil && u.Hostname() != "" && (u.Port() == "" || u.Port() == "443")
}

func geminiNativeImageReference(part gjson.Result) string {
	for _, key := range []string{"imageUrl", "image_url.url", "image_url", "url", "b64_json"} {
		if v := part.Get(key); v.Type == gjson.String && strings.TrimSpace(v.Str) != "" {
			return strings.TrimSpace(v.Str)
		}
	}
	text := strings.TrimSpace(part.Get("text").String())
	if m := geminiNativeMarkdownImage.FindStringSubmatch(text); len(m) > 1 {
		return m[1]
	}
	if (strings.HasPrefix(text, "https://") || strings.HasPrefix(text, "data:image/")) && !strings.ContainsAny(text, " \t\r\n") {
		return text
	}
	return ""
}

// Probe the header and end marker without allocating a decoded pixel buffer.
func geminiNativeResultMIME(data []byte) string {
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		_, _, ok := detectOpenAIWebPDimensions(data)
		if ok && int64(binary.LittleEndian.Uint32(data[4:8]))+8 == int64(len(data)) {
			return "image/webp"
		}
		return ""
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return ""
	}
	switch format {
	case "png":
		if !bytes.HasSuffix(data, []byte("IEND\xaeB\x60\x82")) {
			return ""
		}
	case "jpeg":
		if !bytes.HasSuffix(data, []byte{0xff, 0xd9}) {
			return ""
		}
	case "gif":
		if data[len(data)-1] != 0x3b {
			return ""
		}
	default:
		return ""
	}
	return "image/" + format
}

type geminiNativeImageDelivery struct {
	limit    int64
	client   *http.Client
	observed bool
	reason   string
}

// Prefer native parts, including multiple outputs and cumulative SSE events.
// For compatible providers returning a single reference instead, resolve at
// most one per generation. Never retry the generation to recover an image.
func (o *geminiNativeImageDelivery) normalize(ctx context.Context, body []byte) []byte {
	if o.observed {
		return body
	}
	if !gjson.ValidBytes(body) {
		o.reason = "invalid_json"
		return nil
	}
	root := gjson.ParseBytes(body)
	var ref string
	for _, candidate := range root.Get("candidates").Array() {
		for _, part := range candidate.Get("content.parts").Array() {
			if part.Get("thought").Bool() {
				continue
			}
			if geminiPartIsImage(part) {
				// A MIME label alone does not establish that the decoded bytes are an image.
				for _, key := range []string{"inlineData.data", "inline_data.data"} {
					if encoded := part.Get(key); encoded.Type == gjson.String {
						data, err := base64.StdEncoding.DecodeString(encoded.Str)
						if err != nil || geminiNativeResultMIME(data) == "" {
							o.reason = "invalid_image"
							return nil
						}
					}
				}
				o.observed = true
				continue
			}
			if ref == "" {
				ref = geminiNativeImageReference(part)
			}
		}
	}
	if o.observed {
		return body
	}
	for _, item := range []gjson.Result{root.Get("data.0"), root.Get("output.0"), root} {
		if ref != "" {
			break
		}
		ref = geminiNativeImageReference(item)
	}
	if ref == "" {
		return body
	}
	data, err := o.readReference(ctx, ref)
	if err != nil {
		o.reason = "unreadable_reference"
		return nil
	}
	mime := geminiNativeResultMIME(data)
	if mime == "" {
		o.reason = "invalid_image"
		return nil
	}
	if int64(base64.StdEncoding.EncodedLen(len(data))) > o.limit {
		o.reason = "result_too_large"
		return nil
	}

	// Preserve response metadata without leaking temporary URLs.
	result := gin.H{}
	for _, key := range []string{"usageMetadata", "responseId", "modelVersion", "turnToken"} {
		if v := root.Get(key); v.Exists() {
			result[key] = json.RawMessage(v.Raw)
		}
	}
	part := gin.H{"inlineData": gin.H{"mimeType": mime, "data": data}}
	result["candidates"] = []gin.H{{"index": 0, "finishReason": "STOP", "content": gin.H{"role": "model", "parts": []gin.H{part}}}}
	out, err := json.Marshal(result)
	if err != nil || int64(len(out)) > o.limit {
		o.reason = "result_too_large"
		return nil
	}
	o.observed = true
	return out
}

func (o *geminiNativeImageDelivery) readReference(ctx context.Context, ref string) ([]byte, error) {
	limit := min(defaultImageMaxDownloadBytes, o.limit)
	uploader := NewImageResultUploader(nil, "", limit, o.client)
	switch {
	case strings.HasPrefix(ref, "https://"):
		u, err := url.Parse(ref)
		if err != nil || !allowedGeminiNativeImageURL(u) {
			return nil, fmt.Errorf("invalid image URL")
		}
		data, _, err := uploader.download(ctx, ref)
		return data, err
	case strings.HasPrefix(ref, "data:"):
		data, _, err := uploader.decodeImageDataURL(ref)
		return data, err
	default:
		if int64(base64.StdEncoding.DecodedLen(len(ref))) > limit {
			return nil, fmt.Errorf("image exceeds download limit")
		}
		return base64.StdEncoding.DecodeString(ref)
	}
}

func (s *GeminiMessagesCompatService) missingNativeImage(c *gin.Context, o *geminiNativeImageDelivery, account *Account, requestID string, stream bool) error {
	message := "Gemini did not return an image (" + o.reason + ")"
	s.markGeminiResponseSignal(c, account, geminiResponseSignal{Kind: geminiSignalAbnormalStop, Reason: "IMAGE_OUTPUT_MISSING", Message: message, Status: http.StatusBadGateway}, stream, requestID)
	MarkResponseCommitted(c)
	payload := gin.H{"error": gin.H{"code": 502, "status": "UNAVAILABLE", "message": message}}
	if c.Writer.Written() {
		c.SSEvent("", payload)
		c.Writer.Flush()
	} else {
		c.Header("Content-Type", "application/json")
		c.JSON(http.StatusBadGateway, payload)
	}
	return fmt.Errorf("%s", message)
}
