package service

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIStreamingPassthroughFlushesFirstFunctionArgumentFragment(t *testing.T) {
	firstFlush := "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"resp_fc"}}` + "\n\n" +
		"event: response.output_item.added\n" +
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","name":"exec","call_id":"c1","arguments":""}}` + "\n\n" +
		"event: response.function_call_arguments.delta\n" +
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"cmd\":"}` + "\n\n"
	rest := "event: response.function_call_arguments.delta\n" +
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"\"ls\"}"}` + "\n\n" +
		"event: response.function_call_arguments.done\n" +
		`data: {"type":"response.function_call_arguments.done","output_index":0,"arguments":"{\"cmd\":\"ls\"}"}` + "\n\n"
	itemDone := "event: response.output_item.done\n" +
		`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","name":"exec","call_id":"c1","arguments":"{\"cmd\":\"ls\"}"}}` + "\n\n"
	terminal := "event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_fc","usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}` + "\n\n"
	upstream := firstFlush + rest + itemDone + terminal

	result, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.NoError(t, err)
	require.NotNil(t, result)
	// 字节原样、顺序不变地到达下游
	require.Equal(t, upstream, recorder.Body.String())
	// The first flush contains the preamble through the first argument delta.
	require.NotEmpty(t, writer.flushBodyLengths)
	require.Equal(t, len(firstFlush), writer.flushBodyLengths[0])
	require.Equal(t, 3, result.usage.InputTokens)
}

func TestOpenAIStreamingPassthroughKeepsFailureOnStreamAfterFirstFunctionArgs(t *testing.T) {
	upstream := "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"resp_fc"}}` + "\n\n" +
		"event: response.output_item.added\n" +
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","name":"exec","call_id":"c1","arguments":""}}` + "\n\n" +
		"event: response.function_call_arguments.delta\n" +
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"cmd\":"}` + "\n\n" +
		"event: response.failed\n" +
		`data: {"type":"response.failed","response":{"id":"resp_fc","status":"failed","error":{"code":"server_error","message":"Our servers are currently overloaded. Please try again later."}}}` + "\n\n"

	_, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr))
	require.Contains(t, recorder.Body.String(), "response.function_call_arguments.delta")
	require.NotEmpty(t, writer.flushBodyLengths)
}

func TestOpenAIStreamingPassthroughVisibleTextStillFlushesImmediately(t *testing.T) {
	first := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","delta":"hi"}` + "\n\n"
	upstream := first + "event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_txt","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}` + "\n\n"

	_, recorder, writer, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.NoError(t, err)
	require.Equal(t, upstream, recorder.Body.String())
	require.Equal(t, len(first), writer.flushBodyLengths[0])
}

func TestOpenAIStreamingPassthroughPendingCapFailsOpen(t *testing.T) {
	big := strings.Repeat("x", openAIPassthroughPendingMaxBytes)
	upstream := "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"r"},"padding":"` + big + `"}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_big","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}` + "\n\n"

	_, recorder, _, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1)

	require.NoError(t, err)
	// 超上限后放弃保护，内容仍完整送达
	require.Equal(t, upstream, recorder.Body.String())
	require.False(t, errors.As(err, new(*UpstreamFailoverError)))
}

// 裸 error 帧（上游只发 {"type":"error",...} 后关流，不补 response.failed）此前
// 从不经过透传规则判定：读取分支先置位 sawBareError，规则检查被 `!sawBareError`
// 短路。命中 skip_monitoring 的规则因此抑制不了这类失败的落库。线上回放样本：
// {"type":"error","code":"context_too_large","message":"Your input exceeds the
// context window of this model. ..."}。超窗口现在会换号，这里改用同样不换号的
// invalid_request_error 帧。
func TestOpenAIStreamingPassthroughBareErrorConsultsPassthroughRule(t *testing.T) {
	upstream := "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"resp_ctx"}}` + "\n\n" +
		"event: error\n" +
		`data: {"type":"error","error":{"type":"invalid_request_error","code":"invalid_value","message":"Invalid value for 'tools[0].name'."},"sequence_number":0}` + "\n\n"

	var requestContext *gin.Context
	ruleSvc := &ErrorPassthroughService{}
	ruleSvc.setLocalCache([]*model.ErrorPassthroughRule{{
		ID:              1,
		Name:            "skip invalid-request monitoring",
		Enabled:         true,
		Priority:        1,
		ErrorCodes:      []int{http.StatusBadRequest},
		MatchMode:       model.MatchModeAny,
		Platforms:       []string{PlatformOpenAI},
		PassthroughCode: true,
		PassthroughBody: true,
		SkipMonitoring:  true,
	}})
	_, recorder, _, err := runPassthroughFlushTest(t, io.NopCloser(strings.NewReader(upstream)), -1, func(c *gin.Context) {
		requestContext = c
		BindErrorPassthroughService(c, ruleSvc)
	})

	// invalid_request_error 是确定性请求错误，不换号。
	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "确定性请求错误不得触发换号")
	// 客户端仍收到合成的终态，行为不变。
	require.Contains(t, recorder.Body.String(), "response.failed")
	value, exists := requestContext.Get(OpsSkipPassthroughKey)
	require.True(t, exists, "裸 error 终态化必须咨询 skip_monitoring 规则")
	require.Equal(t, true, value)
}
