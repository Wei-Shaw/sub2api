//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type grokCompactHookUpstream struct {
	*httpUpstreamRecorder
	beforeResp func()
}

func (u *grokCompactHookUpstream) Do(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	if u.beforeResp != nil {
		u.beforeResp()
	}
	return u.httpUpstreamRecorder.Do(req, proxyURL, accountID, concurrency)
}

func newGrokCompactV2TestEnv(resp *http.Response) (*OpenAIGatewayService, *Account, *httpUpstreamRecorder) {
	account := healthyGrokOAuthGatewayTestAccount(77, "grok-tok")
	account.Credentials["model_mapping"] = map[string]any{"grok-alias": "grok-4.7"}
	repo := &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}
	upstream := &httpUpstreamRecorder{resp: resp}
	svc := &OpenAIGatewayService{
		httpUpstream:      upstream,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
	}
	return svc, account, upstream
}

func newGrokCompactV2TestContext(body []byte, nativeV2 bool) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	c.Set("api_key", &APIKey{ID: 9, Group: &Group{Platform: PlatformGrok}})
	if nativeV2 {
		MarkOpenAINativeCompactionV2(c)
	}
	return c, rec
}

func TestBuildGrokCompactRequestBodyStripsCompactionTrigger(t *testing.T) {
	t.Run("array input with tools and stream_options", func(t *testing.T) {
		body := []byte(`{
			"model":"grok-4.7",
			"stream":true,
			"stream_options":{"include_usage":true},
			"tool_choice":"auto",
			"tools":[{"type":"function","name":"read_file","parameters":{"type":"object"}}],
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]},
				{"type":"compaction_trigger"}
			]
		}`)

		patched, err := buildGrokCompactRequestBody(body)
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(patched, "stream").Bool())
		require.False(t, gjson.GetBytes(patched, "store").Bool())
		require.False(t, gjson.GetBytes(patched, "stream_options").Exists())
		require.Equal(t, "none", gjson.GetBytes(patched, "tool_choice").String())
		require.Equal(t, "reasoning.encrypted_content", gjson.GetBytes(patched, "include.0").String())

		items := gjson.GetBytes(patched, "input").Array()
		require.Len(t, items, 2)
		require.Equal(t, "hello", items[0].Get("content.0.text").String())
		require.Contains(t, items[1].Get("content.0.text").String(), "Respond with ONLY the <summary>...</summary> block")
		require.NotContains(t, string(patched), `"compaction_trigger"`)
	})

	t.Run("single trigger object without tools", func(t *testing.T) {
		body := []byte(`{"model":"grok-4.7","stream":true,"tool_choice":"auto","input":{"type":"compaction_trigger"}}`)

		patched, err := buildGrokCompactRequestBody(body)
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(patched, "tool_choice").Exists())
		require.Len(t, gjson.GetBytes(patched, "input").Array(), 1)
		require.NotContains(t, string(patched), `"compaction_trigger"`)
	})
}

func TestForwardGrokResponsesRemoteCompactionV2(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstreamJSON := `{
		"id":"resp_grok_v2",
		"object":"response",
		"status":"completed",
		"model":"grok-4.7",
		"output":[
			{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc-grok-blob"},
			{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"<summary>carry forward</summary>"}]}
		],
		"usage":{"input_tokens":20,"output_tokens":10,"total_tokens":30}
	}`
	svc, account, upstream := newGrokCompactV2TestEnv(&http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(upstreamJSON)),
	})

	body := []byte(`{
		"model":"grok-alias",
		"stream":true,
		"prompt_cache_key":"pck-1",
		"input":[
			{"id":"cmp_prev","type":"compaction","status":"completed","encrypted_content":"enc-prev","summary":[{"type":"summary_text","text":"earlier summary"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"next step"}]},
			{"type":"compaction_trigger"}
		]
	}`)
	c, rec := newGrokCompactV2TestContext(body, true)

	res, err := svc.forwardGrokResponses(context.Background(), c, account, body, "grok-alias", true, time.Now())
	require.NoError(t, err)
	require.NotNil(t, res)
	require.True(t, res.Stream)
	require.Equal(t, 20, res.Usage.InputTokens)
	require.Equal(t, 10, res.Usage.OutputTokens)
	require.False(t, openAICompactClientWantsStream(c))

	require.False(t, gjson.GetBytes(upstream.lastBody, "stream").Bool())
	require.False(t, gjson.GetBytes(upstream.lastBody, "prompt_cache_key").Exists())
	require.Empty(t, upstream.lastReq.Header.Get(grokConversationIDHeader))
	require.NotContains(t, string(upstream.lastBody), `"compaction_trigger"`)
	require.Equal(t, "reasoning", gjson.GetBytes(upstream.lastBody, "input.0.type").String())
	require.Equal(t, "enc-prev", gjson.GetBytes(upstream.lastBody, "input.0.encrypted_content").String())
	require.Contains(t, gjson.GetBytes(upstream.lastBody, "input.1.content.0.text").String(), "earlier summary")
	require.Contains(t, gjson.GetBytes(upstream.lastBody, "input.3.content.0.text").String(), "<summary>")

	require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
	var donePayload, completedPayload []byte
	forEachOpenAISSEFrame(rec.Body.String(), func(eventType string, data []byte) {
		switch eventType {
		case "response.output_item.done":
			donePayload = append([]byte(nil), data...)
		case "response.completed":
			completedPayload = append([]byte(nil), data...)
		}
	})
	require.NotEmpty(t, donePayload)
	require.NotEmpty(t, completedPayload)
	require.Equal(t, int64(0), gjson.GetBytes(donePayload, "sequence_number").Int())
	require.Equal(t, "compaction", gjson.GetBytes(donePayload, "item.type").String())
	require.Equal(t, "enc-grok-blob", gjson.GetBytes(donePayload, "item.encrypted_content").String())
	require.Equal(t, "<summary>carry forward</summary>", gjson.GetBytes(donePayload, "item.summary.0.text").String())

	require.Equal(t, int64(1), gjson.GetBytes(completedPayload, "sequence_number").Int())
	require.Equal(t, "grok-alias", gjson.GetBytes(completedPayload, "response.model").String())
	require.Len(t, gjson.GetBytes(completedPayload, "response.output").Array(), 1)
	require.Equal(t, "compaction", gjson.GetBytes(completedPayload, "response.output.0.type").String())

	// Follow-up turn must replay the returned compaction item back to Grok.
	nextTurn, err := json.Marshal(map[string]any{
		"model": "grok-4.7",
		"input": []any{
			json.RawMessage(gjson.GetBytes(donePayload, "item").Raw),
			map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "continue"}}},
		},
	})
	require.NoError(t, err)
	replayed, err := patchGrokResponsesBody(nextTurn, "grok-4.7")
	require.NoError(t, err)
	require.Equal(t, "reasoning", gjson.GetBytes(replayed, "input.0.type").String())
	require.Equal(t, "enc-grok-blob", gjson.GetBytes(replayed, "input.0.encrypted_content").String())
	require.Contains(t, gjson.GetBytes(replayed, "input.1.content.0.text").String(), "<summary>carry forward</summary>")
}

func TestForwardGrokResponsesRemoteCompactionV2UpstreamSSEAndJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("upstream SSE converted and bridged to client SSE", func(t *testing.T) {
		upstreamSSE := "event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_sse_1","object":"response","status":"completed","model":"grok-4.7","output":[{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc-sse-blob"},{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"<summary>from sse</summary>"}]}],"usage":{"input_tokens":12,"output_tokens":5,"total_tokens":17}}}` + "\n\n"
		svc, account, _ := newGrokCompactV2TestEnv(&http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(upstreamSSE)),
		})
		body := []byte(`{"model":"grok-4.7","stream":true,"input":[{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"}]}`)
		c, rec := newGrokCompactV2TestContext(body, true)

		res, err := svc.forwardGrokResponses(context.Background(), c, account, body, "grok-4.7", true, time.Now())
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
		require.Contains(t, rec.Body.String(), "event: response.output_item.done")
		require.Contains(t, rec.Body.String(), `"encrypted_content":"enc-sse-blob"`)
		require.Contains(t, rec.Body.String(), "event: response.completed")
	})

	t.Run("non-streaming request returns JSON compaction response", func(t *testing.T) {
		upstreamJSON := `{"id":"resp_json_1","object":"response","status":"completed","model":"grok-4.7","output":[{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc-json"},{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"<summary>json</summary>"}]}],"usage":{"input_tokens":8,"output_tokens":4,"total_tokens":12}}`
		svc, account, upstream := newGrokCompactV2TestEnv(&http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(upstreamJSON)),
		})
		body := []byte(`{"model":"grok-4.7","stream":false,"input":[{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"}]}`)
		c, rec := newGrokCompactV2TestContext(body, false)

		res, err := svc.forwardGrokResponses(context.Background(), c, account, body, "grok-4.7", false, time.Now())
		require.NoError(t, err)
		require.False(t, res.Stream)
		require.NotContains(t, string(upstream.lastBody), `"compaction_trigger"`)
		require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
		require.Equal(t, "compaction", gjson.GetBytes(rec.Body.Bytes(), "output.0.type").String())
		require.Equal(t, "enc-json", gjson.GetBytes(rec.Body.Bytes(), "output.0.encrypted_content").String())
	})
}

func TestForwardGrokResponsesRemoteCompactionV2SkipsFreeToolCacheRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstreamJSON := `{"id":"resp_free_1","object":"response","status":"completed","model":"grok-4.7","output":[{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc-free"},{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"<summary>free</summary>"}]}],"usage":{"input_tokens":8,"output_tokens":4,"total_tokens":12}}`
	svc, account, upstream := newGrokCompactV2TestEnv(&http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(upstreamJSON)),
	})
	account.Credentials["subscription_tier"] = "free"

	body := []byte(`{
		"model":"grok-4.7","stream":true,"prompt_cache_key":"pck-free",
		"tools":[{"type":"function","name":"read_file","parameters":{"type":"object"}}],
		"input":[{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"}]
	}`)
	c, _ := newGrokCompactV2TestContext(body, true)
	c.Request.Header.Set(grokClientToolCacheOptInHeader, "1")

	_, err := svc.forwardGrokResponses(context.Background(), c, account, body, "grok-4.7", true, time.Now())
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(upstream.lastBody, "prompt_cache_key").Exists())
	require.Empty(t, upstream.lastReq.Header.Get(grokConversationIDHeader))
	require.Equal(t, "none", gjson.GetBytes(upstream.lastBody, "tool_choice").String())
	require.NotContains(t, string(upstream.lastBody), `"web_search"`)
	require.NotContains(t, string(upstream.lastBody), `"x_search"`)
}

func TestForwardGrokResponsesRemoteCompactionV2Errors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	compactBody := []byte(`{"model":"grok-4.7","stream":true,"input":[{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"}]}`)

	for _, tc := range []struct {
		name        string
		contentType string
		respBody    string
		wantErr     string
	}{
		{
			name:        "missing encrypted_content",
			contentType: "application/json",
			respBody:    `{"id":"resp_bad","object":"response","status":"completed","model":"grok-4.7","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"only text"}]}],"usage":{"input_tokens":8,"output_tokens":4,"total_tokens":12}}`,
			wantErr:     "reasoning.encrypted_content",
		},
		{
			name:        "incomplete JSON response",
			contentType: "application/json",
			respBody:    `{"id":"resp_inc","object":"response","status":"incomplete","model":"grok-4.7","output":[{"id":"rs_1","type":"reasoning","encrypted_content":"enc-inc"}],"usage":{"input_tokens":8,"output_tokens":4,"total_tokens":12}}`,
			wantErr:     `status is "incomplete"`,
		},
		{
			name:        "incomplete SSE response",
			contentType: "text/event-stream",
			respBody:    "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_inc_sse\",\"status\":\"incomplete\",\"output\":[{\"id\":\"rs_1\",\"type\":\"reasoning\",\"encrypted_content\":\"enc-inc\"}]}}\n\n",
			wantErr:     "response.incomplete",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, account, _ := newGrokCompactV2TestEnv(&http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{tc.contentType}},
				Body:       io.NopCloser(strings.NewReader(tc.respBody)),
			})
			c, rec := newGrokCompactV2TestContext(compactBody, true)

			_, err := svc.forwardGrokResponses(context.Background(), c, account, compactBody, "grok-4.7", true, time.Now())
			require.ErrorContains(t, err, tc.wantErr)
			require.Empty(t, rec.Body.String())
		})
	}

	t.Run("upstream SSE response.failed does not leak compact fallback signal", func(t *testing.T) {
		failedSSE := "event: response.failed\n" +
			`data: {"type":"response.failed","response":{"status":"failed","error":{"code":"context_length_exceeded","message":"prompt too long"}}}` + "\n\n"
		svc, account, _ := newGrokCompactV2TestEnv(&http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(failedSSE)),
		})
		c, rec := newGrokCompactV2TestContext(compactBody, true)

		_, err := svc.forwardGrokResponses(context.Background(), c, account, compactBody, "grok-4.7", true, time.Now())
		require.Error(t, err)
		_, leaked := asOpenAICompactFallbackSignal(err)
		require.False(t, leaked)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Equal(t, "context_length_exceeded", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
	})

	t.Run("upstream 429 fails over cleanly without mutating context", func(t *testing.T) {
		svc, account, _ := newGrokCompactV2TestEnv(&http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited"}}`)),
		})
		c, rec := newGrokCompactV2TestContext(compactBody, true)

		_, err := svc.forwardGrokResponses(context.Background(), c, account, compactBody, "grok-4.7", true, time.Now())
		var failoverErr *UpstreamFailoverError
		require.True(t, errors.As(err, &failoverErr))
		require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
		require.False(t, openAICompactClientWantsStream(c))
		require.Empty(t, rec.Body.String())
	})

	t.Run("keepalive beat during unary wait degrades upstream 400 to response.failed", func(t *testing.T) {
		c, rec := newGrokCompactV2TestContext(compactBody, true)
		account := healthyGrokOAuthGatewayTestAccount(77, "grok-tok")
		repo := &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}
		svc := &OpenAIGatewayService{
			cfg:               &config.Config{Gateway: config.GatewayConfig{StreamKeepaliveInterval: 60}},
			grokTokenProvider: NewGrokTokenProvider(repo, nil),
			httpUpstream: &grokCompactHookUpstream{
				httpUpstreamRecorder: &httpUpstreamRecorder{
					resp: &http.Response{
						StatusCode: http.StatusBadRequest,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"prompt too long"}}`)),
					},
				},
				beforeResp: func() {
					require.True(t, keepaliveInstance(t, c).beat())
				},
			},
		}

		_, err := svc.forwardGrokResponses(context.Background(), c, account, compactBody, "grok-4.7", true, time.Now())
		require.Error(t, err)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
		require.Contains(t, rec.Body.String(), ": keepalive\n\n")
		require.Contains(t, rec.Body.String(), "event: response.failed")
		require.Contains(t, rec.Body.String(), `"code":"context_length_exceeded"`)
	})
}
