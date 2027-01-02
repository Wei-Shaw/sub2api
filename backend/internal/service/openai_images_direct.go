package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type openAIImagesForceResponsesContextKey struct{}
type openAIImagesForceUnifiedGenerationsContextKey struct{}

func withOpenAIImagesForceResponses(ctx context.Context) context.Context {
	return context.WithValue(ctx, openAIImagesForceResponsesContextKey{}, true)
}

func isOpenAIImagesForceResponses(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	forced, _ := ctx.Value(openAIImagesForceResponsesContextKey{}).(bool)
	return forced
}

func withOpenAIImagesForceUnifiedGenerations(ctx context.Context) context.Context {
	return context.WithValue(ctx, openAIImagesForceUnifiedGenerationsContextKey{}, true)
}

func isOpenAIImagesForceUnifiedGenerations(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	forced, _ := ctx.Value(openAIImagesForceUnifiedGenerationsContextKey{}).(bool)
	return forced
}

func isGPTImage26Model(model string) bool {
	normalized := strings.ToLower(strings.TrimSpace(model))
	return normalized == "gpt-image-2.6" || strings.HasPrefix(normalized, "gpt-image-2.6-")
}

// 显式列出已接入的模型，不把未来模型或未知快照自动送到直调端点。
func usesCodexDirectImages(model string) bool {
	if isGPTImage26Model(model) {
		return true
	}
	switch strings.TrimSpace(model) {
	case "gpt-image-1.5", "gpt-image-2",
		"gpt-image-2.5-flare", "gpt-image-2.5-sunburst",
		"gpt-image-2.5-flare-2026-09-08", "gpt-image-2.5-sunburst-2026-09-08":
		return true
	default:
		return false
	}
}

// Codex Responses binds image_generation to an internal model and cannot
// preserve the requested 2.6 model. Do not fall back to that bridge for 2.6.
func requiresCodexDirectImages(model string) bool {
	return isGPTImage26Model(model)
}

// 正式转发与后台测试共用同一份端点选择和请求构造。
func buildOpenAIImagesOAuthPayload(parsed *OpenAIImagesRequest, model string) ([]byte, string, error) {
	return buildOpenAIImagesOAuthPayloadForContext(context.Background(), parsed, model)
}

func buildOpenAIImagesOAuthPayloadForContext(ctx context.Context, parsed *OpenAIImagesRequest, model string) ([]byte, string, error) {
	if parsed == nil {
		return nil, "", fmt.Errorf("parsed images request is required")
	}
	if !usesCodexDirectImages(model) {
		body, err := buildOpenAIImagesResponsesRequest(parsed, model)
		return body, chatgptCodexURL, err
	}
	if strings.TrimSpace(parsed.Prompt) == "" {
		return nil, "", fmt.Errorf("prompt is required")
	}
	// 只把已解析并校验的图片字段发送给上游，避免客户端注入任意 JSON 字段。
	payload := make(map[string]any, 16)
	payload["model"] = model
	prompt := parsed.Prompt
	if !parsed.Multipart && gjson.ValidBytes(parsed.Body) {
		if rawPrompt := gjson.GetBytes(parsed.Body, "prompt").String(); rawPrompt != "" {
			prompt = rawPrompt
		}
	}
	// Codex direct Images ignores the `size` field for gpt-image-2 (~1.57M fixed
	// pixel budget) but honors natural-language aspect ratio hints in `prompt`.
	// Mutate only the local variable so retries reusing `parsed` never duplicate it.
	prompt = appendCodexGPTImage2AspectRatioHint(prompt, parsed, model)
	payload["prompt"] = prompt
	for _, field := range []struct {
		key   string
		value string
	}{
		{"size", parsed.Size}, {"quality", parsed.Quality}, {"complexity", parsed.Complexity},
		{"background", parsed.Background}, {"output_format", parsed.OutputFormat},
		{"moderation", parsed.Moderation}, {"input_fidelity", parsed.InputFidelity},
		{"style", parsed.Style},
	} {
		if value := strings.TrimSpace(field.value); value != "" {
			payload[field.key] = value
		}
	}
	if parsed.N > 1 {
		payload["n"] = parsed.N
	}
	if parsed.OutputCompression != nil {
		payload["output_compression"] = *parsed.OutputCompression
	}
	if parsed.PartialImages != nil {
		payload["partial_images"] = *parsed.PartialImages
	}
	if parsed.FrameCount != nil {
		payload["frame_count"] = *parsed.FrameCount
	}
	if parsed.FrameDurationMS != nil {
		payload["frame_duration_ms"] = *parsed.FrameDurationMS
	}
	if parsed.SVG != nil {
		payload["svg"] = parsed.SVG
	}
	if parsed.Stream {
		payload["stream"] = true
	}

	endpoint := "/images/generations"
	if parsed.IsEdits() && !isOpenAIImagesForceUnifiedGenerations(ctx) {
		endpoint = "/images/edits"
	}
	if parsed.IsEdits() || parsed.HasImageInputs() {
		images := make([]map[string]string, 0, len(parsed.InputImageURLs)+len(parsed.Uploads))
		for _, imageURL := range parsed.InputImageURLs {
			if imageURL = strings.TrimSpace(imageURL); imageURL != "" {
				images = append(images, map[string]string{"image_url": imageURL})
			}
		}
		for _, upload := range parsed.Uploads {
			url, err := openAIImageUploadToDataURL(upload)
			if err != nil {
				return nil, "", err
			}
			images = append(images, map[string]string{"image_url": url})
		}
		if len(images) == 0 {
			return nil, "", fmt.Errorf("image input is required")
		}
		payload["images"] = images
		mask := strings.TrimSpace(parsed.MaskImageURL)
		if parsed.MaskUpload != nil {
			var err error
			mask, err = openAIImageUploadToDataURL(*parsed.MaskUpload)
			if err != nil {
				return nil, "", err
			}
		}
		if mask != "" {
			payload["mask"] = map[string]string{"image_url": mask}
		}
		markup := strings.TrimSpace(parsed.MarkupImageURL)
		if parsed.MarkupUpload != nil {
			var err error
			markup, err = openAIImageUploadToDataURL(*parsed.MarkupUpload)
			if err != nil {
				return nil, "", err
			}
		}
		if markup != "" {
			payload["markup"] = map[string]string{"image_url": markup}
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, "", fmt.Errorf("marshal Codex Images request: %w", err)
	}
	return body, strings.TrimSuffix(chatgptCodexURL, "/responses") + endpoint, nil
}

type openAIImageAspectRatio struct {
	width  int
	height int
}

// Canonical aspect ratios accepted when translating an explicit WxH size into a
// prompt hint for gpt-image-2 Codex direct image requests. Keys are GCD-reduced
// (e.g. 21:9 reduces to 7:3) and values are the canonical display ratio.
var codexGPTImage2CanonicalAspectRatios = map[openAIImageAspectRatio]string{
	{1, 1}:  "1:1",
	{3, 2}:  "3:2",
	{2, 3}:  "2:3",
	{4, 3}:  "4:3",
	{3, 4}:  "3:4",
	{16, 9}: "16:9",
	{9, 16}: "9:16",
	{7, 3}:  "21:9",
	{3, 7}:  "9:21",
	{4, 5}:  "4:5",
	{5, 4}:  "5:4",
	{2, 1}:  "2:1",
	{1, 2}:  "1:2",
}

// Unreduced standard ratio literals recognized in user prompts without requiring
// surrounding aspect-ratio keywords. Keeping this unreduced prevents clock times
// like 10:20 (which reduces to 1:2) from being mistaken for aspect ratios.
var codexGPTImage2KnownPromptAspectRatios = map[openAIImageAspectRatio]struct{}{
	{1, 1}:  {},
	{3, 2}:  {},
	{2, 3}:  {},
	{4, 3}:  {},
	{3, 4}:  {},
	{16, 9}: {},
	{9, 16}: {},
	{21, 9}: {},
	{9, 21}: {},
	{4, 5}:  {},
	{5, 4}:  {},
	{2, 1}:  {},
	{1, 2}:  {},
}

var (
	codexAspectRatioCandidateRe     = regexp.MustCompile(`(\d+)\s*[:：]\s*(\d+)`)
	codexAspectRatioContextBeforeRe = regexp.MustCompile(`(?i)(?:(?:\b(?:aspect[\s-]*ratio|ratio|format|canvas|frame)\b|(?:^|[\s(\[{"'])--ar\b|\bar\b|画幅|比例|长宽比|宽高比|纵横比)\s*(?:of\b|is\b|to\b|for\b|为|是)?\s*[:：=\-]?\s*)$`)
	codexAspectRatioContextAfterRe  = regexp.MustCompile(`(?i)^\s*(?:(?:square|landscape|portrait|vertical|horizontal|wide(?:screen)?)\s+)?(?:(?:aspect[\s-]*ratio|ratio|format|canvas|frame)\b|画幅|比例|长宽比|宽高比|纵横比)`)
	codexNonRatioContextBeforeRe    = regexp.MustCompile(`(?i)(?:\b(?:score|scored|scores|scoreboard|time|clock|timer|stopwatch)\b|比分|战绩|领先|时间|时钟|表盘)\s*(?:is\b|of\b|shows?\b|showing\b|reads?\b|reading\b|display(?:s|ing)?\b|at\b|为|是)?\s*[:：=\-]?\s*$`)
	codexTimeMeridiemAfterRe        = regexp.MustCompile(`(?i)^\s*(?:am|pm|a\.m\.|p\.m\.)(?:[^a-zA-Z]|$)`)
	codexChainedRatioBeforeRe       = regexp.MustCompile(`\d\s*[:：]\s*$`)
	codexChainedRatioAfterRe        = regexp.MustCompile(`^\s*[:：]\s*\d`)
	codexExplicitAspectPhraseRe     = regexp.MustCompile(`(?i)(?:\b(?:square|landscape|portrait|vertical|horizontal|wide(?:screen)?)\s+(?:aspect[\s-]*ratio|canvas|frame)\b|\baspect[\s-]*ratio\s*(?:of|is|[:：=])?\s*(?:square|landscape|portrait|vertical|horizontal|wide(?:screen)?|\d+\s*(?:by|to|x|×)\s*\d+)\b|(?:正方形|宽屏|横屏|竖屏|横版|竖版)\s*(?:画幅|比例|构图)|(?:画幅|比例|长宽比|宽高比|纵横比)\s*(?:为|是|:|：)?\s*(?:正方形|方图|横版|竖版|横屏|竖屏|宽屏))`)
)

func appendCodexGPTImage2AspectRatioHint(prompt string, parsed *OpenAIImagesRequest, model string) string {
	if strings.TrimSpace(model) != "gpt-image-2" {
		return prompt
	}
	if parsed == nil || !parsed.ExplicitSize || hasCodexDirectImageMaskOrMarkup(parsed) {
		return prompt
	}
	size := strings.TrimSpace(parsed.Size)
	if size == "" || strings.EqualFold(size, "auto") {
		return prompt
	}
	hint, ok := codexGPTImage2AspectRatioHint(size)
	if !ok || promptHasExplicitAspectRatio(prompt) {
		return prompt
	}
	return prompt + "\n\n" + hint
}

func hasCodexDirectImageMaskOrMarkup(parsed *OpenAIImagesRequest) bool {
	return parsed.HasMask ||
		parsed.MaskUpload != nil ||
		strings.TrimSpace(parsed.MaskImageURL) != "" ||
		parsed.MarkupUpload != nil ||
		strings.TrimSpace(parsed.MarkupImageURL) != ""
}

func codexGPTImage2AspectRatioHint(size string) (string, bool) {
	width, height, ok := parseImageBillingDimensions(size)
	if !ok {
		return "", false
	}
	g := gcdInt(width, height)
	ratio, ok := codexGPTImage2CanonicalAspectRatios[openAIImageAspectRatio{
		width:  width / g,
		height: height / g,
	}]
	if !ok {
		return "", false
	}
	orientation := "square"
	if width > height {
		orientation = "landscape"
	} else if width < height {
		orientation = "portrait"
	}
	return fmt.Sprintf("Use a %s %s aspect ratio.", ratio, orientation), true
}

func gcdInt(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	if a < 0 {
		return -a
	}
	return a
}

func promptHasExplicitAspectRatio(prompt string) bool {
	if codexExplicitAspectPhraseRe.MatchString(prompt) {
		return true
	}
	for _, match := range codexAspectRatioCandidateRe.FindAllStringSubmatchIndex(prompt, -1) {
		if match[0] > 0 {
			prev, _ := utf8.DecodeLastRuneInString(prompt[:match[0]])
			if prev == '.' || (prev >= '0' && prev <= '9') {
				continue
			}
		}
		if match[1] < len(prompt) {
			next, _ := utf8.DecodeRuneInString(prompt[match[1]:])
			if next == '.' || (next >= '0' && next <= '9') {
				continue
			}
		}
		before := prompt[:match[0]]
		after := prompt[match[1]:]
		if codexChainedRatioBeforeRe.MatchString(before) || codexChainedRatioAfterRe.MatchString(after) {
			continue
		}
		rawW := prompt[match[2]:match[3]]
		rawH := prompt[match[4]:match[5]]
		if (len(rawW) > 1 && rawW[0] == '0') || (len(rawH) > 1 && rawH[0] == '0') {
			continue
		}
		w, errW := strconv.Atoi(rawW)
		h, errH := strconv.Atoi(rawH)
		if errW != nil || errH != nil || w <= 0 || h <= 0 {
			continue
		}
		if codexTimeMeridiemAfterRe.MatchString(after) {
			continue
		}
		if codexAspectRatioContextBeforeRe.MatchString(before) || codexAspectRatioContextAfterRe.MatchString(after) {
			return true
		}
		if codexNonRatioContextBeforeRe.MatchString(before) {
			continue
		}
		if _, ok := codexGPTImage2KnownPromptAspectRatios[openAIImageAspectRatio{width: w, height: h}]; ok {
			return true
		}
	}
	return false
}

// 原生 JSON 响应与后台图片预览使用同一份校验，防止空 data 被计为成功。
func parseCodexDirectImagesResponse(body []byte) ([]openAIResponsesImageResult, error) {
	if !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("invalid Images API JSON response")
	}
	if upstreamErr := openAIImagesUpstreamErrorFromSSEPayload(body); upstreamErr != nil {
		return nil, upstreamErr
	}
	root := gjson.ParseBytes(body)
	if upstreamErr := openAIImagesUpstreamErrorFromGJSON(root.Get("error"), ""); upstreamErr != nil {
		return nil, upstreamErr
	}
	var results []openAIResponsesImageResult
	for _, item := range root.Get("data").Array() {
		result := strings.TrimSpace(item.Get("b64_json").String())
		if result == "" {
			continue
		}
		meta := func(key string) string {
			if value := item.Get(key).String(); value != "" {
				return value
			}
			return root.Get(key).String()
		}
		results = append(results, openAIResponsesImageResult{
			Result: result, RevisedPrompt: item.Get("revised_prompt").String(),
			OutputFormat: meta("output_format"), Size: meta("size"),
			Quality: meta("quality"), Background: meta("background"), Model: meta("model"),
		})
	}
	if len(results) == 0 {
		return nil, &OpenAIImagesUpstreamError{StatusCode: 502, ErrorType: "upstream_error", Message: "Images API returned no image output"}
	}
	reconcileOpenAIResponsesImageResultSizes(results, nil)
	return results, nil
}

func codexDirectImageURL(body []byte, path, outputFormat string) []byte {
	if result := gjson.GetBytes(body, path+"b64_json").String(); result != "" {
		body, _ = sjson.SetBytes(body, path+"url", "data:"+openAIImageOutputMIMEType(outputFormat)+";base64,"+result)
		body, _ = sjson.DeleteBytes(body, path+"b64_json")
	}
	return body
}

func isOpenAIImagesMainModelError(status int, body []byte) bool {
	if !isOpenAICodexPlanGatedModelError(status, body) {
		return false
	}
	message := extractUpstreamErrorMessage(body)
	model := openAIImagesResponsesMainModelValue()
	return strings.Contains(message, "'"+model+"'") ||
		strings.Contains(message, `"`+model+`"`)
}

// Images 端点只输出图片；未提供输出分类时，output_tokens 全部是图片 token。
// 缓存图片数量只采信明确明细，不根据总缓存量猜测图文占比。
func codexDirectImagesUsage(body []byte) (OpenAIUsage, bool) {
	value := gjson.GetBytes(body, "usage")
	usage, ok := openAIUsageFromGJSON(value)
	if !ok {
		return usage, false
	}
	if !value.Get("output_tokens_details.image_tokens").Exists() {
		usage.ImageOutputTokens = usage.OutputTokens
	}
	cached := value.Get("input_tokens_details.cached_tokens_details")
	if !value.Get("input_tokens_details.cached_tokens").Exists() && cached.IsObject() {
		imageTokens, _ := boundedJSONNonNegativeInt(cached.Get("image_tokens"))
		textTokens, _ := boundedJSONNonNegativeInt(cached.Get("text_tokens"))
		usage.CacheReadInputTokens = min(imageTokens, max(usage.InputTokens, 0))
		usage.CacheReadInputTokens += min(textTokens, max(usage.InputTokens-usage.CacheReadInputTokens, 0))
	}
	imageCached, _ := boundedJSONNonNegativeInt(cached.Get("image_tokens"))
	usage.ImageCacheReadTokens = min(imageCached, max(usage.ImageInputTokens, 0), max(usage.CacheReadInputTokens, 0))
	return usage, true
}

func (s *OpenAIGatewayService) handleCodexDirectImagesNonStreamingResponse(resp *http.Response, c *gin.Context, parsed *OpenAIImagesRequest) (OpenAIUsage, int, []string, error) {
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		if shouldClassifyOpenAIUpstreamStreamReadError(err) {
			err = newOpenAIUpstreamStreamReadError(err)
		}
		return OpenAIUsage{}, 0, nil, err
	}
	results, err := parseCodexDirectImagesResponse(body)
	if err != nil {
		return OpenAIUsage{}, 0, nil, err
	}
	usage, _ := codexDirectImagesUsage(body)
	if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
		observer.Observe(gjson.GetBytes(body, "model").String(), true)
		for _, result := range results {
			observer.Observe(result.Model, true)
		}
	}
	clientModel := strings.TrimSpace(parsed.Model)
	if clientModel != "" {
		for i := range gjson.GetBytes(body, "data").Array() {
			body, _ = sjson.SetBytes(body, fmt.Sprintf("data.%d.model", i), clientModel)
		}
	}
	for i, item := range gjson.GetBytes(body, "data").Array() {
		if actualSize := detectOpenAIImageResultSize(item.Get("b64_json").String()); actualSize != "" {
			body, _ = sjson.SetBytes(body, fmt.Sprintf("data.%d.size", i), actualSize)
			if i == 0 {
				body, _ = sjson.SetBytes(body, "size", actualSize)
			}
		}
	}
	if parsed.ResponseFormat == "url" {
		for i, item := range gjson.GetBytes(body, "data").Array() {
			format := item.Get("output_format").String()
			if format == "" {
				format = gjson.GetBytes(body, "output_format").String()
			}
			if format == "" {
				format = parsed.OutputFormat
			}
			body = codexDirectImageURL(body, fmt.Sprintf("data.%d.", i), format)
		}
	}
	responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	contentType := "application/json"
	if s.cfg != nil && !s.cfg.Security.ResponseHeaders.Enabled {
		if upstreamType := strings.TrimSpace(resp.Header.Get("Content-Type")); upstreamType != "" {
			contentType = upstreamType
		}
	}
	c.Data(resp.StatusCode, contentType, body)
	return usage, len(results), openAIResponsesImageResultSizes(results), nil
}
