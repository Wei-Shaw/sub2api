package service

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNativeSearchConnectionResetRetainsBillableResult(t *testing.T) {
	for _, completed := range []bool{false, true} {
		name := "metadata_only_retries"
		if completed {
			name = "completed_search_does_not_replay"
		}
		t.Run(name, func(t *testing.T) {
			stream := "data: " + `{"type":"response.created","response":{"id":"resp_search_reset"}}` + "\n\n"
			if completed {
				stream += "data: " + `{"type":"response.web_search_call.completed","item_id":"ws_reset","output_index":0}` + "\n\n"
			}
			upstream := &openAIResetRetryUpstream{responses: []*http.Response{
				openAIResetRetryStreamResponse("rid-search-reset", &openAIStreamReadThenErrorCloser{
					reader: strings.NewReader(stream),
					err:    syscall.ECONNRESET,
				}),
				openAIResetRetryStreamResponse("rid-retry-ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
			}}
			ctx, recorder, body, svc := newOpenAIResetRetryForward(t, upstream, nil)

			result, err := svc.Forward(ctx.Request.Context(), ctx, newOpenAIResetRetryAccount(), body)

			require.NotNil(t, result)
			if completed {
				require.Error(t, err)
				require.Len(t, upstream.requests, 1)
				require.Equal(t, 1, result.NativeWebSearchCalls)
				require.Equal(t, OpenAIUsage{}, result.Usage)
				require.NotContains(t, recorder.Body.String(), "recovered")
			} else {
				require.NoError(t, err)
				require.Len(t, upstream.requests, 2)
				require.Zero(t, result.NativeWebSearchCalls)
				require.Equal(t, 5, result.Usage.InputTokens)
				require.Contains(t, recorder.Body.String(), "recovered")
			}
		})
	}
}

func TestNativeSearchFailedAfterOutputPreservesDiagnostics(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		name := "native"
		if passthrough {
			name = "passthrough"
		}
		t.Run(name, func(t *testing.T) {
			events := []string{
				`{"type":"response.created","response":{"id":"resp_search_failed"}}`,
				`{"type":"response.web_search_call.completed","item_id":"ws_failed","output_index":0}`,
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"ws_failed","status":"completed"}}`,
				`{"type":"response.output_text.delta","delta":"partial"}`,
				`{"type":"error","error":{"code":"server_error","message":"An error occurred while processing your request"}}`,
				`{"type":"response.failed","response":{"id":"resp_search_failed","status":"failed","output":[{"type":"web_search_call","id":"ws_failed","status":"completed"}],"error":{"code":"server_error","message":"An error occurred while processing your request"}}}`,
			}
			stream := "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
			upstream := &openAIResetRetryUpstream{responses: []*http.Response{
				openAIResetRetryStreamResponse("rid-search-failed", io.NopCloser(strings.NewReader(stream))),
			}}
			ctx, recorder, body, svc := newOpenAIResetRetryForward(t, upstream, nil)
			account := newOpenAIResetRetryAccount()
			account.Extra = map[string]any{"openai_passthrough": passthrough}

			result, err := svc.Forward(ctx.Request.Context(), ctx, account, body)

			require.Error(t, err)
			var failoverErr *UpstreamFailoverError
			require.False(t, errors.As(err, &failoverErr))
			require.Len(t, upstream.requests, 1)
			require.NotNil(t, result)
			require.Equal(t, 1, result.NativeWebSearchCalls)
			require.Equal(t, OpenAIUsage{}, result.Usage)
			require.Contains(t, recorder.Body.String(), "response.failed")
			rawEvents, exists := ctx.Get(OpsUpstreamErrorsKey)
			require.True(t, exists)
			diagnostics, ok := rawEvents.([]*OpsUpstreamErrorEvent)
			require.True(t, ok)
			require.Len(t, diagnostics, 1)
			require.Equal(t, "stream_failed_after_output", diagnostics[0].Kind)
			require.Equal(t, "rid-search-failed", diagnostics[0].UpstreamRequestID)
			require.Contains(t, diagnostics[0].Message, "An error occurred while processing your request")
		})
	}
}
