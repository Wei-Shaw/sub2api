//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const nativeResultPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGNYv/88AAReAj684oyiAAAAAElFTkSuQmCC"

func TestGeminiForwardNativeMissingImage(t *testing.T) {
	for _, tc := range []struct {
		name, model, body string
		stream            bool
	}{
		{"text only", "gemini-3-pro-image", geminiImageResponse(`{"text":"no result"}`), false},
		{"no image", "gemini-3.1-flash-image-preview", `{"candidates":[{"finishReason":"NO_IMAGE"}]}`, false},
		{"thought only", "gemini-nano-banana-3", geminiImageResponse(`{"thought":true,"inlineData":{"mimeType":"image/png","data":"` + nativeResultPNG + `"}}`), false},
		{"bad inline image", "gemini-3-pro-image", geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"aGVsbG8="}}`), false},
		{"bad data", "gemini-2.5-flash-image", `{"data":[{"b64_json":"aGVsbG8="}]}`, false},
		{"stream done", "gemini-3-pro-image", geminiSignalTestStopSSE + "data: [DONE]\n\n", true},
		{"stream EOF", "gemini-3-pro-image", geminiSignalTestStopSSE, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newGeminiNativeTestContext(t)
			action, ct := "generateContent", "application/json"
			if tc.stream {
				action, ct = "streamGenerateContent", "text/event-stream"
			}
			svc := newGeminiSignalService(ct, tc.body)
			res, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(), tc.model, action, tc.stream, geminiSignalTestRequest())
			require.Error(t, err)
			require.Nil(t, res)
			require.Equal(t, 1, svc.httpUpstream.(*geminiCompatHTTPUpstreamStub).calls)
			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.Equal(t, int64(502), gjson.Get(rec.Body.String(), "error.code").Int())
			require.Len(t, upstreamErrorEventsFromContext(t, c), 1)
		})
	}
}

func TestGeminiForwardNativeNoPhantomImage(t *testing.T) {
	for _, tc := range []struct{ name, action, request, body string }{
		{"count tokens", "countTokens", string(geminiSignalTestRequest()), `{"totalTokens":2}`},
		{"explicit text", "generateContent", `{"generation_config":{"response_modalities":["TEXT"]},"contents":[{"parts":[{"text":"hi"}]}]}`, geminiImageResponse(`{"text":"hi"}`)},
		{"blocked", "generateContent", string(geminiSignalTestRequest()), `{"promptFeedback":{"blockReason":"SAFETY"}}`},
		{"error envelope", "generateContent", string(geminiSignalTestRequest()), `{"error":{"code":400,"message":"bad request"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newGeminiNativeTestContext(t)
			svc := newGeminiSignalService("application/json", tc.body)
			res, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(), "gemini-3-pro-image", tc.action, false, []byte(tc.request))
			require.NoError(t, err)
			require.Zero(t, res.ImageCount)
			require.False(t, res.ImageEndpoint)
			require.Equal(t, tc.body, rec.Body.String())
		})
	}
}

func TestGeminiNativeCollectedImageSurvivesTrailingText(t *testing.T) {
	img := geminiImageResponse(`{"fileData":{"mimeType":"image/png","fileUri":"gs://bucket/cat.png"}}`)
	body := "data: " + img + "\n\n" + geminiSignalTestStopSSE
	result, usage, err := collectGeminiSSE(nil, strings.NewReader(body), false)
	require.NoError(t, err)
	require.Equal(t, 4, usage.OutputTokens)
	parts := extractGeminiParts(result)
	require.Len(t, parts, 2)
	require.Equal(t, "hello!", parts[0]["text"])
	require.Contains(t, parts[1], "fileData")
}

func TestGeminiNativeImageNormalization(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct{ name, body string }{
			{"base64", `{"data":[{"b64_json":"` + nativeResultPNG + `"}],"usageMetadata":{"promptTokenCount":10},"responseId":"test-response"}`},
			{"data URL", geminiImageResponse(`{"text":"data:image/png;base64,` + nativeResultPNG + `"}`)},
			{"markdown", geminiImageResponse(`{"text":"![result](data:image/png;base64,` + nativeResultPNG + `)"}`)},
			{"image url", geminiImageResponse(`{"image_url":{"url":"data:image/png;base64,` + nativeResultPNG + `"}}`)},
			{"native", geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"` + nativeResultPNG + `"}}`)},
			{"two native", geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"` + nativeResultPNG + `"}},{"fileData":{"mimeType":"image/png","fileUri":"gs://bucket/image.png"}}`)},
		} {
			name := tc.name
			if stream {
				name += "/stream"
			}
			t.Run(name, func(t *testing.T) {
				c, rec := newGeminiNativeTestContext(t)
				action, ct, body := "generateContent", "application/json", tc.body
				if stream {
					action, ct, body = "streamGenerateContent", "text/event-stream", "data: "+body+"\n\n"+geminiSignalTestStopSSE+"data: [DONE]\n\n"
				}
				svc := newGeminiSignalService(ct, body)
				res, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(), "gemini-3-pro-image", action, stream, geminiSignalTestRequest())
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, rec.Code)
				count := 1
				if tc.name == "two native" {
					count = 2
				}
				require.Equal(t, count, res.ImageCount)
				if strings.Contains(tc.name, "native") {
					require.Equal(t, body, rec.Body.String())
				}
				out := rec.Body.String()
				if stream {
					out = strings.TrimPrefix(strings.Split(out, "\n")[0], "data: ")
				}
				data, err := base64.StdEncoding.DecodeString(gjson.Get(out, "candidates.0.content.parts.0.inlineData.data").String())
				require.NoError(t, err)
				original, _ := base64.StdEncoding.DecodeString(nativeResultPNG)
				require.Equal(t, original, data)
				if tc.name == "base64" {
					require.Equal(t, 10, res.Usage.InputTokens)
					require.Equal(t, "test-response", gjson.Get(out, "responseId").String())
				}
			})
		}
	}
}

func TestGeminiNativeImageReferences(t *testing.T) {
	png, _ := base64.StdEncoding.DecodeString(nativeResultPNG)
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "GET", req.Method)
		require.Empty(t, req.Header)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"image/png"}}, Body: io.NopCloser(bytes.NewReader(png))}, nil
	})}
	delivery := &geminiNativeImageDelivery{limit: 1 << 20, client: client, reason: "missing_image"}
	body := []byte(geminiImageResponse(`{"text":"![result](https://images.example/result.png?signature=private)"}`))
	result := delivery.normalize(context.Background(), body)
	require.True(t, delivery.observed)
	require.Equal(t, 1, countGeminiImageOutputs(result))
	require.NotContains(t, string(result), "signature=")
	require.Equal(t, 1, calls)
	delivery.normalize(context.Background(), body)
	require.Equal(t, 1, calls)
	for _, ref := range []string{"http://127.0.0.1/x", "https://user:password@images.example/x", "https://images.example:8443/x"} {
		d := &geminiNativeImageDelivery{limit: 1 << 20, client: client, reason: "missing_image"}
		require.Nil(t, d.normalize(context.Background(), []byte(`{"url":"`+ref+`"}`)))
		require.False(t, d.observed)
	}
	require.Equal(t, 1, calls)
	d := &geminiNativeImageDelivery{limit: 40, client: client, reason: "missing_image"}
	require.Nil(t, d.normalize(context.Background(), []byte(`{"b64_json":"`+nativeResultPNG+`"}`)))
	require.False(t, d.observed)
}

func TestGeminiNativeImageDownloadIsolation(t *testing.T) {
	client := newGeminiNativeImageClient()
	req := httptest.NewRequest(http.MethodGet, "https://127.0.0.1/image.png", nil)
	req.RequestURI = ""
	_, err := client.Do(req)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not allowed")
	u, _ := url.Parse("http://example.com/image.png")
	require.Error(t, client.CheckRedirect(&http.Request{URL: u, Header: http.Header{}}, []*http.Request{{}}))
	u, _ = url.Parse("https://example.com/image.png")
	require.Error(t, client.CheckRedirect(&http.Request{URL: u, Header: http.Header{}}, make([]*http.Request, 4)))
}

func TestGeminiNativeImageIntent(t *testing.T) {
	for _, tc := range []struct {
		original, mapped, action, body string
		want                           bool
	}{
		{"gemini-3-pro-image", "", "generateContent", `{}`, true},
		{"alias", "gemini-3.1-flash-image-preview", "generateContent", `{}`, true},
		{"gemini-nano-banana-3", "", "generateContent", `{}`, true},
		{"gemini-3-pro-image", "", "countTokens", `{}`, false},
		{"gemini-3-pro-image", "", "generateContent", `{"generationConfig":{"responseModalities":["TEXT"]}}`, false},
		{"gemini-3-pro-image", "", "generateContent", `{"generation_config":{"response_modalities":[1]}}`, false},
		{"alias", "", "generateContent", `{"generation_config":{"response_modalities":[2]}}`, true},
		{"alias", "", "generateContent", `{}`, false},
		{"banana-bread", "", "generateContent", `{}`, false},
	} {
		require.Equal(t, tc.want, geminiNativeNeedsImage(tc.original, tc.mapped, tc.action, []byte(tc.body)), tc)
	}
}

func TestGeminiNativeImageStreamPreamble(t *testing.T) {
	image := geminiImageResponse(`{"inlineData":{"mimeType":"image/png","data":"` + nativeResultPNG + `"}}`)
	for _, tc := range []struct {
		name, body string
		count      int
	}{
		{"preamble and cumulative images", ": keepalive\n\n" + geminiSignalTestStopSSE + "data: " + image + "\n\ndata: " + image + "\n\ndata: [DONE]\n\n", 1},
		{"content policy", geminiSignalTestProhibitedSSE, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newGeminiNativeTestContext(t)
			svc := newGeminiSignalService("text/event-stream", tc.body)
			res, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(), "gemini-3-pro-image", "streamGenerateContent", true, geminiSignalTestRequest())
			require.NoError(t, err)
			require.Equal(t, tc.count, res.ImageCount)
			require.Equal(t, tc.body, rec.Body.String())
		})
	}
}
