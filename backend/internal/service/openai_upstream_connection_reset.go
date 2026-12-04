package service

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"

	"github.com/gin-gonic/gin"
)

// 移植自上游 Wei-Shaw/sub2api cbde784ed（issue #8933）。
//
// 上游前面的 CDN 会整条重置一个 HTTP/2 TCP 连接，复用在这条连接上的所有请求
// 一起失败；上游通常已经读完请求体并照常计费，网关却拿不到流和 usage。连接是
// 建立之后、给客户端写出任何字节之前断的，就在同一个账号上重放一次：坏的是
// 这条共享连接，不是账号凭证，所以不计入账号健康。
//
// 与上游的差异：判定收窄。上游把裸 io.EOF 也算作重置，并且先匹配 errno 再看
// 拨号/代理否决词。这里只认下面这些"已建立连接/流被拆掉"的明确信号，否决词
// 先于一切正向匹配。

// openAIUpstreamConnectionResetMarkers 是已建立的连接或其上某条流被拆掉的
// 传输层错误文本。拨号、代理、超时类失败不在此列，重放只会重复失败。
var openAIUpstreamConnectionResetMarkers = []string{
	"connection reset by peer",
	"connection was forcibly closed",
	"broken pipe",
	// HTTP/2 连接在流未结束时被对端关闭（无 GOAWAY）时，x/net/http2 把 io.EOF
	// 改写成 io.ErrUnexpectedEOF；HTTP/1.1 响应体被截断同理。
	"unexpected eof",
	// fork 0b0db2a7a / enableOpenAIHTTP2KeepAlive 的 PING 探测判定死连接后，
	// 流上报的就是这句。
	"http2: client connection lost",
	"server sent goaway",
}

// openAIUpstreamResetHTTP2StreamCodes 是 CDN/代理丢弃单条 HTTP/2 流时常用的
// RST_STREAM 错误码。PROTOCOL_ERROR、FLOW_CONTROL_ERROR、ENHANCE_YOUR_CALM、
// HTTP_1_1_REQUIRED 等要么是确定性失败、要么是对端在限流，重放没有意义，不在此列。
var openAIUpstreamResetHTTP2StreamCodes = []string{
	"internal_error",
	"cancel",
	"refused_stream",
}

// openAIUpstreamNonResetMarkers 一票否决重放，即使错误文本里同时带有重置特征。
// 拨号、DNS、代理握手、TLS 握手、超时类失败发生在请求到达上游之前或属于
// 截止时间，应继续走原有的换号处理。
var openAIUpstreamNonResetMarkers = []string{
	"connection refused",
	"no route to host",
	"network is unreachable",
	"no such host",
	"dial tcp",
	"proxyconnect",
	"socks connect",
	"socks5 connect",
	"connect to proxy",
	"connect request",
	"connect response",
	"proxy connect",
	"tls handshake",
	"timeout",
	"deadline exceeded",
	"context canceled",
}

// isOpenAIUpstreamConnectionResetError 判断 err 是否是已建立的上游连接被重置/
// 关闭。超时、取消、拨号与代理握手失败都排除在外：它们不是这次修复要吸收的
// 共享连接事故。裸 io.EOF 也不认：net/http 在拨号、代理、TLS 握手阶段对端
// 直接关连接时同样报 EOF，单凭它分不清请求有没有发出去。
func isOpenAIUpstreamConnectionResetError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}
	// TCP/TLS 握手或代理 CONNECT 期间的重置属于拨号阶段，请求还没发到上游，
	// 由原有的可达性处理负责。
	var opErr *net.OpError
	if errors.As(err, &opErr) && (opErr.Op == "dial" || opErr.Op == "proxyconnect") {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(err.Error()))
	for _, marker := range openAIUpstreamNonResetMarkers {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	if errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	for _, marker := range openAIUpstreamConnectionResetMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if strings.Contains(lower, "stream error: stream id ") {
		for _, code := range openAIUpstreamResetHTTP2StreamCodes {
			if strings.Contains(lower, "; "+code) {
				return true
			}
		}
	}
	return false
}

// openAIUpstreamRequestMayHaveReachedUpstreamViaPlugin 报告插件转发可能已经在
// 上游执行过。重放可能重复副作用（和计费），所以不做重置重放——与
// handleOpenAIUpstreamTransportError 换号前的判断一致。
func openAIUpstreamRequestMayHaveReachedUpstreamViaPlugin(err error) bool {
	var pluginErr *PluginTransportError
	return errors.As(err, &pluginErr) && pluginErr != nil && pluginErr.RequestSent
}

// appendOpenAIUpstreamResetReplayOps 把一次同号重放记成一条 ops 上游事件
// （kind=same_account_retry，与加密语义重试同一 kind）。重放成功时，这条请求会
// 作为"已恢复"落进 ops_error_logs，上线后可以按 kind + 文案统计重放次数和效果。
// 只记录：不调用 setOpsUpstreamError（不改写本次请求最终的上游错误字段），
// 也不碰账号健康。
func appendOpenAIUpstreamResetReplayOps(c *gin.Context, account *Account, err error) {
	if c == nil || account == nil {
		return
	}
	message := openAIUpstreamResetReplayOpsMessage
	if err != nil {
		message += ": " + err.Error()
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:     opsUpstreamProxyID(account),
		ProxyName:   opsUpstreamProxyName(account),
		Platform:    account.Platform,
		AccountID:   account.ID,
		AccountName: account.Name,
		Kind:        "same_account_retry",
		Message:     message,
	})
}

const openAIUpstreamResetReplayOpsMessage = "upstream connection reset before output; retrying once on the same account"

// openAIUpstreamResetRetryAllowed 判断刚失败的这次尝试能否在同一账号上重放一次。
// 窗口刻意收得很窄：
//   - 失败是连接重置（见上面的判定）；
//   - 客户端仍连着，重放有人接收；
//   - 请求体可以重建（GetBody 非空）；
//   - 本次尝试没有向客户端写出任何语义字节。心跳注释不计，与现有首字前换号的
//     计数口径一致：它们不含模型输出，重放不会重复客户端已消费的内容。
func openAIUpstreamResetRetryAllowed(
	c *gin.Context,
	req *http.Request,
	clientCtx context.Context,
	outputSizeBefore int,
	connectionReset bool,
) bool {
	if !connectionReset {
		return false
	}
	if c == nil || c.Writer == nil || req == nil || req.GetBody == nil {
		// 没有 GetBody 就无法重建已被消费的请求体；硬重放会发出空/残缺的请求，
		// 还多计一次失败的上游调用。
		return false
	}
	if clientCtx != nil && clientCtx.Err() != nil {
		return false
	}
	if IsResponseCommitted(c) {
		return false
	}
	return OpenAICompactKeepaliveAdjustedWrittenSize(c) == outputSizeBefore
}
