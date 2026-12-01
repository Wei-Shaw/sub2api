//go:build unit

package service

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 上游 Gemini 原生流里并行工具调用是一帧一个完整的 functionCall（args 是对象）。
// 同名的连续调用以前被当成「同一个调用的分片」续写进同一个块，下游 Chat Completions
// 拿到同一个 tool_calls[index] 下拼起来的多份参数（{...}{...}），不是合法 JSON。
func geminiParallelToolCallFrames(calls [][2]string) string {
	var b strings.Builder
	for _, c := range calls {
		frame := map[string]any{"candidates": []any{map[string]any{
			"content": map[string]any{"role": "model", "parts": []any{
				map[string]any{"functionCall": map[string]any{"name": c[0], "args": json.RawMessage(c[1])}},
			}},
		}}}
		raw, _ := json.Marshal(frame)
		b.WriteString("data: " + string(raw) + "\n\n")
	}
	last, _ := json.Marshal(map[string]any{
		"candidates":    []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{}}, "finishReason": "STOP"}},
		"usageMetadata": map[string]any{"promptTokenCount": 10, "candidatesTokenCount": 5},
	})
	b.WriteString("data: " + string(last) + "\n\n")
	return b.String()
}

var parallelCalls = [][2]string{
	{"read_file", `{"path":"a.lua"}`},
	{"read_file", `{"path":"b.lua"}`},
	{"read_file", `{"path":"c.lua"}`},
	{"grep", `{"q":"x"}`},
	{"grep", `{"q":"y"}`},
	{"list_dir", `{"path":"."}`},
}

func newGeminiStreamTestContext(path string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, path, nil)
	return c, w
}

func geminiSSEResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestGeminiChatCompletionsStream_ParallelSameNameToolCallsGetOwnIndex(t *testing.T) {
	c, w := newGeminiStreamTestContext("/v1/chat/completions")
	svc := &GeminiMessagesCompatService{}
	_, err := svc.handleChatCompletionsStreamingResponseFromGemini(c, geminiSSEResponse(geminiParallelToolCallFrames(parallelCalls)), time.Now(), "gemini-4-hydrogen", false, false)
	require.NoError(t, err)

	type acc struct {
		id, name, args string
	}
	byIndex := map[int]*acc{}
	sc := bufio.NewScanner(strings.NewReader(w.Body.String()))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") || strings.TrimPrefix(line, "data: ") == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &chunk))
		for _, ch := range chunk.Choices {
			for _, tc := range ch.Delta.ToolCalls {
				a := byIndex[tc.Index]
				if a == nil {
					a = &acc{}
					byIndex[tc.Index] = a
				}
				if tc.ID != "" {
					a.id = tc.ID
				}
				a.name += tc.Function.Name
				a.args += tc.Function.Arguments
			}
		}
	}

	require.Len(t, byIndex, len(parallelCalls), "每个 functionCall 占一个独立的 index")
	ids := map[string]bool{}
	for i, want := range parallelCalls {
		got := byIndex[i]
		require.NotNil(t, got, "index %d", i)
		require.Equal(t, want[0], got.name, "index %d", i)
		require.JSONEq(t, want[1], got.args, "index %d 的参数要是单独一份合法 JSON", i)
		require.False(t, ids[got.id], "tool call id 不能重复")
		ids[got.id] = true
	}
}

func TestGeminiMessagesStream_ParallelSameNameToolCallsGetOwnBlock(t *testing.T) {
	c, w := newGeminiStreamTestContext("/v1/messages")
	svc := &GeminiMessagesCompatService{}
	_, err := svc.handleStreamingResponse(c, geminiSSEResponse(geminiParallelToolCallFrames(parallelCalls)), time.Now(), "gemini-4-hydrogen")
	require.NoError(t, err)

	type block struct {
		name, input string
	}
	blocks := map[int]*block{}
	order := []int{}
	sc := bufio.NewScanner(strings.NewReader(w.Body.String()))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var evt struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &evt))
		switch evt.Type {
		case "content_block_start":
			if evt.ContentBlock.Type == "tool_use" {
				blocks[evt.Index] = &block{name: evt.ContentBlock.Name}
				order = append(order, evt.Index)
			}
		case "content_block_delta":
			if b := blocks[evt.Index]; b != nil && evt.Delta.Type == "input_json_delta" {
				b.input += evt.Delta.PartialJSON
			}
		}
	}
	require.Len(t, order, len(parallelCalls), "每个 functionCall 开一个独立的 tool_use 块")
	for i, want := range parallelCalls {
		b := blocks[order[i]]
		require.Equal(t, want[0], b.name)
		require.JSONEq(t, want[1], b.input)
	}
}

func TestGeminiFunctionCallContinuesOpenTool(t *testing.T) {
	obj := map[string]any{"name": "read_file", "args": map[string]any{"path": "b"}}
	require.False(t, geminiFunctionCallContinuesOpenTool(obj, "read_file", "", false, `{"path":"a"}`), "同名完整调用 → 新块")
	require.False(t, geminiFunctionCallContinuesOpenTool(obj, "read_file", "", true, `{"path":`), "对象参数不是分片")

	frag := map[string]any{"name": "read_file", "args": `"b"}`}
	require.True(t, geminiFunctionCallContinuesOpenTool(frag, "read_file", "", true, `{"path":`), "字符串分片续写")
	require.False(t, geminiFunctionCallContinuesOpenTool(map[string]any{"name": "read_file", "args": `{"path":"b"}`}, "read_file", "", true, `{"path":"a"}`), "已收完整 JSON 又来一份完整字符串参数 → 新块")
	require.True(t, geminiFunctionCallContinuesOpenTool(map[string]any{"name": "read_file", "args": `{"path":"a"}`}, "read_file", "", true, `{"path":"a"}`), "累积重发同一份 → 同一个调用")
	require.False(t, geminiFunctionCallContinuesOpenTool(frag, "grep", "", true, `{"path":`), "换名字 → 新块")

	withID := map[string]any{"name": "read_file", "id": "c1", "args": map[string]any{"path": "b"}}
	require.True(t, geminiFunctionCallContinuesOpenTool(withID, "read_file", "c1", false, `{"path":"a"}`), "同 id 续写")
	require.False(t, geminiFunctionCallContinuesOpenTool(map[string]any{"name": "read_file", "id": "c2", "args": `x`}, "read_file", "c1", true, ""), "不同 id → 新块")
}

func TestGeminiStreams_SameNameStringArgsCompleteCallsSplit(t *testing.T) {
	frames := ""
	for _, a := range []string{`{"path":"a"}`, `{"path":"b"}`} {
		raw, _ := json.Marshal(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{
			map[string]any{"functionCall": map[string]any{"name": "read_file", "args": a}},
		}}}}})
		frames += "data: " + string(raw) + "\n\n"
	}
	c, w := newGeminiStreamTestContext("/v1/chat/completions")
	_, err := (&GeminiMessagesCompatService{}).handleChatCompletionsStreamingResponseFromGemini(c, geminiSSEResponse(frames), time.Now(), "m", false, false)
	require.NoError(t, err)
	require.Contains(t, w.Body.String(), `"index":1`, "两份完整的字符串参数是两个调用")
	require.NotContains(t, w.Body.String(), `}{`)

	c2, w2 := newGeminiStreamTestContext("/v1/messages")
	_, err = (&GeminiMessagesCompatService{}).handleStreamingResponse(c2, geminiSSEResponse(frames), time.Now(), "m")
	require.NoError(t, err)
	require.Equal(t, 2, strings.Count(w2.Body.String(), `"type":"tool_use"`))
}

func TestGeminiChatCompletionsStream_StringArgFragmentsStillMerge(t *testing.T) {
	frames := ""
	for _, frag := range []string{`{"path":`, `"a.lua"}`} {
		raw, _ := json.Marshal(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{
			map[string]any{"functionCall": map[string]any{"name": "read_file", "args": frag}},
		}}}}})
		frames += "data: " + string(raw) + "\n\n"
	}
	c, w := newGeminiStreamTestContext("/v1/chat/completions")
	svc := &GeminiMessagesCompatService{}
	_, err := svc.handleChatCompletionsStreamingResponseFromGemini(c, geminiSSEResponse(frames), time.Now(), "m", false, false)
	require.NoError(t, err)
	out := w.Body.String()
	require.NotContains(t, out, `"index":1`, "字符串分片属于同一个调用")
	require.Contains(t, out, `\"path\":`)
}
