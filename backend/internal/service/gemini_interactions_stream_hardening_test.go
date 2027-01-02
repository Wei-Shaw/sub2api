//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type interactionsErrAfterDataReader struct {
	data []byte
	pos  int
	err  error
}

func (r *interactionsErrAfterDataReader) Read(p []byte) (int, error) {
	if r.pos < len(r.data) {
		n := copy(p, r.data[r.pos:])
		r.pos += n
		return n, nil
	}
	return 0, r.err
}

type interactionsFailAfterFirstWriteWriter struct {
	gin.ResponseWriter
	writes int
}

func (w *interactionsFailAfterFirstWriteWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes > 1 {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseWriter.Write(p)
}

func (w *interactionsFailAfterFirstWriteWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func (w *interactionsFailAfterFirstWriteWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func TestGeminiInteractions_StreamHardening(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	newAccount := func(id int64) *Account {
		return &Account{
			ID:          id,
			Platform:    PlatformGemini,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k", "base_url": "https://generativelanguage.googleapis.com"},
		}
	}
	newService := func(body io.ReadCloser) *GeminiMessagesCompatService {
		return &GeminiMessagesCompatService{
			cfg: &config.Config{},
			httpUpstream: &interactionsHTTPStub{
				resp: &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
					Body:       body,
				},
			},
		}
	}
	newCtx := func() *gin.Context {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/interactions", strings.NewReader(`{}`))
		return c
	}

	t.Run("rejects invalid JSON request body with 400", func(t *testing.T) {
		svc := newService(io.NopCloser(strings.NewReader("")))
		c := newCtx()
		_, _, err := svc.ForwardInteractions(context.Background(), c, newAccount(1), "gemini-2.5-flash", false, []byte(`{invalid`))
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, c.Writer.Status())
	})

	t.Run("partial streaming usage accumulates across frames", func(t *testing.T) {
		sse := strings.Join([]string{
			"event: interaction.created",
			`data: {"event_type":"interaction.created","interaction":{"id":"v1_partial","status":"in_progress"},"usage":{"total_input_tokens":120,"total_cached_tokens":20}}`,
			"",
			"event: step.delta",
			`data: {"event_type":"step.delta","usage":{"total_output_tokens":500}}`,
			"",
			"event: interaction.completed",
			`data: {"event_type":"interaction.completed","interaction":{"id":"v1_partial","status":"completed"},"usage":{"total_cached_tokens":0}}`,
			"",
			"",
		}, "\n")
		res, id, err := newService(io.NopCloser(strings.NewReader(sse))).ForwardInteractions(
			context.Background(), newCtx(), newAccount(2), "gemini-2.5-flash", true, []byte(`{"model":"gemini-2.5-flash","stream":true,"input":"hi"}`),
		)
		require.NoError(t, err)
		require.Equal(t, "v1_partial", id)
		require.Equal(t, 120, res.Usage.InputTokens)
		require.Equal(t, 0, res.Usage.CacheReadInputTokens)
		require.Equal(t, 500, res.Usage.OutputTokens)
	})

	t.Run("requires_action completes without stream_incomplete error", func(t *testing.T) {
		sse := "event: interaction.updated\n" +
			`data: {"event_type":"interaction.updated","interaction":{"id":"v1_req_act","model":"gemini-2.5-flash","status":"requires_action"}}` + "\n\n"
		c := newCtx()
		_, id, err := newService(io.NopCloser(strings.NewReader(sse))).ForwardInteractions(
			context.Background(), c, newAccount(3), "gemini-2.5-flash", true, []byte(`{"model":"gemini-2.5-flash","stream":true,"input":"hi"}`),
		)
		require.NoError(t, err)
		require.Equal(t, "v1_req_act", id)
		_, hasErr := GetOpsStreamError(c)
		require.False(t, hasErr)
	})

	t.Run("multiline invalid completed event does not finish stream or bill images", func(t *testing.T) {
		sse := strings.Join([]string{
			"event: step.delta",
			`data: {"event_type":"step.delta","index":0,"content_index":0,"delta":{"type":"image","mime_type":"image/png","data":"` + png + `"}}`,
			"",
			"event: interaction.completed",
			`data: {"event_type":"interaction.completed"}`,
			`data: {"interaction":`,
			"",
			"",
		}, "\n")
		c := newCtx()
		res, id, err := newService(io.NopCloser(strings.NewReader(sse))).ForwardInteractions(
			context.Background(), c, newAccount(4), "gemini-nano-banana-3", true, []byte(`{"model":"gemini-nano-banana-3","stream":true,"input":"draw"}`),
		)
		require.NoError(t, err)
		require.Empty(t, id)
		require.Zero(t, res.ImageCount)
		opsErr, ok := GetOpsStreamError(c)
		require.True(t, ok)
		require.Equal(t, "stream_incomplete", opsErr.Code)
	})

	t.Run("downstream write failure retains usage and does not bill drained images", func(t *testing.T) {
		sse := strings.Join([]string{
			"event: interaction.created",
			`data: {"event_type":"interaction.created","interaction":{"id":"v1_wfail","status":"in_progress"}}`,
			"",
			"event: step.delta",
			`data: {"event_type":"step.delta","index":0,"content_index":0,"delta":{"type":"image","mime_type":"image/png","data":"` + png + `"}}`,
			"",
			"event: interaction.completed",
			`data: {"event_type":"interaction.completed","interaction":{"id":"v1_wfail","status":"completed"},"usage":{"total_input_tokens":33,"total_output_tokens":77}}`,
			"",
			"",
		}, "\n")
		c := newCtx()
		c.Writer = &interactionsFailAfterFirstWriteWriter{ResponseWriter: c.Writer}
		res, _, err := newService(io.NopCloser(strings.NewReader(sse))).ForwardInteractions(
			context.Background(), c, newAccount(5), "gemini-nano-banana-3", true, []byte(`{"model":"gemini-nano-banana-3","stream":true,"input":"draw"}`),
		)
		require.NoError(t, err)
		require.True(t, res.ClientDisconnect)
		require.Equal(t, 33, res.Usage.InputTokens)
		require.Equal(t, 77, res.Usage.OutputTokens)
		require.Zero(t, res.ImageCount)
	})

	t.Run("unterminated final completed event retains usage without completing", func(t *testing.T) {
		sse := strings.Join([]string{
			"event: interaction.completed",
			`data: {"event_type":"interaction.completed","interaction":{"id":"v1_unterm","status":"completed","steps":[{"type":"model_output","outputs":[{"type":"image","mime_type":"image/png","data":"` + png + `"}]}]},"usage":{"total_input_tokens":33,"total_output_tokens":77}}`,
			"",
		}, "\n")
		c := newCtx()
		res, id, err := newService(io.NopCloser(strings.NewReader(sse))).ForwardInteractions(
			context.Background(), c, newAccount(6), "gemini-nano-banana-3", true, []byte(`{"model":"gemini-nano-banana-3","stream":true,"input":"draw"}`),
		)
		require.NoError(t, err)
		require.Empty(t, id)
		require.Equal(t, 33, res.Usage.InputTokens)
		require.Equal(t, 77, res.Usage.OutputTokens)
		require.Zero(t, res.ImageCount)
		opsErr, ok := GetOpsStreamError(c)
		require.True(t, ok)
		require.Equal(t, "stream_incomplete", opsErr.Code)
	})

	t.Run("completed event followed by unterminated DONE recovers on transport error", func(t *testing.T) {
		sse := strings.Join([]string{
			"event: interaction.completed",
			`data: {"event_type":"interaction.completed","interaction":{"id":"v1_done","status":"completed","steps":[{"type":"model_output","outputs":[{"type":"image","mime_type":"image/png","data":"` + png + `"}]}]},"usage":{"total_input_tokens":33,"total_output_tokens":77}}`,
			"",
			"data: [DONE]",
			"",
		}, "\n")
		res, id, err := newService(io.NopCloser(&interactionsErrAfterDataReader{data: []byte(sse), err: io.ErrUnexpectedEOF})).ForwardInteractions(
			context.Background(), newCtx(), newAccount(7), "gemini-nano-banana-3", true, []byte(`{"model":"gemini-nano-banana-3","stream":true,"input":"draw"}`),
		)
		require.NoError(t, err)
		require.Equal(t, "v1_done", id)
		require.Equal(t, 33, res.Usage.InputTokens)
		require.Equal(t, 77, res.Usage.OutputTokens)
		require.Equal(t, 1, res.ImageCount)
	})

	t.Run("transport error before completion preserves partial usage alongside error", func(t *testing.T) {
		sse := strings.Join([]string{
			"event: interaction.created",
			`data: {"event_type":"interaction.created","interaction":{"id":"v1_err","status":"in_progress"},"usage":{"total_input_tokens":33}}`,
			"",
			"",
		}, "\n")
		res, id, err := newService(io.NopCloser(&interactionsErrAfterDataReader{data: []byte(sse), err: io.ErrUnexpectedEOF})).ForwardInteractions(
			context.Background(), newCtx(), newAccount(8), "gemini-nano-banana-3", true, []byte(`{"model":"gemini-nano-banana-3","stream":true,"input":"draw"}`),
		)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.NotNil(t, res)
		require.Empty(t, id)
		require.Equal(t, 33, res.Usage.InputTokens)
		require.Zero(t, res.ImageCount)
	})
}
