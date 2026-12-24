//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const geminiTestPNG = "iVBORw0KGgoAAAANSUhEUg=="

func newGeminiImageTestContext(t *testing.T) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost,
		"/v1beta/models/nana-banana-2:generateContent", strings.NewReader("{}"))
	return c
}

func geminiImageResponse(parts string) string {
	return `{"candidates":[{"content":{"role":"model","parts":[` + parts + `]},"finishReason":"STOP"}]}`
}

func TestCountGeminiImageOutputs(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    int
	}{
		{
			name:    "camelCase inlineData",
			payload: geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}`),
			want:    1,
		},
		{
			// 官方 SDK 与部分中转把字段回成 snake_case。
			name:    "snake_case inline_data",
			payload: geminiImageResponse(`{"inline_data":{"mime_type":"image/png","data":"` + geminiTestPNG + `"}}`),
			want:    1,
		},
		{
			name: "text and image mixed",
			payload: geminiImageResponse(`{"text":"here you go"},` +
				`{"inlineData":{"mimeType":"image/jpeg","data":"` + geminiTestPNG + `"}}`),
			want: 1,
		},
		{
			name: "multiple images",
			payload: geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}},` +
				`{"inlineData":{"mimeType":"image/webp","data":"` + geminiTestPNG + `"}}`),
			want: 2,
		},
		{
			name:    "uppercase mime type",
			payload: geminiImageResponse(`{"inlineData":{"mimeType":"IMAGE/PNG","data":"` + geminiTestPNG + `"}}`),
			want:    1,
		},
		{
			name:    "text only",
			payload: geminiImageResponse(`{"text":"no image here"}`),
			want:    0,
		},
		{
			// 非图片的内联附件（例如音频）不能按图片计费。
			name:    "non image mime type",
			payload: geminiImageResponse(`{"inlineData":{"mimeType":"audio/mpeg","data":"` + geminiTestPNG + `"}}`),
			want:    0,
		},
		{
			name:    "empty data is not billable",
			payload: geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":""}}`),
			want:    0,
		},
		{
			name:    "camelCase fileData",
			payload: geminiImageResponse(`{"fileData":{"mimeType":"image/jpeg","fileUri":"https://example.test/image.jpg"}}`),
			want:    1,
		},
		{
			name:    "snake_case file_data",
			payload: geminiImageResponse(`{"file_data":{"mime_type":"image/png","file_uri":"gs://bucket/image.png"}}`),
			want:    1,
		},
		{
			name:    "mixed inline and referenced images",
			payload: geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}},{"fileData":{"mimeType":"image/webp","fileUri":"https://example.test/image.webp"}}`),
			want:    2,
		},
		{
			name:    "a part is counted once",
			payload: geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"},"fileData":{"mimeType":"image/png","fileUri":"https://example.test/image.png"}}`),
			want:    1,
		},
		{
			name:    "non image file",
			payload: geminiImageResponse(`{"fileData":{"mimeType":"application/pdf","fileUri":"https://example.test/file.pdf"}}`),
			want:    0,
		},
		{
			name:    "empty file URI",
			payload: geminiImageResponse(`{"fileData":{"mimeType":"image/png","fileUri":"  "}}`),
			want:    0,
		},
		{
			name:    "missing file URI",
			payload: geminiImageResponse(`{"fileData":{"mimeType":"image/png"}}`),
			want:    0,
		},
		{
			name:    "non string file URI",
			payload: geminiImageResponse(`{"fileData":{"mimeType":"image/png","fileUri":123}}`),
			want:    0,
		},
		{
			name:    "svg layering with png preview counts as one",
			payload: geminiImageResponse(`{"inlineData":{"mimeType":"image/svg+xml","data":"PHN2Zz48L3N2Zz4="}},{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}`),
			want:    1,
		},
		{
			name:    "svg only counts as one",
			payload: geminiImageResponse(`{"inlineData":{"mimeType":"image/svg+xml","data":"PHN2Zz48L3N2Zz4="}}`),
			want:    1,
		},
		{
			name: "raster layer decomposition counts all non-thought layers",
			payload: geminiImageResponse(
				`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}},` +
					`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}},` +
					`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}},` +
					`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}`),
			want: 4,
		},
		{
			name: "thought image parts are excluded from billing count",
			payload: geminiImageResponse(
				`{"thought":true,"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}},` +
					`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}`),
			want: 1,
		},
		{
			name:    "thought only image parts count as zero",
			payload: geminiImageResponse(`{"thought":true,"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}`),
			want:    0,
		},
		{name: "empty payload", payload: "", want: 0},
		{name: "invalid json", payload: "not-json", want: 0},
		{name: "error response", payload: `{"error":{"code":429,"message":"quota"}}`, want: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, countGeminiImageOutputs([]byte(tc.payload)))
		})
	}
}

// 累积式 SSE 会把同一张图在后续 chunk 里整段重发，逐 chunk 累加会重复计费。
// 计数器取单个 payload 内的最大值，正是为了挡住这一点。
func TestObserveGeminiImageOutputs_CumulativeChunksDoNotDoubleCount(t *testing.T) {
	c := newGeminiImageTestContext(t)
	beginGeminiImageOutputObservation(c)

	oneImage := geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}`)
	for range 4 {
		observeGeminiImageOutputs(c, []byte(oneImage))
	}

	require.Equal(t, 1, observedGeminiImageOutputs(c))
}

func TestObserveGeminiImageOutputs_KeepsLargestChunk(t *testing.T) {
	c := newGeminiImageTestContext(t)
	beginGeminiImageOutputObservation(c)

	observeGeminiImageOutputs(c, []byte(geminiImageResponse(`{"text":"working"}`)))
	observeGeminiImageOutputs(c, []byte(geminiImageResponse(
		`{"inlineData":{"mimeType":"image/png","data":"`+geminiTestPNG+`"}},`+
			`{"inlineData":{"mimeType":"image/png","data":"`+geminiTestPNG+`"}}`)))
	// 收尾 chunk 只带 usageMetadata，不能把已数到的张数抹掉。
	observeGeminiImageOutputs(c, []byte(`{"usageMetadata":{"promptTokenCount":9}}`))

	require.Equal(t, 2, observedGeminiImageOutputs(c))
}

// failover 会拿同一个 gin.Context 重跑 Forward，计数器必须按次重置，
// 否则失败账号已经回吐的图会被叠加到成功账号的账单上。
func TestBeginGeminiImageOutputObservation_ResetsPerForward(t *testing.T) {
	c := newGeminiImageTestContext(t)
	oneImage := []byte(geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}`))

	beginGeminiImageOutputObservation(c)
	observeGeminiImageOutputs(c, oneImage)
	require.Equal(t, 1, observedGeminiImageOutputs(c))

	beginGeminiImageOutputObservation(c)
	require.Equal(t, 0, observedGeminiImageOutputs(c))
	observeGeminiImageOutputs(c, oneImage)
	require.Equal(t, 1, observedGeminiImageOutputs(c))
}

// issue #5358：自定义模型名（客户端名与上游映射名都不在白名单里）走 Gemini 原生
// generateContent 生图，改动前 ImageCount 恒为 0，calculateRecordUsageCost 的按次
// 计费分支整条不触发，四次生图全部记 $0。
func TestResolveGeminiImageCount(t *testing.T) {
	oneImage := []byte(geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}`))
	textOnly := []byte(geminiImageResponse(`{"text":"hello"}`))

	t.Run("custom model name bills by observed images", func(t *testing.T) {
		c := newGeminiImageTestContext(t)
		beginGeminiImageOutputObservation(c)
		observeGeminiImageOutputs(c, oneImage)

		require.False(t, isImageGenerationModel("nana-banana-2"), "前置条件：白名单判不出自定义名")
		require.Equal(t, 1, resolveGeminiImageCount(c, "nana-banana-2", "nana-banana-2"))
	})

	t.Run("text-only response does not bill requested image model", func(t *testing.T) {
		c := newGeminiImageTestContext(t)
		beginGeminiImageOutputObservation(c)
		observeGeminiImageOutputs(c, textOnly)

		require.Equal(t, 0, resolveGeminiImageCount(c, "gemini-3-pro-image-preview", "gemini-3-pro-image-preview"))
	})

	t.Run("text-only response does not bill mapped image model", func(t *testing.T) {
		c := newGeminiImageTestContext(t)
		beginGeminiImageOutputObservation(c)
		observeGeminiImageOutputs(c, textOnly)

		require.Equal(t, 0, resolveGeminiImageCount(c, "my-image-alias", "gemini-2.5-flash-image"))
	})

	t.Run("unobserved response retains legacy model fallback", func(t *testing.T) {
		c := newGeminiImageTestContext(t)
		beginGeminiImageOutputObservation(c)

		require.Equal(t, 1, resolveGeminiImageCount(c, "gemini-3-pro-image-preview", "gemini-3-pro-image-preview"))
		require.Equal(t, 1, resolveGeminiImageCount(c, "my-image-alias", "gemini-2.5-flash-image"))
	})

	t.Run("text model stays unbilled", func(t *testing.T) {
		c := newGeminiImageTestContext(t)
		beginGeminiImageOutputObservation(c)
		observeGeminiImageOutputs(c, textOnly)

		require.Equal(t, 0, resolveGeminiImageCount(c, "gemini-2.5-pro", "gemini-2.5-pro"))
	})

	t.Run("no counter on context degrades to name heuristic", func(t *testing.T) {
		c := newGeminiImageTestContext(t)
		require.Equal(t, 0, resolveGeminiImageCount(c, "nana-banana-2", "nana-banana-2"))
		require.Equal(t, 1, resolveGeminiImageCount(c, "gemini-3-pro-image", "gemini-3-pro-image"))
	})
}

// 端到端守住接线：/v1beta/models/{model}:generateContent 的非流式响应体
// 必须真的喂进计数器，否则上面的单测全绿而线上依然记 $0。
func TestHandleNativeNonStreamingResponse_FeedsImageCounter(t *testing.T) {
	c := newGeminiImageTestContext(t)
	beginGeminiImageOutputObservation(c)

	body := geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}`)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	svc := &GeminiMessagesCompatService{}
	usage, err := svc.handleNativeNonStreamingResponse(c, resp, false, nil, "")
	require.NoError(t, err)
	require.NotNil(t, usage)

	require.Equal(t, 1, observedGeminiImageOutputs(c))
	require.Equal(t, 1, resolveGeminiImageCount(c, "nana-banana-2", "nana-banana-2"))
}

// fileData from a custom native model must reach per-image billing without
// depending on the model-name heuristic (issue #8300).
func TestHandleNativeNonStreamingResponse_FileDataImageBilling(t *testing.T) {
	c := newGeminiImageTestContext(t)
	beginGeminiImageOutputObservation(c)
	body := geminiImageResponse(`{"file_data":{"mime_type":"image/jpeg","file_uri":"https://example.test/one.jpg"}},{"fileData":{"mimeType":"image/png","fileUri":"https://example.test/two.png"}}`)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	_, err := (&GeminiMessagesCompatService{}).handleNativeNonStreamingResponse(c, resp, false, nil, "")
	require.NoError(t, err)
	const model = "gemini-nano-banana-2.1"
	require.False(t, isImageGenerationModel(model))
	count := resolveGeminiImageCount(c, model, model)
	require.Equal(t, 2, count)
	groupID := int64(128)
	svc := &GatewayService{
		billingService: NewBillingService(&config.Config{}, nil),
		resolver:       newOpenAIImageChannelPricingResolverForTest(t, groupID, model, 0.25),
	}
	cost := svc.calculateRecordUsageCost(context.Background(),
		&ForwardResult{Model: model, ImageCount: count, ImageSize: "1K"},
		&APIKey{GroupID: i64p(groupID), Group: &Group{ID: groupID}},
		model, 0.15, 1.0, time.Time{})
	require.NotNil(t, cost)
	require.Equal(t, string(BillingModeImage), cost.BillingMode)
	require.InDelta(t, 0.50, cost.TotalCost, 1e-12)
}

func TestGeminiForwardNative_ImageTokenAccounting(t *testing.T) {
	const model = "gemini-nano-banana-3"
	const image = `{"inline_data":{"mime_type":"image/png","data":"` + geminiTestPNG + `"}}`
	const details = `,"candidates_tokens_details":[{"modality":"TEXT","token_count":20},{"modality":"image","token_count":3780}]`
	for _, tc := range []struct {
		name, part, breakdown string
		wantTokens            int
		perImage, wantWarning bool
	}{
		{name: "compatible usage", part: image, breakdown: details, wantTokens: 3780},
		{name: "missing breakdown", part: image, wantWarning: true},
		{name: "per image pricing", part: image, perImage: true},
		{name: "model name alone", part: `{"text":"no image"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.TrimSuffix(geminiImageResponse(tc.part), "}") +
				`,"usage_metadata":{"prompt_token_count":100,"cached_content_token_count":20,"candidates_token_count":3800,"thoughts_token_count":5` + tc.breakdown + `}}`
			c, rec := newGeminiNativeTestContext(t)
			account := geminiSignalTestAccount()
			upstream := newGeminiSignalService("application/json", body)
			result, err := upstream.ForwardNative(t.Context(), c, account, model, "generateContent", false, geminiSignalTestRequest())
			require.NoError(t, err)
			require.Equal(t, body, rec.Body.String())
			if tc.part == image {
				require.Equal(t, 1, result.ImageCount)
			}
			require.Equal(t, tc.wantTokens, result.Usage.ImageOutputTokens)
			require.Equal(t, 80, result.Usage.InputTokens)
			require.Equal(t, 20, result.Usage.CacheReadInputTokens)
			require.Equal(t, 3805, result.Usage.OutputTokens)

			const groupID int64 = 128
			repo := &openAIRecordUsageLogRepoStub{inserted: true}
			svc := newGatewayRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
			svc.resolver = newOpenAITokenImageChannelPricingResolverForTest(t, groupID, model)
			if tc.perImage {
				svc.resolver = newOpenAIImageChannelPricingResolverForTest(t, groupID, model, 0.25)
			}
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			err = svc.RecordUsage(t.Context(), &RecordUsageInput{
				Result: result, Account: account, User: &User{ID: 602},
				APIKey: &APIKey{ID: 802, GroupID: i64p(groupID), Group: &Group{ID: groupID, RateMultiplier: 1}},
			})
			require.NoError(t, err)
			require.NotNil(t, repo.lastLog)
			require.Equal(t, tc.wantTokens, repo.lastLog.ImageOutputTokens)
			require.InDelta(t, float64(tc.wantTokens)*15e-6, repo.lastLog.ImageOutputCost, 1e-12)
			require.Equal(t, tc.wantWarning, strings.Contains(logs.String(), "gemini_image_output_tokens_missing"))
			require.NotContains(t, logs.String(), geminiTestPNG)
		})
	}
}

func TestObserveGeminiImageOutputs_FileDataCumulativeChunks(t *testing.T) {
	c := newGeminiImageTestContext(t)
	beginGeminiImageOutputObservation(c)
	payload := []byte(geminiImageResponse(`{"fileData":{"mimeType":"image/png","fileUri":"https://example.test/image.png"}}`))
	for range 4 {
		observeGeminiImageOutputs(c, payload)
	}
	require.Equal(t, 1, observedGeminiImageOutputs(c))
	beginGeminiImageOutputObservation(c)
	require.Zero(t, observedGeminiImageOutputs(c))
}

func TestGeminiImageOutputAccounting_Hardening(t *testing.T) {
	const model = "gemini-3-pro-image-preview"
	const pngPart = `{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}`
	const svgPart = `{"inlineData":{"mimeType":"image/svg+xml","data":"PHN2Zz48L3N2Zz4="}}`
	const filePart = `{"fileData":{"mimeType":"image/png","fileUri":"https://example.test/a.png"}}`

	t.Run("observed text-only and safety refusals suppress model-name fallback", func(t *testing.T) {
		for _, payload := range []string{
			`{"candidates":[{"content":{"parts":[{"text":"cannot generate"}]},"finishReason":"STOP"}]}`,
			`{"candidates":[{"finishReason":"SAFETY"}]}`,
			`{"promptFeedback":{"blockReason":"SAFETY"}}`,
		} {
			c := newGeminiImageTestContext(t)
			beginGeminiImageOutputObservation(c)
			observeGeminiImageOutputs(c, []byte(payload))
			require.Zero(t, resolveGeminiImageCount(c, model, model), payload)
		}
	})

	t.Run("compat excludes SVG-only and non-primary candidates; vertex excludes fileData", func(t *testing.T) {
		c := newGeminiImageTestContext(t)
		beginGeminiImageOutputObservation(c)
		observeGeminiCompatImageOutputs(c, []byte(`{"candidates":[{"index":0,"content":{"parts":[`+svgPart+`]}},{"index":1,"content":{"parts":[`+pngPart+`]}}]}`))
		require.Zero(t, resolveGeminiImageCount(c, model, model))

		beginGeminiImageOutputObservation(c)
		observeGeminiAntigravityCompatImageOutputs(c, []byte(`{"candidates":[{"index":0,"content":{"parts":[`+filePart+`]}}]}`))
		require.Zero(t, resolveGeminiImageCount(c, model, model))

		beginGeminiImageOutputObservation(c)
		observeGeminiCompatImageOutputs(c, []byte(`{"candidates":[{"index":0,"content":{"parts":[`+svgPart+`,`+pngPart+`]}}]}`))
		require.Equal(t, 1, resolveGeminiImageCount(c, model, model))
	})

	t.Run("thought image does not suppress identical visible image", func(t *testing.T) {
		c := newGeminiImageTestContext(t)
		beginGeminiImageOutputObservation(c)
		observeGeminiImageOutputs(c, []byte(`{"candidates":[{"content":{"parts":[{"thought":true,"inlineData":{"mimeType":"image/png","data":"`+geminiTestPNG+`"}}]}}]}`))
		observeGeminiImageOutputs(c, []byte(`{"candidates":[{"content":{"parts":[`+pngPart+`]},"finishReason":"STOP"}]}`))
		require.Equal(t, 1, resolveGeminiImageCount(c, model, model))
	})

	t.Run("native streaming first-write and delimiter failures do not bill images", func(t *testing.T) {
		const frame = `{"candidates":[{"content":{"parts":[` + pngPart + `]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":18}}`
		reqBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"draw"}]}]}`)

		t.Run("first write failure", func(t *testing.T) {
			svc := newGeminiSignalService("text/event-stream", "data: "+frame+"\n\n")
			c, _ := newGeminiNativeTestContext(t)
			c.Writer = &failAlwaysWriter{ResponseWriter: c.Writer}
			res, err := svc.ForwardNative(t.Context(), c, geminiSignalTestAccount(), model, "streamGenerateContent", true, reqBody)
			require.NoError(t, err)
			require.True(t, res.ClientDisconnect)
			require.Equal(t, 40, res.Usage.InputTokens)
			require.Equal(t, 18, res.Usage.OutputTokens)
			require.Zero(t, res.ImageCount)
		})

		t.Run("delimiter write failure", func(t *testing.T) {
			svc := newGeminiSignalService("text/event-stream", "data: "+frame+"\n\n")
			c, _ := newGeminiNativeTestContext(t)
			c.Writer = &failAfterFirstWriteWriter{ResponseWriter: c.Writer}
			res, err := svc.ForwardNative(t.Context(), c, geminiSignalTestAccount(), model, "streamGenerateContent", true, reqBody)
			require.NoError(t, err)
			require.True(t, res.ClientDisconnect)
			require.Equal(t, 40, res.Usage.InputTokens)
			require.Equal(t, 18, res.Usage.OutputTokens)
			require.Zero(t, res.ImageCount)
		})
	})

	t.Run("antigravity native streaming does not count images drained after write failure", func(t *testing.T) {
		c, _ := newGeminiNativeTestContext(t)
		c.Writer = &failAfterFirstWriteWriter{ResponseWriter: c.Writer}
		beginGeminiImageOutputObservation(c)
		stream := strings.Join([]string{
			`data: {"response":{"candidates":[{"content":{"parts":[{"text":"hi"}]}}]}}`,
			`data: {"response":{"candidates":[{"content":{"parts":[` + pngPart + `]}}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":10}}}`,
			`data: {"response":{"candidates":[{"content":{"parts":[` + pngPart + `]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":20}}}`,
			"",
		}, "\n\n")
		svc := &AntigravityGatewayService{settingService: &SettingService{cfg: &config.Config{}}}
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}
		res, err := svc.handleGeminiStreamingResponse(c, resp, time.Now())
		require.NoError(t, err)
		require.True(t, res.clientDisconnect)
		require.Equal(t, 50, res.usage.InputTokens)
		require.Equal(t, 20, res.usage.OutputTokens)
		require.Zero(t, observedGeminiImageOutputs(c))
	})
}

type failAlwaysWriter struct{ gin.ResponseWriter }

func (w *failAlwaysWriter) Write([]byte) (int, error)       { return 0, io.ErrClosedPipe }
func (w *failAlwaysWriter) WriteString(string) (int, error) { return 0, io.ErrClosedPipe }
func (w *failAlwaysWriter) Flush()                          {}

type failAfterFirstWriteWriter struct {
	gin.ResponseWriter
	writes int
}

func (w *failAfterFirstWriteWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes > 1 {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseWriter.Write(p)
}

func (w *failAfterFirstWriteWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }
func (w *failAfterFirstWriteWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
