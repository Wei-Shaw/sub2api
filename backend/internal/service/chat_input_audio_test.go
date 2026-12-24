//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChatInputAudioCommittedWriterBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range []string{"openai", "grok", "anthropic", "native-anthropic", "gemini", "antigravity", "antigravity-claude"} {
		for _, committed := range []bool{false, true} {
			for _, payload := range []string{`{"data":"YXVkaW8=","format":"wav"}`, `{"data":"bad base64","format":"wav"}`} {
				if payload == `{"data":"YXVkaW8=","format":"wav"}` && (route == "gemini" || route == "antigravity") {
					continue
				}
				t.Run(fmt.Sprintf("%s/committed=%t/%s", route, committed, payload), func(t *testing.T) {
					model := "gemini-3.1-pro-high"
					if route == "antigravity-claude" {
						model = "claude-sonnet-4-5"
					}
					if route == "grok" {
						model = "grok-4.5"
					}
					body := []byte(fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":%s}]}]}`, model, committed, payload))
					if route == "grok" {
						body = []byte(strings.Replace(string(body), `"type":"input_audio"`, `"type":"input_audio","type":"text","text":"hidden"`, 1))
					}
					ginContext, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
					ginContext.Set("api_key", &APIKey{ID: 7101})
					if committed {
						ginContext.Header("Content-Type", "text/event-stream")
						_, err := ginContext.Writer.WriteString(":\n\n")
						require.NoError(t, err)
						ginContext.Writer.Flush()
						require.True(t, ginContext.Writer.Written())
					}
					upstream := &geminiCompatHTTPUpstreamStub{}
					var err error
					switch route {
					case "openai", "grok", "native-anthropic":
						svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
						account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
						if route == "grok" {
							account.Platform = PlatformGrok
						}
						if route == "native-anthropic" {
							_, err = svc.forwardChatCompletionsViaNativeAnthropic(context.Background(), ginContext, account, body, "")
						} else {
							_, err = svc.ForwardAsChatCompletions(context.Background(), ginContext, account, body, "audio-boundary-session", "")
						}
					case "anthropic":
						_, err = (&GatewayService{httpUpstream: upstream}).ForwardAsChatCompletions(context.Background(), ginContext, &Account{}, body, nil)
					case "gemini":
						_, err = (&GeminiMessagesCompatService{httpUpstream: upstream}).ForwardAsChatCompletions(context.Background(), ginContext, &Account{}, body)
					default:
						queued := &queuedHTTPUpstreamStub{}
						_, err = newAntigravityCompatService(config.GatewayConfig{}, queued).ForwardAsChatCompletions(context.Background(), ginContext, newAntigravityCompatAccount(AccountTypeOAuth), body, nil)
						require.Empty(t, queued.requestBodies)
					}
					require.Error(t, err)
					require.Zero(t, upstream.calls)
					response := recorder.Body.String()
					if committed {
						require.Equal(t, http.StatusOK, recorder.Code)
						require.Equal(t, "text/event-stream", recorder.Result().Header.Get("Content-Type"))
						response = strings.TrimPrefix(response, ":\n\n")
						require.True(t, strings.HasSuffix(response, "\n\n"), response)
						for _, line := range strings.Split(strings.TrimSpace(response), "\n") {
							if strings.HasPrefix(line, "event:") {
								continue
							}
							require.True(t, strings.HasPrefix(line, "data: "), line)
						}
						response = strings.TrimSpace(strings.TrimPrefix(response, "data: "))
					} else {
						require.Equal(t, http.StatusBadRequest, recorder.Code)
					}
					require.True(t, json.Valid([]byte(response)), response)
					require.Equal(t, "invalid_request_error", gjson.Get(response, "error.type").String())
					var validationErr *apicompat.InputAudioValidationError
					require.ErrorAs(t, err, &validationErr)
				})
			}
		}
	}
}

func TestChatInputAudioFullConversionChain(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for format, mimeType := range map[string]string{"wav": "audio/wav", "mp3": "audio/mpeg", "ogg": "audio/ogg", "flac": "audio/flac", "aac": "audio/aac", "mp4": "audio/mp4", "m4a": "audio/mp4"} {
		for _, route := range []string{"gemini", "antigravity", "gemini-stream", "antigravity-stream", "gemini-stream-usage", "antigravity-stream-usage"} {
			t.Run(route+"/"+format, func(t *testing.T) {
				stream := strings.Contains(route, "stream")
				includeUsage := strings.Contains(route, "usage")
				body := []byte(fmt.Sprintf(`{"model":"audio-alias","stream":%t,"stream_options":{"include_usage":%t},"messages":[{"role":"user","content":[{"type":"text","text":"transcribe"},{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":%q}},{"type":"text","text":"please"}]}]}`, stream, includeUsage, format))
				c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
				var sent []byte
				if strings.HasPrefix(route, "antigravity") {
					upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}}
					svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
					account := newAntigravityCompatAccount(AccountTypeOAuth)
					account.Credentials["model_mapping"].(map[string]any)["audio-alias"] = "gemini-3.1-pro-high"
					_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, nil)
					require.NoError(t, err)
					require.Len(t, upstream.requestBodies, 1)
					sent = upstream.requestBodies[0]
				} else {
					upstream := &geminiCompatHTTPUpstreamStub{response: antigravityCompatSuccessResponse()}
					svc := &GeminiMessagesCompatService{tokenProvider: &GeminiTokenProvider{}, httpUpstream: upstream, cfg: &config.Config{}}
					account := &Account{ID: 101, Platform: PlatformGemini, Type: AccountTypeOAuth, Concurrency: 1, Credentials: map[string]any{"access_token": "test-token", "project_id": "test-project"}}
					_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
					require.NoError(t, err)
					require.Equal(t, 1, upstream.calls)
					sent, err = io.ReadAll(upstream.lastReq.Body)
					require.NoError(t, err)
				}
				require.Equal(t, http.StatusOK, recorder.Code)
				if stream {
					require.Contains(t, recorder.Header().Get("Content-Type"), "text/event-stream")
					require.Contains(t, recorder.Body.String(), "data: [DONE]")
					if includeUsage {
						require.Contains(t, recorder.Body.String(), `"prompt_tokens":8`)
					}
				}
				parts := gjson.GetBytes(sent, "request.contents.0.parts").Array()
				require.Len(t, parts, 3)
				require.Equal(t, "transcribe", parts[0].Get("text").String())
				require.Equal(t, mimeType, parts[1].Get("inlineData.mimeType").String())
				require.Equal(t, "YXVkaW8=", parts[1].Get("inlineData.data").String())
				require.Equal(t, "please", parts[2].Get("text").String())
			})
		}
	}
}

func TestChatInputAudioPreservesGeminiToolResultImages(t *testing.T) {
	body := []byte(`{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"inspect","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGVsbG8="}}]},{"type":"image","source":{"type":"base64","media_type":"audio/wav","data":"YXVkaW8="}}]}]}`)
	for _, model := range []string{"gemini-2.5-flash", "gemini-3.1-pro-high"} {
		t.Run(model, func(t *testing.T) {
			converted, err := convertClaudeMessagesToGeminiGenerateContent(body, model)
			require.NoError(t, err)
			frParts := gjson.GetBytes(converted, "contents.1.parts").Array()
			require.Len(t, frParts, 1)
			require.Equal(t, "inspect", frParts[0].Get("functionResponse.name").String())
			require.Equal(t, "user", gjson.GetBytes(converted, "contents.2.role").String())
			trailingParts := gjson.GetBytes(converted, "contents.2.parts").Array()
			require.GreaterOrEqual(t, len(trailingParts), 1)
			require.Equal(t, "audio/wav", trailingParts[0].Get("inlineData.mimeType").String())
			require.Equal(t, "YXVkaW8=", trailingParts[0].Get("inlineData.data").String())
			if model == "gemini-3.1-pro-high" {
				require.Len(t, trailingParts, 1)
				require.Equal(t, "image/png", frParts[0].Get("functionResponse.parts.0.inlineData.mimeType").String())
				require.Equal(t, "aGVsbG8=", frParts[0].Get("functionResponse.parts.0.inlineData.data").String())
				require.Empty(t, frParts[0].Get("functionResponse.response.content").String())
			} else {
				require.Len(t, trailingParts, 2)
				require.False(t, frParts[0].Get("functionResponse.parts").Exists())
				require.Equal(t, "[image attached below]", frParts[0].Get("functionResponse.response.content").String())
				require.Equal(t, "image/png", trailingParts[1].Get("inlineData.mimeType").String())
				require.Equal(t, "aGVsbG8=", trailingParts[1].Get("inlineData.data").String())
			}
		})
	}
}

func TestChatInputAudioInvalidOrUnsupportedReturns400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, payload := range []string{
		`{"data":"YXVkaW8=","format":"wav"}`,
		`null`, `{}`, `"audio"`,
		`{"data":123,"format":"wav"}`,
		`{"data":"","format":"wav"}`,
		`{"data":"not base64","format":"wav"}`,
		`{"data":"YXVkaW8=","format":"pcm16"}`,
		`{"data":"YXVkaW8=","format":"audio/wav"}`,
		`{"data":"YXVkaW8="}`,
	} {
		for _, route := range []string{"gemini", "antigravity", "anthropic", "openai-responses", "antigravity-claude"} {
			if payload == `{"data":"YXVkaW8=","format":"wav"}` && (route == "gemini" || route == "antigravity") {
				continue
			}
			t.Run(route+"/"+payload, func(t *testing.T) {
				model := "gemini-3.1-pro-high"
				if route == "antigravity-claude" {
					model = "claude-sonnet-4-5"
				}
				body := []byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":[{"type":"text","text":"transcribe"},{"type":"input_audio","input_audio":%s}]}]}`, model, payload))
				c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
				var err error
				switch route {
				case "gemini":
					upstream := &geminiCompatHTTPUpstreamStub{}
					_, err = (&GeminiMessagesCompatService{httpUpstream: upstream}).ForwardAsChatCompletions(context.Background(), c, &Account{}, body)
					require.Zero(t, upstream.calls)
				case "anthropic":
					_, err = (&GatewayService{}).ForwardAsChatCompletions(context.Background(), c, &Account{}, body, nil)
				case "openai-responses":
					upstream := &geminiCompatHTTPUpstreamStub{}
					svc := &OpenAIGatewayService{httpUpstream: upstream, cfg: &config.Config{}}
					_, err = svc.ForwardAsChatCompletions(context.Background(), c, &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, body, "", "")
					require.Zero(t, upstream.calls)
				default:
					upstream := &queuedHTTPUpstreamStub{}
					svc := newAntigravityCompatService(config.GatewayConfig{}, upstream)
					_, err = svc.ForwardAsChatCompletions(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), body, nil)
					require.Empty(t, upstream.requestBodies)
				}
				require.Error(t, err)
				require.Equal(t, http.StatusBadRequest, recorder.Code)
				require.Equal(t, "invalid_request_error", gjson.Get(recorder.Body.String(), "error.type").String())
				require.Contains(t, recorder.Body.String(), "input_audio")
			})
		}
	}
}

func TestAntigravityChatInputAudioThinkingAwareFamily(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, testCase := range []struct {
		name        string
		highModel   string
		mediumModel string
		allowAudio  bool
	}{
		{"default_gemini_routes_claude", "gemini-3.8-flash-high", "claude-sonnet-4-5", false},
		{"default_claude_routes_gemini", "claude-sonnet-4-5", "gemini-3.8-flash-medium", true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			body := []byte(`{"model":"gemini-3.8-flash","reasoning_effort":"medium","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":"wav"}}]}]}`)
			c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
			account := newAntigravityCompatAccount(AccountTypeOAuth)
			account.Credentials["model_mapping"] = map[string]any{
				"gemini-3.8-flash-high":   testCase.highModel,
				"gemini-3.8-flash-medium": testCase.mediumModel,
			}
			require.Equal(t, testCase.highModel, svc.getMappedModel(account, "gemini-3.8-flash"))
			_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, nil)
			if !testCase.allowAudio {
				require.Error(t, err)
				require.Equal(t, http.StatusBadRequest, recorder.Code)
				require.Equal(t, "invalid_request_error", gjson.Get(recorder.Body.String(), "error.type").String())
				require.Contains(t, recorder.Body.String(), "input_audio")
				require.Empty(t, upstream.requestBodies)
				return
			}
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Len(t, upstream.requestBodies, 1)
			require.Equal(t, testCase.mediumModel, gjson.GetBytes(upstream.requestBodies[0], "model").String())
			require.Contains(t, string(upstream.requestBodies[0]), `"mimeType":"audio/wav"`)
			require.Contains(t, string(upstream.requestBodies[0]), `"data":"YXVkaW8="`)
		})
	}
}

func TestAntigravityChatInputAudioImageGenerationGate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, allowImages := range []bool{false, true} {
		t.Run(fmt.Sprintf("allow_images=%t", allowImages), func(t *testing.T) {
			body := []byte(`{"model":"gemini-3.8-flash","reasoning_effort":"medium","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":"wav"}}]}]}`)
			ginContext, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
			withGeminiImageGateAPIKey(ginContext, &Group{ID: 20, Platform: PlatformAntigravity, AllowImageGeneration: allowImages})
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
			account := newAntigravityCompatAccount(AccountTypeOAuth)
			account.Credentials["model_mapping"] = map[string]any{
				"gemini-3.8-flash-high":   "gemini-3.8-flash",
				"gemini-3.8-flash-medium": "gemini-3-pro-image",
			}

			result, err := svc.ForwardAsChatCompletions(context.Background(), ginContext, account, body, nil)
			if !allowImages {
				require.Error(t, err)
				require.Nil(t, result)
				requireGeminiImagePermissionError(t, recorder, "")
				require.Zero(t, upstream.callCount)
				return
			}
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Len(t, upstream.requestBodies, 1)
			require.Equal(t, "gemini-3-pro-image", gjson.GetBytes(upstream.requestBodies[0], "model").String())
			require.Contains(t, string(upstream.requestBodies[0]), `"mimeType":"audio/wav"`)
			require.Contains(t, string(upstream.requestBodies[0]), `"data":"YXVkaW8="`)
		})
	}
}

func TestChatInputAudioRawPassthroughUnchanged(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, platform := range []string{PlatformOpenAI, PlatformGrok} {
		t.Run(platform, func(t *testing.T) {
			body := []byte(`{"model":"audio-model","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":"pcm16"}}]}]}`)
			ginContext, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"chatcmpl_audio","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`)),
			}}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			account := rawChatCompletionsTestAccount()
			account.Platform = platform
			account.Extra = map[string]any{"openai_responses_supported": false}
			_, err := svc.ForwardAsChatCompletions(context.Background(), ginContext, account, body, "", "")
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.JSONEq(t, gjson.GetBytes(body, "messages").Raw, gjson.GetBytes(upstream.lastBody, "messages").Raw)
		})
	}
}

func TestChatAudioFileDataURIKeepsDocumentBehavior(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range []string{"gemini", "antigravity"} {
		for _, withAudio := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/audio=%t", route, withAudio), func(t *testing.T) {
				extra := ""
				if withAudio {
					extra = `,{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":"wav"}}`
				}
				body := []byte(fmt.Sprintf(`{"model":"gemini-3.1-pro-high","chatInputAudio":{"0":{"0":"data:audio/wav;base64,YXVkaW8="}},"messages":[{"role":"user","content":[{"type":"file","file":{"file_data":"data:audio/wav;base64,YXVkaW8=","chatInputAudio":true}}%s]}]}`, extra))
				c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
				var sent []byte
				if route == "antigravity" {
					upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}}
					svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
					_, err := svc.ForwardAsChatCompletions(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), body, nil)
					require.NoError(t, err)
					require.Len(t, upstream.requestBodies, 1)
					sent = upstream.requestBodies[0]
				} else {
					upstream := &geminiCompatHTTPUpstreamStub{response: antigravityCompatSuccessResponse()}
					svc := &GeminiMessagesCompatService{tokenProvider: &GeminiTokenProvider{}, httpUpstream: upstream, cfg: &config.Config{}}
					account := &Account{ID: 101, Platform: PlatformGemini, Type: AccountTypeOAuth, Concurrency: 1, Credentials: map[string]any{"access_token": "test-token", "project_id": "test-project"}}
					_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
					require.NoError(t, err)
					require.Equal(t, 1, upstream.calls)
					sent, err = io.ReadAll(upstream.lastReq.Body)
					require.NoError(t, err)
				}
				require.Equal(t, http.StatusOK, recorder.Code)
				parts := gjson.GetBytes(sent, "request.contents.0.parts").Array()
				expectedParts := 1
				if withAudio {
					expectedParts++
				}
				require.Len(t, parts, expectedParts)
				require.Equal(t, "audio/wav", parts[0].Get("inlineData.mimeType").String())
				require.Equal(t, "YXVkaW8=", parts[0].Get("inlineData.data").String())
				require.False(t, parts[0].Get("chatInputAudio").Exists())
				if withAudio {
					require.Equal(t, "audio/wav", parts[1].Get("inlineData.mimeType").String())
					require.Equal(t, "YXVkaW8=", parts[1].Get("inlineData.data").String())
				}
			})
		}
	}
}

func TestGeminiNativeMessagesNonAudioDocumentUnchanged(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			base64Doc := `{"type":"document","title":"Existing PDF","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}`
			urlDoc := `{"type":"document","title":"Remote PDF","source":{"type":"url","url":"https://example.com/a.pdf"}}`
			body := []byte(fmt.Sprintf(`{"model":"gemini-3.1-pro-high","max_tokens":100,"stream":%t,"messages":[{"role":"user","content":[{"type":"text","text":"read this"},%s,%s]}]}`, stream, base64Doc, urlDoc))
			c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)
			upstream := &geminiCompatHTTPUpstreamStub{response: antigravityCompatSuccessResponse()}
			svc := &GeminiMessagesCompatService{tokenProvider: &GeminiTokenProvider{}, httpUpstream: upstream, cfg: &config.Config{}}
			account := &Account{ID: 101, Platform: PlatformGemini, Type: AccountTypeOAuth, Concurrency: 1, Credentials: map[string]any{"access_token": "test-token", "project_id": "test-project"}}
			_, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, 1, upstream.calls)
			sent, err := io.ReadAll(upstream.lastReq.Body)
			require.NoError(t, err)
			parts := gjson.GetBytes(sent, "request.contents.0.parts").Array()
			require.Len(t, parts, 3)
			require.Equal(t, "read this", parts[0].Get("text").String())
			require.Equal(t, "application/pdf", parts[1].Get("inlineData.mimeType").String())
			require.Equal(t, "JVBERi0=", parts[1].Get("inlineData.data").String())
			require.False(t, parts[2].Get("inlineData").Exists())
			require.JSONEq(t, urlDoc, parts[2].Get("text").String())
		})
	}
}

func TestGeminiNativeMessagesAudioDocumentUnchanged(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			base64Doc := `{"type":"document","chatInputAudio":true,"source":{"type":"base64","media_type":"audio/wav","data":"YXVkaW8="}}`
			urlDoc := `{"type":"document","chatInputAudio":true,"source":{"type":"url","url":"https://example.com/a.wav"}}`
			body := []byte(fmt.Sprintf(`{"model":"gemini-3.1-pro-high","max_tokens":100,"stream":%t,"chatInputAudio":{"0":{"0":"data:audio/wav;base64,YXVkaW8="}},"messages":[{"role":"user","content":[%s,%s]}]}`, stream, base64Doc, urlDoc))
			c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)
			upstream := &geminiCompatHTTPUpstreamStub{response: antigravityCompatSuccessResponse()}
			svc := &GeminiMessagesCompatService{tokenProvider: &GeminiTokenProvider{}, httpUpstream: upstream, cfg: &config.Config{}}
			account := &Account{ID: 101, Platform: PlatformGemini, Type: AccountTypeOAuth, Concurrency: 1, Credentials: map[string]any{"access_token": "test-token", "project_id": "test-project"}}
			_, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, 1, upstream.calls)
			sent, err := io.ReadAll(upstream.lastReq.Body)
			require.NoError(t, err)
			parts := gjson.GetBytes(sent, "request.contents.0.parts").Array()
			require.Len(t, parts, 2)
			require.Equal(t, "audio/wav", parts[0].Get("inlineData.mimeType").String())
			require.Equal(t, "YXVkaW8=", parts[0].Get("inlineData.data").String())
			require.False(t, parts[1].Get("inlineData").Exists())
			require.JSONEq(t, urlDoc, parts[1].Get("text").String())
		})
	}
}

func TestChatInputAudioMalformedSiblingReturns400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, sibling := range []string{`null`, `{"type":"text","text":null}`, `{"type":"file","file":null}`, `{"type":"unknown"}`} {
		for _, route := range []string{"gemini", "antigravity"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/stream=%t/%s", route, stream, sibling), func(t *testing.T) {
					body := []byte(fmt.Sprintf(`{"model":"gemini-3.1-pro-high","stream":%t,"messages":[{"role":"user","content":[%s,{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":"wav"}}]}]}`, stream, sibling))
					c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
					if route == "gemini" {
						upstream := &geminiCompatHTTPUpstreamStub{}
						_, err := (&GeminiMessagesCompatService{httpUpstream: upstream}).ForwardAsChatCompletions(context.Background(), c, &Account{}, body)
						require.Error(t, err)
						require.Zero(t, upstream.calls)
					} else {
						upstream := &queuedHTTPUpstreamStub{}
						svc := newAntigravityCompatService(config.GatewayConfig{}, upstream)
						_, err := svc.ForwardAsChatCompletions(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), body, nil)
						require.Error(t, err)
						require.Empty(t, upstream.requestBodies)
					}
					require.Equal(t, http.StatusBadRequest, recorder.Code)
					require.Equal(t, "invalid_request_error", gjson.Get(recorder.Body.String(), "error.type").String())
					require.Contains(t, recorder.Body.String(), "input_audio")
				})
			}
		}
	}
}

func TestChatInputAudioDuplicateFieldsReturns400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	audio := `[{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":"wav"}}]`
	for _, messages := range []string{
		`"messages":[{"role":"user","content":[{"type":"input_audio","type":"text","text":"hidden"}]}]`,
		`"messages":[{"role":"user","content":[{"TYPE":"input_audio","type":"text","text":"hidden"}]}]`,
		`"messages":[{"role":"user","content":[{"type":"input_audio","TYPE":"text","text":"hidden"}]}]`,
		`"messages":[{"role":"user","content":` + audio + `,"CONTENT":"hidden"}]`,
		`"messages":[{"role":"user","content":` + audio + `}],"MESSAGES":[]`,
		`"messages":[{"role":"assistant","ROLE":"user","content":` + audio + `}]`,
		`"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":null,"INPUT_AUDIO":{"data":"YXVkaW8=","format":"wav"}}]}]`,
		`"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"","DATA":"YXVkaW8=","format":"wav"}}]}]`,
		`"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":"pcm16","FORMAT":"wav"}}]}]`,
		`"messages":[{"role":"user","content":[{"type":"text","text":"first","TEXT":"last"},{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":"wav"}}]}]`,
	} {
		for _, route := range []string{"gemini", "antigravity", "anthropic", "openai-responses", "anthropic-native"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/stream=%t/%s", route, stream, messages), func(t *testing.T) {
					body := []byte(fmt.Sprintf(`{"model":"gemini-3.1-pro-high","stream":%t,%s}`, stream, messages))
					c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
					var err error
					switch route {
					case "gemini":
						upstream := &geminiCompatHTTPUpstreamStub{}
						_, err = (&GeminiMessagesCompatService{httpUpstream: upstream}).ForwardAsChatCompletions(context.Background(), c, &Account{}, body)
						require.Zero(t, upstream.calls)
					case "antigravity":
						upstream := &queuedHTTPUpstreamStub{}
						svc := newAntigravityCompatService(config.GatewayConfig{}, upstream)
						_, err = svc.ForwardAsChatCompletions(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), body, nil)
						require.Empty(t, upstream.requestBodies)
					case "anthropic":
						upstream := &geminiCompatHTTPUpstreamStub{}
						_, err = (&GatewayService{httpUpstream: upstream}).ForwardAsChatCompletions(context.Background(), c, &Account{}, body, nil)
						require.Zero(t, upstream.calls)
					default:
						upstream := &geminiCompatHTTPUpstreamStub{}
						svc := &OpenAIGatewayService{httpUpstream: upstream, cfg: &config.Config{}}
						if route == "anthropic-native" {
							_, err = svc.forwardChatCompletionsViaNativeAnthropic(context.Background(), c, &Account{}, body, "")
						} else {
							_, err = svc.ForwardAsChatCompletions(context.Background(), c, &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, body, "", "")
						}
						require.Zero(t, upstream.calls)
					}
					require.Error(t, err)
					require.Equal(t, http.StatusBadRequest, recorder.Code)
					require.Equal(t, "invalid_request_error", gjson.Get(recorder.Body.String(), "error.type").String())
				})
			}
		}
	}
}

func TestChatInputAudioDuplicateNegativeControlsForwarded(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, content := range []string{
		`[{"type":"unknown","type":"text","text":"input_audio"}]`,
		`[{"type":"text","text":"{\"type\":\"input_audio\"}"}]`,
		`[{"TYPE":"input_audio","INPUT_AUDIO":{"DATA":"YXVkaW8=","FORMAT":"wav"}},{"type":"text","text":"tail","metadata":1,"metadata":2}]`,
	} {
		for _, route := range []string{"gemini", "antigravity"} {
			t.Run(route+"/"+content, func(t *testing.T) {
				body := []byte(`{"model":"gemini-3.1-pro-high","metadata":{"type":"input_audio","type":"text"},"messages":[{"role":"user","content":` + content + `}]}`)
				c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
				var sent []byte
				if route == "gemini" {
					upstream := &geminiCompatHTTPUpstreamStub{response: antigravityCompatSuccessResponse()}
					svc := &GeminiMessagesCompatService{tokenProvider: &GeminiTokenProvider{}, httpUpstream: upstream, cfg: &config.Config{}}
					account := &Account{ID: 101, Platform: PlatformGemini, Type: AccountTypeOAuth, Concurrency: 1, Credentials: map[string]any{"access_token": "test-token", "project_id": "test-project"}}
					_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
					require.NoError(t, err)
					require.Equal(t, 1, upstream.calls)
					sent, err = io.ReadAll(upstream.lastReq.Body)
					require.NoError(t, err)
				} else {
					upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}}
					svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
					_, err := svc.ForwardAsChatCompletions(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), body, nil)
					require.NoError(t, err)
					require.Len(t, upstream.requestBodies, 1)
					sent = upstream.requestBodies[0]
				}
				require.Equal(t, http.StatusOK, recorder.Code)
				parts := gjson.GetBytes(sent, "request.contents.0.parts").Array()
				if strings.Contains(content, `"TYPE":"input_audio"`) {
					require.Len(t, parts, 2)
					require.Equal(t, "audio/wav", parts[0].Get("inlineData.mimeType").String())
					require.Equal(t, "YXVkaW8=", parts[0].Get("inlineData.data").String())
					require.Equal(t, "tail", parts[1].Get("text").String())
				} else {
					require.Len(t, parts, 1)
					require.Contains(t, parts[0].Get("text").String(), "input_audio")
				}
			})
		}
	}
}

func TestChatInputAudioDuplicateRawPassthroughPreserved(t *testing.T) {
	gin.SetMode(gin.TestMode)
	content := `[{"type":"input_audio","type":"text","text":"native","input_audio":{"data":"YXVkaW8=","format":"pcm16"}}]`
	body := []byte(`{"model":"audio-model","messages":[{"role":"user","content":` + content + `}]}`)
	c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"chatcmpl_audio","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`)),
	}}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	account := rawChatCompletionsTestAccount()
	account.Extra = map[string]any{"openai_responses_supported": false}
	_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, content, gjson.GetBytes(upstream.lastBody, "messages.0.content").Raw)
}

func TestChatInputAudioGrokReachableMaskingReturns400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	audio := `[{"type":"input_audio","input_audio":{"data":"YXVkaW8=","format":"wav"}}]`
	for _, messages := range []string{
		`"messages":[{"role":"user","content":[{"type":"input_audio","type":"text","text":"hidden"}]}]`,
		`"messages":[{"role":"user","content":` + audio + `,"content":"hidden"}]`,
		`"messages":[{"role":"user","content":` + audio + `}],"messages":[{"role":"user","content":"hidden"}]`,
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("stream=%t/%s", stream, messages), func(t *testing.T) {
				body := []byte(fmt.Sprintf(`{"model":"grok","prompt_cache_key":"stable-session","stream":%t,%s}`, stream, messages))
				eligible, reason := grokChatResponsesBridgeEligibility(body)
				require.True(t, eligible, reason)
				c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)
				c.Set("api_key", &APIKey{ID: 7101})
				upstream := &httpUpstreamRecorder{}
				svc := &OpenAIGatewayService{httpUpstream: upstream}
				_, err := svc.ForwardAsChatCompletions(context.Background(), c, grokChatBridgeTestAccount(71), body, "", "")
				require.Error(t, err)
				require.Nil(t, upstream.lastReq)
				require.Equal(t, http.StatusBadRequest, recorder.Code)
				require.Equal(t, "invalid_request_error", gjson.Get(recorder.Body.String(), "error.type").String())
				require.Contains(t, recorder.Body.String(), "input_audio")
			})
		}
	}
}
