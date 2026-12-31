package service

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// openAICompactClientStreamKey 标记 body-signal compact 请求（Codex remote
// compact v2，见 #3777）的原始 body 携带 stream:true。白名单归一化会删除
// stream 字段并让上游走 unary /responses/compact（JSON），但客户端仍按
// Responses SSE 协议消费响应：它必须收到 response.output_item.done（其中恰好
// 一个 type=compaction 的 item）和 response.completed，否则报
// "stream closed before response.completed" 并无限重连（#3875）。
const openAICompactClientStreamKey = "openai_compact_client_stream"

// MarkOpenAICompactClientStream 由 handler 在 body-signal 提升时调用，记录
// 客户端的原始 stream 意图，供响应写回阶段决定是否合成 SSE。
func MarkOpenAICompactClientStream(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(openAICompactClientStreamKey, true)
}

func OpenAICompactClientStreamKeyForTest() string {
	return openAICompactClientStreamKey
}

func openAICompactClientWantsStream(c *gin.Context) bool {
	if c == nil {
		return false
	}
	value, ok := c.Get(openAICompactClientStreamKey)
	if !ok {
		return false
	}
	wants, _ := value.(bool)
	return wants
}

// writeOpenAICompactSSEBridge 将 unary compact 的最终 JSON 响应按 Codex remote
// compact v2 的消费协议合成为最小 Responses SSE 流写回客户端。仅当请求被标记
// 为 body-signal 客户端流式、状态码为 2xx 且 body 是合法 JSON 对象时生效；
// 返回 false 表示未写出任何内容，调用方应按原路径写回。
//
// 若下游心跳已把响应头提交为 200（见 openAICompactSSEKeepalive），则本函数
// 必须接管一切写回：非 2xx 或不可合成的响应降级为 response.failed 终止事件，
// 不能再返回 false（否则调用方的 JSON 写回会与已提交的 SSE 流交错）。
func writeOpenAICompactSSEBridge(c *gin.Context, statusCode int, finalResponse []byte) bool {
	handled, _ := writeOpenAICompactSSEBridgeWithCheck(c, statusCode, finalResponse, false, false)
	return handled
}

// writeOpenAICompactSSEBridgeForAccount keeps the existing other-vendor bridge
// contract while making covered GPT compact responses use checked delivery.
func writeOpenAICompactSSEBridgeForAccount(c *gin.Context, account *Account, statusCode int, finalResponse []byte) (bool, error) {
	return writeOpenAICompactSSEBridgeWithCheck(c, statusCode, finalResponse, false, account != nil && account.IsOpenAI())
}

func isOpenAISSEStreamCommitted(c *gin.Context) bool {
	if StopOpenAICompactSSEKeepaliveCommitted(c) {
		return true
	}
	return c != nil && c.Writer != nil && c.Writer.Written() &&
		strings.HasPrefix(strings.ToLower(c.Writer.Header().Get("Content-Type")), "text/event-stream")
}

func writeOpenAICompactSSEBridgeWithCheck(c *gin.Context, statusCode int, finalResponse []byte, forceStream, checked bool) (bool, error) {
	if c == nil || (!forceStream && !openAICompactClientWantsStream(c)) {
		return false, nil
	}
	// 先停心跳再写回，避免注释行与最终事件交错；停止后经互斥锁与心跳
	// goroutine 建立 happens-before，可安全接管 ResponseWriter。
	committed := isOpenAISSEStreamCommitted(c)
	if statusCode < 200 || statusCode >= 300 {
		if committed {
			return true, writeOpenAICompactSSEFailureWithCheck(c, statusCode, finalResponse, checked)
		}
		return false, nil
	}
	payload, ok := buildOpenAICompactSSEPayload(finalResponse)
	if !ok {
		if committed {
			return true, writeOpenAICompactSSEFailureWithCheck(c, http.StatusBadGateway, finalResponse, checked)
		}
		return false, nil
	}
	if !committed {
		header := c.Writer.Header()
		header.Set("Content-Type", "text/event-stream")
		header.Set("Cache-Control", "no-cache")
		header.Set("Connection", "keep-alive")
		header.Set("X-Accel-Buffering", "no")
		c.Writer.WriteHeader(statusCode)
	}
	if checked {
		_, err := deliverOpenAIBufferedResponse(c.Request.Context(), c, statusCode, "text/event-stream", payload)
		return true, err
	}
	_, _ = c.Writer.Write(payload)
	c.Writer.Flush()
	return true, nil
}

func writeOpenAICompactSSEFailureWithCheck(c *gin.Context, statusCode int, errorBody []byte, checked bool) error {
	message := ""
	if len(errorBody) > 0 {
		message = sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(errorBody)))
	}
	if message == "" {
		message = "Upstream compact request failed with HTTP " + strconv.Itoa(statusCode)
	}
	return writeOpenAICompactSSEFailureMessageWithCheck(c, statusCode, "upstream_error", message, checked)
}

// writeOpenAICompactSSEFailureMessage 写出 response.failed 终止事件。Codex 对
// 流式 Responses 请求把 response.failed 作为合法终止事件处理（普通 error 帧
// 不被识别，会退化为 "stream closed before response.completed" 盲重连）。
// 同时标记流内错误，保证挂在 200 流上的失败仍进入 ops 错误看板。
func writeOpenAICompactSSEFailureMessage(c *gin.Context, statusCode int, errType, message string) {
	_ = writeOpenAICompactSSEFailureMessageWithCheck(c, statusCode, errType, message, false)
}

func writeOpenAICompactSSEFailureMessageWithCheck(c *gin.Context, statusCode int, errType, message string, checked bool) error {
	return writeOpenAICompactSSEFailureEvent(c, statusCode, errType, errType, message, checked)
}

// writeOpenAICompactSSEFailureWithCode 同 writeOpenAICompactSSEFailureMessage，
// 但 response.error.code 使用调用方给出的结构化错误码（如
// invalid_encrypted_content），供客户端区分确定性请求失败；code 为空时回落
// upstream_error。ops 侧的错误类型保持 upstream_error 不变。message 由调用方
// 负责脱敏。
//
// 容量降载码（server_is_overloaded / slow_down）不得原样写进 response.failed：
// Codex 把它们判为致命错误并直接终止会话，所有写 response.failed 的路径都改写为
// 可重试的 openAICapacityShedRetryableClientCode（见该常量注释）。
func writeOpenAICompactSSEFailureWithCode(c *gin.Context, statusCode int, code, message string, checked bool) error {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "":
		code = "upstream_error"
	case "server_is_overloaded", "slow_down":
		code = openAICapacityShedRetryableClientCode
	}
	return writeOpenAICompactSSEFailureEvent(c, statusCode, "upstream_error", code, message, checked)
}

func writeOpenAICompactSSEFailureEvent(c *gin.Context, statusCode int, opsErrType, code, message string, checked bool) error {
	return writeOpenAICompactSSEFailureEventWithOptions(c, statusCode, opsErrType, code, message, false, checked)
}

func writeOpenAICompactSSERequestScopedFailureEvent(c *gin.Context, statusCode int, opsErrType, code, message string) {
	_ = writeOpenAICompactSSEFailureEventWithOptions(c, statusCode, opsErrType, code, message, true, false)
}

func writeOpenAICompactSSEFailureEventWithOptions(c *gin.Context, statusCode int, opsErrType, code, message string, requestScoped, checked bool) error {
	if c == nil {
		return nil
	}
	if requestScoped {
		MarkOpsStreamErrorValue(c, OpsStreamError{
			ErrType:        opsErrType,
			Code:           code,
			Message:        message,
			IntendedStatus: statusCode,
			RequestScoped:  true,
		})
	} else {
		MarkOpsStreamError(c, opsErrType, message, statusCode)
	}
	model := ""
	if c.Request != nil {
		ctx := c.Request.Context()
		model, _ = ctx.Value(ctxkey.Model).(string)
		model = compositeClientModel(ctx, model)
	}
	payload, err := json.Marshal(map[string]any{
		"type":            "response.failed",
		"sequence_number": 0,
		"response": map[string]any{
			"id":     "resp_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
			"object": "response",
			// 严格客户端把 created_at 当必填字段，缺失会反序列化失败，
			// 终止事件就白发了（退化成盲重连）。与 writeResponsesFailedSSE 对齐。
			"created_at": time.Now().Unix(),
			"model":      model,
			"status":     "failed",
			"output":     []any{},
			"error": map[string]any{
				"code":    code,
				"message": message,
			},
		},
	})
	if err != nil {
		return err
	}
	if checked {
		body := append([]byte("event: response.failed\ndata: "), payload...)
		body = append(body, '\n', '\n')
		_, err := deliverOpenAIBufferedResponse(c.Request.Context(), c, http.StatusOK, "text/event-stream", body)
		return err
	}
	_, _ = c.Writer.Write([]byte("event: response.failed\ndata: "))
	_, _ = c.Writer.Write(payload)
	_, _ = c.Writer.Write([]byte("\n\n"))
	c.Writer.Flush()
	return nil
}

// buildOpenAICompactSSEPayload 把 compact 的 Response JSON 转成 SSE 事件序列：
// 每个 output[] item 一条 response.output_item.done，最后一条 response.completed
// 携带完整 response 对象。Codex 的 SSE 解析只从 output_item.done 收集 item，
// 并要求 response.completed 的 response.id 必填、usage（若存在）必须携带
// input_tokens/output_tokens/total_tokens 整数字段，否则整条 completed 事件
// 解析失败，故此处做兜底修补。每帧还要带单调的 sequence_number：grok-build
// 把它当必填，缺了整轮反序列化失败。
func buildOpenAICompactSSEPayload(finalResponse []byte) ([]byte, bool) {
	if len(finalResponse) == 0 || !gjson.ValidBytes(finalResponse) {
		return nil, false
	}
	if !gjson.ParseBytes(finalResponse).IsObject() {
		return nil, false
	}
	// SSE 的 data 行不允许出现裸换行：上游 JSON 可能是 pretty-printed 形态，
	// 嵌入前必须压缩为单行。
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, finalResponse); err != nil {
		return nil, false
	}
	response := compacted.Bytes()
	root := gjson.ParseBytes(response)
	if strings.TrimSpace(root.Get("id").String()) == "" {
		next, err := sjson.SetBytes(response, "id", "resp_"+strings.ReplaceAll(uuid.NewString(), "-", ""))
		if err != nil {
			return nil, false
		}
		response = next
	}
	if usage := gjson.GetBytes(response, "usage"); usage.Exists() && !openAICompactUsageParsableByCodex(usage) {
		next, err := sjson.DeleteBytes(response, "usage")
		if err != nil {
			return nil, false
		}
		response = next
	}

	var buf bytes.Buffer
	outputIndex := 0
	sequenceNumber := 0
	appendEvent := func(eventType string, data []byte) bool {
		numbered, err := sjson.SetBytes(data, "sequence_number", sequenceNumber)
		if err != nil {
			return false
		}
		sequenceNumber++
		_, _ = buf.WriteString("event: ")
		_, _ = buf.WriteString(eventType)
		_, _ = buf.WriteString("\ndata: ")
		_, _ = buf.Write(numbered)
		_, _ = buf.WriteString("\n\n")
		return true
	}
	for _, item := range gjson.GetBytes(response, "output").Array() {
		if !item.IsObject() {
			continue
		}
		event, err := sjson.SetBytes([]byte(`{"type":"response.output_item.done"}`), "output_index", outputIndex)
		if err != nil {
			return nil, false
		}
		event, err = sjson.SetRawBytes(event, "item", []byte(item.Raw))
		if err != nil {
			return nil, false
		}
		if !appendEvent("response.output_item.done", event) {
			return nil, false
		}
		outputIndex++
	}

	completed, err := sjson.SetRawBytes([]byte(`{"type":"response.completed"}`), "response", response)
	if err != nil {
		return nil, false
	}
	if !appendEvent("response.completed", completed) {
		return nil, false
	}
	return buf.Bytes(), true
}

func openAICompactUsageParsableByCodex(usage gjson.Result) bool {
	if !usage.IsObject() {
		return false
	}
	for _, field := range []string{"input_tokens", "output_tokens", "total_tokens"} {
		if usage.Get(field).Type != gjson.Number {
			return false
		}
	}
	return true
}
