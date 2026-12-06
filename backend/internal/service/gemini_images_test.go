//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// geminiImagesStub 每次调用都返回一份新的回包（n>1 会调多次），并记下发给上游的请求体。
type geminiImagesStub struct {
	status int
	bodies []string // 第 i 次调用回 bodies[min(i, len-1)]
	calls  int
	sent   [][]byte
}

func (s *geminiImagesStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if req != nil && req.Body != nil {
		b, _ := io.ReadAll(req.Body)
		s.sent = append(s.sent, b)
	}
	i := s.calls
	if i >= len(s.bodies) {
		i = len(s.bodies) - 1
	}
	s.calls++
	return &http.Response{
		StatusCode: s.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(s.bodies[i])),
	}, nil
}

func (s *geminiImagesStub) DoWithTLS(req *http.Request, p string, id int64, n int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, p, id, n)
}

func newGeminiImagesService(status int, bodies ...string) (*GeminiMessagesCompatService, *geminiImagesStub) {
	stub := &geminiImagesStub{status: status, bodies: bodies}
	return &GeminiMessagesCompatService{
		httpUpstream:     stub,
		cfg:              &config.Config{},
		rateLimitService: NewRateLimitService(&errorPolicyRepoStub{}, nil, &config.Config{}, nil, nil),
	}, stub
}

func newGeminiImagesContext(path, contentType string, body []byte) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", contentType)
	return c, rec
}

func parseGeminiImagesJSON(t *testing.T, body string) *OpenAIImagesRequest {
	t.Helper()
	c, _ := newGeminiImagesContext("/v1/images/generations", "application/json", []byte(body))
	req, err := ParseGeminiImagesRequest(c, []byte(body))
	require.NoError(t, err)
	return req
}

// 一张图 + 一张 Gemini 3 的中间草图（thought）+ 一段文字。
const geminiImageOKBody = `{"candidates":[{"content":{"role":"model","parts":[` +
	`{"inlineData":{"mimeType":"image/png","data":"DRAFT"},"thought":true},` +
	`{"text":"Here is your image."},` +
	`{"inlineData":{"mimeType":"image/jpeg","data":"SU1BR0U="}}]},"finishReason":"STOP"}],` +
	`"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":1290,"totalTokenCount":1302}}`

func TestParseGeminiImagesRequest_Validation(t *testing.T) {
	cases := []struct {
		name, body, wantErr string
	}{
		{"ok", `{"model":"gemini-3-pro-image","prompt":"a cat","size":"1536x1024","n":2}`, ""},
		{"missing model", `{"prompt":"a cat"}`, "model is required"},
		{"missing prompt", `{"model":"gemini-3-pro-image"}`, "prompt is required"},
		{"stream", `{"model":"gemini-3-pro-image","prompt":"a cat","stream":true}`, "streaming is not supported"},
		{"n too big", `{"model":"gemini-3-pro-image","prompt":"a cat","n":5}`, "n must be at most 4"},
		{"bad size", `{"model":"gemini-3-pro-image","prompt":"a cat","size":"big"}`, "invalid size"},
		{"bad image_size", `{"model":"gemini-3-pro-image","prompt":"a cat","image_size":"8K"}`, "image_size must be one of"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newGeminiImagesContext("/v1/images/generations", "application/json", []byte(tc.body))
			req, err := ParseGeminiImagesRequest(c, []byte(tc.body))
			if tc.wantErr == "" {
				require.NoError(t, err)
				require.Equal(t, "gemini-3-pro-image", req.Model)
				require.Equal(t, 2, req.N)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}

	// edits 带遮罩：Gemini 没有遮罩编辑，明确拒绝。
	body := `{"model":"gemini-3-pro-image","prompt":"make it blue","images":[{"image_url":"https://example.com/a.png"}],"mask":{"image_url":"https://example.com/m.png"}}`
	c, _ := newGeminiImagesContext("/v1/images/edits", "application/json", []byte(body))
	_, err := ParseGeminiImagesRequest(c, []byte(body))
	require.ErrorContains(t, err, "mask is not supported")
}

func TestGeminiImagesImageConfig(t *testing.T) {
	cases := []struct {
		body        string
		wantCfg     map[string]any
		wantBilling string
	}{
		{`{"model":"m","prompt":"p"}`, nil, "1K"},
		{`{"model":"m","prompt":"p","size":"auto"}`, nil, "1K"},
		{`{"model":"m","prompt":"p","size":"1024x1024"}`, map[string]any{"aspectRatio": "1:1", "imageSize": "1K"}, "1K"},
		{`{"model":"m","prompt":"p","size":"1536x1024"}`, map[string]any{"aspectRatio": "3:2", "imageSize": "2K"}, "2K"},
		{`{"model":"m","prompt":"p","size":"1024x1792"}`, map[string]any{"aspectRatio": "9:16", "imageSize": "2K"}, "2K"},
		{`{"model":"m","prompt":"p","size":"4K"}`, map[string]any{"imageSize": "4K"}, "4K"},
		// 扩展字段优先，原样交给 Gemini。
		{`{"model":"m","prompt":"p","size":"1024x1024","aspect_ratio":"21:9","image_size":"4k"}`, map[string]any{"aspectRatio": "21:9", "imageSize": "4K"}, "4K"},
	}
	for _, tc := range cases {
		cfg, billing, err := geminiImagesImageConfig(parseGeminiImagesJSON(t, tc.body))
		require.NoError(t, err, tc.body)
		require.Equal(t, tc.wantCfg, cfg, tc.body)
		require.Equal(t, tc.wantBilling, billing, tc.body)
	}
}

func TestGeminiForwardAsImages_Generation(t *testing.T) {
	svc, stub := newGeminiImagesService(http.StatusOK, geminiImageOKBody)
	req := parseGeminiImagesJSON(t, `{"model":"gemini-3-pro-image","prompt":"a red fox","size":"1536x1024"}`)
	c, rec := newGeminiImagesContext("/v1/images/generations", "application/json", nil)

	res, err := svc.ForwardAsImages(context.Background(), c, geminiPoolModeAPIKeyAccount(), req, "gemini-3-pro-image")
	require.NoError(t, err)
	require.Equal(t, 1, stub.calls)

	// 上游请求：提示词、出图模态、尺寸。
	sent := stub.sent[0]
	require.Equal(t, "a red fox", gjson.GetBytes(sent, "contents.0.parts.0.text").String())
	require.Equal(t, `["TEXT","IMAGE"]`, gjson.GetBytes(sent, "generationConfig.responseModalities").Raw)
	require.Equal(t, "3:2", gjson.GetBytes(sent, "generationConfig.imageConfig.aspectRatio").String())
	require.Equal(t, "2K", gjson.GetBytes(sent, "generationConfig.imageConfig.imageSize").String())

	// 回包：OpenAI Images 格式，只收最终图（不收 thought 草图和文字）。
	require.Equal(t, http.StatusOK, rec.Code)
	out := rec.Body.String()
	require.True(t, gjson.Get(out, "created").Exists())
	require.Equal(t, int64(1), gjson.Get(out, "data.#").Int())
	require.Equal(t, "SU1BR0U=", gjson.Get(out, "data.0.b64_json").String())
	require.False(t, gjson.Get(out, "data.0.url").Exists())
	require.Equal(t, "jpeg", gjson.Get(out, "output_format").String())
	require.Equal(t, int64(12), gjson.Get(out, "usage.input_tokens").Int())
	require.Equal(t, int64(1290), gjson.Get(out, "usage.output_tokens").Int())

	require.Equal(t, 1, res.ImageCount)
	require.Equal(t, "2K", res.ImageSize)
	require.Equal(t, 12, res.Usage.InputTokens)
	require.Equal(t, 1290, res.Usage.OutputTokens)
	require.False(t, res.Stream)
}

func TestGeminiForwardAsImages_MultipleAndURL(t *testing.T) {
	svc, stub := newGeminiImagesService(http.StatusOK, geminiImageOKBody)
	req := parseGeminiImagesJSON(t, `{"model":"gemini-3-pro-image","prompt":"a red fox","n":3,"response_format":"url"}`)
	c, rec := newGeminiImagesContext("/v1/images/generations", "application/json", nil)

	res, err := svc.ForwardAsImages(context.Background(), c, geminiPoolModeAPIKeyAccount(), req, "gemini-3-pro-image")
	require.NoError(t, err)
	require.Equal(t, 3, stub.calls, "one upstream call per image")
	require.False(t, gjson.GetBytes(stub.sent[0], "generationConfig.imageConfig").Exists(), "no size → Gemini default")
	out := rec.Body.String()
	require.Equal(t, int64(3), gjson.Get(out, "data.#").Int())
	require.Equal(t, "data:image/jpeg;base64,SU1BR0U=", gjson.Get(out, "data.2.url").String())
	require.Equal(t, "SU1BR0U=", gjson.Get(out, "data.2.b64_json").String())
	require.Equal(t, int64(36), gjson.Get(out, "usage.input_tokens").Int())
	require.Equal(t, 3, res.ImageCount)
	require.Equal(t, "1K", res.ImageSize)
}

func TestGeminiForwardAsImages_EditsMultipart(t *testing.T) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("model", "gemini-3-pro-image")
	_ = w.WriteField("prompt", "make the sky purple")
	fw, _ := w.CreateFormFile("image", "in.png")
	png := []byte("\x89PNG\r\n\x1a\nfake")
	_, _ = fw.Write(png)
	_ = w.Close()

	c, rec := newGeminiImagesContext("/v1/images/edits", w.FormDataContentType(), buf.Bytes())
	req, err := ParseGeminiImagesRequest(c, buf.Bytes())
	require.NoError(t, err)
	require.Len(t, req.Uploads, 1)

	svc, stub := newGeminiImagesService(http.StatusOK, geminiImageOKBody)
	_, err = svc.ForwardAsImages(context.Background(), c, geminiPoolModeAPIKeyAccount(), req, "gemini-3-pro-image")
	require.NoError(t, err)
	sent := stub.sent[0]
	require.Equal(t, "make the sky purple", gjson.GetBytes(sent, "contents.0.parts.0.text").String())
	require.Equal(t, "image/png", gjson.GetBytes(sent, "contents.0.parts.1.inlineData.mimeType").String())
	require.Equal(t, "iVBORw0KGgpmYWtl", gjson.GetBytes(sent, "contents.0.parts.1.inlineData.data").String())
	require.Equal(t, int64(1), gjson.Get(rec.Body.String(), "data.#").Int())
}

func TestGeminiForwardAsImages_SafetyBlockIsContentBlock(t *testing.T) {
	for name, body := range map[string]string{
		"finishReason": `{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"IMAGE_SAFETY"}],"usageMetadata":{"promptTokenCount":9}}`,
		"promptBlock":  `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},"usageMetadata":{"promptTokenCount":9}}`,
	} {
		t.Run(name, func(t *testing.T) {
			svc, stub := newGeminiImagesService(http.StatusOK, body)
			req := parseGeminiImagesJSON(t, `{"model":"gemini-3-pro-image","prompt":"x"}`)
			c, rec := newGeminiImagesContext("/v1/images/generations", "application/json", nil)
			_, err := svc.ForwardAsImages(context.Background(), c, geminiPoolModeAPIKeyAccount(), req, "gemini-3-pro-image")
			require.True(t, IsUpstreamContentBlocked(err), "err=%v", err)
			require.Equal(t, 1, stub.calls)
			require.Equal(t, http.StatusForbidden, rec.Code)
			require.Equal(t, "content_policy_violation", gjson.Get(rec.Body.String(), "error.code").String())
			require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "content filter")
		})
	}
}

func TestGeminiForwardAsImages_TextOnlyFailsOver(t *testing.T) {
	svc, _ := newGeminiImagesService(http.StatusOK, `{"candidates":[{"content":{"role":"model","parts":[{"text":"I can describe it instead."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":7}}`)
	req := parseGeminiImagesJSON(t, `{"model":"gemini-3-pro-image","prompt":"x"}`)
	c, rec := newGeminiImagesContext("/v1/images/generations", "application/json", nil)
	_, err := svc.ForwardAsImages(context.Background(), c, geminiPoolModeAPIKeyAccount(), req, "gemini-3-pro-image")
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "err=%v", err)
	require.Equal(t, GeminiImagesNoImageReason, failoverErr.Reason)
	require.False(t, c.Writer.Written(), "nothing reaches the client before failover")
	require.Empty(t, rec.Body.String())
}

// 拿文字模型调 Images API：直接 400，不换号、不记账号故障。别名里带 image / banana 的照常换号。
func TestGeminiForwardAsImages_TextModelIsRequestError(t *testing.T) {
	textOnly := `{"candidates":[{"content":{"role":"model","parts":[{"text":"I am a text model."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":7}}`
	svc, stub := newGeminiImagesService(http.StatusOK, textOnly)
	req := parseGeminiImagesJSON(t, `{"model":"gemini-2.5-pro","prompt":"x"}`)
	c, rec := newGeminiImagesContext("/v1/images/generations", "application/json", nil)
	_, err := svc.ForwardAsImages(context.Background(), c, geminiPoolModeAPIKeyAccount(), req, "gemini-2.5-pro")
	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "no account walk for a text model")
	require.Equal(t, 1, stub.calls)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "does not generate images")
	_, recorded := c.Get(OpsUpstreamErrorsKey)
	require.False(t, recorded, "not attributed to the account")

	for _, alias := range []string{"nano-banana-pro", "my-image-model"} {
		svc, _ := newGeminiImagesService(http.StatusOK, textOnly)
		req := parseGeminiImagesJSON(t, `{"model":"`+alias+`","prompt":"x"}`)
		c, _ := newGeminiImagesContext("/v1/images/generations", "application/json", nil)
		_, err := svc.ForwardAsImages(context.Background(), c, geminiPoolModeAPIKeyAccount(), req, alias)
		require.True(t, errors.As(err, &failoverErr), alias)
	}
}

// n>1 时第一张出了、后面一张没出图：回已出的图，按实际张数计费，用量含两次调用，不换号重出。
func TestGeminiForwardAsImages_PartialFailureReturnsImagesSoFar(t *testing.T) {
	svc, stub := newGeminiImagesService(http.StatusOK, geminiImageOKBody, `{"candidates":[{"content":{"parts":[{"text":"no"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2}}`)
	req := parseGeminiImagesJSON(t, `{"model":"gemini-3-pro-image","prompt":"x","n":3}`)
	c, rec := newGeminiImagesContext("/v1/images/generations", "application/json", nil)
	res, err := svc.ForwardAsImages(context.Background(), c, geminiPoolModeAPIKeyAccount(), req, "gemini-3-pro-image")
	require.NoError(t, err)
	require.Equal(t, 2, stub.calls, "stops at the first failure")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(1), gjson.Get(rec.Body.String(), "data.#").Int())
	require.Equal(t, 1, res.ImageCount)
	require.Equal(t, 13, res.Usage.InputTokens, "both upstream calls are accounted")
	require.Equal(t, 1292, res.Usage.OutputTokens)
}

// 后面一张回包解析失败（不是换号错误也一样）：回已出的图，不写 502。
func TestGeminiForwardAsImages_PartialOnUnparseableLaterResponse(t *testing.T) {
	svc, stub := newGeminiImagesService(http.StatusOK, geminiImageOKBody, `not json`)
	req := parseGeminiImagesJSON(t, `{"model":"gemini-3-pro-image","prompt":"x","n":2}`)
	c, rec := newGeminiImagesContext("/v1/images/generations", "application/json", nil)
	res, err := svc.ForwardAsImages(context.Background(), c, geminiPoolModeAPIKeyAccount(), req, "gemini-3-pro-image")
	require.NoError(t, err)
	require.Equal(t, 2, stub.calls)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(1), gjson.Get(rec.Body.String(), "data.#").Int())
	require.Equal(t, 1, res.ImageCount)
}

// 第一张回包就解析失败：换号，不直接写 502。
func TestGeminiForwardAsImages_UnparseableFirstResponseFailsOver(t *testing.T) {
	svc, _ := newGeminiImagesService(http.StatusOK, `not json`)
	req := parseGeminiImagesJSON(t, `{"model":"gemini-3-pro-image","prompt":"x"}`)
	c, rec := newGeminiImagesContext("/v1/images/generations", "application/json", nil)
	_, err := svc.ForwardAsImages(context.Background(), c, geminiPoolModeAPIKeyAccount(), req, "gemini-3-pro-image")
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "err=%v", err)
	require.Empty(t, rec.Body.String())
}

// 后面一张因内容安全不出图：已写 403，不回部分结果。
func TestGeminiForwardAsImages_LaterSafetyBlockStillBlocks(t *testing.T) {
	svc, _ := newGeminiImagesService(http.StatusOK, geminiImageOKBody, `{"candidates":[{"content":{"parts":[]},"finishReason":"IMAGE_SAFETY"}]}`)
	req := parseGeminiImagesJSON(t, `{"model":"gemini-3-pro-image","prompt":"x","n":2}`)
	c, rec := newGeminiImagesContext("/v1/images/generations", "application/json", nil)
	_, err := svc.ForwardAsImages(context.Background(), c, geminiPoolModeAPIKeyAccount(), req, "gemini-3-pro-image")
	require.True(t, IsUpstreamContentBlocked(err))
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.False(t, gjson.Get(rec.Body.String(), "data").Exists())
}

// dealon 的审核拒绝在 Images 入口同样回 403 内容拦截（OpenAI 错误格式）。
func TestGeminiForwardAsImages_UpstreamContentErrorBlocks(t *testing.T) {
	svc, stub := newGeminiImagesService(http.StatusUnavailableForLegalReasons, dealonContentErrorBody)
	req := parseGeminiImagesJSON(t, `{"model":"gemini-3-pro-image","prompt":"x"}`)
	c, rec := newGeminiImagesContext("/v1/images/generations", "application/json", nil)
	_, err := svc.ForwardAsImages(context.Background(), c, dealonLikePoolAccount(), req, "gemini-3-pro-image")
	require.True(t, IsUpstreamContentBlocked(err))
	require.Equal(t, 1, stub.calls)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Equal(t, "content_policy_violation", gjson.Get(rec.Body.String(), "error.code").String())
}

func TestGeminiImagesChatBody(t *testing.T) {
	req := parseGeminiImagesJSON(t, `{"model":"gemini-3-pro-image","prompt":"a cat"}`)
	body, err := GeminiImagesChatBody(req)
	require.NoError(t, err)
	require.Equal(t, "gemini-3-pro-image", gjson.GetBytes(body, "model").String())
	require.Equal(t, "user", gjson.GetBytes(body, "messages.0.role").String())
	require.Equal(t, "a cat", gjson.GetBytes(body, "messages.0.content.0.text").String())
	require.False(t, gjson.GetBytes(body, "stream").Bool())
}
