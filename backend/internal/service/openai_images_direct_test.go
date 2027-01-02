package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func directImagesTestAccount() *Account {
	return &Account{ID: 35, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "test-token", "chatgpt_account_id": "test-account"}}
}

func TestCodexDirectImagesRouting(t *testing.T) {
	for _, model := range []string{"gpt-image-1.5", "gpt-image-2", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst", "gpt-image-2.5-flare-2026-09-08", "gpt-image-2.5-sunburst-2026-09-08", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst"} {
		t.Run(model, func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"model":%q,"prompt":"  原样保留 prompt  ","quality":"max","size":"auto","response_format":"url","extra":{"preserve":true}}`, model))
			c, rec := newOpenAIImagesTestContext(t, body)
			upstream := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
			svc := newOpenAIImagesTestService(upstream)
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			result, err := svc.ForwardImages(ctx, c, directImagesTestAccount(), body, parsed, "")
			require.NoError(t, err)
			require.Equal(t, 1, result.ImageCount)
			require.Equal(t, 20, result.Usage.ImageOutputTokens)
			require.Equal(t, model, result.UpstreamModel)
			require.Equal(t, "/backend-api/codex/images/generations", result.UpstreamEndpoint)
			require.Equal(t, "https://chatgpt.com/backend-api/codex/images/generations", upstream.lastReq.URL.String())
			require.NoError(t, upstream.lastReq.Context().Err())
			require.Equal(t, "Bearer test-token", upstream.lastReq.Header.Get("Authorization"))
			require.Equal(t, "application/json", upstream.lastReq.Header.Get("Accept"))
			require.Empty(t, upstream.lastReq.Header.Get("OpenAI-Beta"))
			require.NotEmpty(t, upstream.lastReq.Header.Get("Originator"))
			require.NotEmpty(t, upstream.lastReq.Header.Get("User-Agent"))
			require.Equal(t, model, gjson.GetBytes(upstream.lastBody, "model").String())
			require.Equal(t, "  原样保留 prompt  ", gjson.GetBytes(upstream.lastBody, "prompt").String())
			require.False(t, gjson.GetBytes(upstream.lastBody, "extra").Exists())
			for _, key := range []string{"tools", "reasoning", "instructions", "response_format", "stream"} {
				require.False(t, gjson.GetBytes(upstream.lastBody, key).Exists(), key)
			}
			require.Equal(t, "data:image/png;base64,aGVsbG8=", gjson.GetBytes(rec.Body.Bytes(), "data.0.url").String())
		})
	}
}

func TestCodexDirectImagesMappingBeforeRouting(t *testing.T) {
	for _, accountType := range []string{AccountTypeOAuth, AccountTypeSetupToken} {
		t.Run(accountType, func(t *testing.T) {
			body := []byte(`{"model":"gpt-image-1","prompt":"draw"}`)
			c, _ := newOpenAIImagesTestContext(t, body)
			upstream := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
			svc := newOpenAIImagesTestService(upstream)
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			account := directImagesTestAccount()
			account.Type = accountType
			account.Credentials["model_mapping"] = map[string]any{"gpt-image-2": "gpt-image-2.5-flare"}
			result, err := svc.ForwardImages(context.Background(), c, account, body, parsed, "gpt-image-2")
			require.NoError(t, err)
			require.Equal(t, "gpt-image-2.5-flare", result.UpstreamModel)
			require.Equal(t, "gpt-image-2", result.Model)
			require.Equal(t, "gpt-image-2.5-flare", gjson.GetBytes(upstream.lastBody, "model").String())
		})
	}
	for _, model := range []string{"gpt-image-1", "gpt-image-future"} {
		body, target, err := buildOpenAIImagesOAuthPayload(&OpenAIImagesRequest{Prompt: "draw"}, model)
		require.NoError(t, err)
		require.Equal(t, chatgptCodexURL, target)
		require.Equal(t, "gpt-5.6-luna", gjson.GetBytes(body, "model").String())
		require.Equal(t, model, gjson.GetBytes(body, "tools.0.model").String())
	}
}

func TestCodexDirectImagesHTTPErrorFallbacksOnlyWhenEndpointUnavailable(t *testing.T) {
	for _, status := range []int{400, 401, 403, 429, 500, 502, 503, 404, 405} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			upstream := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				calls++
				if calls == 1 {
					require.Equal(t, "/backend-api/codex/images/generations", req.URL.Path)
					return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"image request rejected"}}`))}, nil
				}
				require.Contains(t, req.URL.Path, "/backend-api/codex/responses")
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"image_generation_call\",\"result\":\"aGVsbG8=\"}]}}\n\n"))}, nil
			}}
			body := []byte(`{"model":"gpt-image-2.5-sunburst","prompt":"draw"}`)
			c, _ := newOpenAIImagesTestContext(t, body)
			svc := newOpenAIImagesTestService(upstream)
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			result, err := svc.ForwardImages(context.Background(), c, directImagesTestAccount(), body, parsed, "")
			if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, 2, calls)
			} else {
				require.Error(t, err)
				require.Equal(t, 1, calls)
			}
		})
	}
}

func TestCodexDirectImagesStreamDeliversPlainJSON(t *testing.T) {
	body := []byte(`{"model":"gpt-image-2","prompt":"draw","stream":true}`)
	c, rec := newOpenAIImagesTestContext(t, body)
	svc := newOpenAIImagesTestService(&httpUpstreamRecorder{resp: openAIImagesJSONResponse()})
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	result, err := svc.ForwardImages(context.Background(), c, directImagesTestAccount(), body, parsed, "")
	require.NoError(t, err)
	require.Equal(t, 1, result.ImageCount)
	require.Equal(t, 20, result.Usage.ImageOutputTokens)
	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	require.Contains(t, rec.Body.String(), "event: image_generation.completed")
	require.Contains(t, rec.Body.String(), `"b64_json":"aGVsbG8="`)
}

// The live endpoint pretty-prints its JSON; the usage copied into the
// completed event must not split the SSE data line.
func TestCodexDirectImagesStreamKeepsPrettyPrintedUsageOnOneLine(t *testing.T) {
	body := []byte(`{"model":"gpt-image-2","prompt":"draw","stream":true}`)
	c, rec := newOpenAIImagesTestContext(t, body)
	resp := openAIImagesJSONResponse()
	resp.Body = io.NopCloser(strings.NewReader("{\n  \"created\": 1710000000,\n  \"data\": [\n    {\n      \"b64_json\": \"aGVsbG8=\"\n    }\n  ],\n  \"usage\": {\n    \"input_tokens\": 10,\n    \"output_tokens\": 20\n  }\n}\n"))
	svc := newOpenAIImagesTestService(&httpUpstreamRecorder{resp: resp})
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	_, err = svc.ForwardImages(context.Background(), c, directImagesTestAccount(), body, parsed, "")
	require.NoError(t, err)

	out := strings.TrimRight(rec.Body.String(), "\n")
	var data string
	for _, line := range strings.Split(out, "\n") {
		require.True(t, line == "" || strings.HasPrefix(line, "event: ") || strings.HasPrefix(line, "data: "), "SSE line split mid-payload: %q", line)
		if strings.HasPrefix(line, "data: ") {
			data = strings.TrimPrefix(line, "data: ")
		}
	}
	require.True(t, gjson.Valid(data), "data line is not complete JSON: %q", data)
	require.Equal(t, "aGVsbG8=", gjson.Get(data, "b64_json").String())
	require.Equal(t, int64(20), gjson.Get(data, "usage.output_tokens").Int())
}

func TestCodexDirectImagesMultipleOutputs(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"model":"gpt-image-2.5-flare","prompt":"draw","n":2,"stream":%t}`, stream))
			c, _ := newOpenAIImagesTestContext(t, body)
			response := `{"data":[{"b64_json":"AA=="},{"b64_json":"AQ=="}],"usage":{"input_tokens":10,"output_tokens":40}}`
			if stream {
				response = "data: {\"type\":\"image_generation.completed\",\"b64_json\":\"AA==\"}\n\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"AQ==\",\"usage\":{\"input_tokens\":10,\"output_tokens\":40}}\n\n"
			}
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(response))}}
			svc := newOpenAIImagesTestService(upstream)
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			result, err := svc.ForwardImages(context.Background(), c, directImagesTestAccount(), body, parsed, "")
			require.NoError(t, err)
			require.Equal(t, 2, result.ImageCount)
			require.Equal(t, 40, result.Usage.ImageOutputTokens)
		})
	}
}

func TestCodexDirectImagesStreaming(t *testing.T) {
	for _, test := range []struct {
		name, events          string
		wantCount             int
		wantError, disconnect bool
	}{
		{"completed", "complete", 1, false, false},
		{"duplicate", "complete,complete", 1, false, false},
		{"disconnect", "partial,complete", 1, false, true},
		{"truncated", "partial", 0, true, false},
		{"partial_requested_multiple", "complete", 1, false, false},
		{"error", "error", 0, true, false},
		{"partial_success", "complete,error", 1, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := []byte(`{"model":"gpt-image-2","prompt":"edit","images":[{"image_url":"data:image/png;base64,AA=="}],"stream":true,"response_format":"url"}`)
			if test.name == "partial_requested_multiple" {
				body = []byte(`{"model":"gpt-image-2","prompt":"edit","n":2,"images":[{"image_url":"data:image/png;base64,AA=="}],"stream":true,"response_format":"url"}`)
			}
			c, rec := newOpenAIImagesTestContext(t, body)
			c.Request.URL.Path = "/v1/images/edits"
			if test.disconnect {
				c.Writer = &failingOpenAIImageWriter{ResponseWriter: c.Writer, failAfter: 1}
			}
			frames := map[string]string{
				"partial":  `{"type":"image_generation.partial_image","b64_json":"AA==","partial_image_index":0}`,
				"complete": `{"type":"image_generation.completed","model":"gpt-image-2-codex","size":"1024x1024","b64_json":"aGVsbG8=","output_format":"webp","usage":{"input_tokens":10,"output_tokens":20}}`,
				"error":    `{"type":"error","error":{"type":"server_error","message":"overloaded"}}`,
			}
			var stream strings.Builder
			for _, event := range strings.Split(test.events, ",") {
				fmt.Fprintf(&stream, "data: %s\n\n", frames[event])
			}
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream.String()))}}
			svc := newOpenAIImagesTestService(upstream)
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			require.NoError(t, err)
			result, err := svc.ForwardImages(context.Background(), c, directImagesTestAccount(), body, parsed, "")
			if test.wantError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			if test.wantCount > 0 {
				require.NotNil(t, result)
				require.Equal(t, test.wantCount, result.ImageCount)
				require.Equal(t, 20, result.Usage.ImageOutputTokens)
				if !test.wantError {
					require.Equal(t, "gpt-image-2-codex", result.UpstreamResponseModel)
				}
			}
			require.Equal(t, "/backend-api/codex/images/edits", upstream.lastReq.URL.Path)
			require.Equal(t, "text/event-stream", upstream.lastReq.Header.Get("Accept"))
			if !test.disconnect && test.wantCount > 0 {
				require.Contains(t, rec.Body.String(), "event: image_edit.completed")
				require.Contains(t, rec.Body.String(), "data:image/webp;base64,aGVsbG8=")
			}
		})
	}
}

func TestCodexDirectImagesEmptyResponseFails(t *testing.T) {
	for _, body := range []string{`{"data":[]}`, `{"data":[{"b64_json":""}]}`, `{}`, `{"error":{"message":"overloaded","type":"server_error"}}`, `not json`} {
		_, err := parseCodexDirectImagesResponse([]byte(body))
		require.Error(t, err)
	}
}

func TestCodexDirectImagesAccountTestAndWhitelist(t *testing.T) {
	body := []byte(`{"model":"gpt-image-2.5-sunburst","prompt":"draw"}`)
	c, rec := newOpenAIImagesTestContext(t, body)
	upstream := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
	svc := &AccountTestService{httpUpstream: upstream}
	require.NoError(t, svc.testOpenAIImageOAuth(c, context.Background(), directImagesTestAccount(), "gpt-image-2.5-sunburst", "draw"))
	require.Equal(t, "/backend-api/codex/images/generations", upstream.lastReq.URL.Path)
	require.Contains(t, rec.Body.String(), `"success":true`)
	newCodexModelsOAuthCacheServer(t, `{"models":[{"slug":"gpt-5.6-luna"}]}`)
	svc.openaiGatewayService = &OpenAIGatewayService{}
	account := newCodexModelsTestAccount()
	account.Credentials["model_mapping"] = map[string]any{"gpt-image-2.5-flare": "gpt-image-2.5-flare"}
	models, err := svc.FetchOpenAIAccountModels(context.Background(), account)
	require.NoError(t, err)
	for _, model := range models {
		require.NotEqual(t, "gpt-image-2.5-sunburst", model.ID)
	}
}

func TestCodexDirectImagesGPTImage2AspectRatioHint(t *testing.T) {
	t.Run("canonical explicit sizes append hint without mutating parsed prompt", func(t *testing.T) {
		tests := []struct {
			size     string
			wantHint string
		}{
			{size: "1536x1024", wantHint: "\n\nUse a 3:2 landscape aspect ratio."},
			{size: "1024x1536", wantHint: "\n\nUse a 2:3 portrait aspect ratio."},
			{size: "1024x1024", wantHint: "\n\nUse a 1:1 square aspect ratio."},
			{size: "2048x1152", wantHint: "\n\nUse a 16:9 landscape aspect ratio."},
			{size: "2520x1080", wantHint: "\n\nUse a 21:9 landscape aspect ratio."},
		}
		for _, tc := range tests {
			t.Run(tc.size, func(t *testing.T) {
				rawBody := []byte(fmt.Sprintf(`{"model":"gpt-image-2","prompt":"  draw a cyberpunk cat  ","size":%q}`, tc.size))
				c, _ := newOpenAIImagesTestContext(t, rawBody)
				svc := newOpenAIImagesTestService(&httpUpstreamRecorder{resp: openAIImagesJSONResponse()})
				parsed, err := svc.ParseOpenAIImagesRequest(c, rawBody)
				require.NoError(t, err)
				require.True(t, parsed.ExplicitSize)
				originalPrompt := parsed.Prompt

				body1, target1, err := buildOpenAIImagesOAuthPayloadForContext(context.Background(), parsed, "gpt-image-2")
				require.NoError(t, err)
				require.Equal(t, "https://chatgpt.com/backend-api/codex/images/generations", target1)
				require.Equal(t, "  draw a cyberpunk cat  "+tc.wantHint, gjson.GetBytes(body1, "prompt").String())
				require.Equal(t, tc.size, gjson.GetBytes(body1, "size").String())
				require.Equal(t, originalPrompt, parsed.Prompt)

				// Calling twice with the same parsed request must not duplicate the hint.
				body2, target2, err := buildOpenAIImagesOAuthPayloadForContext(context.Background(), parsed, "gpt-image-2")
				require.NoError(t, err)
				require.Equal(t, target1, target2)
				require.Equal(t, gjson.GetBytes(body1, "prompt").String(), gjson.GetBytes(body2, "prompt").String())
				require.Equal(t, originalPrompt, parsed.Prompt)
			})
		}
	})

	t.Run("auto or non-explicit size skips hint", func(t *testing.T) {
		tests := []struct {
			name   string
			parsed *OpenAIImagesRequest
		}{
			{
				name:   "explicit auto",
				parsed: &OpenAIImagesRequest{Prompt: "draw a cat", Size: "auto", ExplicitSize: true},
			},
			{
				name:   "explicit AUTO uppercase",
				parsed: &OpenAIImagesRequest{Prompt: "draw a cat", Size: "AUTO", ExplicitSize: true},
			},
			{
				name:   "implicit size default",
				parsed: &OpenAIImagesRequest{Prompt: "draw a cat", Size: "1536x1024", ExplicitSize: false},
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				body, _, err := buildOpenAIImagesOAuthPayloadForContext(context.Background(), tc.parsed, "gpt-image-2")
				require.NoError(t, err)
				require.Equal(t, "draw a cat", gjson.GetBytes(body, "prompt").String())
			})
		}
	})

	t.Run("non-gpt-image-2 models skip hint", func(t *testing.T) {
		for _, model := range []string{"gpt-image-1.5", "gpt-image-2.5-flare", "gpt-image-2.6-flare"} {
			t.Run(model, func(t *testing.T) {
				parsed := &OpenAIImagesRequest{Prompt: "draw a cat", Size: "1536x1024", ExplicitSize: true}
				body, _, err := buildOpenAIImagesOAuthPayloadForContext(context.Background(), parsed, model)
				require.NoError(t, err)
				require.Equal(t, "draw a cat", gjson.GetBytes(body, "prompt").String())
				require.Equal(t, "1536x1024", gjson.GetBytes(body, "size").String())
			})
		}
		// Upstream response model name must not match the mapped model guard.
		parsed := &OpenAIImagesRequest{Prompt: "draw a cat", Size: "1536x1024", ExplicitSize: true}
		require.Equal(t, "draw a cat", appendCodexGPTImage2AspectRatioHint("draw a cat", parsed, "gpt-image-2-codex"))
	})

	t.Run("irregular or unparseable sizes skip hint", func(t *testing.T) {
		for _, size := range []string{"1312x1199", "1000x777", "not-a-size"} {
			t.Run(size, func(t *testing.T) {
				parsed := &OpenAIImagesRequest{Prompt: "draw a cat", Size: size, ExplicitSize: true}
				body, _, err := buildOpenAIImagesOAuthPayloadForContext(context.Background(), parsed, "gpt-image-2")
				require.NoError(t, err)
				require.Equal(t, "draw a cat", gjson.GetBytes(body, "prompt").String())
			})
		}
	})

	t.Run("edits append hint unless mask or markup is present", func(t *testing.T) {
		pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
		baseEdit := func() *OpenAIImagesRequest {
			return &OpenAIImagesRequest{
				Endpoint:       openAIImagesEditsEndpoint,
				Prompt:         "change background to sunset",
				Size:           "1024x1536",
				ExplicitSize:   true,
				InputImageURLs: []string{"data:image/png;base64,AA=="},
			}
		}

		body, target, err := buildOpenAIImagesOAuthPayloadForContext(context.Background(), baseEdit(), "gpt-image-2")
		require.NoError(t, err)
		require.Equal(t, "https://chatgpt.com/backend-api/codex/images/edits", target)
		require.Equal(t, "change background to sunset\n\nUse a 2:3 portrait aspect ratio.", gjson.GetBytes(body, "prompt").String())

		withMaskURL := baseEdit()
		withMaskURL.MaskImageURL = "data:image/png;base64,AA=="
		body, _, err = buildOpenAIImagesOAuthPayloadForContext(context.Background(), withMaskURL, "gpt-image-2")
		require.NoError(t, err)
		require.Equal(t, "change background to sunset", gjson.GetBytes(body, "prompt").String())

		withMaskUpload := baseEdit()
		withMaskUpload.MaskUpload = &OpenAIImagesUpload{ContentType: "image/png", Data: pngBytes}
		body, _, err = buildOpenAIImagesOAuthPayloadForContext(context.Background(), withMaskUpload, "gpt-image-2")
		require.NoError(t, err)
		require.Equal(t, "change background to sunset", gjson.GetBytes(body, "prompt").String())

		withMarkupURL := baseEdit()
		withMarkupURL.MarkupImageURL = "data:image/png;base64,AA=="
		body, _, err = buildOpenAIImagesOAuthPayloadForContext(context.Background(), withMarkupURL, "gpt-image-2")
		require.NoError(t, err)
		require.Equal(t, "change background to sunset", gjson.GetBytes(body, "prompt").String())

		withMarkupUpload := baseEdit()
		withMarkupUpload.MarkupUpload = &OpenAIImagesUpload{ContentType: "image/png", Data: pngBytes}
		body, _, err = buildOpenAIImagesOAuthPayloadForContext(context.Background(), withMarkupUpload, "gpt-image-2")
		require.NoError(t, err)
		require.Equal(t, "change background to sunset", gjson.GetBytes(body, "prompt").String())
	})

	t.Run("existing aspect ratio in prompt skips hint while times and scores still append", func(t *testing.T) {
		tests := []struct {
			name       string
			prompt     string
			wantAppend bool
		}{
			{name: "standard ASCII ratio", prompt: "a cyber cat, 16:9", wantAppend: false},
			{name: "full-width colon ratio", prompt: "画一只橘猫 3：4", wantAppend: false},
			{name: "spaced ratio with keyword", prompt: "a poster with aspect ratio 4 : 3", wantAppend: false},
			{name: "Chinese label immediately followed by ratio", prompt: "比例：16：9 的电影海报", wantAppend: false},
			{name: "non-canonical ratio with flag", prompt: "cinematic shot --ar 5:7", wantAppend: false},
			{name: "explicit square aspect ratio phrase", prompt: "minimalist logo in square aspect ratio", wantAppend: false},
			{name: "clock time 12:30", prompt: "a vintage wall clock showing 12:30", wantAppend: true},
			{name: "clock time with leading zero", prompt: "digital display showing 03:04", wantAppend: true},
			{name: "clock time with meridiem", prompt: "coffee shop scene at 3:2 pm", wantAppend: true},
			{name: "unreduced clock time 10:20", prompt: "train station board showing 10:20", wantAppend: true},
			{name: "chained timestamp", prompt: "VHS frame timestamp 12:03:04", wantAppend: true},
			{name: "English score", prompt: "stadium scoreboard showing score 2:1", wantAppend: true},
			{name: "Chinese score", prompt: "球场大屏比分 3:2", wantAppend: true},
			{name: "subject word portrait", prompt: "a studio portrait of a young woman", wantAppend: true},
			{name: "subject word landscape", prompt: "a mountain landscape at sunset", wantAppend: true},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				parsed := &OpenAIImagesRequest{Prompt: tc.prompt, Size: "1536x1024", ExplicitSize: true}
				body, _, err := buildOpenAIImagesOAuthPayloadForContext(context.Background(), parsed, "gpt-image-2")
				require.NoError(t, err)
				want := tc.prompt
				if tc.wantAppend {
					want += "\n\nUse a 3:2 landscape aspect ratio."
				}
				require.Equal(t, want, gjson.GetBytes(body, "prompt").String())
			})
		}
	})
}
