package service

import (
	"crypto/sha256"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// geminiImageOutputCounterKey 是请求级图片计数器挂在 gin.Context 上的键。
const geminiImageOutputCounterKey = "gemini_image_output_counter"

// geminiImageOutputCounter 记录一次转发里 Gemini 上游真正回吐的图片数量。
//
// A candidate can emit incremental images or replay cumulative parts. Count
// the largest multiplicity of each image within that candidate across frames.
// Only digests are retained, never image payloads or URIs.
type geminiImageOutputCounter struct {
	count             int
	responseObserved  bool
	seen              map[geminiImageKey]int
	rasterByCandidate map[int64]int
	svgByCandidate    map[int64]int
}

type geminiImageKey struct {
	candidate int64
	file      bool
	kind      geminiImagePartKind
	thought   bool
	digest    [sha256.Size]byte
}

// Reset per upstream frame. In one frame repeated equal parts are distinct;
// across frames a repeat could be a cumulative replay, so count it only once.
type geminiImageFrame map[geminiImageKey]int

func (counter *geminiImageOutputCounter) observeImage(frame *geminiImageFrame, candidate int64, file bool, kind geminiImagePartKind, data string) bool {
	return counter.observeImagePart(frame, candidate, file, kind, false, data)
}

func (counter *geminiImageOutputCounter) observeImagePart(frame *geminiImageFrame, candidate int64, file bool, kind geminiImagePartKind, thought bool, data string) bool {
	if counter == nil || kind == geminiImagePartNone || strings.TrimSpace(data) == "" {
		return false
	}
	key := geminiImageKey{candidate: candidate, file: file, kind: kind, thought: thought, digest: sha256.Sum256([]byte(data))}
	if *frame == nil {
		*frame = make(geminiImageFrame)
	}
	(*frame)[key]++
	if (*frame)[key] > counter.seen[key] {
		if counter.seen == nil {
			counter.seen = make(map[geminiImageKey]int)
		}
		prev := counter.seen[key]
		delta := (*frame)[key] - prev
		counter.seen[key] = (*frame)[key]
		if kind == geminiImagePartSVG {
			if counter.svgByCandidate == nil {
				counter.svgByCandidate = make(map[int64]int)
			}
			counter.svgByCandidate[candidate] += delta
		} else {
			if counter.rasterByCandidate == nil {
				counter.rasterByCandidate = make(map[int64]int)
			}
			counter.rasterByCandidate[candidate] += delta
		}
		counter.recomputeCount()
		return true
	}
	return false
}

func (counter *geminiImageOutputCounter) recomputeCount() {
	total := 0
	for cid, raster := range counter.rasterByCandidate {
		total += max(raster, counter.svgByCandidate[cid])
	}
	for cid, svg := range counter.svgByCandidate {
		if _, ok := counter.rasterByCandidate[cid]; !ok {
			total += svg
		}
	}
	counter.count = total
}

// beginGeminiImageOutputObservation 在每次 Forward 开头重置计数器。
// failover 会拿同一个 gin.Context 重跑转发，不重置就会把上一个账号的图数带进来。
func beginGeminiImageOutputObservation(c *gin.Context) *geminiImageOutputCounter {
	if c == nil {
		return nil
	}
	counter := &geminiImageOutputCounter{}
	c.Set(geminiImageOutputCounterKey, counter)
	return counter
}

func geminiImageOutputCounterFromContext(c *gin.Context) *geminiImageOutputCounter {
	if c == nil {
		return nil
	}
	value, ok := c.Get(geminiImageOutputCounterKey)
	if !ok {
		return nil
	}
	counter, _ := value.(*geminiImageOutputCounter)
	return counter
}

// observeGeminiImageOutputs 观测一段上游响应（整份或单个 chunk）里的图片。
// 调用点与 upstreamResponseModelObserver.ObserveGemini 一一对应——那里拿得到
// 解包后的上游响应体，这里需要的是同一份字节。
func observeGeminiImageOutputs(c *gin.Context, payload []byte) {
	counter := geminiImageOutputCounterFromContext(c)
	counter.observe(payload)
}

// observeGeminiImageOutputsEnvelope validates a raw SSE/JSON envelope before
// unwrapping an optional OAuth/v1internal {"response": ...} wrapper.
func observeGeminiImageOutputsEnvelope(c *gin.Context, payload []byte) {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return
	}
	inner, _ := unwrapGeminiResponse(payload)
	observeGeminiImageOutputs(c, inner)
}

// observeGeminiCompatImageOutputs mirrors geminiCompatImageText delivery rules
// so Messages/Chat/Responses compatibility routes never bill undeliverable images
// (such as inline SVG payloads or non-primary candidates).
func observeGeminiCompatImageOutputs(c *gin.Context, payload []byte) {
	counter := geminiImageOutputCounterFromContext(c)
	counter.observeCompat(payload)
}

func (counter *geminiImageOutputCounter) observeCompat(payload []byte) {
	if counter == nil || !gjson.ValidBytes(payload) || !gjson.ParseBytes(payload).IsObject() {
		return
	}
	counter.responseObserved = true
	var frame geminiImageFrame
	candidates := gjson.GetBytes(payload, "candidates").Array()
	indices, valid := geminiCandidateIndices(candidates)
	if !valid {
		return
	}
	for i, candidate := range candidates {
		index := indices[i]
		// Messages/Chat conversion only projects the primary candidate (index 0).
		if index != 0 {
			continue
		}
		candidate.Get("content.parts").ForEach(func(_, part gjson.Result) bool {
			if part.Get("thought").Bool() {
				return true
			}
			if data, file, ok := geminiCompatDeliverableImagePart(part); ok {
				counter.observeImage(&frame, index, file, geminiImagePartRaster, data)
			}
			return true
		})
	}
}

// observeGeminiAntigravityCompatImageOutputs mirrors the Vertex/Antigravity
// Claude renderers: primary candidate only (index 0) and inlineData only
// (fileData URIs are not rendered by TransformGeminiToClaude / StreamingProcessor).
func observeGeminiAntigravityCompatImageOutputs(c *gin.Context, payload []byte) {
	counter := geminiImageOutputCounterFromContext(c)
	counter.observeAntigravityCompat(payload)
}

func (counter *geminiImageOutputCounter) observeAntigravityCompat(payload []byte) {
	if counter == nil || !gjson.ValidBytes(payload) || !gjson.ParseBytes(payload).IsObject() {
		return
	}
	counter.responseObserved = true
	var frame geminiImageFrame
	candidates := gjson.GetBytes(payload, "candidates").Array()
	indices, valid := geminiCandidateIndices(candidates)
	if !valid {
		return
	}
	for i, candidate := range candidates {
		index := indices[i]
		if index != 0 {
			continue
		}
		candidate.Get("content.parts").ForEach(func(_, part gjson.Result) bool {
			if part.Get("thought").Bool() {
				return true
			}
			if data, kind := geminiInlineImagePartInfo(part); kind != geminiImagePartNone {
				counter.observeImage(&frame, index, false, kind, data)
			}
			return true
		})
	}
}

// geminiInlineImagePartInfo matches antigravity.GeminiPart JSON decoding:
// camelCase inlineData, mimeType, and non-empty data only.
func geminiInlineImagePartInfo(part gjson.Result) (string, geminiImagePartKind) {
	image := part.Get("inlineData")
	if !image.IsObject() {
		return "", geminiImagePartNone
	}
	mimeType := image.Get("mimeType")
	kind := geminiImageKindForMIME(strings.ToLower(strings.TrimSpace(mimeType.String())))
	if kind == geminiImagePartNone {
		return "", geminiImagePartNone
	}
	data := image.Get("data")
	if data.Type == gjson.String && strings.TrimSpace(data.String()) != "" {
		return data.String(), kind
	}
	return "", geminiImagePartNone
}

func geminiCompatDeliverableImagePart(part gjson.Result) (string, bool, bool) {
	for _, key := range []string{"inlineData", "inline_data", "fileData", "file_data"} {
		media := part.Get(key)
		if !media.IsObject() {
			continue
		}
		mime := media.Get("mimeType")
		if !mime.Exists() {
			mime = media.Get("mime_type")
		}
		normalizedMIME := strings.ToLower(strings.TrimSpace(mime.String()))
		if !isGeminiInlineImageMIMEType(normalizedMIME) {
			continue
		}
		if key == "fileData" || key == "file_data" {
			uri := media.Get("fileUri")
			if !uri.Exists() {
				uri = media.Get("file_uri")
			}
			rawURI := uri.String()
			if uri.Type != gjson.String || strings.TrimSpace(rawURI) == "" {
				continue
			}
			safeURI := strings.NewReplacer("<", "%3C", ">", "%3E", "\r", "%0D", "\n", "%0A").Replace(rawURI)
			u, err := url.Parse(safeURI)
			if err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
				return rawURI, true, true
			}
			continue
		}
		data := media.Get("data")
		if data.Type == gjson.String && isValidBase64(data.String()) {
			return data.String(), false, true
		}
	}
	return "", false, false
}

// Gemini index is a protobuf scalar: omission denotes zero, even when
// candidate zero is not first on the wire. Reject ambiguous identities before
// delivering a frame or assigning any of its images to a billable candidate.
func geminiCandidateIndices(candidates []gjson.Result) ([]int64, bool) {
	indices := make([]int64, len(candidates))
	var seen map[int64]struct{}
	if len(candidates) > 1 {
		seen = make(map[int64]struct{}, len(candidates))
	}
	for i, candidate := range candidates {
		if !candidate.IsObject() {
			return nil, false
		}
		if index := candidate.Get("index"); index.Exists() {
			n, err := strconv.ParseUint(index.Raw, 10, 31)
			if index.Type != gjson.Number || err != nil {
				return nil, false
			}
			indices[i] = int64(n)
		}
		if seen != nil {
			if _, duplicate := seen[indices[i]]; duplicate {
				return nil, false
			}
			seen[indices[i]] = struct{}{}
		}
	}
	return indices, true
}

func (counter *geminiImageOutputCounter) observe(payload []byte) {
	if counter == nil || !gjson.ValidBytes(payload) || !gjson.ParseBytes(payload).IsObject() {
		return
	}
	// We inspect the upstream response before content conversion. Zero images
	// is an observed result too; refusal and usage-only frames cannot invent an
	// image charge. Trailers never erase images counted in an earlier frame.
	counter.responseObserved = true
	var frame geminiImageFrame
	candidates := gjson.GetBytes(payload, "candidates").Array()
	indices, valid := geminiCandidateIndices(candidates)
	if !valid {
		return
	}
	for i, candidate := range candidates {
		index := indices[i]
		candidate.Get("content.parts").ForEach(func(_, part gjson.Result) bool {
			if part.Get("thought").Bool() {
				return true
			}
			if data, file, kind := geminiImagePartInfo(part); kind != geminiImagePartNone && strings.TrimSpace(data) != "" {
				counter.observeImage(&frame, index, file, kind, data)
			}
			return true
		})
	}
}

func observedGeminiImageOutputs(c *gin.Context) int {
	counter := geminiImageOutputCounterFromContext(c)
	if counter == nil {
		return 0
	}
	return counter.count
}

func markGeminiImageResponseObserved(c *gin.Context) {
	if counter := geminiImageOutputCounterFromContext(c); counter != nil {
		counter.responseObserved = true
	}
}

func recordDeliveredGeminiCompatImage(c *gin.Context) {
	if counter := geminiImageOutputCounterFromContext(c); counter != nil {
		counter.responseObserved = true
		counter.count++
	}
}

// resolveGeminiImageCount 决定本次请求按几张图计费。
//
// 优先用上游真正返回的图片数：走 GeminiMessagesCompatService 的账号多是
// API Key + 自定义模型映射，客户端请求名和上游模型名都可能是站长自取的别名
// （issue #5358 里的 nana-banana-2），isImageGenerationModel 的白名单必然判不出，
// 于是 ImageCount=0，calculateRecordUsageCost 整条按次计费分支不触发，
// 生图请求全部记 $0。
//
// 只有未观测到有效响应时才退回模型名启发式。已经观测到的零图片结果
// （包括安全拒绝和纯文本响应）不能根据图片模型名制造一张图片的费用。
func resolveGeminiImageCount(c *gin.Context, originalModel, mappedModel string) int {
	if counter := geminiImageOutputCounterFromContext(c); counter != nil &&
		(counter.responseObserved || counter.count > 0) {
		return counter.count
	}
	if isImageGenerationModel(originalModel) || isImageGenerationModel(mappedModel) {
		return 1
	}
	return 0
}

// countGeminiImageOutputs 统计一段 Gemini 响应 JSON 里的可计费图片产出数。
// 同时识别 inlineData、fileData 及 snake_case 字段，跳过 thought=true 的思考中间帧。
// 当同一 candidate 同时返回 SVG（image/svg+xml）与压平位图预览时按 max(raster, svg) 计数，
// 避免 SVG+PNG 预览被双倍计费，同时保证纯 SVG 输出与多层位图输出准确计数。
func countGeminiImageOutputs(payload []byte) int {
	var counter geminiImageOutputCounter
	counter.observe(payload)
	return counter.count
}

type geminiImagePartKind uint8

const (
	geminiImagePartNone geminiImagePartKind = iota
	geminiImagePartRaster
	geminiImagePartSVG
)

func geminiImagePartData(part gjson.Result) (string, bool) {
	data, file, kind := geminiImagePartInfo(part)
	if kind == geminiImagePartNone {
		return "", false
	}
	return data, file
}

func geminiImagePartInfo(part gjson.Result) (string, bool, geminiImagePartKind) {
	for _, key := range []string{"inlineData", "inline_data", "fileData", "file_data"} {
		image := part.Get(key)
		mimeType := image.Get("mimeType")
		if !mimeType.Exists() {
			mimeType = image.Get("mime_type")
		}
		normalizedMIME := strings.ToLower(strings.TrimSpace(mimeType.String()))
		kind := geminiImageKindForMIME(normalizedMIME)
		if kind == geminiImagePartNone {
			continue
		}
		data := image.Get("data")
		if key == "fileData" || key == "file_data" {
			data = image.Get("fileUri")
			if !data.Exists() {
				data = image.Get("file_uri")
			}
		}
		// 只认带有实际数据或 URI 的图片 part；同一个 part 最多计费一次。
		if data.Type == gjson.String && strings.TrimSpace(data.String()) != "" {
			return data.String(), key == "fileData" || key == "file_data", kind
		}
	}
	return "", false, geminiImagePartNone
}

func geminiImageKindForMIME(mimeType string) geminiImagePartKind {
	if isGeminiInlineImageMIMEType(mimeType) {
		return geminiImagePartRaster
	}
	if mimeType == "image/svg+xml" {
		return geminiImagePartSVG
	}
	return geminiImagePartNone
}
