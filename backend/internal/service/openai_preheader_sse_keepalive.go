package service

import (
	"time"

	"github.com/gin-gonic/gin"
)

// startOpenAIHeaderWaitSSEKeepalive 在等待上游 HTTP 响应头期间为下游启动 SSE
// 心跳（#9887）。
//
// 普通 /v1/responses 转发（Forward）与 Auto Passthrough 的 SSE 心跳原先都只在
// 上游响应头到达之后才启动：前者在 handleStreamingResponseWithReasoning 的流
// 循环里，后者在 handleStreamingResponsePassthrough 入口。上游迟迟不返回响应头
// 时下游一个字节都收不到，Codex 等客户端或中间反向代理会按空闲超时断开连接，
// 即使 gateway.stream_keepalive_interval 已配置且上游稍后会正常响应。
//
// 这里复用请求级 SSE 心跳器（startOpenAISSEKeepalive），只覆盖 doOpenAIUpstream
// 的响应头等待窗口：上游响应头一到即停拍，后续流循环继续使用原有心跳策略。
//   - 仅对客户端流式请求启用；非流式请求与 interval<=0 保持原样；
//   - 首拍延迟一个完整 interval：快速返回的 4xx/5xx 仍保留真实 HTTP 状态码；
//   - 心跳仅是 SSE 注释，不计入语义输出，pre-output failover / retry 不受影响
//     （字节由 OpenAICompactKeepaliveAdjustedWrittenSize 统一排除）；
//   - 一旦心跳把响应头提交为 200，后续上游错误由既有 committed-stream 路径降级
//     为流内终止事件，不会把 JSON 拼进已提交的 SSE 流。
//
// 若请求级已有活跃心跳（例如 compact 路径由 handler 启动），不重复启动；新实例
// 会覆盖 context 中的心跳器，旧 goroutine 仍在写，会造成并发写同一 writer。
func (s *OpenAIGatewayService) startOpenAIHeaderWaitSSEKeepalive(c *gin.Context, streaming bool) func() {
	if !streaming || s == nil || s.cfg == nil || s.cfg.Gateway.StreamKeepaliveInterval <= 0 {
		return func() {}
	}
	return ensureOpenAIHeaderWaitSSEKeepalive(c, time.Duration(s.cfg.Gateway.StreamKeepaliveInterval)*time.Second)
}

// StartOpenAIStreamSSEKeepalive 为整个流式请求启动请求级 SSE 心跳（幂等）：
// 已有活跃心跳（compact 路径或前一次尝试）时直接复用并返回 no-op stop。
// handler 在进入换号/重试循环前调用它，可让心跳覆盖首次响应头等待之外的
// 失败切换窗口；真实响应写回会通过 wrapper 自动停拍，handler 结束时 defer
// stop 兜底清理。
func StartOpenAIStreamSSEKeepalive(c *gin.Context, interval time.Duration) func() {
	return ensureOpenAIHeaderWaitSSEKeepalive(c, interval)
}

// ensureOpenAIHeaderWaitSSEKeepalive 是 startOpenAIHeaderWaitSSEKeepalive 的实现，
// 独立出 duration 参数以便单元测试使用短间隔。
func ensureOpenAIHeaderWaitSSEKeepalive(c *gin.Context, interval time.Duration) func() {
	if c == nil || c.Writer == nil || interval <= 0 {
		return func() {}
	}
	// 已有活跃心跳（compact 路径的 handler 级心跳）正在覆盖整段请求，直接复用。
	if openAISSEKeepaliveRunning(c) {
		return func() {}
	}
	// 上一次尝试的心跳器已停止，但包装器可能仍挂在 c.Writer 上（例如排队等待的
	// ping 通过 wrapper.Header()/Write() suspend 了 compact 心跳却没有解包）。
	// 先解包已停用的心跳包装器，避免每次重试/换号在 writer 上叠加一层。
	// 时序安全：suspend 走 k.Stop()，beat() 全程持有 k.mu，因此 Stop 返回时不会
	// 再有在途 beat；下面的 openAIKeepaliveActive 同样获取 k.mu，观察到 stopped
	// 即与旧 goroutine 建立 happens-before，可以安全接管底层 writer。
	// 下方 startOpenAISSEKeepalive 不会早退（c/c.Writer 非空与 interval>0 已在上方
	// 校验）；即使早退，context 中旧心跳器的 k.writer 也正是这里刚解包出的同一
	// 底层 writer，Stop / OpenAICompactKeepaliveAdjustedWrittenSize 的统计仍一致，
	// 保留旧实例还能维持跨重试的 committed 判定与 accounting 累计。
	for {
		w, ok := c.Writer.(*openAICompactKeepaliveWriter)
		if !ok || w.ResponseWriter == nil || w.k == nil {
			break
		}
		if openAIKeepaliveActive(w.k) {
			return func() {}
		}
		c.Writer = w.ResponseWriter
	}
	return startOpenAISSEKeepalive(c, interval)
}

// openAISSEKeepaliveRunning 报告当前请求级 SSE 心跳器是否仍在运行。
func openAISSEKeepaliveRunning(c *gin.Context) bool {
	if c == nil {
		return false
	}
	value, ok := c.Get(openAICompactSSEKeepaliveKey)
	if !ok {
		return false
	}
	k, ok := value.(*openAICompactSSEKeepalive)
	if !ok || k == nil {
		return false
	}
	return openAIKeepaliveActive(k)
}

func openAIKeepaliveActive(k *openAICompactSSEKeepalive) bool {
	if k == nil {
		return false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return !k.stopped
}
