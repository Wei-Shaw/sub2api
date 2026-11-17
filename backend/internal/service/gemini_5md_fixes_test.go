package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type gemini5MDFixUpstreamStub struct {
	mu           sync.Mutex
	capturedURLs []string
	capturedBody [][]byte
	respond      func(callIdx int, req *http.Request, body []byte) *http.Response
}

func (u *gemini5MDFixUpstreamStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	u.mu.Lock()
	callIdx := len(u.capturedBody)
	u.capturedURLs = append(u.capturedURLs, req.URL.String())
	u.capturedBody = append(u.capturedBody, body)
	u.mu.Unlock()
	return u.respond(callIdx, req, body), nil
}

func (u *gemini5MDFixUpstreamStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

type geminiResponsesStateMemoryCache struct {
	mu         sync.Mutex
	entries    map[string][]byte
	setCalls   int
	getCalls   int
	setCtxErrs []error
}

func (c *geminiResponsesStateMemoryCache) GetSessionAccountID(context.Context, int64, string) (int64, error) {
	return 0, ErrStickySessionNotFound
}
func (c *geminiResponsesStateMemoryCache) SetSessionAccountID(context.Context, int64, string, int64, time.Duration) error {
	return nil
}
func (c *geminiResponsesStateMemoryCache) RefreshSessionTTL(context.Context, int64, string, time.Duration) error {
	return nil
}
func (c *geminiResponsesStateMemoryCache) DeleteSessionAccountID(context.Context, int64, string) error {
	return nil
}
func (c *geminiResponsesStateMemoryCache) SetGrokVideoPendingBilling(context.Context, string, []byte, time.Duration) error {
	return nil
}
func (c *geminiResponsesStateMemoryCache) GetGrokVideoPendingBilling(context.Context, string) ([]byte, error) {
	return nil, nil
}
func (c *geminiResponsesStateMemoryCache) ClaimGrokVideoBilled(context.Context, string, time.Duration) (bool, error) {
	return true, nil
}
func (c *geminiResponsesStateMemoryCache) ReleaseGrokVideoBilled(context.Context, string) error {
	return nil
}
func (c *geminiResponsesStateMemoryCache) SetReasoningContent(context.Context, string, string, time.Duration) error {
	return nil
}
func (c *geminiResponsesStateMemoryCache) GetReasoningContent(context.Context, string) (string, error) {
	return "", ErrReasoningContentNotFound
}
func (c *geminiResponsesStateMemoryCache) SetAnthropicFileOwner(context.Context, string, int64, int64, string, time.Duration) error {
	return nil
}

func (c *geminiResponsesStateMemoryCache) GetAnthropicFileOwner(context.Context, string) (int64, int64, string, bool, error) {
	return 0, 0, "", false, nil
}

func (c *geminiResponsesStateMemoryCache) SetGeminiResponsesState(ctx context.Context, responseID string, payload []byte, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setCalls++
	c.setCtxErrs = append(c.setCtxErrs, ctx.Err())
	if c.entries == nil {
		c.entries = make(map[string][]byte)
	}
	c.entries[responseID] = append([]byte(nil), payload...)
	return nil
}
func (c *geminiResponsesStateMemoryCache) GetGeminiResponsesState(_ context.Context, responseID string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.getCalls++
	v, ok := c.entries[responseID]
	if !ok {
		return nil, ErrGeminiResponsesStateNotFound
	}
	return append([]byte(nil), v...), nil
}

func newGemini5MDTestService(upstream HTTPUpstream, cache GatewayCache) *GeminiMessagesCompatService {
	cfg := &config.Config{
		Security: config.SecurityConfig{
			URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true},
		},
	}
	return NewGeminiMessagesCompatService(nil, nil, cache, nil, nil, nil, upstream, nil, cfg)
}

func newGemini5MDTestAccount() *Account {
	return &Account{
		ID:       165,
		Name:     "gemini-apikey-165",
		Platform: PlatformGemini,
		Type:     AccountTypeAPIKey,
		Status:   StatusActive,
		Credentials: map[string]any{
			"api_key":  "test-gemini-key",
			"base_url": "https://generativelanguage.googleapis.com",
		},
	}
}

func TestGeminiToolResultPDF_FinalTurnSiblingInlineData(t *testing.T) {
	// Matches Claude Code Read tool without pages (traffic/0070.request.json).
	claudeBody := `{
		"model": "gemini-4-hydrogen",
		"max_tokens": 1024,
		"messages": [
			{"role": "user", "content": [{"type": "text", "text": "Read /work/sample.pdf"}]},
			{"role": "assistant", "content": [
				{"type": "tool_use", "id": "toolu_pdf_1", "name": "Read", "input": {"file_path": "/work/sample.pdf"}}
			]},
			{"role": "user", "content": [
				{"type": "tool_result", "tool_use_id": "toolu_pdf_1", "content": [
					{"type": "text", "text": "PDF file read: /work/sample.pdf (589 bytes)"},
					{"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBERi0xLjQK"}}
				]}
			]}
		]
	}`

	for _, model := range []string{"gemini-4-hydrogen", "gemini-3.1-pro", "gemini-2.5-flash"} {
		t.Run(model, func(t *testing.T) {
			out, err := convertClaudeMessagesToGeminiGenerateContent([]byte(claudeBody), model)
			require.NoError(t, err)

			contents := gjson.GetBytes(out, "contents").Array()
			require.Len(t, contents, 4, "final tool_result with trailing PDF splits into functionResponse user turn + PDF inlineData user turn")

			frTurn := contents[2]
			require.Equal(t, "user", frTurn.Get("role").String())
			require.Len(t, frTurn.Get("parts").Array(), 1)
			require.Equal(t, "Read", frTurn.Get("parts.0.functionResponse.name").String())
			require.Equal(t, "PDF file read: /work/sample.pdf (589 bytes)", frTurn.Get("parts.0.functionResponse.response.content").String())
			require.False(t, frTurn.Get("parts.0.functionResponse.parts").Exists(), "application/pdf must never be placed in functionResponse.parts")

			pdfTurn := contents[3]
			require.Equal(t, "user", pdfTurn.Get("role").String())
			require.Len(t, pdfTurn.Get("parts").Array(), 1)
			require.Equal(t, "application/pdf", pdfTurn.Get("parts.0.inlineData.mimeType").String())
			require.Equal(t, "JVBERi0xLjQK", pdfTurn.Get("parts.0.inlineData.data").String())
		})
	}
}

func TestGeminiToolResultMixedImageAndPDF_Gemini4(t *testing.T) {
	claudeBody := `{
		"model": "gemini-4-hydrogen",
		"max_tokens": 1024,
		"messages": [
			{"role": "assistant", "content": [
				{"type": "tool_use", "id": "toolu_mix", "name": "Read", "input": {"file_path": "/work/bundle"}}
			]},
			{"role": "user", "content": [
				{"type": "tool_result", "tool_use_id": "toolu_mix", "content": [
					{"type": "text", "text": "Read image and PDF"},
					{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}},
					{"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBERi0xLjQK"}}
				]}
			]},
			{"role": "assistant", "content": [{"type": "text", "text": "Done."}]},
			{"role": "user", "content": "Thanks"}
		]
	}`

	out, err := convertClaudeMessagesToGeminiGenerateContent([]byte(claudeBody), "gemini-4-hydrogen")
	require.NoError(t, err)

	userTurnParts := gjson.GetBytes(out, "contents.1.parts").Array()
	require.Len(t, userTurnParts, 2)
	// image/png stays inside functionResponse.parts on Gemini 4.
	require.Len(t, userTurnParts[0].Get("functionResponse.parts").Array(), 1)
	require.Equal(t, "image/png", userTurnParts[0].Get("functionResponse.parts.0.inlineData.mimeType").String())
	// application/pdf stays as sibling inlineData part after functionResponse.
	require.Equal(t, "application/pdf", userTurnParts[1].Get("inlineData.mimeType").String())
	require.Equal(t, "JVBERi0xLjQK", userTurnParts[1].Get("inlineData.data").String())
}

func TestGeminiToolResultPDFOnlyWithoutTextAndTextDocument(t *testing.T) {
	claudeBody := `{
		"model": "gemini-4-hydrogen",
		"max_tokens": 1024,
		"messages": [
			{"role": "assistant", "content": [
				{"type": "tool_use", "id": "t1", "name": "Read", "input": {}},
				{"type": "tool_use", "id": "t2", "name": "Read", "input": {}}
			]},
			{"role": "user", "content": [
				{"type": "tool_result", "tool_use_id": "t1", "content": [
					{"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBERi0="}}
				]},
				{"type": "tool_result", "tool_use_id": "t2", "content": [
					{"type": "document", "source": {"type": "text", "media_type": "text/plain", "data": "Plain text doc"}}
				]}
			]}
		]
	}`

	out, err := convertClaudeMessagesToGeminiGenerateContent([]byte(claudeBody), "gemini-4-hydrogen")
	require.NoError(t, err)

	contents := gjson.GetBytes(out, "contents").Array()
	require.Len(t, contents, 3)
	require.Equal(t, "[document attached below]", contents[1].Get("parts.0.functionResponse.response.content").String())
	require.Equal(t, "Plain text doc", contents[1].Get("parts.1.functionResponse.response.content").String())
	require.Equal(t, "application/pdf", contents[2].Get("parts.0.inlineData.mimeType").String())
}

func TestGeminiForwardAsResponses_PreviousResponseID_NonStreamingAndStreaming(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, stream := range []bool{false, true} {
		name := "non_stream"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			cache := &geminiResponsesStateMemoryCache{}
			upstream := &gemini5MDFixUpstreamStub{
				respond: func(callIdx int, _ *http.Request, _ []byte) *http.Response {
					var reply string
					switch callIdx {
					case 0:
						reply = "Understood, I remembered HYDROGEN-42."
					case 1:
						reply = "The secret code is HYDROGEN-42."
					default:
						reply = "Confirmed again: HYDROGEN-42."
					}
					if stream {
						sse := "data: " + `{"candidates":[{"content":{"role":"model","parts":[{"text":` + geminiTestMustJSON(t, reply) + `}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":50,"cachedContentTokenCount":20,"candidatesTokenCount":12}}` + "\n\n"
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
							Body:       io.NopCloser(strings.NewReader(sse)),
						}
					}
					body := `{"candidates":[{"content":{"role":"model","parts":[{"text":` + geminiTestMustJSON(t, reply) + `}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":50,"cachedContentTokenCount":20,"candidatesTokenCount":12}}`
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(body)),
					}
				},
			}

			svc := newGemini5MDTestService(upstream, cache)
			account := newGemini5MDTestAccount()

			sendTurn := func(payload map[string]any) (int, string) {
				raw, err := json.Marshal(payload)
				require.NoError(t, err)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(raw))
				SetOpenAIHTTPResponseOwner(c, 101, 202)
				_, err = svc.ForwardAsResponses(context.Background(), c, account, raw)
				require.NoError(t, err)
				return rec.Code, rec.Body.String()
			}

			extractRespID := func(body string) string {
				if !stream {
					return gjson.Get(body, "id").String()
				}
				for _, line := range strings.Split(body, "\n") {
					if strings.HasPrefix(line, "data: ") {
						data := strings.TrimPrefix(line, "data: ")
						if gjson.Get(data, "type").String() == "response.completed" {
							return gjson.Get(data, "response.id").String()
						}
					}
				}
				return ""
			}

			// Turn 1: store: true
			code1, resp1 := sendTurn(map[string]any{
				"model":  "gemini-4-hydrogen",
				"input":  "Remember secret code: HYDROGEN-42",
				"store":  true,
				"stream": stream,
			})
			require.Equal(t, http.StatusOK, code1)
			resp1ID := extractRespID(resp1)
			require.NotEmpty(t, resp1ID)

			// Verify cached token accounting in Turn 1 response.
			if !stream {
				require.Equal(t, int64(50), gjson.Get(resp1, "usage.input_tokens").Int())
				require.Equal(t, int64(20), gjson.Get(resp1, "usage.input_tokens_details.cached_tokens").Int())
			}

			// Turn 2: previous_response_id + budget 4096 (matches responses_previous_response_id_budget4096)
			code2, resp2 := sendTurn(map[string]any{
				"model":                "gemini-4-hydrogen",
				"previous_response_id": resp1ID,
				"input":                "What was the secret code?",
				"max_output_tokens":    4096,
				"reasoning":            map[string]any{"effort": "medium"},
				"store":                true,
				"stream":               stream,
			})
			require.Equal(t, http.StatusOK, code2)
			resp2ID := extractRespID(resp2)
			require.NotEmpty(t, resp2ID)

			// Turn 3: transitive continuation from Turn 2
			code3, _ := sendTurn(map[string]any{
				"model":                "gemini-4-hydrogen",
				"previous_response_id": resp2ID,
				"input":                "Repeat it once more.",
				"stream":               stream,
			})
			require.Equal(t, http.StatusOK, code3)

			// Inspect upstream /v1beta payloads.
			require.Len(t, upstream.capturedBody, 3)
			require.Contains(t, upstream.capturedURLs[0], "/v1beta/models/gemini-4-hydrogen:")

			turn2Contents := gjson.GetBytes(upstream.capturedBody[1], "contents").Array()
			require.Len(t, turn2Contents, 3)
			require.Equal(t, "user", turn2Contents[0].Get("role").String())
			require.Equal(t, "Remember secret code: HYDROGEN-42", turn2Contents[0].Get("parts.0.text").String())
			require.Equal(t, "model", turn2Contents[1].Get("role").String())
			require.Equal(t, "Understood, I remembered HYDROGEN-42.", turn2Contents[1].Get("parts.0.text").String())
			require.Equal(t, "user", turn2Contents[2].Get("role").String())
			require.Equal(t, "What was the secret code?", turn2Contents[2].Get("parts.0.text").String())

			turn3Contents := gjson.GetBytes(upstream.capturedBody[2], "contents").Array()
			require.Len(t, turn3Contents, 5)
			require.Equal(t, "The secret code is HYDROGEN-42.", turn3Contents[3].Get("parts.0.text").String())
			require.Equal(t, "Repeat it once more.", turn3Contents[4].Get("parts.0.text").String())
		})
	}
}

func TestGeminiForwardAsResponses_PreviousResponseID_ToolCallAndIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cache := &geminiResponsesStateMemoryCache{}
	upstream := &gemini5MDFixUpstreamStub{
		respond: func(callIdx int, _ *http.Request, _ []byte) *http.Response {
			if callIdx == 0 {
				body := `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"city":"Tokyo"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}
			}
			body := `{"candidates":[{"content":{"role":"model","parts":[{"text":"It is 22C in Tokyo."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":8}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}
		},
	}

	svc := newGemini5MDTestService(upstream, cache)
	account := newGemini5MDTestAccount()

	// Turn 1: triggers function_call (user 10, key 100)
	req1 := `{"model":"gemini-4-hydrogen","input":"Weather in Tokyo?","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}],"store":true}`
	rec1 := httptest.NewRecorder()
	c1, _ := gin.CreateTestContext(rec1)
	c1.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(req1))
	SetOpenAIHTTPResponseOwner(c1, 10, 100)
	_, err := svc.ForwardAsResponses(context.Background(), c1, account, []byte(req1))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec1.Code)
	resp1ID := gjson.Get(rec1.Body.String(), "id").String()
	callID := gjson.Get(rec1.Body.String(), "output.0.call_id").String()
	require.NotEmpty(t, resp1ID)
	require.NotEmpty(t, callID)

	// Cross-tenant attempt (user 99) must be rejected with 400 previous_response_not_found.
	reqBadTenant := `{"model":"gemini-4-hydrogen","previous_response_id":` + geminiTestMustJSON(t, resp1ID) + `,"input":"steal context"}`
	recBad := httptest.NewRecorder()
	cBad, _ := gin.CreateTestContext(recBad)
	cBad.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(reqBadTenant))
	SetOpenAIHTTPResponseOwner(cBad, 99, 999)
	_, err = svc.ForwardAsResponses(context.Background(), cBad, account, []byte(reqBadTenant))
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, recBad.Code)
	require.Equal(t, "previous_response_not_found", gjson.Get(recBad.Body.String(), "error.code").String())

	// Same user (user 10, key 101) continues with function_call_output.
	req2 := `{"model":"gemini-4-hydrogen","previous_response_id":` + geminiTestMustJSON(t, resp1ID) + `,"input":[{"type":"function_call_output","call_id":` + geminiTestMustJSON(t, callID) + `,"output":"{\"temp\":22}"}]}`
	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(req2))
	SetOpenAIHTTPResponseOwner(c2, 10, 101)
	_, err = svc.ForwardAsResponses(context.Background(), c2, account, []byte(req2))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec2.Code)

	require.Len(t, upstream.capturedBody, 2)
	turn2Contents := gjson.GetBytes(upstream.capturedBody[1], "contents").Array()
	require.Len(t, turn2Contents, 3)
	require.Equal(t, "get_weather", turn2Contents[1].Get("parts.0.functionCall.name").String())
	require.Equal(t, "get_weather", turn2Contents[2].Get("parts.0.functionResponse.name").String())
	require.Equal(t, `{"temp":22}`, turn2Contents[2].Get("parts.0.functionResponse.response.content").String())
}

func TestGeminiForwardAsResponses_StoreFalseDoesNotPersistAndTextFormat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cache := &geminiResponsesStateMemoryCache{}
	upstream := &gemini5MDFixUpstreamStub{
		respond: func(_ int, _ *http.Request, _ []byte) *http.Response {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"role":"model","parts":[{"text":"{\"ok\":true}"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":4}}`)),
			}
		},
	}
	svc := newGemini5MDTestService(upstream, cache)
	account := newGemini5MDTestAccount()

	req1 := `{"model":"gemini-4-hydrogen","input":"return json","store":false,"text":{"format":{"type":"json_schema","name":"result","schema":{"type":"object","properties":{"ok":{"type":"boolean"}}}}}}`
	rec1 := httptest.NewRecorder()
	c1, _ := gin.CreateTestContext(rec1)
	c1.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(req1))
	_, err := svc.ForwardAsResponses(context.Background(), c1, account, []byte(req1))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec1.Code)
	resp1ID := gjson.Get(rec1.Body.String(), "id").String()

	// Verify text.format json_schema propagated to Gemini generationConfig.
	require.Equal(t, "application/json", gjson.GetBytes(upstream.capturedBody[0], "generationConfig.responseMimeType").String())
	require.Equal(t, "boolean", gjson.GetBytes(upstream.capturedBody[0], "generationConfig.responseJsonSchema.properties.ok.type").String())

	// Turn 2 referencing store=false response must fail with previous_response_not_found.
	req2 := `{"model":"gemini-4-hydrogen","previous_response_id":` + geminiTestMustJSON(t, resp1ID) + `,"input":"next"}`
	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(req2))
	_, err = svc.ForwardAsResponses(context.Background(), c2, account, []byte(req2))
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec2.Code)
	require.Equal(t, "previous_response_not_found", gjson.Get(rec2.Body.String(), "error.code").String())
}

func TestGeminiGroundingMetadata_AllThreeCompatEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groundingJSON := `{
		"candidates": [{
			"content": {"role": "model", "parts": [{"text": "Go 1.26 was released in 2026."}]},
			"finishReason": "STOP",
			"groundingMetadata": {
				"webSearchQueries": ["Go 1.26 release date", "golang 1.26"],
				"groundingChunks": [
					{"web": {"uri": "https://go.dev/doc/devel/release", "title": "Go Release History"}},
					{"web": {"uri": "https://go.dev/blog/go1.26", "title": "Go 1.26 Blog"}}
				],
				"groundingSupports": [
					{
						"segment": {"startIndex": 0, "endIndex": 29, "text": "Go 1.26 was released in 2026."},
						"groundingChunkIndices": [0, 1]
					}
				]
			}
		}],
		"usageMetadata": {"promptTokenCount": 40, "cachedContentTokenCount": 10, "candidatesTokenCount": 9}
	}`

	groundingSSE := strings.Join([]string{
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Go 1.26 was "}]}}]}`,
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"released in 2026."}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["Go 1.26 release date"],"groundingChunks":[{"web":{"uri":"https://go.dev/doc/devel/release","title":"Go Release History"}}],"groundingSupports":[{"segment":{"startIndex":0,"endIndex":29,"text":"Go 1.26 was released in 2026."},"groundingChunkIndices":[0]}]}}],"usageMetadata":{"promptTokenCount":40,"cachedContentTokenCount":10,"candidatesTokenCount":9}}`,
		"",
	}, "\n\n")

	t.Run("messages_non_stream", func(t *testing.T) {
		upstream := &gemini5MDFixUpstreamStub{
			respond: func(_ int, _ *http.Request, _ []byte) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(groundingJSON)),
				}
			},
		}
		svc := newGemini5MDTestService(upstream, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := `{"model":"gemini-4-hydrogen","max_tokens":1024,"tools":[{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"When was Go 1.26 released?"}]}`
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))

		_, err := svc.Forward(context.Background(), c, newGemini5MDTestAccount(), []byte(body))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)

		respBody := rec.Body.String()
		content := gjson.Get(respBody, "content").Array()
		// 2 queries -> 2 pairs of (server_tool_use + web_search_tool_result) + 1 text block = 5 blocks.
		require.Len(t, content, 5)
		require.Equal(t, "server_tool_use", content[0].Get("type").String())
		require.Equal(t, "web_search", content[0].Get("name").String())
		require.Equal(t, "Go 1.26 release date", content[0].Get("input.query").String())
		require.Equal(t, "web_search_tool_result", content[1].Get("type").String())
		require.Equal(t, content[0].Get("id").String(), content[1].Get("tool_use_id").String())
		require.Len(t, content[1].Get("content").Array(), 2)
		require.Equal(t, "https://go.dev/doc/devel/release", content[1].Get("content.0.url").String())
		require.Equal(t, "Go Release History", content[1].Get("content.0.title").String())

		textBlock := content[4]
		require.Equal(t, "text", textBlock.Get("type").String())
		require.Equal(t, "Go 1.26 was released in 2026.", textBlock.Get("text").String())
		require.Len(t, textBlock.Get("citations").Array(), 2)
		require.Equal(t, "web_search_result_location", textBlock.Get("citations.0.type").String())
		require.Equal(t, "https://go.dev/doc/devel/release", textBlock.Get("citations.0.url").String())
		require.Equal(t, "Go 1.26 was released in 2026.", textBlock.Get("citations.0.cited_text").String())
		require.Equal(t, int64(10), gjson.Get(respBody, "usage.cache_read_input_tokens").Int())
	})

	t.Run("messages_stream", func(t *testing.T) {
		upstream := &gemini5MDFixUpstreamStub{
			respond: func(_ int, _ *http.Request, _ []byte) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(groundingSSE)),
				}
			},
		}
		svc := newGemini5MDTestService(upstream, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := `{"model":"gemini-4-hydrogen","max_tokens":1024,"stream":true,"tools":[{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"When was Go 1.26 released?"}]}`
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))

		_, err := svc.Forward(context.Background(), c, newGemini5MDTestAccount(), []byte(body))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)

		sseOut := rec.Body.String()
		require.Contains(t, sseOut, `"type":"citations_delta"`)
		require.Contains(t, sseOut, `"https://go.dev/doc/devel/release"`)
		require.Contains(t, sseOut, `"type":"server_tool_use"`)
		require.Contains(t, sseOut, `"type":"web_search_tool_result"`)
		require.Contains(t, sseOut, `"cache_read_input_tokens":10`)
	})

	t.Run("responses_non_stream", func(t *testing.T) {
		upstream := &gemini5MDFixUpstreamStub{
			respond: func(_ int, _ *http.Request, _ []byte) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(groundingJSON)),
				}
			},
		}
		svc := newGemini5MDTestService(upstream, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := `{"model":"gemini-4-hydrogen","tools":[{"type":"web_search_preview"}],"input":"When was Go 1.26 released?"}`
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))

		_, err := svc.ForwardAsResponses(context.Background(), c, newGemini5MDTestAccount(), []byte(body))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)
		// Verify google_search tool was sent to AI Studio /v1beta.
		require.True(t, gjson.GetBytes(upstream.capturedBody[0], "tools.0.google_search").Exists())

		respBody := rec.Body.String()
		output := gjson.Get(respBody, "output").Array()
		require.Len(t, output, 2)
		require.Equal(t, "web_search_call", output[0].Get("type").String())
		require.Equal(t, "completed", output[0].Get("status").String())
		require.Equal(t, "search", output[0].Get("action.type").String())
		require.Equal(t, "Go 1.26 release date", output[0].Get("action.query").String())
		require.Len(t, output[0].Get("action.queries").Array(), 2)
		require.Len(t, output[0].Get("action.sources").Array(), 2)
		require.Equal(t, "https://go.dev/doc/devel/release", output[0].Get("action.sources.0.url").String())

		require.Equal(t, "message", output[1].Get("type").String())
		anns := output[1].Get("content.0.annotations").Array()
		require.Len(t, anns, 2)
		require.Equal(t, "url_citation", anns[0].Get("type").String())
		require.Equal(t, "https://go.dev/doc/devel/release", anns[0].Get("url").String())
		require.Equal(t, "Go Release History", anns[0].Get("title").String())
		require.Equal(t, int64(29), anns[0].Get("end_index").Int())
	})

	t.Run("responses_stream", func(t *testing.T) {
		upstream := &gemini5MDFixUpstreamStub{
			respond: func(_ int, _ *http.Request, _ []byte) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(groundingSSE)),
				}
			},
		}
		svc := newGemini5MDTestService(upstream, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := `{"model":"gemini-4-hydrogen","stream":true,"tools":[{"type":"web_search"}],"input":"When was Go 1.26 released?"}`
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))

		_, err := svc.ForwardAsResponses(context.Background(), c, newGemini5MDTestAccount(), []byte(body))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)

		sseOut := rec.Body.String()
		require.Contains(t, sseOut, "event: response.output_text.annotation.added")
		require.Contains(t, sseOut, "event: response.web_search_call.completed")
		require.Contains(t, sseOut, `"type":"web_search_call"`)
		require.Contains(t, sseOut, `"type":"url_citation"`)
		require.Contains(t, sseOut, `"https://go.dev/doc/devel/release"`)

		var completedData string
		for _, line := range strings.Split(sseOut, "\n") {
			if strings.HasPrefix(line, "data: ") {
				d := strings.TrimPrefix(line, "data: ")
				if gjson.Get(d, "type").String() == "response.completed" {
					completedData = d
				}
			}
		}
		require.NotEmpty(t, completedData)
		require.Len(t, gjson.Get(completedData, "response.output").Array(), 2)
		require.Equal(t, "url_citation", gjson.Get(completedData, "response.output.0.content.0.annotations.0.type").String())
		require.Equal(t, "web_search_call", gjson.Get(completedData, "response.output.1.type").String())
		require.Equal(t, "Go 1.26 release date", gjson.Get(completedData, "response.output.1.action.query").String())
		require.Equal(t, "https://go.dev/doc/devel/release", gjson.Get(completedData, "response.output.1.action.sources.0.url").String())
	})

	t.Run("chat_completions_non_stream", func(t *testing.T) {
		upstream := &gemini5MDFixUpstreamStub{
			respond: func(_ int, _ *http.Request, _ []byte) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(groundingJSON)),
				}
			},
		}
		svc := newGemini5MDTestService(upstream, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := `{"model":"gemini-4-hydrogen","web_search_options":{},"messages":[{"role":"user","content":"When was Go 1.26 released?"}]}`
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))

		_, err := svc.ForwardAsChatCompletions(context.Background(), c, newGemini5MDTestAccount(), []byte(body))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)
		// Verify web_search_options promoted to Gemini google_search tool.
		require.True(t, gjson.GetBytes(upstream.capturedBody[0], "tools.0.google_search").Exists())

		respBody := rec.Body.String()
		anns := gjson.Get(respBody, "choices.0.message.annotations").Array()
		require.Len(t, anns, 2)
		require.Equal(t, "url_citation", anns[0].Get("type").String())
		require.Equal(t, "https://go.dev/doc/devel/release", anns[0].Get("url_citation.url").String())
		require.Equal(t, "Go Release History", anns[0].Get("url_citation.title").String())
		require.Equal(t, int64(29), anns[0].Get("url_citation.end_index").Int())
		require.Equal(t, int64(10), gjson.Get(respBody, "usage.prompt_tokens_details.cached_tokens").Int())
	})

	t.Run("chat_completions_stream", func(t *testing.T) {
		upstream := &gemini5MDFixUpstreamStub{
			respond: func(_ int, _ *http.Request, _ []byte) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(groundingSSE)),
				}
			},
		}
		svc := newGemini5MDTestService(upstream, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := `{"model":"gemini-4-hydrogen","stream":true,"tools":[{"type":"web_search"}],"messages":[{"role":"user","content":"When was Go 1.26 released?"}]}`
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))

		_, err := svc.ForwardAsChatCompletions(context.Background(), c, newGemini5MDTestAccount(), []byte(body))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)

		sseOut := rec.Body.String()
		require.Contains(t, sseOut, `"annotations":[{"type":"url_citation"`)
		require.Contains(t, sseOut, `"https://go.dev/doc/devel/release"`)
		require.Contains(t, sseOut, "data: [DONE]")
	})
}

func TestCollectGeminiSSE_PreservesGroundingMetadataOnFinalMetadataOnlyChunk(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Hello world"}]}}]}`,
		`data: {"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["hello"],"groundingChunks":[{"web":{"uri":"https://example.com","title":"Example"}}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3}}`,
		"",
	}, "\n\n")

	collected, usage, err := collectGeminiSSE(nil, strings.NewReader(sse), false)
	require.NoError(t, err)
	require.Equal(t, 10, usage.InputTokens)
	require.Equal(t, 3, usage.OutputTokens)

	info := extractGeminiGroundingMetadata(collected)
	require.NotNil(t, info)
	require.Equal(t, []string{"hello"}, info.Queries)
	require.Len(t, info.Sources, 1)
	require.Equal(t, "https://example.com", info.Sources[0].URL)
}

type geminiEOFTriggerReader struct {
	r         io.Reader
	onEOF     func()
	triggered bool
}

func (r *geminiEOFTriggerReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err == io.EOF && !r.triggered {
		r.triggered = true
		if r.onEOF != nil {
			r.onEOF()
		}
	}
	return n, err
}

type geminiTerminalWriteObserverRecorder struct {
	*httptest.ResponseRecorder
	onTerminalWrite func(chunk string)
}

func (w *geminiTerminalWriteObserverRecorder) Write(p []byte) (int, error) {
	chunk := string(p)
	if strings.Contains(chunk, "event: response.completed") && w.onTerminalWrite != nil {
		w.onTerminalWrite(chunk)
	}
	return w.ResponseRecorder.Write(p)
}

func TestGeminiForwardAsResponses_StreamPersistsStateBeforeTerminalWriteAndDetachesCancel(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cache := &geminiResponsesStateMemoryCache{}
	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sse := "data: " + `{"candidates":[{"content":{"role":"model","parts":[{"text":"Saved before flush."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4}}` + "\n\n"
	upstream := &gemini5MDFixUpstreamStub{
		respond: func(_ int, _ *http.Request, _ []byte) *http.Response {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body: io.NopCloser(&geminiEOFTriggerReader{
					r: strings.NewReader(sse),
					onEOF: func() {
						// Simulate the client canceling the request context right as the
						// stream reaches completion.
						cancel()
					},
				}),
			}
		},
	}

	svc := newGemini5MDTestService(upstream, cache)
	account := newGemini5MDTestAccount()

	var statePresentBeforeTerminalWrite bool
	var capturedRespID string
	baseRec := httptest.NewRecorder()
	obsRec := &geminiTerminalWriteObserverRecorder{
		ResponseRecorder: baseRec,
		onTerminalWrite: func(chunk string) {
			for _, line := range strings.Split(chunk, "\n") {
				if strings.HasPrefix(line, "data: ") {
					id := gjson.Get(strings.TrimPrefix(line, "data: "), "response.id").String()
					if id != "" {
						capturedRespID = id
						cache.mu.Lock()
						_, statePresentBeforeTerminalWrite = cache.entries[id]
						cache.mu.Unlock()
					}
				}
			}
		},
	}

	c, _ := gin.CreateTestContext(obsRec)
	body := `{"model":"gemini-4-hydrogen","input":"hello","stream":true,"store":true}`
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body)).WithContext(reqCtx)
	SetOpenAIHTTPResponseOwner(c, 501, 601)

	_, err := svc.ForwardAsResponses(reqCtx, c, account, []byte(body))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, baseRec.Code)
	require.NotEmpty(t, capturedRespID)
	require.True(t, statePresentBeforeTerminalWrite, "previous_response_id state must be persisted before response.completed is written to client")

	cache.mu.Lock()
	defer cache.mu.Unlock()
	require.Equal(t, 1, cache.setCalls, "state must be persisted exactly once")
	require.Len(t, cache.setCtxErrs, 1)
	require.NoError(t, cache.setCtxErrs[0], "cache write context must detach from canceled request context")
}

func TestGeminiForwardAsResponses_PreviousResponseID_PreservesNamespaceAndToolSearchCall(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("namespace_tool_roundtrip", func(t *testing.T) {
		cache := &geminiResponsesStateMemoryCache{}
		var flattenedName string
		upstream := &gemini5MDFixUpstreamStub{
			respond: func(callIdx int, _ *http.Request, body []byte) *http.Response {
				if callIdx == 0 {
					flattenedName = gjson.GetBytes(body, "tools.0.functionDeclarations.0.name").String()
					reply := `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":` + geminiTestMustJSON(t, flattenedName) + `,"args":{"host":"db.local"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":6}}`
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(reply)),
					}
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Host db.local is healthy."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":7}}`)),
				}
			},
		}

		svc := newGemini5MDTestService(upstream, cache)
		account := newGemini5MDTestAccount()
		toolsJSON := `[{"type":"namespace","name":"mcp_ops","description":"ops","tools":[{"type":"function","name":"ping","description":"ping host","parameters":{"type":"object","properties":{"host":{"type":"string"}}}}]}]`

		req1 := `{"model":"gemini-4-hydrogen","input":"Ping db.local","tools":` + toolsJSON + `,"store":true}`
		rec1 := httptest.NewRecorder()
		c1, _ := gin.CreateTestContext(rec1)
		c1.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(req1))
		SetOpenAIHTTPResponseOwner(c1, 70, 700)
		_, err := svc.ForwardAsResponses(context.Background(), c1, account, []byte(req1))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec1.Code)
		require.NotEmpty(t, flattenedName)

		resp1ID := gjson.Get(rec1.Body.String(), "id").String()
		callID := gjson.Get(rec1.Body.String(), "output.0.call_id").String()
		require.Equal(t, "mcp_ops", gjson.Get(rec1.Body.String(), "output.0.namespace").String())
		require.Equal(t, "ping", gjson.Get(rec1.Body.String(), "output.0.name").String())

		req2 := `{"model":"gemini-4-hydrogen","previous_response_id":` + geminiTestMustJSON(t, resp1ID) + `,"tools":` + toolsJSON + `,"input":[{"type":"function_call_output","call_id":` + geminiTestMustJSON(t, callID) + `,"output":"{\"ok\":true}"}]}`
		rec2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(rec2)
		c2.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(req2))
		SetOpenAIHTTPResponseOwner(c2, 70, 700)
		_, err = svc.ForwardAsResponses(context.Background(), c2, account, []byte(req2))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec2.Code)

		require.Len(t, upstream.capturedBody, 2)
		turn2Contents := gjson.GetBytes(upstream.capturedBody[1], "contents").Array()
		require.Len(t, turn2Contents, 3)
		require.Equal(t, flattenedName, turn2Contents[1].Get("parts.0.functionCall.name").String(), "replayed namespaced function_call must be flattened to match tool declaration")
		require.Equal(t, flattenedName, turn2Contents[2].Get("parts.0.functionResponse.name").String())
	})

	t.Run("tool_search_call_roundtrip", func(t *testing.T) {
		cache := &geminiResponsesStateMemoryCache{}
		var proxyToolName string
		upstream := &gemini5MDFixUpstreamStub{
			respond: func(callIdx int, _ *http.Request, body []byte) *http.Response {
				if callIdx == 0 {
					proxyToolName = gjson.GetBytes(body, "tools.0.functionDeclarations.0.name").String()
					reply := `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":` + geminiTestMustJSON(t, proxyToolName) + `,"args":{"query":"weather"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":6}}`
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(reply)),
					}
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Loaded weather tool."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":5}}`)),
				}
			},
		}

		svc := newGemini5MDTestService(upstream, cache)
		account := newGemini5MDTestAccount()
		toolsJSON := `[{"type":"tool_search"}]`

		req1 := `{"model":"gemini-4-hydrogen","input":"Find weather tools","tools":` + toolsJSON + `,"store":true}`
		rec1 := httptest.NewRecorder()
		c1, _ := gin.CreateTestContext(rec1)
		c1.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(req1))
		SetOpenAIHTTPResponseOwner(c1, 71, 701)
		_, err := svc.ForwardAsResponses(context.Background(), c1, account, []byte(req1))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec1.Code)
		require.NotEmpty(t, proxyToolName)

		resp1ID := gjson.Get(rec1.Body.String(), "id").String()
		callID := gjson.Get(rec1.Body.String(), "output.0.call_id").String()
		require.Equal(t, "tool_search_call", gjson.Get(rec1.Body.String(), "output.0.type").String())
		require.NotEmpty(t, callID)

		req2 := `{"model":"gemini-4-hydrogen","previous_response_id":` + geminiTestMustJSON(t, resp1ID) + `,"tools":` + toolsJSON + `,"input":[{"type":"tool_search_output","call_id":` + geminiTestMustJSON(t, callID) + `,"status":"completed","tools":[]}]}`
		rec2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(rec2)
		c2.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(req2))
		SetOpenAIHTTPResponseOwner(c2, 71, 701)
		_, err = svc.ForwardAsResponses(context.Background(), c2, account, []byte(req2))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec2.Code)

		require.Len(t, upstream.capturedBody, 2)
		turn2Contents := gjson.GetBytes(upstream.capturedBody[1], "contents").Array()
		require.Len(t, turn2Contents, 3)
		require.Equal(t, proxyToolName, turn2Contents[1].Get("parts.0.functionCall.name").String(), "replayed tool_search_call must be preserved and lowered to proxy functionCall")
		require.Equal(t, proxyToolName, turn2Contents[2].Get("parts.0.functionResponse.name").String())
	})
}

func TestGeminiForwardAsResponses_OversizedPreviousResponseIDRejectedWithoutCacheLookup(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cache := &geminiResponsesStateMemoryCache{}
	svc := newGemini5MDTestService(&gemini5MDFixUpstreamStub{}, cache)
	account := newGemini5MDTestAccount()

	oversizedID := strings.Repeat("a", geminiResponsesStateMaxIDBytes+1)
	req := `{"model":"gemini-4-hydrogen","previous_response_id":` + geminiTestMustJSON(t, oversizedID) + `,"input":"hi"}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(req))
	SetOpenAIHTTPResponseOwner(c, 80, 800)

	_, err := svc.ForwardAsResponses(context.Background(), c, account, []byte(req))
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "previous_response_not_found", gjson.Get(rec.Body.String(), "error.code").String())

	cache.mu.Lock()
	defer cache.mu.Unlock()
	require.Equal(t, 0, cache.getCalls, "oversized previous_response_id must not query backing cache")
}

func geminiTestMustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}
